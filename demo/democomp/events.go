package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cloudevents/sdk-go/v2/event"
)

type changeEvent struct {
	ID         string
	EventType  string
	EntityType string
}

func decodeChangeEvent(data []byte, source, entity string) (changeEvent, error) {
	var e event.Event
	if err := json.Unmarshal(data, &e); err != nil {
		return changeEvent{}, fmt.Errorf("decode CloudEvent: %w", err)
	}
	if err := e.Validate(); err != nil {
		return changeEvent{}, fmt.Errorf("invalid CloudEvent: %w", err)
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := e.DataAs(&body); err != nil {
		return changeEvent{}, fmt.Errorf("decode CloudEvent data: %w", err)
	}
	operation := strings.TrimSuffix(strings.TrimPrefix(e.Type(), "com.democomp."+entity+"."), ".v1")
	if e.SpecVersion() != "1.0" || e.Source() != "urn:democomp:"+source ||
		e.DataContentType() != "application/json" || e.Time().IsZero() ||
		body.ID == "" || e.Subject() != entity+"/"+body.ID ||
		e.Type() != "com.democomp."+entity+"."+operation+".v1" ||
		(operation != "created" && operation != "updated" && operation != "deleted") {
		return changeEvent{}, fmt.Errorf("CloudEvent does not match %s %s change contract", source, entity)
	}
	return changeEvent{ID: body.ID, EntityType: entity, EventType: operation}, nil
}
