package telemetry

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestCountEntityCountsPerServiceEntityAndAction(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	entityCounters = sync.Map{}
	t.Cleanup(func() { otel.SetMeterProvider(previous); entityCounters = sync.Map{} })

	ctx := context.Background()
	InitEntityMetrics(ctx, "svc", []string{"widget"}, "created", "updated", "deleted", "produced")
	CountEntity(ctx, "svc", "widget", "created")
	CountEntity(ctx, "svc", "widget", "created")
	CountEntity(ctx, "svc", "widget", "deleted")

	var data metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &data); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
				got[m.Name] += point.Value
			}
		}
	}
	want := map[string]int64{"democomp.svc.widget.created": 2, "democomp.svc.widget.updated": 0, "democomp.svc.widget.deleted": 1, "democomp.svc.widget.produced": 0}
	for name, value := range want {
		if v, ok := got[name]; !ok || v != value {
			t.Errorf("%s = %d (present %v), want %d", name, v, ok, value)
		}
	}
}

type fakeRow struct{ value int64 }

func (r fakeRow) Scan(dest ...any) error {
	*dest[0].(*int64) = r.value
	return nil
}

type fakeQuerier struct{ value int64 }

func (q fakeQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return fakeRow{q.value} }

func TestRegisterEntityCountObservesQueryResult(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	previous := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(previous) })

	if err := RegisterEntityCount("svc", "widget", fakeQuerier{42}, "SELECT 42"); err != nil {
		t.Fatal(err)
	}
	var data metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == "democomp.svc.widget.count" {
				if got := m.Data.(metricdata.Gauge[int64]).DataPoints[0].Value; got != 42 {
					t.Fatalf("count = %d, want 42", got)
				}
				return
			}
		}
	}
	t.Fatal("democomp.svc.widget.count not collected")
}
