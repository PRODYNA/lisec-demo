package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type testPublisher struct {
	msg *azservicebus.Message
	err error
}

const testCloudEvent = `{"specversion":"1.0","id":"event-123","source":"urn:democomp:customer","type":"com.democomp.customer.created.v1","subject":"customer/123","datacontenttype":"application/json","data":{"id":"123"}}`

func (p *testPublisher) SendMessage(_ context.Context, msg *azservicebus.Message, _ *azservicebus.SendMessageOptions) error {
	p.msg = msg
	return p.err
}

func TestServiceBusEndpointHidesKey(t *testing.T) {
	got := ServiceBusEndpoint("Endpoint=sb://example.servicebus.windows.net/;SharedAccessKeyName=rule;SharedAccessKey=secret", "")
	if got != "sb://example.servicebus.windows.net/" {
		t.Fatalf("unexpected endpoint %q", got)
	}
}

func TestServiceBusEndpointFallsBackToNamespace(t *testing.T) {
	if got := ServiceBusEndpoint("", "sb://example.servicebus.windows.net/"); got != "example.servicebus.windows.net" {
		t.Fatalf("unexpected endpoint %q", got)
	}
}

func TestNewBusNeedsConnectionStringOrNamespace(t *testing.T) {
	if _, err := NewBus("", ""); err == nil {
		t.Fatal("expected an error without connection string and namespace")
	}
}

// Creating the client neither connects nor fetches a token yet.
func TestNewBusWithNamespaceUsesAzureCredential(t *testing.T) {
	bus, err := NewBus("", "example.servicebus.windows.net")
	if err != nil {
		t.Fatalf("NewBus: %v", err)
	}
	bus.Close()
}

func TestMessagePropagationSurvivesPersistence(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	oldProvider, oldPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	defer func() {
		otel.SetTracerProvider(oldProvider)
		otel.SetTextMapPropagator(oldPropagator)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	ctx, parent := provider.Tracer("test").Start(context.Background(), "mutation")
	defer parent.End()
	state, err := trace.ParseTraceState("vendor=value")
	if err != nil {
		t.Fatal(err)
	}
	ctx = trace.ContextWithSpanContext(ctx, parent.SpanContext().WithTraceState(state))
	// Match the outbox's JSON round trip across a process restart.
	encoded, err := json.Marshal(Inject(ctx))
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]string
	if err := json.Unmarshal(encoded, &persisted); err != nil {
		t.Fatal(err)
	}
	publisher := &testPublisher{}
	if err := Publish(Extract(context.Background(), persisted), publisher, "customer", []byte(testCloudEvent)); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		ID          string            `json:"id"`
		TraceParent string            `json:"traceparent"`
		TraceState  string            `json:"tracestate"`
		Data        map[string]string `json:"data"`
	}
	msg := publisher.msg
	if err := json.Unmarshal(msg.Body, &envelope); err != nil ||
		envelope.TraceParent == "" || envelope.TraceParent != msg.ApplicationProperties["traceparent"] ||
		envelope.TraceState != "vendor=value" || envelope.TraceState != msg.ApplicationProperties["tracestate"] ||
		envelope.ID != "event-123" || envelope.Data["id"] != "123" ||
		msg.ContentType == nil || *msg.ContentType != "application/cloudevents+json" ||
		msg.MessageID == nil || *msg.MessageID != "event-123" || msg.Subject == nil || *msg.Subject != "customer/123" {
		t.Fatal("producer must embed context in CloudEvents without changing event identity/data")
	}
	consumer, end := Consume(&Delivery{Topic: "customer", Subscription: "test", Data: msg.Body})
	if trace.SpanContextFromContext(consumer).TraceID() != parent.SpanContext().TraceID() {
		t.Error("consumer lost originating trace")
	}
	end()
	spans := exporter.GetSpans()
	if len(spans) != 2 || spans[0].SpanKind != trace.SpanKindProducer ||
		spans[1].SpanKind != trace.SpanKindConsumer || spans[1].Parent.SpanID() != spans[0].SpanContext.SpanID() {
		t.Fatalf("invalid producer/consumer relationship: %+v", spans)
	}
	publisher.err = errors.New("broker unavailable")
	if err := Publish(ctx, publisher, "customer", []byte(testCloudEvent)); !errors.Is(err, publisher.err) {
		t.Fatalf("publish error not returned: %v", err)
	}
	spans = exporter.GetSpans()
	if spans[len(spans)-1].Status.Code != codes.Error {
		t.Error("publish failure must mark producer span as failed")
	}
}

func TestUnsettleableDeliveryIgnoresSettlement(t *testing.T) {
	d := &Delivery{Topic: "customer"}
	if d.Complete() != nil || d.Retry(0) != nil || d.DeadLetter(errors.New("bad")) != nil {
		t.Fatal("deliveries without a receiver must settle as no-ops")
	}
}

func TestOrderingKeySurvivesSequenceReset(t *testing.T) {
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	before := OrderingKey(base, 5000)
	sameMillisecond := OrderingKey(base, 5001)
	afterReset := OrderingKey(base.Add(time.Second), 1)
	if !(before < sameMillisecond && sameMillisecond < afterReset) {
		t.Fatalf("keys must increase across ties and broker resets: %d %d %d", before, sameMillisecond, afterReset)
	}
	if OrderingKey(base, 7) != OrderingKey(base, 7) {
		t.Fatal("redelivery must keep its key")
	}
	if key := OrderingKey(time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), 1<<40); key>>63 != 0 {
		t.Fatalf("key must fit a signed BIGINT: %d", key)
	}
}

func TestRequireEnv(t *testing.T) {
	t.Setenv("TEST_TOPIC", " customer ")
	t.Setenv("TEST_TOPICS", "customer, product,,order ")
	t.Setenv("TEST_EMPTY", " , ")
	if got, err := RequireEnv("TEST_TOPIC"); err != nil || got != "customer" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := RequireEnv("TEST_MISSING"); err == nil {
		t.Fatal("missing setting must fail")
	}
	if got, err := RequireEnvList("TEST_TOPICS"); err != nil || len(got) != 3 || got[2] != "order" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := RequireEnvList("TEST_EMPTY"); err == nil {
		t.Fatal("empty list must fail")
	}
}

// Check fails instead of letting the service start without Service Bus.
func TestCheckFailsWithoutServiceBus(t *testing.T) {
	bus, err := NewBus("Endpoint=sb://127.0.0.1:5999;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=SAS_KEY_VALUE;UseDevelopmentEmulator=true;", "")
	if err != nil {
		t.Fatalf("NewBus: %v", err)
	}
	defer bus.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := bus.Check(ctx, []string{"topic"}, "subscription", []string{"topic"}); err == nil {
		t.Fatal("expected Check to fail without a reachable Service Bus")
	}
}
