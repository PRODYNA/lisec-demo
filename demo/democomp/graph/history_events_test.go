package graph

import (
	"context"
	"demo/democomp/graph/model"
	"testing"
)

func TestHistoryEventsDeliverAndCancel(t *testing.T) {
	var events HistoryEvents
	ctx, cancel := context.WithCancel(context.Background())
	ch := events.Subscribe(ctx)
	h := &model.CustomerHistory{ID: "1"}
	events.Publish(h)
	if got := <-ch; got != h {
		t.Fatalf("got %v, want %v", got, h)
	}
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("subscription remained open after cancellation")
	}
}

func TestHistoryEventsDisconnectSlowSubscriber(t *testing.T) {
	var events HistoryEvents
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := events.Subscribe(ctx)
	for i := 0; i < 17; i++ {
		events.Publish(&model.CustomerHistory{})
	}
	for range ch {
	}
	events.Publish(&model.CustomerHistory{})
}
