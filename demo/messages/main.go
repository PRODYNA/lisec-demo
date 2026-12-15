package main

import (
	"context"
	"demo/messages/internal/telemetry"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/urfave/cli/v3"
	"github.com/valkey-io/valkey-go"
	"github.com/valkey-io/valkey-go/valkeyotel"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "messages"

// version is "undefined" unless set when building. Go cannot change a
// constant at link time, so it is a variable:
//
//	go build -ldflags "-X main.version=1.2.3"
var version = "undefined"

// serviceFlags are the service's settings. Each one can be given on the
// command line (--topic-name) or through the environment variable derived
// from its name (TOPIC_NAME).
func serviceFlags() []cli.Flag {
	return []cli.Flag{
		stringFlag("log-format", "Log format on stdout: json or text", "json", false),
		stringFlag("auth-enabled", "Require and forward Microsoft Entra ID tokens: true or false", "false", false),
		stringFlag("auth-tenant-id", "Microsoft Entra tenant ID (with auth-enabled)", "", false),
		stringFlag("auth-audience", "Client ID of the API app registration the tokens are issued for (with auth-enabled)", "", false),
		stringFlag("auth-scope", "Scope of the service's own token for calls without a user (default: <auth-audience>/.default)", "", false),
		stringFlag("auth-allowed-clients", "Comma-separated client IDs whose app tokens the API accepts; empty: any client of the tenant", "", false),
		stringFlag("http-port", "TCP port the HTTP server listens on", "8080", false),
		stringFlag("main-path", "URL path prefix the service is served under", "/messages/api", false),
		stringFlag("servicebus-connection-string", "Azure Service Bus connection string (emulator or SAS key); takes precedence over servicebus-namespace", "", false),
		stringFlag("servicebus-namespace", "Service Bus namespace host name (e.g. sb-democomp-dev.servicebus.windows.net), reached with the managed identity", "", false),
		stringFlag("servicebus-topics", "comma-separated Service Bus topics to consume", "", true),
		stringFlag("servicebus-subscription", "Service Bus subscription name to consume with", "", true),
		stringFlag("valkey-address", "Valkey address (host:port) for the message feed", "", false),
		stringFlag("messages-history-limit", "number of messages kept in the feed history", "1000", false),
		stringFlag("messages-stream", "Valkey stream key the feed is stored in", "messages:feed", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "Message feed service",
		Version: version,
		Commands: []*cli.Command{
			{
				Name:  "service",
				Usage: "start the service",
				Flags: serviceFlags(),
				// Report wrong or missing settings through the JSON log below
				// instead of printing usage text.
				OnUsageError: func(_ context.Context, _ *cli.Command, err error, _ bool) error { return err },
				Action: func(_ context.Context, cmd *cli.Command) error {
					exportFlags(cmd)
					if code := telemetry.Run(serviceName, version, run); code != 0 {
						return cli.Exit("", code)
					}
					return nil
				},
			},
			{
				Name:  "version",
				Usage: "print the version",
				Action: func(_ context.Context, cmd *cli.Command) error {
					_, err := fmt.Fprintln(cmd.Root().Writer, version)
					return err
				},
			},
		},
	}
	if err := cmd.Run(context.Background(), os.Args); err != nil {
		slog.Error("service failed", "error", err)
		os.Exit(1)
	}
}

// envName derives a flag's environment variable: topic-name -> TOPIC_NAME.
func envName(flag string) string {
	return strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}

func stringFlag(name, usage, value string, required bool) *cli.StringFlag {
	return &cli.StringFlag{
		Name:     name,
		Usage:    usage,
		Value:    value,
		Required: required,
		Sources:  cli.EnvVars(envName(name)),
	}
}

// exportFlags writes the resolved flag values (command line, then
// environment, then default) back to the environment the service reads.
func exportFlags(cmd *cli.Command) {
	for _, f := range cmd.Flags {
		sf, ok := f.(*cli.StringFlag)
		if !ok {
			continue
		}
		value := cmd.String(sf.Name)
		if value == "" {
			continue
		}
		os.Setenv(envName(sf.Name), value)
	}
}

// update is the SSE payload; messages-frontend renders it unchanged.
type update struct {
	Type      string    `json:"type"`
	Messages  []message `json:"messages,omitempty"`
	Message   *message  `json:"message,omitempty"`
	Connected bool      `json:"connected"`
	Gap       bool      `json:"gap"`
}

// feed consumes the Service Bus subscriptions into the store and serves the
// stored messages. Replicas compete for deliveries and share the store.
type feed struct {
	store     *store
	connected atomic.Bool
	// pollWait bounds one blocking stream read, so status changes and client
	// disconnects are noticed.
	pollWait time.Duration
}

// receive stores one delivery and completes it only after it is stored, so a
// failed write leaves the message on the subscription for a retry.
func (f *feed) receive(d *telemetry.Delivery) {
	f.connected.Store(true)
	ctx, end := telemetry.Consume(d)
	defer end()
	var envelope event.Event
	err := json.Unmarshal(d.Data, &envelope)
	if err == nil {
		err = envelope.Validate()
	}
	if err != nil {
		// Invalid events are still shown in the feed, as before the split.
		slog.ErrorContext(ctx, "invalid CloudEvent received", "topic", d.Topic, "error", err)
	}
	added, err := f.store.add(ctx, deliveryKey(d.Topic, d.Subscription, d.Sequence), d.Topic, d.Data, time.Now())
	if err != nil {
		slog.ErrorContext(ctx, "store message", "topic", d.Topic, "error", err)
		if err := d.Retry(5 * time.Second); err != nil {
			slog.ErrorContext(ctx, "abandon message", "topic", d.Topic, "error", err)
		}
		return
	}
	if !added {
		slog.InfoContext(ctx, "duplicate delivery skipped", "topic", d.Topic, "ordering_key", d.Sequence)
	}
	if err := d.Complete(); err != nil {
		slog.ErrorContext(ctx, "complete message", "topic", d.Topic, "error", err)
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func run() error {
	serviceBusConnection := os.Getenv("SERVICEBUS_CONNECTION_STRING")
	serviceBusNamespace := os.Getenv("SERVICEBUS_NAMESPACE")
	path := strings.TrimRight(env("MAIN_PATH", "/messages/api"), "/")
	port := env("HTTP_PORT", "8080")
	address := os.Getenv("VALKEY_ADDRESS")
	if address == "" {
		return errNoValkey
	}
	limit, err := strconv.Atoi(env("MESSAGES_HISTORY_LIMIT", "1000"))
	if err != nil || limit < 1 {
		return fmt.Errorf("MESSAGES_HISTORY_LIMIT must be a positive number")
	}
	topics, err := telemetry.RequireEnvList("SERVICEBUS_TOPICS")
	if err != nil {
		return err
	}
	subscription, err := telemetry.RequireEnv("SERVICEBUS_SUBSCRIPTION")
	if err != nil {
		return err
	}
	slog.Info("service configuration", "http_port", port, "main_path", path, "valkey", address,
		"history_limit", limit, "servicebus", telemetry.ServiceBusEndpoint(serviceBusConnection, serviceBusNamespace))
	client, err := valkeyotel.NewClient(valkey.ClientOption{InitAddress: []string{address}, DisableCache: true})
	if err != nil {
		return fmt.Errorf("connect to Valkey: %w", err)
	}
	defer client.Close()
	f := &feed{store: &store{client: client, stream: env("MESSAGES_STREAM", "messages:feed"), limit: limit}, pollWait: 5 * time.Second}
	bus, err := telemetry.NewBus(serviceBusConnection, serviceBusNamespace)
	if err != nil {
		return fmt.Errorf("connect to Service Bus: %w", err)
	}
	defer bus.Close()
	if err = bus.Check(context.Background(), nil, subscription, topics); err != nil {
		return fmt.Errorf("service bus unavailable: %w", err)
	}
	options := &telemetry.SubscribeOptions{OnError: func(error) { f.connected.Store(false) }}
	for _, topic := range topics {
		if err := bus.Subscribe(topic, subscription, f.receive, options); err != nil {
			return fmt.Errorf("subscribe to %s: %w", topic, err)
		}
	}
	f.connected.Store(true)
	return telemetry.Serve(":"+port, telemetry.RequireAuth(routes(f, path)), path, path+"/messages", path+"/events")
}

func routes(f *feed, path string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET "+path+"/messages", func(w http.ResponseWriter, r *http.Request) {
		messages, _, err := f.store.snapshot(r.Context())
		if err != nil {
			slog.ErrorContext(r.Context(), "read messages", "error", err)
			http.Error(w, "messages unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(messages)
	})
	mux.HandleFunc("GET "+path+"/events", func(w http.ResponseWriter, r *http.Request) {
		telemetry.Activity(r.Context(), "Stream messages", "message", "subscribe", "")
		flusher, ok := w.(http.Flusher)
		if !ok {
			telemetry.ActivityError(r.Context())
			http.Error(w, "streaming not supported", http.StatusInternalServerError)
			return
		}
		messages, last, err := f.store.snapshot(r.Context())
		if err != nil {
			telemetry.ActivityError(r.Context())
			slog.ErrorContext(r.Context(), "read messages snapshot", "error", err)
			http.Error(w, "messages unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		send := func(u update) error {
			data, err := json.Marshal(u)
			if err != nil {
				return err
			}
			if _, err = fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return err
			}
			flusher.Flush()
			return nil
		}
		connected := f.connected.Load()
		if err := send(update{Type: "snapshot", Messages: messages, Connected: connected}); err != nil {
			slog.ErrorContext(r.Context(), "send messages snapshot", "error", err)
			return
		}
		// Stream reads are not traced per poll; the request span covers the stream.
		ctx := context.WithoutCancel(r.Context())
		for r.Context().Err() == nil {
			batch, next, err := f.store.next(r.Context(), last, f.pollWait)
			healthy := err == nil && f.connected.Load()
			if err != nil && r.Context().Err() == nil {
				slog.ErrorContext(ctx, "read messages stream", "error", err)
			}
			if healthy != connected {
				connected = healthy
				if send(update{Type: "status", Connected: connected}) != nil {
					return
				}
			}
			if err != nil {
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
				continue
			}
			last = next
			for i := range batch {
				if send(update{Type: "message", Message: &batch[i], Connected: connected}) != nil {
					return
				}
			}
		}
	})
	return mux
}
