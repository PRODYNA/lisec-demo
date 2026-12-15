package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
)

func TestProjectionCloudEventIdentitySurvivesRetry(t *testing.T) {
	created := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	change := projectionEvent{ID: "entity-123", EntityType: "customer", EventType: "updated"}
	first, err := encodeProjectionEvent(change, "outbox-123", created)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := encodeProjectionEvent(change, "outbox-123", created)
	if err != nil || !bytes.Equal(first, retry) {
		t.Fatalf("retry changed CloudEvent identity or data: %s %s %v", first, retry, err)
	}
	var e event.Event
	if err := json.Unmarshal(first, &e); err != nil || e.ID() != "outbox-123" || !e.Time().Equal(created) {
		t.Fatalf("unexpected outbox identity: %s %v", first, err)
	}
	got, err := decodeChangeEvent(first, "democomp", "customer")
	if err != nil || got != change {
		t.Fatalf("unexpected change: %+v %v", got, err)
	}
}
