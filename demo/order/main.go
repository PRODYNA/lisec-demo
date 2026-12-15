package main

import (
	"context"
	"demo/order/graph"
	"demo/order/internal/migrate"
	"demo/order/internal/telemetry"
	"demo/order/migrations"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "order"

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
		stringFlag("database-url", "PostgreSQL connection URL", "postgres://democomp:democomp@localhost:5432/order?sslmode=disable", false),
		stringFlag("database-auth", "PostgreSQL authentication: password (from database-url) or azure (Microsoft Entra token of the managed identity)", "password", false),
		stringFlag("servicebus-connection-string", "Azure Service Bus connection string (emulator or SAS key); takes precedence over servicebus-namespace", "", false),
		stringFlag("servicebus-namespace", "Service Bus namespace host name (e.g. sb-democomp-dev.servicebus.windows.net), reached with the managed identity", "", false),
		stringFlag("servicebus-publish-topic", "Service Bus topic events are published to", "", true),
		stringFlag("product-api-url", "URL of the product GraphQL API", "http://product:8080/product/api/graphql", false),
		stringFlag("pricing-api-url", "URL of the pricing GraphQL API", "http://pricing:8080/pricing/api/graphql", false),
	}
}

// This is the main function
func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "Order GraphQL service",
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

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func run() error {
	databaseURL := env("DATABASE_URL", "postgres://democomp:democomp@localhost:5432/order?sslmode=disable")
	serviceBusConnection := os.Getenv("SERVICEBUS_CONNECTION_STRING")
	serviceBusNamespace := os.Getenv("SERVICEBUS_NAMESPACE")
	slog.Info("service configuration", "http_port", env("HTTP_PORT", "8080"),
		"main_path", strings.TrimRight(env("MAIN_PATH", "/api"), "/"),
		"database", telemetry.SafeURL(databaseURL), "servicebus", telemetry.ServiceBusEndpoint(serviceBusConnection, serviceBusNamespace),
		"product_api", telemetry.SafeURL(env("PRODUCT_API_URL", "http://product:8080/product/api/graphql")),
		"pricing_api", telemetry.SafeURL(env("PRICING_API_URL", "http://pricing:8080/pricing/api/graphql")),
	)
	ctx := context.Background()
	telemetry.InitEntityMetrics(ctx, serviceName, []string{"order"}, "created", "updated", "deleted", "produced")
	db, err := telemetry.NewPool(ctx, databaseURL, os.Getenv("DATABASE_AUTH"))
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
	if err = telemetry.RegisterEntityCount(serviceName, "order", db, `SELECT count(*) FROM "order"."order" WHERE NOT deleted`); err != nil {
		return fmt.Errorf("register order count metric: %w", err)
	}
	publishTopic, err := telemetry.RequireEnv("SERVICEBUS_PUBLISH_TOPIC")
	if err != nil {
		return err
	}
	bus, err := telemetry.NewBus(serviceBusConnection, serviceBusNamespace)
	if err != nil {
		return fmt.Errorf("connect to Service Bus: %w", err)
	}
	defer bus.Close()
	if err = bus.Check(ctx, []string{publishTopic}, "", nil); err != nil {
		return fmt.Errorf("service bus unavailable: %w", err)
	}

	path := strings.TrimRight(env("MAIN_PATH", "/api"), "/")
	play := playground.Handler("Order GraphQL", path+"/graphql", playground.WithStoragePrefix("order:"))
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{DB: db, Bus: bus, Topic: publishTopic}}))
	server.Use(telemetry.GraphQLExtension())
	server.AroundFields(telemetry.GraphQLField)
	graphQL := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("query") == "" {
			play.ServeHTTP(w, r)
			return
		}
		server.ServeHTTP(w, r)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc(path+"/graphql", graphQL)
	mux.HandleFunc(path+"/graphql/", graphQL)
	port := env("HTTP_PORT", "8080")
	return telemetry.Serve(":"+port, telemetry.RequireAuth(mux), path, path+"/graphql", "/health")
}
