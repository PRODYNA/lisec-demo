package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

type sourceOrder struct {
	ID        string `json:"id"`
	ProductID string `json:"productId"`
	Amount    int    `json:"amount"`
}

type sourceProduct struct {
	ID        string `json:"id"`
	ProductID string `json:"productId"`
	Name      string `json:"name"`
	Deleted   bool   `json:"deleted"`
}

func batchQuery[T any](ctx context.Context, api, field, selection string, ids []string) (map[string]*T, error) {
	var definitions, fields []string
	variables := make(map[string]string, len(ids))
	for i, id := range ids {
		key := fmt.Sprintf("item%d", i)
		definitions = append(definitions, "$"+key+":ID!")
		fields = append(fields, key+":"+field+"(id:$"+key+"){"+selection+"}")
		variables[key] = id
	}
	var response map[string]*T
	if err := query(ctx, api, "query("+strings.Join(definitions, ",")+"){"+strings.Join(fields, " ")+"}", variables, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func enrichOrders(ctx context.Context, orderAPI, productAPI string, orders []order) error {
	if len(orders) == 0 {
		return nil
	}
	orderIDs := make([]string, len(orders))
	for i := range orders {
		orderIDs[i] = orders[i].OriginID
		orders[i].ProductName = "Unresolved product"
	}
	ordersResponse, orderErr := batchQuery[sourceOrder](ctx, orderAPI, "order", "id productId amount", orderIDs)
	var errs []error
	if orderErr != nil {
		errs = append(errs, fmt.Errorf("order service: %w", orderErr))
	}
	var productIDs []string
	productIndex := map[string]int{}
	orderProducts := make(map[int]string)
	for i := range orders {
		o := &orders[i]
		if orderErr != nil {
			o.ProductName = "Unavailable"
			continue
		}
		source := ordersResponse[fmt.Sprintf("item%d", i)]
		if source == nil || source.ID != o.OriginID || source.ProductID == "" || source.Amount <= 0 {
			errs = append(errs, fmt.Errorf("order %s missing or invalid in order service response", o.OriginID))
			o.ProductName = "Unavailable"
			continue
		}
		n := source.Amount
		o.Amount = &n
		if o.Product == nil || source.ProductID != o.ProductOriginID {
			continue
		}
		p := o.Product
		if p.OriginID == "" {
			errs = append(errs, fmt.Errorf("order %s has missing projected product", o.OriginID))
			o.ProductName = "Unavailable"
			continue
		}
		if _, ok := productIndex[p.OriginID]; !ok {
			productIndex[p.OriginID] = len(productIDs)
			productIDs = append(productIDs, p.OriginID)
		}
		orderProducts[i] = p.OriginID
	}
	if len(productIDs) == 0 {
		return errors.Join(errs...)
	}
	response, err := batchQuery[sourceProduct](ctx, productAPI, "product", "id productId name deleted", productIDs)
	if err != nil {
		errs = append(errs, fmt.Errorf("product service: %w", err))
	}
	for i := range orders {
		o := &orders[i]
		originID, ok := orderProducts[i]
		if !ok {
			continue
		}
		index := productIndex[originID]
		if err != nil {
			o.ProductName = "Unavailable"
			continue
		}
		result := response[fmt.Sprintf("item%d", index)]
		if result == nil || result.ID != originID || result.ProductID == "" || result.Name == "" {
			errs = append(errs, fmt.Errorf("product %s missing or invalid in product service response", originID))
			o.ProductName = "Unavailable"
			continue
		}
		if result.Deleted || result.ProductID != o.ProductOriginID {
			continue
		}
		o.ProductName = result.Name
	}
	return errors.Join(errs...)
}
