package telemetry

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDatabaseSpansRequireParent(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		provider.Shutdown(context.Background())
	})
	tracer, err := newDatabaseTracer()
	if err != nil {
		t.Fatal(err)
	}
	ctx := tracer.TraceConnectStart(context.Background(), pgx.TraceConnectStartData{ConnConfig: &pgx.ConnConfig{}})
	tracer.TraceConnectEnd(ctx, pgx.TraceConnectEndData{})
	ctx = tracer.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "CREATE TABLE startup ()"})
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
	if len(recorder.Started()) != 0 {
		t.Fatal("database work without a parent created a span")
	}
	parentCtx, parent := provider.Tracer("test").Start(context.Background(), "business activity")
	ctx = tracer.TraceConnectStart(parentCtx, pgx.TraceConnectStartData{ConnConfig: &pgx.ConnConfig{}})
	tracer.TraceConnectEnd(ctx, pgx.TraceConnectEndData{})
	parent.End()
	ended := recorder.Ended()
	if len(ended) != 2 || ended[0].Name() != "postgresql connect" || ended[0].Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Fatalf("connection with a parent was not traced as its child: %v", ended)
	}
}
