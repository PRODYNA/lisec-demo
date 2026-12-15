package main

import (
	"context"
	"demo/democomp/graph/model"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func lockProjection(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(726912846306)`)
	return err
}

func customerForEmail(ctx context.Context, tx pgx.Tx, email string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO democomp.customer(email) VALUES($1)
		ON CONFLICT (email) DO UPDATE SET email=EXCLUDED.email RETURNING id::text`, email).Scan(&id)
	return id, err
}

func storeCustomer(ctx context.Context, event customerEvent, customer *customerData, sequence uint64) (*model.CustomerHistory, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockProjection(ctx, tx); err != nil {
		return nil, err
	}
	var previous int64
	var oldID string
	err = tx.QueryRow(ctx, `SELECT stream_sequence,customer_id::text FROM democomp.customer_origin WHERE origin_id=$1`, event.ID).Scan(&previous, &oldID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err == nil && uint64(previous) >= sequence {
		return nil, tx.Commit(ctx)
	}
	before, err := customerStates(ctx, tx, customer.Email, oldID)
	if err != nil {
		return nil, err
	}
	id, err := customerForEmail(ctx, tx, customer.Email)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO democomp.customer_origin(origin_id,customer_id,deleted,stream_sequence)
		VALUES($1,$2,$3,$4) ON CONFLICT(origin_id) DO UPDATE SET customer_id=EXCLUDED.customer_id,
		deleted=EXCLUDED.deleted,stream_sequence=EXCLUDED.stream_sequence`, event.ID, id, customer.Deleted, sequence); err != nil {
		return nil, err
	}
	history := &model.CustomerHistory{}
	err = tx.QueryRow(ctx, `INSERT INTO democomp.customer_history(customer_id,origin_id,email,operation,origin)
		VALUES($1,$2,$3,$4,'customer')
		RETURNING id::text,customer_id::text,origin_id::text,email,operation,origin,timestamp`,
		id, event.ID, customer.Email, event.EventType).
		Scan(&history.ID, &history.CustomerID, &history.OriginID, &history.Email, &history.Operation, &history.Origin, &history.Timestamp)
	if err != nil {
		return nil, err
	}
	if err = notifyChange(ctx, tx, "customer_history", history.ID); err != nil {
		return nil, err
	}
	after, err := customerStates(ctx, tx, customer.Email, oldID)
	if err != nil {
		return nil, err
	}
	if err = enqueueCustomerChanges(ctx, tx, before, after, id); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit customer projection: %w", err)
	}
	return history, nil
}

func reconcileProducts(ctx context.Context, tx pgx.Tx, excludeOrder string) error {
	rows, err := tx.Query(ctx, `UPDATE democomp."order" o SET product_id = matched.product_id
		FROM (SELECT o2.id, (SELECT CASE WHEN count(*)=1 THEN (array_agg(p.id))[1] ELSE NULL END
			FROM democomp.product p WHERE p.product_id=o2.product_origin_id AND NOT p.deleted) AS product_id
			FROM democomp."order" o2) matched
		WHERE o.id=matched.id AND o.product_id IS DISTINCT FROM matched.product_id
		RETURNING o.id::text`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id != excludeOrder {
			if err := enqueueEvent(ctx, tx, "order", id, "updated"); err != nil {
				return err
			}
		}
	}
	return nil
}
