package main

import (
	"bytes"
	"context"
	"demo/democomp/graph"
	"demo/democomp/internal/migrate"
	"demo/democomp/internal/telemetry"
	"demo/democomp/migrations"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "democomp"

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
		stringFlag("main-path", "URL path prefix the service is served under", "/api", false),
		stringFlag("database-url", "PostgreSQL connection URL", "postgres://democomp:democomp@localhost:5432/democomp?sslmode=disable", false),
		stringFlag("database-auth", "PostgreSQL authentication: password (from database-url) or azure (Microsoft Entra token of the managed identity)", "password", false),
		stringFlag("servicebus-connection-string", "Azure Service Bus connection string (emulator or SAS key); takes precedence over servicebus-namespace", "", false),
		stringFlag("servicebus-namespace", "Service Bus namespace host name (e.g. sb-democomp-dev.servicebus.windows.net), reached with the managed identity", "", false),
		stringFlag("servicebus-publish-topic", "Service Bus topic events are published to", "", true),
		stringFlag("servicebus-subscription", "Service Bus subscription name to consume with", "", true),
		stringFlag("servicebus-customer-topic", "Service Bus topic customer events are consumed from", "", true),
		stringFlag("servicebus-product-topic", "Service Bus topic product events are consumed from", "", true),
		stringFlag("servicebus-order-topic", "Service Bus topic order events are consumed from", "", true),
		stringFlag("servicebus-pricing-topic", "Service Bus topic pricing events are consumed from", "", true),
		stringFlag("customer-api-url", "URL of the customer GraphQL API", "http://customer:8080/customer/api/graphql", false),
		stringFlag("product-api-url", "URL of the product GraphQL API", "http://product:8080/product/api/graphql", false),
		stringFlag("order-api-url", "URL of the order GraphQL API", "http://order:8080/order/api/graphql", false),
		stringFlag("pricing-api-url", "URL of the pricing GraphQL API", "http://pricing:8080/pricing/api/graphql", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "DemoComp GraphQL service",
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

var db *pgxpool.Pool
var mainPath string
var graphqlPlayground http.Handler

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func run() error {
	databaseURL := env("DATABASE_URL", "postgres://democomp:democomp@localhost:5432/democomp?sslmode=disable")
	serviceBusConnection := os.Getenv("SERVICEBUS_CONNECTION_STRING")
	serviceBusNamespace := os.Getenv("SERVICEBUS_NAMESPACE")
	slog.Info("service configuration", "http_port", env("HTTP_PORT", "8080"),
		"main_path", strings.TrimRight(env("MAIN_PATH", "/api"), "/"),
		"database", telemetry.SafeURL(databaseURL), "servicebus", telemetry.ServiceBusEndpoint(serviceBusConnection, serviceBusNamespace),
		"customer_api", telemetry.SafeURL(env("CUSTOMER_API_URL", "http://customer:8080/customer/api/graphql")),
		"product_api", telemetry.SafeURL(env("PRODUCT_API_URL", "http://product:8080/product/api/graphql")),
		"order_api", telemetry.SafeURL(env("ORDER_API_URL", "http://order:8080/order/api/graphql")),
		"pricing_api", telemetry.SafeURL(env("PRICING_API_URL", "http://pricing:8080/pricing/api/graphql")),
	)
	ctx := context.Background()
	telemetry.InitEntityMetrics(ctx, serviceName, []string{"customer", "product", "order", "price"},
		"created", "updated", "deleted", "produced", "consumed")
	mainPath = strings.TrimRight(env("MAIN_PATH", "/api"), "/")
	graphqlPlayground = playground.Handler("DemoComp GraphQL", mainPath+"/graphql", playground.WithStoragePrefix("democomp:"))
	var err error
	db, err = telemetry.NewPool(ctx, databaseURL, os.Getenv("DATABASE_AUTH"))
	if err != nil {
		return fmt.Errorf("create database pool: %w", err)
	}
	defer db.Close()
	// Fail at once if the database cannot be reached; the container then
	// exits and has to be started again.
	pingCtx, cancelPing := context.WithTimeout(ctx, 15*time.Second)
	err = db.Ping(pingCtx)
	cancelPing()
	if err != nil {
		return fmt.Errorf("database unavailable: %w", err)
	}
	if err = migrate.Up(ctx, db, migrations.FS); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}

	if err = telemetry.RegisterEntityCount(serviceName, "customer", db, `SELECT count(*) FROM democomp.customer c
		WHERE EXISTS(SELECT 1 FROM democomp.customer_origin WHERE customer_id=c.id AND NOT deleted)
		OR EXISTS(SELECT 1 FROM democomp."order" WHERE customer_id=c.id AND NOT deleted)`); err != nil {
		return fmt.Errorf("register customer count metric: %w", err)
	}
	if err = telemetry.RegisterEntityCount(serviceName, "product", db, `SELECT count(*) FROM democomp.product WHERE NOT deleted`); err != nil {
		return fmt.Errorf("register product count metric: %w", err)
	}
	if err = telemetry.RegisterEntityCount(serviceName, "order", db, `SELECT count(*) FROM democomp."order" WHERE NOT deleted`); err != nil {
		return fmt.Errorf("register order count metric: %w", err)
	}
	bus, err := telemetry.NewBus(serviceBusConnection, serviceBusNamespace)
	if err != nil {
		return fmt.Errorf("connect to Service Bus: %w", err)
	}
	defer bus.Close()
	publishTopic, err := telemetry.RequireEnv("SERVICEBUS_PUBLISH_TOPIC")
	if err != nil {
		return err
	}
	subscription, err := telemetry.RequireEnv("SERVICEBUS_SUBSCRIPTION")
	if err != nil {
		return err
	}
	inputs := map[string]func(*telemetry.Delivery){}
	for key, handle := range map[string]func(*telemetry.Delivery){
		"SERVICEBUS_CUSTOMER_TOPIC": handleCustomer, "SERVICEBUS_PRODUCT_TOPIC": handleProduct,
		"SERVICEBUS_ORDER_TOPIC": handleOrder, "SERVICEBUS_PRICING_TOPIC": handlePrice,
	} {
		topic, err := telemetry.RequireEnv(key)
		if err != nil {
			return err
		}
		if _, duplicate := inputs[topic]; duplicate {
			return fmt.Errorf("%s repeats topic %q; each input needs its own topic", key, topic)
		}
		inputs[topic] = handle
	}
	consumed := make([]string, 0, len(inputs))
	for topic := range inputs {
		consumed = append(consumed, topic)
	}
	if err = bus.Check(ctx, []string{publishTopic}, subscription, consumed); err != nil {
		return fmt.Errorf("service bus unavailable: %w", err)
	}
	democompSender, err := bus.Sender(publishTopic)
	if err != nil {
		return err
	}
	outboxCtx, stopOutbox := context.WithCancel(ctx)
	outboxDone := make(chan struct{})
	go func() { defer close(outboxDone); runOutbox(outboxCtx, democompSender, publishTopic) }()
	defer func() { stopOutbox(); <-outboxDone }()
	var historyEvents graph.HistoryEvents
	var productEvents graph.ProductEvents
	var orderEvents graph.OrderEvents
	feed := &changeFeed{db: db, history: &historyEvents, products: &productEvents, orders: &orderEvents}
	feedCtx, stopFeed := context.WithCancel(ctx)
	feedDone := make(chan struct{})
	go func() { defer close(feedDone); feed.run(feedCtx) }()
	defer func() { stopFeed(); <-feedDone }()
	for topic, handle := range inputs {
		if err = bus.Subscribe(topic, subscription, handle, nil); err != nil {
			return fmt.Errorf("subscribe to %s events: %w", topic, err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{DB: db, Events: &historyEvents, ProductEvents: &productEvents, OrderEvents: &orderEvents}}))
	server.Use(telemetry.GraphQLExtension())
	server.AroundFields(telemetry.GraphQLField)
	graphQL := graphQLHandler(server, graphqlPlayground)
	mux.Handle(mainPath+"/graphql", graphQL)
	mux.Handle(mainPath+"/graphql/", graphQL)
	port := env("HTTP_PORT", "8080")
	return telemetry.Serve(":"+port, telemetry.RequireAuth(mux), mainPath, mainPath+"/graphql", "/health")
}

func graphQLHandler(server, playground http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("query") == "" && !websocket.IsWebSocketUpgrade(r) {
			playground.ServeHTTP(w, r)
			return
		}
		server.ServeHTTP(w, r)
	})
}

type customerData struct {
	Email   string `json:"email"`
	Deleted bool   `json:"deleted"`
}

type customerEvent = changeEvent

func decodeCustomerEvent(data []byte) (customerEvent, error) {
	return decodeChangeEvent(data, "customer", "customer")
}

func handleCustomer(msg *telemetry.Delivery) {
	ctx, end := telemetry.Consume(msg)
	defer end()
	event, err := decodeCustomerEvent(msg.Data)
	if err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "rejecting customer event", "topic", msg.Topic, "error", err)
		if err := msg.DeadLetter(err); err != nil {
			slog.ErrorContext(ctx, "dead-letter invalid customer event", "error", err)
		}
		return
	}
	telemetry.CountEntity(ctx, serviceName, event.EntityType, "consumed")
	telemetry.Projection(ctx, event.EntityType, event.EventType)
	customer, err := fetchCustomer(ctx, event.ID)
	if err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "fetch customer for event", "customer_id", event.ID, "event_type", event.EventType, "error", err)
		if err := msg.Retry(5 * time.Second); err != nil {
			slog.ErrorContext(ctx, "retry customer event", "error", err)
		}
		return
	}
	if _, err := storeCustomer(ctx, event, customer, msg.Sequence); err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "store customer history", "customer_id", event.ID, "error", err)
		if err := msg.Retry(5 * time.Second); err != nil {
			slog.ErrorContext(ctx, "retry customer event", "error", err)
		}
		return
	}
	if err := msg.Complete(); err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "acknowledge customer event", "customer_id", event.ID, "error", err)
	}
}

var customerHTTPClient = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func fetchCustomer(ctx context.Context, id string) (*customerData, error) {
	query := `query($id: ID!) { customer(id:$id) { email deleted } }`
	body, _ := json.Marshal(map[string]interface{}{"query": query, "variables": map[string]interface{}{"id": id}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env("CUSTOMER_API_URL", "http://customer:8080/customer/api/graphql"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := customerHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Data struct {
			Customer *customerData `json:"customer"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("customer API returned %s", resp.Status)
	}
	if err = json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Errors) > 0 {
		return nil, fmt.Errorf("customer API: %s", out.Errors[0].Message)
	}
	if out.Data.Customer == nil {
		return nil, fmt.Errorf("customer %s not found", id)
	}
	return out.Data.Customer, nil
}
