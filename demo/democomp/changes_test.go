package main

import (
	"context"
	"demo/democomp/graph"
	"demo/democomp/graph/model"
	"demo/democomp/internal/migrate/migratetest"
	"demo/democomp/migrations"
	"sync"
	"testing"
	"time"
)

// Two replicas, each with its own feed and subscribers, receive every
// committed change and none that rolled back.
func TestChangesReachEveryReplica(t *testing.T) {
	pool := migratetest.Pool(t, migrations.FS)
	ctx, cancel := context.WithCancel(context.Background())

	type replica struct {
		history  <-chan *model.CustomerHistory
		products <-chan *model.Product
		orders   <-chan *model.Order
	}
	var replicas []replica
	var feeds sync.WaitGroup
	defer func() { cancel(); feeds.Wait() }()
	for range 2 {
		feed := &changeFeed{db: pool, history: &graph.HistoryEvents{}, products: &graph.ProductEvents{}, orders: &graph.OrderEvents{}}
		replicas = append(replicas, replica{feed.history.Subscribe(ctx), feed.products.Subscribe(ctx), feed.orders.Subscribe(ctx)})
		listening := make(chan struct{})
		feeds.Add(1)
		go func() { defer feeds.Done(); feed.listen(ctx, func() { close(listening) }) }()
		select {
		case <-listening:
		case <-time.After(5 * time.Second):
			t.Fatal("feed does not listen")
		}
	}

	const (
		rolledBack = "00000000-0000-0000-0000-000000000001"
		product    = "00000000-0000-0000-0000-000000000002"
		order      = "00000000-0000-0000-0000-000000000003"
	)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO democomp.product(id,source_id,product_id,deleted,stream_sequence)
		VALUES($1,$1,'GONE',false,1)`, rolledBack); err != nil {
		t.Fatal(err)
	}
	if err := notifyChange(ctx, tx, "product", rolledBack); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var history string
	if _, err := tx.Exec(ctx, `INSERT INTO democomp.product(id,source_id,product_id,deleted,stream_sequence)
		VALUES($1,$1,'SKU',false,1)`, product); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO democomp.customer(id,email) VALUES($1,'a@example.test')`, order); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO democomp."order"(id,origin_id,customer_id,product_id,product_origin_id,deleted,stream_sequence)
		VALUES($1,$1,$1,$2,'SKU',false,1)`, order, product); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO democomp.customer_history(customer_id,origin_id,email,operation,origin)
		VALUES($1,$1,'a@example.test','created','customer') RETURNING id::text`, order).Scan(&history); err != nil {
		t.Fatal(err)
	}
	for _, c := range []change{{"product", product}, {"order", order}, {"customer_history", history}} {
		if err := notifyChange(ctx, tx, c.Kind, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// The rolled-back product was announced first: had it been delivered, it
	// would arrive before the committed one.
	for i, r := range replicas {
		if p := receive(t, r.products); p.ID != product || p.ProductID != "SKU" {
			t.Fatalf("replica %d: product %+v", i, p)
		}
		if o := receive(t, r.orders); o.ID != order || o.ProductID == nil || *o.ProductID != product || o.CustomerID != order {
			t.Fatalf("replica %d: order %+v", i, o)
		}
		if h := receive(t, r.history); h.ID != history || h.Email != "a@example.test" || h.Operation != "created" {
			t.Fatalf("replica %d: history %+v", i, h)
		}
	}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v, ok := <-ch:
		if !ok {
			t.Fatal("subscription closed")
		}
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("no live update within 5 s")
	}
	panic("unreachable")
}
