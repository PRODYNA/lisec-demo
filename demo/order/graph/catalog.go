package graph

import (
	"bytes"
	"context"
	"demo/order/graph/model"
	"demo/order/internal/telemetry"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"
)

var catalogClient = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func catalogURL(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func fetchCatalogData(ctx context.Context, api, query string, data interface{}) error {
	body, err := json.Marshal(map[string]string{"query": query})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := catalogClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("catalog API returned %s", resp.Status)
	}
	var result struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if len(result.Errors) > 0 {
		return fmt.Errorf("catalog API: %s", result.Errors[0].Message)
	}
	if len(result.Data) == 0 || string(result.Data) == "null" {
		return fmt.Errorf("catalog API returned no data")
	}
	return json.Unmarshal(result.Data, data)
}

func loadAvailableProducts(ctx context.Context) ([]*model.PricedProduct, error) {
	var products struct {
		Products []*model.PricedProduct `json:"products"`
	}
	if err := fetchCatalogData(ctx, catalogURL("PRODUCT_API_URL", "http://product:8080/product/api/graphql"),
		`{products{productId name}}`, &products); err != nil {
		return nil, fmt.Errorf("load products: %w", err)
	}
	var pricing struct {
		Prices []struct {
			Productnumber string  `json:"productnumber"`
			Price         float64 `json:"price"`
			Defined       bool    `json:"defined"`
		} `json:"prices"`
	}
	if err := fetchCatalogData(ctx, catalogURL("PRICING_API_URL", "http://pricing:8080/pricing/api/graphql"),
		`{prices{productnumber price defined}}`, &pricing); err != nil {
		return nil, fmt.Errorf("load pricing: %w", err)
	}
	defined := make(map[string]float64)
	for _, p := range pricing.Prices {
		if p.Defined {
			defined[p.Productnumber] = p.Price
		}
	}
	available := []*model.PricedProduct{}
	for _, p := range products.Products {
		if value, ok := defined[p.ProductID]; ok {
			p.Price = value
			available = append(available, p)
		}
	}
	return available, nil
}
