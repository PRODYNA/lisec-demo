package main

import (
	"bytes"
	"context"
	"demo/democomp/graph/model"
	"demo/democomp/internal/telemetry"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

type priceData struct {
	ID            string `json:"id"`
	Productnumber string `json:"productnumber"`
	Defined       bool   `json:"defined"`
}

func fetchPrice(ctx context.Context, id string) (*priceData, error) {
	body, err := json.Marshal(map[string]interface{}{
		"query":     `query($id:ID!){price(id:$id){id productnumber defined}}`,
		"variables": map[string]string{"id": id},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, env("PRICING_API_URL", "http://pricing:8080/pricing/api/graphql"), bytes.NewReader(body))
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
		return nil, fmt.Errorf("pricing API returned %s", resp.Status)
	}
	var result struct {
		Data struct {
			Price *priceData `json:"price"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("pricing API: %s", result.Errors[0].Message)
	}
	if result.Data.Price == nil || result.Data.Price.ID != id || result.Data.Price.Productnumber == "" {
		return nil, fmt.Errorf("pricing API returned missing or mismatched price %s", id)
	}
	return result.Data.Price, nil
}

func handlePrice(msg *telemetry.Delivery) {
	ctx, end := telemetry.Consume(msg)
	defer end()
	change, err := decodeChangeEvent(msg.Data, "pricing", "price")
	if err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "rejecting pricing event", "error", err)
		if err := msg.DeadLetter(err); err != nil {
			slog.ErrorContext(ctx, "dead-letter pricing event", "error", err)
		}
		return
	}
	telemetry.CountEntity(ctx, serviceName, "price", "consumed")
	telemetry.Projection(ctx, "price", change.EventType)
	retry := func(err error) {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "process pricing event", "price_id", change.ID, "error", err)
		if err := msg.Retry(5 * time.Second); err != nil {
			slog.ErrorContext(ctx, "retry pricing event", "error", err)
		}
	}
	p, err := fetchPrice(ctx, change.ID)
	if err != nil {
		retry(err)
		return
	}
	if _, err := storePrice(ctx, p, msg.Sequence); err != nil {
		retry(err)
		return
	}
	if err := msg.Complete(); err != nil {
		telemetry.ProcessingError(ctx)
		slog.ErrorContext(ctx, "acknowledge pricing event", "error", err)
	}
}

func storePrice(ctx context.Context, p *priceData, sequence uint64) ([]*model.Product, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockProjection(ctx, tx); err != nil {
		return nil, err
	}
	result, err := tx.Exec(ctx, `INSERT INTO democomp.price(source_id,productnumber,defined,stream_sequence)
		VALUES($1,$2,$3,$4) ON CONFLICT(source_id) DO UPDATE SET
		defined=EXCLUDED.defined,stream_sequence=EXCLUDED.stream_sequence
		WHERE democomp.price.stream_sequence < EXCLUDED.stream_sequence`, p.ID, p.Productnumber, p.Defined, sequence)
	if err != nil {
		return nil, err
	}
	products := []*model.Product{}
	if result.RowsAffected() > 0 {
		rows, err := tx.Query(ctx, `SELECT id::text,source_id::text,product_id,deleted
			FROM democomp.product WHERE product_id=$1`, p.Productnumber)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			product := &model.Product{}
			if err := rows.Scan(&product.ID, &product.OriginID, &product.ProductID, &product.Deleted); err != nil {
				rows.Close()
				return nil, err
			}
			products = append(products, product)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		for _, product := range products {
			if err := enqueueEvent(ctx, tx, "product", product.ID, "updated"); err != nil {
				return nil, err
			}
			if err := notifyChange(ctx, tx, "product", product.ID); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return products, nil
}
