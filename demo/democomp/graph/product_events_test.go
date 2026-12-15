package graph

import (
	"context"
	"demo/democomp/graph/model"
	"testing"
)

func TestProductEvents(t *testing.T) {
	var events ProductEvents
	ctx, cancel := context.WithCancel(context.Background())
	ch := events.Subscribe(ctx)
	product := &model.Product{ID: "123", ProductID: "SKU"}
	events.Publish(product)
	if got := <-ch; got != product {
		t.Fatalf("got %+v", got)
	}
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("subscription remained open after cancellation")
	}
}
