package graph

import (
	"context"
	"demo/democomp/graph/model"
)

func (r *Resolver) loadOrders(ctx context.Context, customerID *string) ([]*model.Order, error) {
	rows, err := r.DB.Query(ctx, `SELECT id::text,origin_id::text,customer_id::text,product_id::text,
		product_origin_id,deleted FROM democomp."order"
		WHERE ($1::uuid IS NULL OR customer_id=$1::uuid) ORDER BY id`, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	orders := []*model.Order{}
	for rows.Next() {
		order := &model.Order{}
		if err := rows.Scan(&order.ID, &order.OriginID, &order.CustomerID, &order.ProductID, &order.ProductOriginID, &order.Deleted); err != nil {
			return nil, err
		}
		orders = append(orders, order)
	}
	return orders, rows.Err()
}
