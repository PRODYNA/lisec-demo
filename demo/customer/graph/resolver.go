package graph

import (
	"demo/customer/internal/telemetry"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Resolver struct {
	DB    *pgxpool.Pool
	Bus   *telemetry.Bus
	Topic string
}
