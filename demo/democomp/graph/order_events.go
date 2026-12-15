package graph

import (
	"context"
	"demo/democomp/graph/model"
	"log/slog"
	"sync"
)

type OrderEvents struct {
	mu          sync.Mutex
	subscribers map[chan *model.Order]struct{}
}

func (e *OrderEvents) Subscribe(ctx context.Context) <-chan *model.Order {
	ch := make(chan *model.Order, 16)
	e.mu.Lock()
	if e.subscribers == nil {
		e.subscribers = make(map[chan *model.Order]struct{})
	}
	e.subscribers[ch] = struct{}{}
	e.mu.Unlock()
	go func() {
		<-ctx.Done()
		e.mu.Lock()
		if _, ok := e.subscribers[ch]; ok {
			delete(e.subscribers, ch)
			close(ch)
		}
		e.mu.Unlock()
	}()
	return ch
}

func (e *OrderEvents) Publish(order *model.Order) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch := range e.subscribers {
		select {
		case ch <- order:
		default:
			slog.Warn("closing slow order subscription")
			delete(e.subscribers, ch)
			close(ch)
		}
	}
}
