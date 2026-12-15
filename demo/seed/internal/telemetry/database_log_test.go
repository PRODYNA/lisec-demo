package telemetry

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestDatabaseQueryLogs(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	provider := sdktrace.NewTracerProvider()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		slog.SetDefault(previousLogger)
		otel.SetTracerProvider(previous)
		provider.Shutdown(context.Background())
	})
	tracer, err := newDatabaseTracer()
	if err != nil {
		t.Fatal(err)
	}
	const query = "UPDATE items\n\t\tSET name=$1 WHERE id=$2"
	ctx := tracer.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: query, Args: []any{"secret-value", 1}})
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("UPDATE 1")})
	if logs.Len() != 0 {
		t.Fatalf("query without a parent trace was logged: %s", logs.String())
	}
	parentCtx, parent := provider.Tracer("test").Start(context.Background(), "business activity")
	defer parent.End()
	ctx = tracer.TraceQueryStart(parentCtx, nil, pgx.TraceQueryStartData{SQL: query, Args: []any{"secret-value", 1}})
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("UPDATE 1")})
	for _, part := range []string{`"msg":"database query executed"`, `"db_operation":"UPDATE"`,
		`"db_query":"UPDATE items SET name=$1 WHERE id=$2"`, `"rows_affected":1`} {
		if !strings.Contains(logs.String(), part) {
			t.Errorf("query log missing %s: %s", part, logs.String())
		}
	}
	if strings.Contains(logs.String(), "secret-value") {
		t.Error("bound argument leaked into logs")
	}
}
