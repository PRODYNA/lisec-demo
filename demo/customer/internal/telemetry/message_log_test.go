package telemetry

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

func TestMessageLogsIncludePayload(t *testing.T) {
	logs := captureLogs(t)
	publisher := &testPublisher{}
	if err := Publish(context.Background(), publisher, "customer", []byte(testCloudEvent)); err != nil {
		t.Fatal(err)
	}
	_, end := Consume(&Delivery{Topic: "customer", Data: publisher.msg.Body})
	end()
	for _, part := range []string{`"msg":"message sent"`, `"msg":"message received"`, `"event_type":"com.democomp.customer.created.v1"`,
		`"event_subject":"customer/123"`, `"payload":"{`} {
		if !strings.Contains(logs.String(), part) {
			t.Errorf("message log missing %s: %s", part, logs.String())
		}
	}
}
