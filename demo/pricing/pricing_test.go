package main

import (
	"bytes"
	"context"
	"demo/pricing/graph"
	"demo/pricing/internal/migrate/migratetest"
	"demo/pricing/migrations"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/google/uuid"
)

func TestPriceEventContract(t *testing.T) {
	payload, err := encodePriceEvent("event-1", "price-1", "updated", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var e event.Event
	if err := json.Unmarshal(payload, &e); err != nil {
		t.Fatal(err)
	}
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
	if e.Source() != "urn:democomp:pricing" || e.Type() != "com.democomp.price.updated.v1" ||
		e.Subject() != "price/price-1" || string(e.Data()) != `{"id":"price-1"}` {
		t.Fatalf("unexpected event: %s", payload)
	}
}

func TestProductEventContract(t *testing.T) {
	for _, operation := range []string{"created", "updated", "deleted", "unknown"} {
		e := event.New()
		e.SetID("event-1")
		e.SetSource("urn:democomp:product")
		e.SetType("com.democomp.product." + operation + ".v1")
		e.SetSubject("product/p")
		e.SetTime(time.Now())
		if err := e.SetData("application/json", map[string]string{"id": "p"}); err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		id, err := decodeProductEvent(payload)
		if operation == "unknown" {
			if err == nil {
				t.Fatal("unknown operation accepted")
			}
		} else if err != nil || id != "p" {
			t.Fatalf("valid event rejected: %s, %v", payload, err)
		}
	}
	for _, payload := range []string{`{`, `{"id":"p"}`, `{"specversion":"1.0"}`} {
		if _, err := decodeProductEvent([]byte(payload)); err == nil {
			t.Fatalf("invalid event accepted: %s", payload)
		}
	}
}

func TestFetchProduct(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"product":{"id":"p","productId":"SKU","deleted":false}}}`))
	}))
	defer api.Close()
	t.Setenv("PRODUCT_API_URL", api.URL)
	p, err := fetchProduct(context.Background(), "p")
	if err != nil || p.ProductID != "SKU" {
		t.Fatalf("unexpected product: %+v, %v", p, err)
	}
	if _, err := fetchProduct(context.Background(), "other"); err == nil {
		t.Fatal("mismatched product accepted")
	}
}

func TestNonFinitePriceRejected(t *testing.T) {
	r := &graph.Resolver{}
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := r.Mutation().UpdatePrice(context.Background(), "p", value); err == nil {
			t.Fatalf("accepted non-finite price %v", value)
		}
	}
}

func TestPricingLifecycle(t *testing.T) {
	ctx := context.Background()
	db := migratetest.Pool(t, migrations.FS)
	s := &service{DB: db}
	p := &product{ID: uuid.NewString(), ProductID: "SKU"}
	if err := s.storeProduct(ctx, p, 1); err != nil {
		t.Fatal(err)
	}
	r := &graph.Resolver{DB: db}
	prices, err := r.Query().Prices(ctx)
	if err != nil || len(prices) != 1 || prices[0].Defined || prices[0].Price != 0 || prices[0].ID == p.ID {
		t.Fatalf("incorrect default price: %+v, %v", prices, err)
	}
	id := prices[0].ID
	updated, err := r.Mutation().UpdatePrice(ctx, id, 0)
	if err != nil || updated == nil || !updated.Defined || updated.Price != 0 {
		t.Fatalf("zero price must become defined: %+v, %v", updated, err)
	}
	var timestampsValid bool
	if err := db.QueryRow(ctx, `SELECT updated > created FROM pricing.price WHERE id=$1`, id).Scan(&timestampsValid); err != nil || !timestampsValid {
		t.Fatalf("saving a price must advance its update timestamp: %v, %v", timestampsValid, err)
	}
	for _, sequence := range []uint64{1, 0, 2} {
		if err := s.storeProduct(ctx, p, sequence); err != nil {
			t.Fatal(err)
		}
	}
	current, err := r.Query().Price(ctx, id)
	if err != nil || !current.Defined || current.ID != id {
		t.Fatalf("replay overwrote price: %+v, %v", current, err)
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM pricing.event_outbox`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("replay duplicated outbox: %d, %v", count, err)
	}
	server := handler.NewDefaultServer(graph.NewExecutableSchema(graph.Config{Resolvers: r}))
	request := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewBufferString(`{"query":"{prices{id productnumber price defined}}"} `))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if !strings.Contains(response.Body.String(), `"defined":true`) || strings.Contains(response.Body.String(), `"errors"`) {
		t.Fatalf("GraphQL price missing: %s", response.Body.String())
	}
	p.ProductID = "NEW"
	if err := s.storeProduct(ctx, p, 3); err != nil {
		t.Fatal(err)
	}
	prices, err = r.Query().Prices(ctx)
	if err != nil || len(prices) != 1 || prices[0].Productnumber != "NEW" || prices[0].Defined {
		t.Fatalf("renamed product must start undefined: %+v, %v", prices, err)
	}
	if changed, err := r.Mutation().UpdatePrice(ctx, id, 5); err != nil || changed != nil {
		t.Fatalf("orphaned price must not be editable: %+v, %v", changed, err)
	}
	p.Deleted = true
	if err := s.storeProduct(ctx, p, 4); err != nil {
		t.Fatal(err)
	}
	prices, err = r.Query().Prices(ctx)
	if err != nil || len(prices) != 0 {
		t.Fatalf("deleted product still listed: %+v, %v", prices, err)
	}
	p.Deleted, p.ProductID = false, "SKU"
	if err := s.storeProduct(ctx, p, 5); err != nil {
		t.Fatal(err)
	}
	other := &product{ID: uuid.NewString(), ProductID: "SKU"}
	if err := s.storeProduct(ctx, other, 6); err != nil {
		t.Fatal(err)
	}
	p.Deleted = true
	if err := s.storeProduct(ctx, p, 7); err != nil {
		t.Fatal(err)
	}
	prices, err = r.Query().Prices(ctx)
	if err != nil || len(prices) != 1 || prices[0].ID != id || !prices[0].Defined {
		t.Fatalf("shared business number lost its price: %+v, %v", prices, err)
	}
	testPricingOutbox(t, ctx, s)
}

func testPricingOutbox(t *testing.T, ctx context.Context, s *service) {
	t.Helper()
	sender := &recordingSender{err: errors.New("topic unavailable")}
	if published, err := s.publishOutbox(ctx, sender, "pricing"); err == nil || published {
		t.Fatalf("failed send should keep outbox event: %v, %v", published, err)
	}
	sender.err = nil
	sender.messages = nil
	for i := 0; i < 3; i++ {
		if published, err := s.publishOutbox(ctx, sender, "pricing"); err != nil || !published {
			t.Fatalf("publish event %d: %v, %v", i, published, err)
		}
		msg := sender.messages[i]
		var e event.Event
		if err := json.Unmarshal(msg.Body, &e); err != nil {
			t.Fatal(err)
		}
		if err := e.Validate(); err != nil || e.Source() != "urn:democomp:pricing" || msg.MessageID == nil || *msg.MessageID != e.ID() {
			t.Fatalf("bad event: %s, %v", msg.Body, err)
		}
	}
	if published, err := s.publishOutbox(ctx, sender, "pricing"); err != nil || published {
		t.Fatalf("outbox not drained: %v, %v", published, err)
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
