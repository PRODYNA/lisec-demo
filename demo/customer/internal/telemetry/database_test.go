package telemetry

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDatabaseQueryText(t *testing.T) {
	url := os.Getenv("TELEMETRY_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TELEMETRY_TEST_DATABASE_URL to test database spans")
	}
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		provider.Shutdown(context.Background())
	})
	pool, err := NewPool(context.Background(), url, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx, parent := provider.Tracer("test").Start(context.Background(), "business activity")
	defer parent.End()
	const query = "SELECT $1::text"
	const secret = "bound-value-must-not-be-exported"
	var value string
	if err := pool.QueryRow(ctx, query, secret).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != secret {
		t.Fatalf("unexpected result %q", value)
	}
	found := false
	for _, span := range recorder.Ended() {
		for _, attr := range span.Attributes() {
			if strings.Contains(attr.Value.Emit(), secret) {
				t.Error("bound argument leaked into trace attributes")
			}
			if string(attr.Key) == "db.query.text" && attr.Value.AsString() == query {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("database span is missing SQL text with its placeholder")
	}
}

func TestTransactionBoundaryDoesNotEndParent(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer provider.Shutdown(context.Background())
	for _, query := range []string{"begin", "  BEGIN  ", "BEGIN ISOLATION LEVEL SERIALIZABLE", "commit", "COMMIT"} {
		t.Run(query, func(t *testing.T) {
			ctx, parent := provider.Tracer("test").Start(context.Background(), "business activity")
			ctx = context.WithValue(ctx, queryStartKey{}, time.Now())
			before := len(recorder.Ended())
			tracer := &databaseTracer{}
			ctx = tracer.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: query})
			tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
			if !parent.IsRecording() || len(recorder.Ended()) != before {
				t.Error("excluded transaction boundary ended the parent span")
			}
			parent.End()
		})
	}
}

func TestQueriesInsideTransactionRemainTraced(t *testing.T) {
	url := os.Getenv("TELEMETRY_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TELEMETRY_TEST_DATABASE_URL to test transaction spans")
	}
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	pool, err := NewPool(context.Background(), url, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx, parent := provider.Tracer("test").Start(context.Background(), "business activity")
	defer parent.End()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var value int
	if err := tx.QueryRow(ctx, "SELECT $1::integer", 42).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if value != 42 || !parent.IsRecording() {
		t.Fatal("transaction result or parent span changed")
	}
	found := false
	for _, span := range recorder.Ended() {
		if span.Name() == "BEGIN" || span.Name() == "COMMIT" {
			t.Errorf("unexpected boundary span: %s", span.Name())
		}
		if span.Name() == "SELECT" {
			found = true
			if span.Parent().SpanID() != parent.SpanContext().SpanID() {
				t.Error("transaction query lost its parent")
			}
		}
	}
	if !found {
		t.Fatal("SQL inside the transaction was not traced")
	}
}

func TestDatabaseAuth(t *testing.T) {
	for _, auth := range []string{"", "password"} {
		if hook, err := DatabaseAuth(auth); err != nil || hook != nil {
			t.Fatalf("DatabaseAuth(%q) = %v, %v; want no hook", auth, hook != nil, err)
		}
	}
	if hook, err := DatabaseAuth("azure"); err != nil || hook == nil {
		t.Fatalf("DatabaseAuth(azure) = %v, %v; want a hook", hook != nil, err)
	}
	if _, err := DatabaseAuth("kerberos"); err == nil {
		t.Fatal("expected an error for an unknown mode")
	}
}
