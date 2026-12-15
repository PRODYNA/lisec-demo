package graph

import (
	"encoding/json"
	"testing"

	"github.com/cloudevents/sdk-go/v2/event"
)

func TestCustomerEventShape(t *testing.T) {
	data, err := encodeCustomerEvent("deleted", "123")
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
	if e.SpecVersion() != "1.0" || e.ID() == "" || e.Source() != "urn:democomp:customer" ||
		e.Type() != "com.democomp.customer.deleted.v1" || e.Subject() != "customer/123" ||
		e.Time().IsZero() || string(e.Data()) != `{"id":"123"}` {
		t.Fatalf("unexpected event: %s", data)
	}
}
