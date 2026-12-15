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

type productEvent = changeEvent

func decodeProductEvent(data []byte) (productEvent, error) {
	return decodeChangeEvent(data, "product", "product")
}

func fetchProduct(ctx context.Context, id string) (*model.Product, error) {
	query := `query($id: ID!) { product(id:$id) { id productId deleted } }`
	body, err := json.Marshal(map[string]interface{}{"query": query, "variables": map[string]string{"id": id}})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env("PRODUCT_API_URL", "http://product:8080/product/api/graphql"), bytes.NewReader(body))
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
		return nil, fmt.Errorf("product API returned %s", resp.Status)
	}
	var result struct {
		Data struct {
			Product *model.Product `json:"product"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("product API: %s", result.Errors[0].Message)
	}
	if result.Data.Product == nil {
		return nil, fmt.Errorf("product %s not found", id)
	}
	if result.Data.Product.ID != id {
		return nil, fmt.Errorf("product API returned mismatched ID for %s", id)
	}
	return result.Data.Product, nil
}

func handleProduct(msg *telemetry.Delivery) {
	ctx, end := telemetry.Consume(msg)
	defer end()
	event, err := decodeProductEvent(msg.Data)
	if err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "rejecting product event", "topic", msg.Topic, "error", err)
		if err := msg.DeadLetter(err); err != nil {
			slog.ErrorContext(ctx, "dead-letter invalid product event", "error", err)
		}
		return
	}
	telemetry.CountEntity(ctx, serviceName, event.EntityType, "consumed")
	telemetry.Projection(ctx, event.EntityType, event.EventType)
	retry := func(err error) {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "process product event", "product_id", event.ID, "event_type", event.EventType, "error", err)
		if err := msg.Retry(5 * time.Second); err != nil {
			slog.ErrorContext(ctx, "retry product event", "error", err)
		}
	}
	product, err := fetchProduct(ctx, event.ID)
	if err != nil {
		retry(err)
		return
	}
	if _, err := storeProduct(ctx, product, msg.Sequence); err != nil {
		retry(err)
		return
	}
	if err := msg.Complete(); err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "acknowledge product event", "product_id", event.ID, "error", err)
	}
}

func storeProduct(ctx context.Context, product *model.Product, sequence uint64) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err = lockProjection(ctx, tx); err != nil {
		return false, err
	}
	sourceID := product.ID
	var previousDeleted bool
	previousErr := tx.QueryRow(ctx, `SELECT deleted FROM democomp.product WHERE source_id=$1`, sourceID).Scan(&previousDeleted)
	if previousErr != nil && !errors.Is(previousErr, pgx.ErrNoRows) {
		return false, previousErr
	}
	err = tx.QueryRow(ctx, `INSERT INTO democomp.product(source_id,product_id,deleted,stream_sequence)
		VALUES($1,$2,$3,$4)
		ON CONFLICT (source_id) DO UPDATE SET product_id=EXCLUDED.product_id,deleted=EXCLUDED.deleted,
			stream_sequence=EXCLUDED.stream_sequence
		WHERE democomp.product.stream_sequence < EXCLUDED.stream_sequence RETURNING id::text`,
		sourceID, product.ProductID, product.Deleted, sequence).Scan(&product.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	changed := err == nil
	if changed {
		product.OriginID = sourceID
		operation := "updated"
		if errors.Is(previousErr, pgx.ErrNoRows) {
			operation = "created"
		} else if !previousDeleted && product.Deleted {
			operation = "deleted"
		}
		if err = enqueueEvent(ctx, tx, "product", product.ID, operation); err != nil {
			return false, err
		}
		if err = notifyChange(ctx, tx, "product", product.ID); err != nil {
			return false, err
		}
		if err = reconcileProducts(ctx, tx, ""); err != nil {
			return false, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return changed, nil
}
