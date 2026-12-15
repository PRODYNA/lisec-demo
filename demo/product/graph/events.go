package graph

import (
	"context"
	"demo/product/internal/telemetry"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/google/uuid"
)

func encodeProductEvent(operation, id string) ([]byte, error) {
	e := event.New()
	e.SetID(uuid.NewString())
	e.SetSource("urn:democomp:product")
	e.SetType("com.democomp.product." + operation + ".v1")
	e.SetSubject("product/" + id)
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
	telemetry.CountEntity(ctx, "product", "product", eventType)
	payload, err := encodeProductEvent(eventType, id)
	if err != nil {
		return err
	}
	if err := r.Bus.Publish(ctx, r.Topic, payload); err != nil {
		return fmt.Errorf("product change committed but event publish failed: %w", err)
	}
	telemetry.CountEntity(ctx, "product", "product", "produced")
	return nil
}
