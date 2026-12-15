package graph

import "github.com/jackc/pgx/v5/pgxpool"

type Resolver struct {
	DB            *pgxpool.Pool
	Events        *HistoryEvents
	ProductEvents *ProductEvents
	OrderEvents   *OrderEvents
}
