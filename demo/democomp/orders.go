package main

import (
	"bytes"
	"context"
	"demo/democomp/graph/model"
	"demo/democomp/internal/telemetry"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type orderData struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	ProductID string `json:"productId"`
	Deleted   bool   `json:"deleted"`
}

type orderEvent = changeEvent

func decodeOrderEvent(data []byte) (orderEvent, error) {
	return decodeChangeEvent(data, "order", "order")
}

func fetchOrder(ctx context.Context, id string) (*orderData, error) {
	body, err := json.Marshal(map[string]interface{}{
		"query":     `query($id: ID!) { order(id:$id) { id email productId deleted } }`,
		"variables": map[string]string{"id": id},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env("ORDER_API_URL", "http://order:8080/order/api/graphql"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := customerHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("order API returned %s", resp.Status)
	}
	var result struct {
		Data struct {
			Order *orderData `json:"order"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("order API: %s", result.Errors[0].Message)
	}
	if result.Data.Order == nil || result.Data.Order.ID != id {
		return nil, fmt.Errorf("order API returned missing or mismatched order %s", id)
	}
	return result.Data.Order, nil
}

func handleOrder(msg *telemetry.Delivery) {
	ctx, end := telemetry.Consume(msg)
	defer end()
	event, err := decodeOrderEvent(msg.Data)
	if err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "rejecting order event", "topic", msg.Topic, "error", err)
		if err := msg.DeadLetter(err); err != nil {
			slog.ErrorContext(ctx, "dead-letter invalid order event", "error", err)
		}
		return
	}
	telemetry.CountEntity(ctx, serviceName, event.EntityType, "consumed")
	telemetry.Projection(ctx, event.EntityType, event.EventType)
	retry := func(err error) {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "process order event", "entity_id", event.ID, "error", err)
		if err := msg.Retry(5 * time.Second); err != nil {
			slog.ErrorContext(ctx, "retry order event", "error", err)
		}
	}
	source, err := fetchOrder(ctx, event.ID)
	if err != nil {
		retry(err)
		return
	}
	if _, err := storeOrder(ctx, source, msg.Sequence); err != nil {
		retry(err)
		return
	}
	if err := msg.Complete(); err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "acknowledge order event", "entity_id", event.ID, "error", err)
	}
}

func storeOrder(ctx context.Context, source *orderData, sequence uint64) (*model.Order, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockProjection(ctx, tx); err != nil {
		return nil, err
	}
	var previous int64
	var oldCustomerID string
	var wasDeleted bool
	err = tx.QueryRow(ctx, `SELECT stream_sequence,customer_id::text,deleted FROM democomp."order" WHERE origin_id=$1`, source.ID).Scan(&previous, &oldCustomerID, &wasDeleted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err == nil && uint64(previous) >= sequence {
		return nil, tx.Commit(ctx)
	}
	existed := err == nil
	before, err := customerStates(ctx, tx, source.Email, oldCustomerID)
	if err != nil {
		return nil, err
	}
	customerID, err := customerForEmail(ctx, tx, source.Email)
	if err != nil {
		return nil, err
	}
	order := &model.Order{}
	err = tx.QueryRow(ctx, `INSERT INTO democomp."order"(origin_id,customer_id,product_origin_id,deleted,stream_sequence)
		VALUES($1,$2,$3,$4,$5) ON CONFLICT(origin_id) DO UPDATE SET
		customer_id=EXCLUDED.customer_id,product_origin_id=EXCLUDED.product_origin_id,
		deleted=EXCLUDED.deleted,stream_sequence=EXCLUDED.stream_sequence
		RETURNING id::text,origin_id::text,customer_id::text,product_origin_id,deleted`,
		source.ID, customerID, source.ProductID, source.Deleted, sequence).
		Scan(&order.ID, &order.OriginID, &order.CustomerID, &order.ProductOriginID, &order.Deleted)
	if err != nil {
		return nil, err
	}
	if err = reconcileProducts(ctx, tx, order.ID); err != nil {
		return nil, err
	}
	if err = tx.QueryRow(ctx, `SELECT product_id::text FROM democomp."order" WHERE id=$1`, order.ID).Scan(&order.ProductID); err != nil {
		return nil, err
	}
	operation := "updated"
	if !existed {
		operation = "created"
	} else if !wasDeleted && order.Deleted {
		operation = "deleted"
	}
	if err = enqueueEvent(ctx, tx, "order", order.ID, operation); err != nil {
		return nil, err
	}
	if err = notifyChange(ctx, tx, "order", order.ID); err != nil {
		return nil, err
	}
	after, err := customerStates(ctx, tx, source.Email, oldCustomerID)
	if err != nil {
		return nil, err
	}
	if err = enqueueCustomerChanges(ctx, tx, before, after, ""); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return order, nil
}
