package graph

import (
	"context"
	"demo/order/internal/telemetry"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/google/uuid"
)

func encodeOrderEvent(operation, id string) ([]byte, error) {
	e := event.New()
	e.SetID(uuid.NewString())
	e.SetSource("urn:democomp:order")
	e.SetType("com.democomp.order." + operation + ".v1")
	e.SetSubject("order/" + id)
	e.SetTime(time.Now().UTC())
	if err := e.SetData("application/json", map[string]string{"id": id}); err != nil {
		return nil, err
	}
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func (r *Resolver) publish(ctx context.Context, eventType, id string) error {
	telemetry.CountEntity(ctx, "order", "order", eventType)
	payload, err := encodeOrderEvent(eventType, id)
	if err != nil {
		return err
	}
	if err := r.Bus.Publish(ctx, r.Topic, payload); err != nil {
		return fmt.Errorf("order change committed but event publish failed: %w", err)
	}
	telemetry.CountEntity(ctx, "order", "order", "produced")
	return nil
}
