package telemetry

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestProjectionActivity(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer provider.Shutdown(context.Background())
	for _, failed := range []bool{false, true} {
		ctx, span := provider.Tracer("test").Start(context.Background(), "customer process")
		Projection(ctx, "customer", "updated")
		if failed {
			ProcessingError(ctx)
		}
		span.End()
		spans := recorder.Ended()
		result := spans[len(spans)-1]
		if result.Name() != "Project customer updated" {
			t.Errorf("projection span name = %q", result.Name())
		}
		attrs := map[string]string{}
		for _, attr := range result.Attributes() {
			attrs[string(attr.Key)] = attr.Value.AsString()
		}
		if attrs["app.event.type"] != "updated" || attrs["app.entity.type"] != "customer" ||
			attrs["app.operation.name"] != "project" {
			t.Errorf("projection metadata = %v", attrs)
		}
		if (result.Status().Code == codes.Error) != failed || (attrs["app.activity.outcome"] == "error") != failed {
			t.Errorf("projection outcome = %v, status = %+v", attrs, result.Status())
		}
	}
}
