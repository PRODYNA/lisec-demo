package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type databaseTracer struct {
	duration metric.Float64Histogram
}

type queryStartKey struct{}

type queryInfoKey struct{}

type queryInfo struct {
	operation string
	sql       string
	traced    bool
}

// hasParent limits database spans to existing activities; startup and background
// polling queries without a parent trace must not create root spans.
func hasParent(ctx context.Context) bool {
	return trace.SpanContextFromContext(ctx).IsValid()
}

// dbNamespace follows the PostgreSQL semantic convention "{database}|{schema}"
// so services sharing one database remain distinguishable by schema.
func dbNamespace(config *pgx.ConnConfig) string {
	if config == nil {
		return ""
	}
	schema := strings.TrimSpace(strings.Split(config.RuntimeParams["search_path"], ",")[0])
	schema = strings.Trim(schema, `"`)
	if schema == "" {
		return config.Database
	}
	return config.Database + "|" + schema
}

func (t *databaseTracer) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	if !hasParent(ctx) {
		return ctx
	}
	ctx, _ = otel.Tracer("postgresql").Start(ctx, "postgresql connect",
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
			attribute.String("db.system.name", "postgresql"),
			attribute.String("db.namespace", dbNamespace(data.ConnConfig)),
			attribute.String("server.address", data.ConnConfig.Host),
			attribute.Int("server.port", int(data.ConnConfig.Port))))
	return ctx
}

func (t *databaseTracer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	if !hasParent(ctx) {
		return
	}
	span := trace.SpanFromContext(ctx)
	defer span.End()
	if data.Err != nil {
		span.RecordError(data.Err)
		span.SetStatus(codes.Error, "database connection failed")
	}
}

func newDatabaseTracer() (*databaseTracer, error) {
	duration, err := otel.Meter("postgresql").Float64Histogram("db.client.operation.duration", metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10))
	return &databaseTracer{duration: duration}, err
}

func (t *databaseTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	operation := "query"
	if fields := strings.Fields(data.SQL); len(fields) > 0 {
		operation = strings.ToUpper(fields[0])
	}
	if operation == "BEGIN" || operation == "COMMIT" {
		return context.WithValue(ctx, queryStartKey{}, time.Time{})
	}
	info := queryInfo{operation: operation, sql: strings.Join(strings.Fields(data.SQL), " "), traced: hasParent(ctx)}
	ctx = context.WithValue(ctx, queryInfoKey{}, info)
	if !info.traced {
		return context.WithValue(ctx, queryStartKey{}, time.Now())
	}
	namespace := ""
	if conn != nil {
		namespace = dbNamespace(conn.Config())
	}
	ctx, _ = otel.Tracer("postgresql").Start(ctx, operation,
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
			attribute.String("db.system.name", "postgresql"),
			attribute.String("db.namespace", namespace),
			attribute.String("db.query.text", data.SQL),
			attribute.String("db.operation.name", operation)))
	return context.WithValue(ctx, queryStartKey{}, time.Now())
}

func (t *databaseTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	started, ok := ctx.Value(queryStartKey{}).(time.Time)
	if !ok || started.IsZero() {
		return
	}
	span := trace.SpanFromContext(ctx)
	defer span.End()
	info, _ := ctx.Value(queryInfoKey{}).(queryInfo)
	elapsed := time.Since(started)
	// Log SQL text with placeholders only; bound arguments are never logged.
	attrs := []any{"db_operation", info.operation, "db_query", info.sql, "duration", elapsed}
	if data.Err != nil && !errors.Is(data.Err, pgx.ErrNoRows) {
		span.RecordError(data.Err)
		span.SetStatus(codes.Error, "database query failed")
		slog.ErrorContext(ctx, "database query failed", append(attrs, "error", data.Err)...)
	} else if info.traced {
		slog.InfoContext(ctx, "database query executed", append(attrs, "rows_affected", data.CommandTag.RowsAffected())...)
	}
	t.duration.Record(ctx, elapsed.Seconds(),
		metric.WithAttributes(attribute.String("db.system.name", "postgresql")))
}

// NewPool opens a pool to url. auth "password" (or empty) uses the password
// in url; "azure" uses a Microsoft Entra token of the managed identity
// instead, fetched for every new connection (see DatabaseAuth).
func NewPool(ctx context.Context, url, auth string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	config.ConnConfig.Tracer, err = newDatabaseTracer()
	if err != nil {
		return nil, err
	}
	if config.BeforeConnect, err = DatabaseAuth(auth); err != nil {
		return nil, err
	}
	return pgxpool.NewWithConfig(ctx, config)
}

// Connect opens one connection to url, authenticated as NewPool does.
func Connect(ctx context.Context, url, auth string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	config.Tracer, err = newDatabaseTracer()
	if err != nil {
		return nil, err
	}
	beforeConnect, err := DatabaseAuth(auth)
	if err != nil {
		return nil, err
	}
	if beforeConnect != nil {
		if err = beforeConnect(ctx, config); err != nil {
			return nil, err
		}
	}
	return pgx.ConnectConfig(ctx, config)
}

// azureDatabaseScope is the Microsoft Entra scope of Azure Database for PostgreSQL.
const azureDatabaseScope = "https://ossrdbms-aad.database.windows.net/.default"

// DatabaseAuth returns what to run before each new connection: nothing for
// "password" (or empty), and for "azure" a hook that sets the password to a
// Microsoft Entra token of DefaultAzureCredential: the workload's managed identity
// through Azure Workload Identity, or az login locally. The credential caches
// the token and renews it before it expires.
func DatabaseAuth(auth string) (func(context.Context, *pgx.ConnConfig) error, error) {
	switch strings.ToLower(strings.TrimSpace(auth)) {
	case "", "password":
		return nil, nil
	case "azure":
		credential, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("create Azure credential: %w", err)
		}
		return func(ctx context.Context, config *pgx.ConnConfig) error {
			token, err := credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{azureDatabaseScope}})
			if err != nil {
				return fmt.Errorf("get Microsoft Entra token for PostgreSQL: %w", err)
			}
			config.Password = token.Token
			return nil
		}, nil
	default:
		return nil, fmt.Errorf("DATABASE_AUTH must be password or azure, not %q", auth)
	}
}
