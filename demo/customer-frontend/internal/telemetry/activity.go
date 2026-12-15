package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

func Activity(ctx context.Context, name, entity, operation, control string) {
	if activity, ok := ctx.Value(activityNameKey{}).(*string); ok {
		*activity = name
	}
	span := trace.SpanFromContext(ctx)
	span.SetName(name)
	attrs := []attribute.KeyValue{
		attribute.String("app.activity.name", name),
		attribute.String("app.entity.type", entity),
		attribute.String("app.operation.name", operation),
		attribute.String("app.activity.outcome", "success"),
	}
	if control != "" {
		attrs = append(attrs, attribute.String("app.ui.control", control))
	}
	span.SetAttributes(attrs...)
	span.AddEvent("app.activity.started", trace.WithAttributes(attrs...))
}

func ActivityError(ctx context.Context) {
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.String("app.activity.outcome", "error"))
	span.SetStatus(codes.Error, "activity failed")
}
