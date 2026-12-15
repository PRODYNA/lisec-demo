package main

import (
	"bufio"
	"context"
	"demo/messages-frontend/internal/telemetry"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPageRendersCloudEventsSafely(t *testing.T) {
	events, _ := url.Parse("http://messages:8080/messages/api/events")
	response := httptest.NewRecorder()
	routes("/messages", events).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/messages", nil))
	html := response.Body.String()
	for _, expected := range []string{"Full CloudEvents JSON", "message-business", `["type", "source", "subject", "data"]`, "document.createTextNode", "Invalid JSON; displaying the original message.", `"/messages" + "/events"`} {
		if !strings.Contains(html, expected) {
			t.Errorf("page missing %q", expected)
		}
	}
	if strings.Contains(html, "innerHTML") {
		t.Error("untrusted event content must not be interpreted as HTML")
	}
}

func TestEventsAreRelayedAsTheyArrive(t *testing.T) {
	second := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/messages/api/events" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"snapshot\"}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-second:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, "data: {\"type\":\"message\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	events, _ := url.Parse(upstream.URL + "/messages/api/events")
	server := httptest.NewServer(telemetry.Handler(routes("/custom", events)))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/custom/events", nil)
	stream, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("unexpected content type %q", stream.Header.Get("Content-Type"))
	}
	scanner := bufio.NewScanner(stream.Body)
	if !scanner.Scan() || scanner.Text() != `data: {"type":"snapshot"}` {
		t.Fatalf("snapshot not relayed before the stream ended: %q", scanner.Text())
	}
	close(second)
	scanner.Scan()
	if !scanner.Scan() || scanner.Text() != `data: {"type":"message"}` {
		t.Fatalf("live event not relayed: %q", scanner.Text())
	}
}

func TestUnavailableMessagesServiceReturnsBadGateway(t *testing.T) {
	events, _ := url.Parse("http://127.0.0.1:1/messages/api/events")
	response := httptest.NewRecorder()
	routes("/messages", events).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/messages/events", nil))
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", response.Code)
	}
}
