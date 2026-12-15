package telemetry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHealthProbesDoNotCreateHTTPSpans(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	calls := 0
	server := httptest.NewServer(Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	})))
	defer server.Close()
	client := &http.Client{Transport: Transport()}
	request := func(path string) {
		t.Helper()
		response, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		closeErr := response.Body.Close()
		if response.StatusCode != http.StatusNoContent || readErr != nil || closeErr != nil {
			t.Fatalf("probe response status=%d read=%v close=%v", response.StatusCode, readErr, closeErr)
		}
	}
	probes := []string{"/health", "/healthz", "/ready", "/readyz", "/live", "/livez"}
	for _, path := range probes {
		request(path)
		request(path + "/")
		request(path + "?probe=1")
	}
	if calls != len(probes)*3 {
		t.Fatalf("probe handlers did not run: %d calls", calls)
	}
	if spans := recorder.Ended(); len(spans) != 0 {
		t.Fatalf("health probes generated %d client/server spans", len(spans))
	}
	for _, path := range []string{"/", "/healthcare", "/customer/history/health", "/customer/api/graphql?health=1"} {
		before := len(recorder.Ended())
		request(path)
		if count := len(recorder.Ended()) - before; count != 2 {
			t.Errorf("normal request %q generated %d spans, want client and server spans", path, count)
		}
	}
}
