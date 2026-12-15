package main

import (
	"context"
	"errors"
	"fmt"
)

type sourceCustomer struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Email       string `json:"email"`
	Phone       string `json:"phone"`
	UpdatedAt   string `json:"updatedAt"`
	Deleted     bool   `json:"deleted"`
	Unavailable bool
}

func enrichCustomers(ctx context.Context, api string, customers []customer) error {
	var ids []string
	for i := range customers {
		ids = append(ids, customers[i].OriginIDs...)
	}
	if len(ids) == 0 {
		return nil
	}
	response, err := batchQuery[sourceCustomer](ctx, api, "customer", "id name email phone updatedAt deleted", ids)
	if err != nil {
		err = fmt.Errorf("customer service: %w", err)
	}
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}
	index := 0
	for i := range customers {
		for _, id := range customers[i].OriginIDs {
			source := response[fmt.Sprintf("item%d", index)]
			index++
			if err != nil || source == nil || source.ID != id {
				customers[i].SourceCustomers = append(customers[i].SourceCustomers, sourceCustomer{ID: id, Unavailable: true})
				if err == nil {
					errs = append(errs, fmt.Errorf("customer %s missing or invalid in customer service response", id))
				}
				continue
			}
			customers[i].SourceCustomers = append(customers[i].SourceCustomers, *source)
		}
	}
	return errors.Join(errs...)
}
