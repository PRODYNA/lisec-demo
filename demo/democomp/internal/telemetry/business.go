package telemetry

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

var entityCounters sync.Map

func entityCounter(name, entity string) (metric.Int64Counter, error) {
	if counter, ok := entityCounters.Load(name); ok {
		return counter.(metric.Int64Counter), nil
	}
	counter, err := otel.Meter("democomp").Int64Counter(name,
		metric.WithUnit("{"+entity+"}"),
		metric.WithDescription(entity+" changes and messages"))
	if err != nil {
		return nil, err
	}
	actual, _ := entityCounters.LoadOrStore(name, counter)
	return actual.(metric.Int64Counter), nil
}

// CountEntity increments democomp.<service>.<entity>.<action>, where action is a
// committed change (created, updated, deleted) or a message produced or consumed.
func CountEntity(ctx context.Context, service, entity, action string) {
	entityAdd(ctx, service, entity, action, 1)
}

// InitEntityMetrics exports zero-valued counters so dashboards show 0 before the first event.
func InitEntityMetrics(ctx context.Context, service string, entities []string, actions ...string) {
	for _, entity := range entities {
		for _, action := range actions {
			entityAdd(ctx, service, entity, action, 0)
		}
	}
}

func entityAdd(ctx context.Context, service, entity, action string, value int64) {
	counter, err := entityCounter("democomp."+service+"."+entity+"."+action, entity)
	if err != nil {
		otel.Handle(err)
		return
	}
	counter.Add(ctx, value)
}

// RowQuerier is satisfied by *pgxpool.Pool.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// RegisterEntityCount reports democomp.<service>.<entity>.count, the number of available
// entities returned by query, on every metric collection. Collection runs outside any
// trace, so the query creates no spans.
func RegisterEntityCount(service, entity string, db RowQuerier, query string) error {
	_, err := otel.Meter("democomp").Int64ObservableGauge("democomp."+service+"."+entity+".count",
		metric.WithUnit("{"+entity+"}"),
		metric.WithDescription("Available "+entity+" entities"),
		metric.WithInt64Callback(func(ctx context.Context, observer metric.Int64Observer) error {
			var count int64
			if err := db.QueryRow(ctx, query).Scan(&count); err != nil {
				return err
			}
			observer.Observe(count)
			return nil
		}))
	return err
}
