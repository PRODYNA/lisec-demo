package graph

import (
	"context"
	"demo/customer/internal/telemetry"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/google/uuid"
)

func encodeCustomerEvent(operation, id string) ([]byte, error) {
	e := event.New()
	e.SetID(uuid.NewString())
	e.SetSource("urn:democomp:customer")
	e.SetType("com.democomp.customer." + operation + ".v1")
	e.SetSubject("customer/" + id)
	e.SetTime(time.Now().UTC())
	if err := e.SetData("application/json", map[string]string{"id": id}); err != nil {
		return nil, err
	}
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

func (r *Resolver) publish(ctx context.Context, eventType string, id string) error {
	telemetry.CountEntity(ctx, "customer", "customer", eventType)
	payload, err := encodeCustomerEvent(eventType, id)
	if err != nil {
		return err
	}
	if err := r.Bus.Publish(ctx, r.Topic, payload); err != nil {
		return fmt.Errorf("customer change committed but event publish failed: %w", err)
	}
	telemetry.CountEntity(ctx, "customer", "customer", "produced")
	return nil
}
