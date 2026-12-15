package telemetry

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestGraphQLActivitySpans(t *testing.T) {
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
	for _, test := range []struct {
		object string
		err    error
	}{
		{"Query", nil}, {"Mutation", nil}, {"Mutation", errors.New("private argument")},
		{"Subscription", nil}, {"Customer", nil},
	} {
		t.Run(test.object+":"+graphqlOperationType(test.object), func(t *testing.T) {
			before := len(recorder.Ended())
			ctx, parent := provider.Tracer("test").Start(context.Background(), "request")
			ctx = graphql.WithFieldContext(ctx, &graphql.FieldContext{
				Object: test.object,
				Args:   map[string]any{"email": "private@example.com"},
				Field: graphql.CollectedField{Field: &ast.Field{
					Name: "customers", Alias: "privateAlias",
				}},
			})
			result, err := GraphQLField(ctx, func(ctx context.Context) (any, error) {
				if !trace.SpanFromContext(ctx).SpanContext().IsValid() {
					t.Error("resolver lost span context")
				}
				return "unchanged", test.err
			})
			parent.End()
			if result != "unchanged" || err != test.err {
				t.Fatal("middleware changed resolver result")
			}
			spans := recorder.Ended()[before:]
			if test.object == "Customer" {
				if len(spans) != 1 {
					t.Fatal("nested fields should not create activity spans")
				}
				return
			}
			if len(spans) != 2 || spans[0].Name() != test.object+".customers" ||
				spans[0].Parent().SpanID() != parent.SpanContext().SpanID() {
				t.Fatalf("incorrect root activity span: %+v", spans)
			}
			for _, attr := range spans[0].Attributes() {
				if strings.Contains(attr.Value.Emit(), "private") {
					t.Errorf("private resolver data leaked: %v", attr)
				}
			}
			if (spans[0].Status().Code == codes.Error) != (test.err != nil) {
				t.Errorf("resolver error status = %+v", spans[0].Status())
			}
		})
	}
}

func TestGraphQLExtensionCapturesQueryAndVariables(t *testing.T) {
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
	query := `mutation Create($email: String!) { createCustomer(name:"Demo",email:$email,phone:"123") { id } }`
	ctx, parent := provider.Tracer("test").Start(context.Background(), "request")
	ctx = graphql.WithOperationContext(ctx, &graphql.OperationContext{
		RawQuery: query, OperationName: "Create",
		Variables: map[string]any{"email": "demo@example.test", "input": map[string]any{"amount": 3}},
	})
	extension := GraphQLExtension()
	response := extension.InterceptResponse(ctx, func(ctx context.Context) *graphql.Response {
		if trace.SpanFromContext(ctx).SpanContext().SpanID() == parent.SpanContext().SpanID() {
			t.Error("operation did not create its own span")
		}
		return &graphql.Response{Data: []byte(`{"createCustomer":{"id":"123"}}`)}
	})
	parent.End()
	spans := recorder.Ended()
	if response == nil || len(spans) != 2 || spans[0].Name() != "Create" ||
		spans[0].Parent().SpanID() != parent.SpanContext().SpanID() ||
		spans[0].InstrumentationScope().Name != "github.com/ravilushqa/otelgqlgen" {
		t.Fatalf("unexpected extension spans: %+v", spans)
	}
	attributes := map[string]string{}
	for _, attribute := range spans[0].Attributes() {
		attributes[string(attribute.Key)] = attribute.Value.AsString()
	}
	if attributes["gql.request.query"] != query ||
		attributes["gql.request.variables.email"] != "demo@example.test" ||
		!strings.Contains(attributes["gql.request.variables.input"], "amount:3") {
		t.Fatalf("query or variable values missing: %+v", attributes)
	}
}
