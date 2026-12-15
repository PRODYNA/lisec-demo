package main

// Live updates for the GraphQL subscriptions. Every replica consumes only its
// share of the Service Bus messages, but its browsers must see every change.
// So each projection transaction announces what it changed through
// PostgreSQL (NOTIFY, delivered only when the transaction commits), and every
// replica listens, loads the changed row and forwards it to its own
// subscribers.

import (
	"context"
	"demo/democomp/graph"
	"demo/democomp/graph/model"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const changesChannel = "democomp_changes"

// change names a changed row: Kind is its table (customer_history, product
// or order), ID its primary key.
type change struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// notifyChange announces a change to every replica once tx commits;
// PostgreSQL drops the notification if tx rolls back.
func notifyChange(ctx context.Context, tx pgx.Tx, kind, id string) error {
	payload, err := json.Marshal(change{Kind: kind, ID: id})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, changesChannel, string(payload))
	return err
}

// changeFeed forwards the announced changes to this replica's subscribers.
type changeFeed struct {
	db       *pgxpool.Pool
	history  *graph.HistoryEvents
	products *graph.ProductEvents
	orders   *graph.OrderEvents
}

// run forwards changes until ctx ends. A lost connection is opened again
// after a growing pause; changes announced in between reach no subscriber,
// and the pages show them on their next load.
func (f *changeFeed) run(ctx context.Context) {
	pause := time.Second
	for {
		err := f.listen(ctx, func() { pause = time.Second })
		if ctx.Err() != nil {
			return
		}
		slog.ErrorContext(ctx, "listen for live updates; changes until the next connection reach no subscriber",
			"error", err, "retry_in", pause)
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, 30*time.Second)
	}
}

// listen takes one connection out of the pool for good, so that waiting for
// notifications never blocks a query, and forwards every notification on it.
func (f *changeFeed) listen(ctx context.Context, listening func()) error {
	pooled, err := f.db.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Hijack()
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+changesChannel); err != nil {
		return err
	}
	listening()
	for {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var c change
		if err := json.Unmarshal([]byte(notification.Payload), &c); err != nil {
			slog.ErrorContext(ctx, "invalid live update", "payload", notification.Payload, "error", err)
			continue
		}
		if err := f.publish(ctx, c); err != nil {
			slog.ErrorContext(ctx, "load live update", "kind", c.Kind, "id", c.ID, "error", err)
		}
	}
}

// publish loads the changed row and hands it to the subscribers.
func (f *changeFeed) publish(ctx context.Context, c change) error {
	switch c.Kind {
	case "customer_history":
		h := &model.CustomerHistory{}
		if err := f.db.QueryRow(ctx, `SELECT id::text,customer_id::text,origin_id::text,email,operation,origin,timestamp
			FROM democomp.customer_history WHERE id=$1::bigint`, c.ID).
			Scan(&h.ID, &h.CustomerID, &h.OriginID, &h.Email, &h.Operation, &h.Origin, &h.Timestamp); err != nil {
			return err
		}
		f.history.Publish(h)
	case "product":
		p := &model.Product{}
		if err := f.db.QueryRow(ctx, `SELECT id::text,source_id::text,product_id,deleted
			FROM democomp.product WHERE id=$1::uuid`, c.ID).
			Scan(&p.ID, &p.OriginID, &p.ProductID, &p.Deleted); err != nil {
			return err
		}
		f.products.Publish(p)
	case "order":
		o := &model.Order{}
		if err := f.db.QueryRow(ctx, `SELECT id::text,origin_id::text,customer_id::text,product_id::text,product_origin_id,deleted
			FROM democomp."order" WHERE id=$1::uuid`, c.ID).
			Scan(&o.ID, &o.OriginID, &o.CustomerID, &o.ProductID, &o.ProductOriginID, &o.Deleted); err != nil {
			return err
		}
		f.orders.Publish(o)
	default:
		return fmt.Errorf("unknown kind %q", c.Kind)
	}
	return nil
}
