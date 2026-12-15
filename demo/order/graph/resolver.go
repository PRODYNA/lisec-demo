package graph

// This file will not be regenerated automatically.
//
// It serves as dependency injection for your app, add any dependencies you require here.

import (
	"demo/order/internal/telemetry"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Resolver struct {
	DB    *pgxpool.Pool
	Bus   *telemetry.Bus
	Topic string
}
