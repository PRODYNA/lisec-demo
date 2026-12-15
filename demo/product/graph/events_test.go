package graph

import (
	"encoding/json"
	"testing"

	"github.com/cloudevents/sdk-go/v2/event"
)

func TestProductCloudEvents(t *testing.T) {
	ids := map[string]bool{}
	for _, operation := range []string{"created", "updated", "deleted"} {
		data, err := encodeProductEvent(operation, "123")
		if err != nil {
			t.Fatal(err)
		}
		var e event.Event
		if err := json.Unmarshal(data, &e); err != nil {
			t.Fatal(err)
		}
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
		if e.SpecVersion() != "1.0" || e.ID() == "" || ids[e.ID()] ||
			e.Source() != "urn:democomp:product" || e.Type() != "com.democomp.product."+operation+".v1" ||
			e.Subject() != "product/123" || e.Time().IsZero() || string(e.Data()) != `{"id":"123"}` {
			t.Fatalf("invalid CloudEvent: %s", data)
		}
		ids[e.ID()] = true
	}
}
