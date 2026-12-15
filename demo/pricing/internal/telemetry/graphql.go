package telemetry

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/ravilushqa/otelgqlgen"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

func GraphQLExtension() otelgqlgen.Tracer {
	return otelgqlgen.Middleware(otelgqlgen.WithCreateSpanFromFields(func(*graphql.FieldContext) bool {
		return false
	}))
}

func GraphQLField(ctx context.Context, next graphql.Resolver) (any, error) {
	field := graphql.GetFieldContext(ctx)
	if field == nil || (field.Object != "Query" && field.Object != "Mutation" && field.Object != "Subscription") {
		return next(ctx)
	}
	// Use schema field names, never user-supplied aliases, arguments or query text.
	name := field.Field.Name
	ctx, span := otel.Tracer("graphql").Start(ctx, field.Object+"."+name)
	defer span.End()
	span.SetAttributes(
		attribute.String("graphql.operation.type", graphqlOperationType(field.Object)),
		attribute.String("graphql.field.name", name),
		attribute.String("app.activity.name", name))
	start := time.Now()
	result, err := next(ctx)
	// Log argument names only; argument values may contain personal data.
	arguments := make([]string, 0, len(field.Args))
	for argument := range field.Args {
		arguments = append(arguments, argument)
	}
	sort.Strings(arguments)
	attrs := []any{"graphql_operation_type", graphqlOperationType(field.Object), "graphql_field", name,
		"graphql_arguments", arguments, "duration", time.Since(start)}
	if graphql.HasOperationContext(ctx) {
		if operation := graphql.GetOperationContext(ctx).OperationName; operation != "" {
			attrs = append(attrs, "graphql_operation_name", operation)
		}
	}
	if err != nil {
		span.SetStatus(codes.Error, "GraphQL resolver failed")
		span.SetAttributes(attribute.String("app.activity.outcome", "error"))
		slog.ErrorContext(ctx, "GraphQL operation failed", append(attrs, "error", err)...)
	} else {
		span.SetAttributes(attribute.String("app.activity.outcome", "success"))
		slog.InfoContext(ctx, "GraphQL operation completed", attrs...)
	}
	return result, err
}

func graphqlOperationType(object string) string {
	switch object {
	case "Mutation":
		return "mutation"
	case "Subscription":
		return "subscription"
	default:
		return "query"
	}
}
