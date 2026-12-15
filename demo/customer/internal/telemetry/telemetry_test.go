package telemetry

import (
	"context"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	logspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracespb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestOTLPExportsHTTPTraceMetricsAndLogs(t *testing.T) {
	var mu sync.Mutex
	var traces tracespb.ExportTraceServiceRequest
	var metrics metricspb.ExportMetricsServiceRequest
	var logs logspb.ExportLogsServiceRequest
	exporter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/traces":
			var batch tracespb.ExportTraceServiceRequest
			err = proto.Unmarshal(body, &batch)
			traces.ResourceSpans = append(traces.ResourceSpans, batch.ResourceSpans...)
		case "/v1/metrics":
			var batch metricspb.ExportMetricsServiceRequest
			err = proto.Unmarshal(body, &batch)
			metrics.ResourceMetrics = append(metrics.ResourceMetrics, batch.ResourceMetrics...)
		case "/v1/logs":
			var batch logspb.ExportLogsServiceRequest
			err = proto.Unmarshal(body, &batch)
			logs.ResourceLogs = append(logs.ResourceLogs, batch.ResourceLogs...)
		default:
			t.Errorf("unexpected OTLP path %s", r.URL.Path)
		}
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer exporter.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", exporter.URL)
	oldTraces, oldMetrics, oldPropagator, oldLogger := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator(), slog.Default()
	t.Cleanup(func() {
		otel.SetTracerProvider(oldTraces)
		otel.SetMeterProvider(oldMetrics)
		otel.SetTextMapPropagator(oldPropagator)
		slog.SetDefault(oldLogger)
	})
	shutdown, err := Start(context.Background(), "telemetry-test", "test")
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			if err := shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		}
	})
	server := httptest.NewServer(Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "correlated application log")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("response"))
	})))
	defer server.Close()
	traceID, err := trace.TraceIDFromHex("1234567890abcdef1234567890abcdef")
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("1234567890abcdef")
	if err != nil {
		t.Fatal(err)
	}
	parent := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled, Remote: true})
	ctx := trace.ContextWithRemoteSpanContext(context.Background(), parent)
	ctx, requestSpan := otel.Tracer("test").Start(ctx, "request")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: Transport()}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil || response.StatusCode != http.StatusCreated {
		t.Fatalf("response: status=%d read=%v close=%v", response.StatusCode, readErr, closeErr)
	}
	if response.Header.Get("traceparent") == "" {
		t.Error("response missing trace context")
	}
	requestSpan.End()
	closed = true
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	spanCount, correlatedLogs := 0, 0
	for _, resource := range traces.ResourceSpans {
		for _, scope := range resource.ScopeSpans {
			for _, span := range scope.Spans {
				spanCount++
				if hex.EncodeToString(span.TraceId) != traceID.String() {
					t.Errorf("HTTP propagation broke: %x", span.TraceId)
				}
			}
		}
	}
	for _, resource := range logs.ResourceLogs {
		for _, scope := range resource.ScopeLogs {
			for _, record := range scope.LogRecords {
				if hex.EncodeToString(record.TraceId) == traceID.String() {
					correlatedLogs++
				}
			}
		}
	}
	if spanCount != 3 || correlatedLogs < 2 || len(metrics.ResourceMetrics) == 0 {
		t.Fatalf("missing signals: spans=%d correlated logs=%d metric resources=%d", spanCount, correlatedLogs, len(metrics.ResourceMetrics))
	}
}
