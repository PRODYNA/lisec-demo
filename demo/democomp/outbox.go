package main

import (
	"context"
	"demo/democomp/internal/telemetry"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/jackc/pgx/v5"
)

type projectionEvent = changeEvent

func encodeProjectionEvent(change projectionEvent, id string, created time.Time) ([]byte, error) {
	e := event.New()
	e.SetID(id)
	e.SetSource("urn:democomp:democomp")
	e.SetType("com.democomp." + change.EntityType + "." + change.EventType + ".v1")
	e.SetSubject(change.EntityType + "/" + change.ID)
	e.SetTime(created.UTC())
	if err := e.SetData("application/json", map[string]string{"id": change.ID}); err != nil {
		return nil, err
	}
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func enqueueEvent(ctx context.Context, tx pgx.Tx, entity, id, operation string) error {
	carrier, err := json.Marshal(telemetry.Inject(ctx))
	if err != nil {
		return fmt.Errorf("encode outbox trace context: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO democomp.event_outbox(entity_type,entity_id,event_type,trace_context)
		VALUES($1,$2,$3,$4)`, entity, id, operation, carrier)
	return err
}

type customerState struct {
	ID      string
	Deleted bool
	Origins []string
	Orders  []string
}

func customerStates(ctx context.Context, tx pgx.Tx, email, oldID string) (map[string]customerState, error) {
	rows, err := tx.Query(ctx, `SELECT c.id::text,
		NOT EXISTS(SELECT 1 FROM democomp.customer_origin WHERE customer_id=c.id AND NOT deleted)
			AND NOT EXISTS(SELECT 1 FROM democomp."order" WHERE customer_id=c.id AND NOT deleted),
		ARRAY(SELECT origin_id::text FROM democomp.customer_origin WHERE customer_id=c.id ORDER BY origin_id),
		ARRAY(SELECT id::text FROM democomp."order" WHERE customer_id=c.id ORDER BY id)
		FROM democomp.customer c WHERE c.email=$1 OR c.id::text=$2`, email, oldID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]customerState)
	for rows.Next() {
		var state customerState
		if err := rows.Scan(&state.ID, &state.Deleted, &state.Origins, &state.Orders); err != nil {
			return nil, err
		}
		states[state.ID] = state
	}
	return states, rows.Err()
}

func enqueueCustomerChanges(ctx context.Context, tx pgx.Tx, before, after map[string]customerState, forceID string) error {
	for id, current := range after {
		previous, existed := before[id]
		if existed && reflect.DeepEqual(previous, current) && id != forceID {
			continue
		}
		operation := "updated"
		if !existed {
			operation = "created"
		} else if !previous.Deleted && current.Deleted {
			operation = "deleted"
		}
		if err := enqueueEvent(ctx, tx, "customer", id, operation); err != nil {
			return err
		}
	}
	return nil
}

func publishOutbox(ctx context.Context, sender telemetry.Sender, topic string) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(726912846307)`); err != nil {
		return false, err
	}
	var id string
	var carrierJSON []byte
	var created time.Time
	var event projectionEvent
	err = tx.QueryRow(ctx, `SELECT id::text,entity_type,entity_id::text,event_type,trace_context,created
		FROM democomp.event_outbox ORDER BY sequence LIMIT 1 FOR UPDATE`).Scan(&id, &event.EntityType, &event.ID, &event.EventType, &carrierJSON, &created)
	if err == pgx.ErrNoRows {
		return false, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	var carrier map[string]string
	if err := json.Unmarshal(carrierJSON, &carrier); err != nil {
		return false, fmt.Errorf("decode outbox trace context: %w", err)
	}
	ctx = telemetry.Extract(ctx, carrier)
	payload, err := encodeProjectionEvent(event, id, created)
	if err != nil {
		return false, err
	}
	if err := telemetry.Publish(ctx, sender, topic, payload); err != nil {
		return false, fmt.Errorf("publish DemoComp event: %w", err)
	}
	telemetry.CountEntity(ctx, serviceName, event.EntityType, "produced")
	if _, err := tx.Exec(ctx, `DELETE FROM democomp.event_outbox WHERE id=$1::uuid`, id); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	telemetry.CountEntity(ctx, serviceName, event.EntityType, event.EventType)
	return true, nil
}

func runOutbox(ctx context.Context, sender telemetry.Sender, topic string) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		// A batch in flight finishes even when shutdown cancels ctx: its event
		// is sent and removed from the outbox, not sent again after the restart.
		batchCtx, cancelBatch := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		published, err := publishOutbox(batchCtx, sender, topic)
		cancelBatch()
		if err != nil && ctx.Err() == nil {
			slog.Error("publish DemoComp outbox", "error", err)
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
