package main

import (
	"bytes"
	"context"
	"demo/pricing/internal/telemetry"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type service struct{ DB *pgxpool.Pool }

type product struct {
	ID        string `json:"id"`
	ProductID string `json:"productId"`
	Deleted   bool   `json:"deleted"`
}

var productClient = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func decodeProductEvent(data []byte) (string, error) {
	var e event.Event
	if err := json.Unmarshal(data, &e); err != nil {
		return "", err
	}
	if err := e.Validate(); err != nil {
		return "", err
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := e.DataAs(&body); err != nil {
		return "", err
	}
	operation := strings.TrimSuffix(strings.TrimPrefix(e.Type(), "com.democomp.product."), ".v1")
	if e.SpecVersion() != "1.0" || e.Source() != "urn:democomp:product" ||
		e.DataContentType() != "application/json" || e.Time().IsZero() ||
		body.ID == "" || e.Subject() != "product/"+body.ID ||
		e.Type() != "com.democomp.product."+operation+".v1" ||
		(operation != "created" && operation != "updated" && operation != "deleted") {
		return "", fmt.Errorf("invalid product change contract")
	}
	return body.ID, nil
}

func fetchProduct(ctx context.Context, id string) (*product, error) {
	body, err := json.Marshal(map[string]interface{}{
		"query":     `query($id:ID!){product(id:$id){id productId deleted}}`,
		"variables": map[string]string{"id": id},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env("PRODUCT_API_URL", "http://product:8080/product/api/graphql"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := productClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("product API returned %s", resp.Status)
	}
	var result struct {
		Data struct {
			Product *product `json:"product"`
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
	if result.Data.Product == nil || result.Data.Product.ID != id || strings.TrimSpace(result.Data.Product.ProductID) == "" {
		return nil, fmt.Errorf("product API returned missing or mismatched product %s", id)
	}
	return result.Data.Product, nil
}

func (s *service) handleProduct(msg *telemetry.Delivery) {
	ctx, end := telemetry.Consume(msg)
	defer end()
	id, err := decodeProductEvent(msg.Data)
	if err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "rejecting product event", "error", err)
		if err := msg.DeadLetter(err); err != nil {
			slog.ErrorContext(ctx, "dead-letter product event", "error", err)
		}
		return
	}
	telemetry.CountEntity(ctx, serviceName, "product", "consumed")
	retry := func(err error) {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "process product event", "product_id", id, "error", err)
		if err := msg.Retry(5 * time.Second); err != nil {
			slog.ErrorContext(ctx, "retry product event", "error", err)
		}
	}
	p, err := fetchProduct(ctx, id)
	if err != nil {
		retry(err)
		return
	}
	if err := s.storeProduct(ctx, p, msg.Sequence); err != nil {
		retry(err)
		return
	}
	if err := msg.Complete(); err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "acknowledge product event", "error", err)
	}
}

func (s *service) storeProduct(ctx context.Context, p *product, sequence uint64) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	result, err := tx.Exec(ctx, `INSERT INTO pricing.product(id,productnumber,deleted,stream_sequence)
		VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET productnumber=EXCLUDED.productnumber,
		deleted=EXCLUDED.deleted,stream_sequence=EXCLUDED.stream_sequence
		WHERE pricing.product.stream_sequence < EXCLUDED.stream_sequence`, p.ID, p.ProductID, p.Deleted, sequence)
	if err != nil {
		return err
	}
	if result.RowsAffected() > 0 && !p.Deleted {
		var id string
		err = tx.QueryRow(ctx, `INSERT INTO pricing.price(productnumber) VALUES($1)
			ON CONFLICT(productnumber) DO NOTHING RETURNING id::text`, p.ProductID).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			carrier, err := json.Marshal(telemetry.Inject(ctx))
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO pricing.event_outbox(price_id,operation,trace_context)
				VALUES($1,'created',$2)`, id, carrier); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}
