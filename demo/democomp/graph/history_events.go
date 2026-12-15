package graph

import (
	"context"
	"demo/democomp/graph/model"
	"log/slog"
	"sync"
)

type HistoryEvents struct {
	mu          sync.Mutex
	subscribers map[chan *model.CustomerHistory]struct{}
}

func (e *HistoryEvents) Subscribe(ctx context.Context) <-chan *model.CustomerHistory {
	ch := make(chan *model.CustomerHistory, 16)
	e.mu.Lock()
	if e.subscribers == nil {
		e.subscribers = make(map[chan *model.CustomerHistory]struct{})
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

func (e *HistoryEvents) Publish(history *model.CustomerHistory) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch := range e.subscribers {
		select {
		case ch <- history:
		default:
			slog.Warn("closing slow customer history subscription")
			delete(e.subscribers, ch)
			close(ch)
		}
	}
}
