package main

import (
	"context"
	"demo/pricing/internal/telemetry"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/jackc/pgx/v5"
)

func encodePriceEvent(id, priceID, operation string, created time.Time) ([]byte, error) {
	e := event.New()
	e.SetID(id)
	e.SetSource("urn:democomp:pricing")
	e.SetType("com.democomp.price." + operation + ".v1")
	e.SetSubject("price/" + priceID)
	e.SetTime(created.UTC())
	if err := e.SetData("application/json", map[string]string{"id": priceID}); err != nil {
		return nil, err
	}
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func (s *service) publishOutbox(ctx context.Context, sender telemetry.Sender, topic string) (bool, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(726912846309)`); err != nil {
		return false, err
	}
	var id, priceID, operation string
	var carrierJSON []byte
	var created time.Time
	err = tx.QueryRow(ctx, `SELECT id::text,price_id::text,operation,trace_context,created
		FROM pricing.event_outbox ORDER BY sequence LIMIT 1 FOR UPDATE`).Scan(&id, &priceID, &operation, &carrierJSON, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	var carrier map[string]string
	if err := json.Unmarshal(carrierJSON, &carrier); err != nil {
		return false, err
	}
	ctx = telemetry.Extract(ctx, carrier)
	payload, err := encodePriceEvent(id, priceID, operation, created)
	if err != nil {
		return false, err
	}
	if err = telemetry.Publish(ctx, sender, topic, payload); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM pricing.event_outbox WHERE id=$1`, id); err != nil {
		return false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	telemetry.CountEntity(ctx, serviceName, "price", operation)
	telemetry.CountEntity(ctx, serviceName, "price", "produced")
	return true, nil
}

func (s *service) runOutbox(ctx context.Context, sender telemetry.Sender, topic string) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		// A batch in flight finishes even when shutdown cancels ctx: its event
		// is sent and removed from the outbox, not sent again after the restart.
		batchCtx, cancelBatch := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		published, err := s.publishOutbox(batchCtx, sender, topic)
		cancelBatch()
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "publish pricing outbox", "error", err)
		}
		if published {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
