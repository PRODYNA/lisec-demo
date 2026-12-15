package main

import (
	"bytes"
	"context"
	"demo/democomp/graph"
	"demo/democomp/graph/model"
	"demo/democomp/internal/migrate/migratetest"
	"demo/democomp/internal/telemetry"
	"demo/democomp/migrations"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestCustomerOrderProductRelationships(t *testing.T) {
	url := migratetest.URL(t, migrations.FS)
	oldProvider, oldPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer func() {
		otel.SetTracerProvider(oldProvider)
		otel.SetTextMapPropagator(oldPropagator)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	ctx, span := provider.Tracer("test").Start(context.Background(), "source message")
	defer span.End()
	pool, err := telemetry.NewPool(ctx, url, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	previousDB := db
	db = pool
	defer func() { db = previousDB }()
	_, err = pool.Exec(ctx, `
		INSERT INTO democomp.customer VALUES
		  ('00000000-0000-0000-0000-000000000001', 'one@example.test'),
		  ('00000000-0000-0000-0000-000000000002', 'two@example.test'),
		  ('00000000-0000-0000-0000-000000000003', 'empty@example.test');
		INSERT INTO democomp.product (id,source_id,product_id,deleted,stream_sequence) VALUES
		  ('00000000-0000-0000-0000-000000000010', '00000000-0000-0000-0000-000000000011', 'SKU', false, 0);
		INSERT INTO democomp."order" (id,origin_id,customer_id,product_id,product_origin_id,deleted,stream_sequence) VALUES
		  ('00000000-0000-0000-0000-000000000020', '00000000-0000-0000-0000-000000000021', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000010', 'SKU', false, 0),
		  ('00000000-0000-0000-0000-000000000022', '00000000-0000-0000-0000-000000000023', '00000000-0000-0000-0000-000000000001', NULL, 'missing', true, 0),
		  ('00000000-0000-0000-0000-000000000024', '00000000-0000-0000-0000-000000000025', '00000000-0000-0000-0000-000000000002', NULL, 'ambiguous', false, 0);
	`)
	if err != nil {
		t.Fatalf("create fixtures: %v", err)
	}
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{DB: pool}}))
	request := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewBufferString(`{"query":"{ currentCustomers { email orders { originId deleted customer { email originIds deleted } product { originId productId } } } __type(name:\"Order\") { fields { name } } }"}`))
	request = request.WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Data struct {
			Customers []struct {
				Email  string `json:"email"`
				Orders []struct {
					OriginID string `json:"originId"`
					Deleted  bool   `json:"deleted"`
					Customer struct {
						Email string `json:"email"`
					} `json:"customer"`
					Product *struct {
						OriginID  string `json:"originId"`
						ProductID string `json:"productId"`
					} `json:"product"`
				} `json:"orders"`
			} `json:"currentCustomers"`
			OrderType struct {
				Fields []struct {
					Name string `json:"name"`
				} `json:"fields"`
			} `json:"__type"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 0 || len(result.Data.Customers) != 3 {
		t.Fatalf("unexpected result: %s", response.Body.String())
	}
	empty, one, two := result.Data.Customers[0], result.Data.Customers[1], result.Data.Customers[2]
	if empty.Email != "empty@example.test" || len(empty.Orders) != 0 ||
		one.Email != "one@example.test" || len(one.Orders) != 2 ||
		two.Email != "two@example.test" || len(two.Orders) != 1 {
		t.Fatalf("incorrect customer grouping: %s", response.Body.String())
	}
	if one.Orders[0].Product == nil ||
		one.Orders[0].Customer.Email != one.Email || one.Orders[1].Customer.Email != one.Email || two.Orders[0].Customer.Email != two.Email ||
		one.Orders[0].Product.ProductID != "SKU" || one.Orders[0].Product.OriginID != "00000000-0000-0000-0000-000000000011" ||
		!one.Orders[1].Deleted || one.Orders[1].Product != nil ||
		two.Orders[0].Product != nil {
		t.Fatalf("incorrect order or product: %s", response.Body.String())
	}
	found := map[string]bool{}
	for _, field := range result.Data.OrderType.Fields {
		found[field.Name] = true
	}
	if found["customerId"] || found["productId"] || found["amount"] || !found["customer"] || !found["product"] || !found["productOriginId"] {
		t.Fatalf("unexpected order fields: %+v", found)
	}
	listener, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(context.Background())
	if _, err := listener.Exec(ctx, "LISTEN "+changesChannel); err != nil {
		t.Fatal(err)
	}
	updated, err := storeOrder(ctx, &orderData{ID: "00000000-0000-0000-0000-000000000021", Email: "two@example.test", ProductID: "SKU"}, 1)
	if err != nil || updated.CustomerID != "00000000-0000-0000-0000-000000000002" || updated.ProductID == nil {
		t.Fatalf("update order without amount: %+v, %v", updated, err)
	}
	created, err := storeOrder(ctx, &orderData{ID: "00000000-0000-0000-0000-000000000026", Email: "new@example.test", ProductID: "unknown"}, 2)
	if err != nil || created == nil || created.CustomerID == "" || created.ProductID != nil {
		t.Fatalf("create order without amount: %+v, %v", created, err)
	}
	sourceCustomer := "00000000-0000-0000-0000-000000000030"
	history, err := storeCustomer(ctx, customerEvent{ID: sourceCustomer, EventType: "created"}, &customerData{Email: "new@example.test"}, 3)
	if err != nil || history == nil || history.CustomerID != created.CustomerID {
		t.Fatalf("merge source customer: %+v, %v", history, err)
	}
	replayed, err := storeCustomer(ctx, customerEvent{ID: sourceCustomer, EventType: "created"}, &customerData{Email: "new@example.test"}, 3)
	if err != nil || replayed != nil {
		t.Fatalf("replayed customer event: %+v, %v", replayed, err)
	}
	moved, err := storeCustomer(ctx, customerEvent{ID: sourceCustomer, EventType: "updated"}, &customerData{Email: "detached@example.test"}, 4)
	if err != nil || moved == nil || moved.CustomerID == created.CustomerID {
		t.Fatalf("move source customer: %+v, %v", moved, err)
	}
	deleted, err := storeCustomer(ctx, customerEvent{ID: sourceCustomer, EventType: "deleted"}, &customerData{Email: "detached@example.test", Deleted: true}, 5)
	if err != nil || deleted == nil {
		t.Fatalf("delete source customer: %+v, %v", deleted, err)
	}
	product := &model.Product{ID: "00000000-0000-0000-0000-000000000031", ProductID: "SKU"}
	changed, err := storeProduct(ctx, product, 4)
	if err != nil || !changed {
		t.Fatalf("create duplicate product: %+v, %v", product, err)
	}
	// Every committed projection announces its row once; the replay announces nothing.
	want := []change{{"order", updated.ID}, {"order", created.ID}, {"customer_history", history.ID},
		{"customer_history", moved.ID}, {"customer_history", deleted.ID}, {"product", product.ID}}
	var announced []change
	for range want {
		waitCtx, cancelWait := context.WithTimeout(ctx, 5*time.Second)
		notification, err := listener.WaitForNotification(waitCtx)
		cancelWait()
		if err != nil {
			t.Fatalf("live updates %+v, then %v", announced, err)
		}
		var c change
		if err := json.Unmarshal([]byte(notification.Payload), &c); err != nil {
			t.Fatal(err)
		}
		announced = append(announced, c)
	}
	if !reflect.DeepEqual(announced, want) {
		t.Fatalf("live updates %+v, want %+v", announced, want)
	}
	var events []projectionEvent
	rows, err := pool.Query(ctx, `SELECT entity_type,entity_id::text,event_type FROM democomp.event_outbox ORDER BY sequence`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var event projectionEvent
		if err := rows.Scan(&event.EntityType, &event.ID, &event.EventType); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	has := func(entity, id, operation string) bool {
		for _, event := range events {
			if event.EntityType == entity && event.ID == id && event.EventType == operation {
				return true
			}
		}
		return false
	}
	if !has("order", updated.ID, "updated") || !has("order", created.ID, "created") ||
		!has("customer", created.CustomerID, "created") || !has("customer", created.CustomerID, "updated") ||
		!has("customer", moved.CustomerID, "created") || !has("customer", moved.CustomerID, "deleted") ||
		!has("product", product.ID, "created") {
		t.Fatalf("missing projection events: %+v", events)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM democomp.event_outbox WHERE entity_type='customer' AND entity_id=$1 AND event_type='updated'`, created.CustomerID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("duplicate customer event after replay: count %d, %v", count, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM democomp.event_outbox WHERE entity_type='order' AND entity_id=$1 AND event_type='updated'`, updated.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("missing product reconciliation event: count %d, %v", count, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM democomp.event_outbox WHERE trace_context->>'traceparent'=$1`,
		telemetry.Inject(ctx)["traceparent"]).Scan(&count); err != nil || count != len(events) {
		t.Fatalf("outbox must persist originating trace: %d, %v", count, err)
	}
	databaseSpans := 0
	for _, recorded := range exporter.GetSpans() {
		if recorded.InstrumentationScope.Name == "postgresql" {
			databaseSpans++
			if recorded.SpanContext.TraceID() != span.SpanContext().TraceID() {
				t.Error("database access lost parent trace")
			}
		}
	}
	if databaseSpans == 0 {
		t.Fatal("expected PostgreSQL connection and query spans")
	}
	testPriceProjection(t, ctx, server)
	// Pricing emits product updates after the events asserted above.
	priceRows, err := pool.Query(ctx, `SELECT entity_type,entity_id::text,event_type FROM democomp.event_outbox
		ORDER BY sequence OFFSET $1`, len(events))
	if err != nil {
		t.Fatal(err)
	}
	for priceRows.Next() {
		var event projectionEvent
		if err := priceRows.Scan(&event.EntityType, &event.ID, &event.EventType); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := priceRows.Err(); err != nil {
		t.Fatal(err)
	}
	priceRows.Close()
	sender := &recordingSender{err: errors.New("topic unavailable")}
	if published, err := publishOutbox(ctx, sender, "democomp"); err == nil || published {
		t.Fatalf("failed send should keep outbox event: published %v, error %v", published, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM democomp.event_outbox`).Scan(&count); err != nil || count != len(events) {
		t.Fatalf("failed publication lost event: %d, %v", count, err)
	}
	sender.err = nil
	sender.messages = nil
	for i := 0; i < len(events); i++ {
		published, err := publishOutbox(context.Background(), sender, "democomp")
		if err != nil || !published {
			t.Fatalf("publish event %d: %v, %v", i, published, err)
		}
		msg := sender.messages[i]
		got, err := decodeChangeEvent(msg.Body, "democomp", events[i].EntityType)
		if err != nil || got != events[i] {
			t.Fatalf("unexpected published event: %+v, %v", got, err)
		}
		traceParent, _ := msg.ApplicationProperties["traceparent"].(string)
		extracted := telemetry.Extract(context.Background(), map[string]string{"traceparent": traceParent})
		if trace.SpanContextFromContext(extracted).TraceID() != span.SpanContext().TraceID() {
			t.Fatal("outbox publication lost persisted trace context")
		}
	}
	if published, err := publishOutbox(ctx, sender, "democomp"); err != nil || published {
		t.Fatalf("expected empty outbox: %v, %v", published, err)
	}
}

type recordingSender struct {
	messages []*azservicebus.Message
	err      error
}

func (r *recordingSender) SendMessage(_ context.Context, msg *azservicebus.Message, _ *azservicebus.SendMessageOptions) error {
	r.messages = append(r.messages, msg)
	return r.err
}
