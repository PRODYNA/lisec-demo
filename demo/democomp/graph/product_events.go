package graph

import (
	"context"
	"demo/democomp/graph/model"
	"log/slog"
	"sync"
)

type ProductEvents struct {
	mu          sync.Mutex
	subscribers map[chan *model.Product]struct{}
}

func (e *ProductEvents) Subscribe(ctx context.Context) <-chan *model.Product {
	ch := make(chan *model.Product, 16)
	e.mu.Lock()
	if e.subscribers == nil {
		e.subscribers = make(map[chan *model.Product]struct{})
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

func (e *ProductEvents) Publish(product *model.Product) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch := range e.subscribers {
		select {
		case ch <- product:
		default:
			slog.Warn("closing slow product subscription")
			delete(e.subscribers, ch)
			close(ch)
		}
	}
}
