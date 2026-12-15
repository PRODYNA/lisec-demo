package graph

import (
	"context"
	"demo/democomp/graph/model"
	"testing"
)

func TestOrderEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := &OrderEvents{}
	ch := events.Subscribe(ctx)
	events.Publish(&model.Order{ID: "local", OriginID: "source"})
	order := <-ch
	if order.ID != "local" || order.OriginID != "source" {
		t.Fatalf("unexpected order: %+v", order)
	}
}
