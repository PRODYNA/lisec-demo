package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/cloudevents/sdk-go/v2/event"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const messagingSystem = "servicebus"

func Inject(ctx context.Context) map[string]string {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	return carrier
}

func Extract(ctx context.Context, carrier map[string]string) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(carrier))
}

// ServiceBusEndpoint returns the namespace endpoint of a connection string
// without the shared access key, for logging.
// ServiceBusEndpoint names the Service Bus endpoint for logs without its key:
// the connection string's endpoint, or else the namespace.
func ServiceBusEndpoint(connectionString, namespace string) string {
	for _, part := range strings.Split(connectionString, ";") {
		if key, value, ok := strings.Cut(part, "="); ok && strings.EqualFold(strings.TrimSpace(key), "Endpoint") {
			return value
		}
	}
	return serviceBusHost(namespace)
}

// serviceBusHost accepts the namespace as host name or as sb:// URL.
func serviceBusHost(namespace string) string {
	namespace = strings.TrimSpace(namespace)
	namespace = strings.TrimPrefix(namespace, "sb://")
	return strings.TrimSuffix(namespace, "/")
}

// RequireEnv returns a required setting such as a topic or subscription name.
func RequireEnv(key string) (string, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return value, nil
}

// RequireEnvList returns a required comma-separated setting.
func RequireEnvList(key string) ([]string, error) {
	value, err := RequireEnv(key)
	if err != nil {
		return nil, err
	}
	var values []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			values = append(values, item)
		}
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("%s is required", key)
	}
	return values, nil
}

// Sender sends one message to a topic; *azservicebus.Sender implements it.
type Sender interface {
	SendMessage(ctx context.Context, message *azservicebus.Message, options *azservicebus.SendMessageOptions) error
}

// Bus owns the Service Bus client, one sender per topic and the receive loops.
type Bus struct {
	client  *azservicebus.Client
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	mu      sync.Mutex
	senders map[string]*azservicebus.Sender
}

// NewBus connects to Service Bus with connectionString (the emulator or a SAS
// key) when it is set, and otherwise to namespace (the namespace's host name,
// e.g. sb-democomp-dev.servicebus.windows.net) with DefaultAzureCredential: the
// workload's managed identity through Azure Workload Identity, or az login locally.
func NewBus(connectionString, namespace string) (*Bus, error) {
	var client *azservicebus.Client
	var err error
	switch namespace = serviceBusHost(namespace); {
	case connectionString != "":
		client, err = azservicebus.NewClientFromConnectionString(connectionString, nil)
	case namespace != "":
		var credential *azidentity.DefaultAzureCredential
		if credential, err = azidentity.NewDefaultAzureCredential(nil); err != nil {
			return nil, fmt.Errorf("create Azure credential: %w", err)
		}
		client, err = azservicebus.NewClient(namespace, credential, nil)
	default:
		return nil, errors.New("SERVICEBUS_CONNECTION_STRING or SERVICEBUS_NAMESPACE is required")
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	bus := &Bus{client: client, ctx: ctx, cancel: cancel, senders: map[string]*azservicebus.Sender{}}
	// On SIGTERM take no new messages, but finish the ones being handled.
	OnShutdown(bus.stopReceiving)
	return bus, nil
}

// Sender returns the cached sender for a topic.
func (b *Bus) Sender(topic string) (Sender, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sender, ok := b.senders[topic]; ok {
		return sender, nil
	}
	sender, err := b.client.NewSender(topic, nil)
	if err != nil {
		return nil, fmt.Errorf("create sender for topic %s: %w", topic, err)
	}
	b.senders[topic] = sender
	return sender, nil
}

// Publish sends a CloudEvent to a topic.
func (b *Bus) Publish(ctx context.Context, topic string, data []byte) error {
	sender, err := b.Sender(topic)
	if err != nil {
		return err
	}
	return Publish(ctx, sender, topic, data)
}

// SubscribeOptions tunes a subscription's receive loop.
type SubscribeOptions struct {
	// ReceiveAndDelete removes messages on receipt; they cannot be settled.
	ReceiveAndDelete bool
	// OnError is called when receiving fails; the loop retries afterwards.
	OnError func(error)
}

// Subscribe receives messages of one topic subscription one at a time and
// passes them to handler until the bus is closed.
func (b *Bus) Subscribe(topic, subscription string, handler func(*Delivery), options *SubscribeOptions) error {
	if options == nil {
		options = &SubscribeOptions{}
	}
	mode := azservicebus.ReceiveModePeekLock
	if options.ReceiveAndDelete {
		mode = azservicebus.ReceiveModeReceiveAndDelete
	}
	receiver, err := b.client.NewReceiverForSubscription(topic, subscription, &azservicebus.ReceiverOptions{ReceiveMode: mode})
	if err != nil {
		return fmt.Errorf("create receiver for %s/%s: %w", topic, subscription, err)
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer receiver.Close(context.Background())
		for b.ctx.Err() == nil {
			messages, err := receiver.ReceiveMessages(b.ctx, 1, nil)
			if err != nil {
				if b.ctx.Err() != nil {
					return
				}
				slog.Error("receive Service Bus messages", "topic", topic, "subscription", subscription, "error", err)
				if options.OnError != nil {
					options.OnError(err)
				}
				select {
				case <-b.ctx.Done():
				case <-time.After(5 * time.Second):
				}
				continue
			}
			for _, message := range messages {
				d := &Delivery{Topic: topic, Subscription: subscription, Data: message.Body, DeliveryCount: message.DeliveryCount,
					message: message, receiver: receiver, settleable: !options.ReceiveAndDelete, stop: b.ctx}
				var sequence int64
				if message.SequenceNumber != nil {
					sequence = *message.SequenceNumber
				}
				var enqueued time.Time
				if message.EnqueuedTime != nil {
					enqueued = *message.EnqueuedTime
				}
				d.SequenceNumber = sequence
				d.Sequence = OrderingKey(enqueued, sequence)
				handler(d)
			}
		}
	}()
	return nil
}

// OrderingKey combines the broker enqueue time (milliseconds, high bits) with
// the low 20 bits of the sequence number. Raw sequence numbers restart when the
// emulator recreates its entities or the namespace changes, which would make
// projections discard newer events as stale; the enqueue time keeps the key
// increasing, and a redelivery keeps its key.
func OrderingKey(enqueued time.Time, sequence int64) uint64 {
	millis := enqueued.UnixMilli()
	if millis < 0 {
		millis = 0
	}
	return uint64(millis)<<20 | uint64(sequence)&(1<<20-1)
}

// Close stops all receive loops and releases the connection.
// Check fails unless the service can use Service Bus as configured, so that a
// wrong namespace, missing rights or a missing topic stop it at startup
// instead of at the first message. It opens a sender link to every topic in
// publish (needs the right to send) and peeks the subscription on every topic
// in consume (needs the right to receive); it neither sends nor takes a
// message.
func (b *Bus) Check(ctx context.Context, publish []string, subscription string, consume []string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, topic := range publish {
		sender, err := b.client.NewSender(topic, nil)
		if err != nil {
			return fmt.Errorf("topic %s: %w", topic, err)
		}
		_, err = sender.NewMessageBatch(ctx, nil)
		_ = sender.Close(context.Background())
		if err != nil {
			return fmt.Errorf("send to topic %s: %w", topic, err)
		}
	}
	for _, topic := range consume {
		receiver, err := b.client.NewReceiverForSubscription(topic, subscription, nil)
		if err != nil {
			return fmt.Errorf("subscription %s/%s: %w", topic, subscription, err)
		}
		_, err = receiver.PeekMessages(ctx, 1, nil)
		_ = receiver.Close(context.Background())
		if err != nil {
			return fmt.Errorf("receive from subscription %s/%s: %w", topic, subscription, err)
		}
	}
	return nil
}

// stopReceiving stops taking new messages and waits until the messages already
// received are handled and settled: their handlers run on their own context
// (Consume), so only the pause before abandoning a failed message is cut short.
func (b *Bus) stopReceiving() {
	b.cancel()
	b.wg.Wait()
}

func (b *Bus) Close() {
	b.stopReceiving()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.mu.Lock()
	for _, sender := range b.senders {
		_ = sender.Close(ctx)
	}
	b.mu.Unlock()
	_ = b.client.Close(ctx)
}

// Delivery is one received message and its settlement.
type Delivery struct {
	Topic        string
	Subscription string
	Data         []byte
	// Sequence orders deliveries of one subscription; see OrderingKey.
	Sequence uint64
	// SequenceNumber is the broker's raw sequence number, for logs.
	SequenceNumber int64
	DeliveryCount  uint32
	message        *azservicebus.ReceivedMessage
	receiver       *azservicebus.Receiver
	settleable     bool
	stop           context.Context
}

func (d *Delivery) settle(fn func(ctx context.Context) error) error {
	if !d.settleable || d.receiver == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return fn(ctx)
}

// Complete removes the message from the subscription.
func (d *Delivery) Complete() error {
	return d.settle(func(ctx context.Context) error { return d.receiver.CompleteMessage(ctx, d.message, nil) })
}

// Retry waits for delay and then makes the message available again.
func (d *Delivery) Retry(delay time.Duration) error {
	if d.stop != nil {
		select {
		case <-d.stop.Done():
		case <-time.After(delay):
		}
	}
	return d.settle(func(ctx context.Context) error { return d.receiver.AbandonMessage(ctx, d.message, nil) })
}

// DeadLetter moves an unprocessable message to the dead-letter queue.
func (d *Delivery) DeadLetter(reason error) error {
	description := reason.Error()
	name := "invalid event"
	return d.settle(func(ctx context.Context) error {
		return d.receiver.DeadLetterMessage(ctx, d.message, &azservicebus.DeadLetterOptions{Reason: &name, ErrorDescription: &description})
	})
}

func Publish(ctx context.Context, sender Sender, topic string, data []byte) error {
	ctx, span := otel.Tracer(messagingSystem).Start(ctx, topic+" publish", trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("messaging.system", messagingSystem), attribute.String("messaging.destination.name", topic)))
	defer span.End()
	start := time.Now()
	defer func() { recordMessage(ctx, topic, "publish", start) }()
	var envelope event.Event
	if err := json.Unmarshal(data, &envelope); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid CloudEvent")
		return fmt.Errorf("decode outgoing CloudEvent: %w", err)
	}
	properties := map[string]any{}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	for key, value := range carrier {
		envelope.SetExtension(key, value)
		properties[key] = value
	}
	if err := envelope.Validate(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid CloudEvent")
		return err
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "encode CloudEvent failed")
		return err
	}
	// The CloudEvent ID doubles as MessageID so topic duplicate detection
	// drops outbox retries of the same event.
	id, subject, contentType := envelope.ID(), envelope.Subject(), "application/cloudevents+json"
	message := &azservicebus.Message{Body: body, MessageID: &id, ContentType: &contentType, ApplicationProperties: properties}
	if subject != "" {
		message.Subject = &subject
	}
	err = sender.SendMessage(ctx, message, nil)
	attrs := messageAttrs(topic, &envelope, body)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "publish failed")
		slog.ErrorContext(ctx, "message publish failed", append(attrs, "error", err)...)
		return err
	}
	slog.InfoContext(ctx, "message sent", attrs...)
	return nil
}

// messageAttrs describes a CloudEvent for logs. Payloads carry only entity
// references, so the full message body is included.
func messageAttrs(topic string, envelope *event.Event, payload []byte) []any {
	return []any{"topic", topic, "event_id", envelope.ID(), "event_type", envelope.Type(),
		"event_source", envelope.Source(), "event_subject", envelope.Subject(), "payload", string(payload)}
}

func Consume(d *Delivery) (context.Context, func()) {
	var envelope struct {
		TraceParent string `json:"traceparent"`
		TraceState  string `json:"tracestate"`
	}
	err := json.Unmarshal(d.Data, &envelope)
	carrier := map[string]string{"traceparent": envelope.TraceParent, "tracestate": envelope.TraceState}
	ctx, span := otel.Tracer(messagingSystem).Start(Extract(context.Background(), carrier),
		d.Topic+" process", trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("messaging.system", messagingSystem), attribute.String("messaging.destination.name", d.Topic),
			attribute.String("messaging.destination.subscription.name", d.Subscription)))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid CloudEvent")
		slog.ErrorContext(ctx, "decode CloudEvent trace context", "error", err)
	}
	var received event.Event
	if json.Unmarshal(d.Data, &received) != nil {
		received = event.New()
	}
	attrs := messageAttrs(d.Topic, &received, d.Data)
	if d.message != nil {
		attrs = append(attrs, "subscription", d.Subscription, "sequence_number", d.SequenceNumber, "ordering_key", d.Sequence, "delivery_count", d.DeliveryCount)
	}
	slog.InfoContext(ctx, "message received", attrs...)
	start := time.Now()
	return ctx, func() {
		recordMessage(ctx, d.Topic, "process", start)
		span.End()
	}
}

func recordMessage(ctx context.Context, topic, operation string, started time.Time) {
	duration, err := otel.Meter(messagingSystem).Float64Histogram("messaging.operation.duration", metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10))
	if err != nil {
		slog.ErrorContext(ctx, "create messaging metric", "error", err)
		return
	}
	duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(
		attribute.String("messaging.system", messagingSystem),
		attribute.String("messaging.destination.name", topic),
		attribute.String("messaging.operation.name", operation)))
}

func Projection(ctx context.Context, entity, eventType string) {
	span := trace.SpanFromContext(ctx)
	name := "Project " + entity + " " + eventType
	span.SetName(name)
	span.SetAttributes(
		attribute.String("app.activity.name", name),
		attribute.String("app.entity.type", entity),
		attribute.String("app.operation.name", "project"),
		attribute.String("app.event.type", eventType),
		attribute.String("app.activity.outcome", "success"))
}

func ProcessingError(ctx context.Context) {
	span := trace.SpanFromContext(ctx)
	span.SetStatus(codes.Error, "message processing failed")
	span.SetAttributes(attribute.String("app.activity.outcome", "error"))
}
