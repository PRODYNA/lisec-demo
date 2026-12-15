package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// ConsoleHandler writes the log to stdout in the format LOG_FORMAT names:
// "json" (the default) or "text". For any other value it returns the JSON
// handler together with an error.
func ConsoleHandler() (slog.Handler, error) {
	switch format := strings.ToLower(strings.TrimSpace(os.Getenv("LOG_FORMAT"))); format {
	case "", "json":
		return slog.NewJSONHandler(os.Stdout, nil), nil
	case "text":
		return slog.NewTextHandler(os.Stdout, nil), nil
	default:
		return slog.NewJSONHandler(os.Stdout, nil), fmt.Errorf("LOG_FORMAT must be json or text, not %q", format)
	}
}

func Start(ctx context.Context, name, version string) (func(context.Context) error, error) {
	console, err := ConsoleHandler()
	if err != nil {
		return nil, err
	}
	res, err := resource.New(ctx, resource.WithFromEnv(), resource.WithTelemetrySDK(),
		resource.WithAttributes(attribute.String("service.name", name), attribute.String("service.version", version)))
	if err != nil {
		return nil, err
	}
	var shutdowns []func(context.Context) error
	shutdown := func(ctx context.Context) error {
		var errs []error
		for i := len(shutdowns) - 1; i >= 0; i-- {
			errs = append(errs, shutdowns[i](ctx))
		}
		return errors.Join(errs...)
	}
	fail := func(err error) (func(context.Context) error, error) {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return nil, errors.Join(err, shutdown(closeCtx))
	}
	traceExporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return fail(fmt.Errorf("create trace exporter: %w", err))
	}
	traces := sdktrace.NewTracerProvider(sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
		sdktrace.WithBatcher(traceExporter))
	shutdowns = append(shutdowns, traces.Shutdown)
	metricExporter, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return fail(fmt.Errorf("create metric exporter: %w", err))
	}
	metrics := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter)))
	shutdowns = append(shutdowns, metrics.Shutdown)
	logExporter, err := otlploghttp.New(ctx)
	if err != nil {
		return fail(fmt.Errorf("create log exporter: %w", err))
	}
	logs := sdklog.NewLoggerProvider(sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter)))
	shutdowns = append(shutdowns, logs.Shutdown)
	otel.SetTracerProvider(traces)
	otel.SetMeterProvider(metrics)
	if err := runtime.Start(runtime.WithMeterProvider(metrics)); err != nil {
		return fail(fmt.Errorf("start runtime metrics: %w", err))
	}
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	slog.SetDefault(slog.New(logHandler{
		console: console,
		otlp:    otelslog.NewHandler(name, otelslog.WithLoggerProvider(logs)),
	}))
	return shutdown, nil
}

func Run(name, version string, run func() error) int {
	shutdown, err := Start(context.Background(), name, version)
	if err != nil {
		slog.Error("initialize telemetry", "error", err)
		return 1
	}
	code := 0
	// Check the settings before any startup work, so that a misconfigured
	// service stops at once.
	if err := CheckAuthSettings(); err != nil {
		slog.Error("service stopped", "error", err)
		code = 1
	} else if err := run(); err != nil {
		slog.Error("service stopped", "error", err)
		code = 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		slog.Error("flush telemetry", "error", err)
		code = 1
	}
	return code
}

// SafeURL reports an endpoint without credentials, paths, or query parameters.
func SafeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "[redacted]"
	}
	return u.Scheme + "://" + u.Host
}

type logHandler struct {
	console slog.Handler
	otlp    slog.Handler
}

func (h logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.console.Enabled(ctx, level) || h.otlp.Enabled(ctx, level)
}

func (h logHandler) Handle(ctx context.Context, record slog.Record) error {
	sc := trace.SpanContextFromContext(ctx)
	if sc.IsValid() {
		record.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	var errs []error
	if h.console.Enabled(ctx, record.Level) {
		errs = append(errs, h.console.Handle(ctx, record.Clone()))
	}
	if h.otlp.Enabled(ctx, record.Level) {
		errs = append(errs, h.otlp.Handle(ctx, record))
	}
	return errors.Join(errs...)
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{console: h.console.WithAttrs(attrs), otlp: h.otlp.WithAttrs(attrs)}
}

func (h logHandler) WithGroup(name string) slog.Handler {
	return logHandler{console: h.console.WithGroup(name), otlp: h.otlp.WithGroup(name)}
}

// Transport traces outgoing calls and, with AUTH_ENABLED, adds the caller's
// or the service's own Microsoft Entra token (authTransport).
func Transport() http.RoundTripper {
	return authTransport{next: otelhttp.NewTransport(http.DefaultTransport, otelhttp.WithFilter(traceRequest))}
}

func traceRequest(r *http.Request) bool {
	if r.URL.Path == "/observability" || strings.HasPrefix(r.URL.Path, "/observability/") {
		return false
	}
	switch r.URL.Path {
	case "/health", "/health/", "/healthz", "/healthz/", "/ready", "/ready/", "/readyz", "/readyz/", "/live", "/live/", "/livez", "/livez/":
		return false
	default:
		return true
	}
}

type activityNameKey struct{}

func Handler(next http.Handler) http.Handler {
	instrumented := otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otel.GetTextMapPropagator().Inject(r.Context(), propagation.HeaderCarrier(w.Header()))
		r = carryToken(r)
		start := time.Now()
		defer func() {
			slog.InfoContext(r.Context(), "HTTP request completed", "method", r.Method,
				"path", r.URL.Path, "duration", time.Since(start))
		}()
		next.ServeHTTP(w, r)
	}), "HTTP", otelhttp.WithFilter(traceRequest), otelhttp.WithMessageEvents(otelhttp.ReadEvents, otelhttp.WriteEvents),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if name, ok := r.Context().Value(activityNameKey{}).(*string); ok && *name != "" {
				return *name
			}
			if r.Pattern != "" {
				return r.Method + " " + r.Pattern
			}
			return r.Method
		}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := ""
		instrumented.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), activityNameKey{}, &name)))
	})
}

// Serve listens on addr and logs the bound address, port, base path and
// endpoint paths once the listener is ready.
var (
	shutdownMu    sync.Mutex
	shutdownHooks []func()
)

// OnShutdown registers f to run when Serve receives the shutdown signal,
// while the HTTP server finishes its requests: e.g. stop taking Service Bus
// messages and finish the ones being handled. Serve waits for every hook.
func OnShutdown(f func()) {
	shutdownMu.Lock()
	defer shutdownMu.Unlock()
	shutdownHooks = append(shutdownHooks, f)
}

func runShutdownHooks() <-chan struct{} {
	shutdownMu.Lock()
	hooks := append([]func(){}, shutdownHooks...)
	shutdownMu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for _, hook := range hooks {
			wg.Add(1)
			go func() { defer wg.Done(); hook() }()
		}
		wg.Wait()
	}()
	return done
}

// shutdownTimeout bounds the graceful shutdown: requests and message handlers
// in flight get this long, inside the container's 25 s stop grace period
// (after its 5 s preStop pause, during which it still serves).
const shutdownTimeout = 15 * time.Second

func Serve(addr string, handler http.Handler, basePath string, endpoints ...string) error {
	if handler == nil {
		handler = http.DefaultServeMux
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	server := &http.Server{Addr: addr, Handler: Handler(handler), ReadHeaderTimeout: 5 * time.Second}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	port := ""
	if tcp, ok := listener.Addr().(*net.TCPAddr); ok {
		port = strconv.Itoa(tcp.Port)
	}
	slog.Info("HTTP server listening", "listen_address", listener.Addr().String(), "port", port,
		"base_path", basePath, "base_url", "http://localhost:"+port+basePath, "endpoints", endpoints)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case sig := <-signals:
		slog.Info("shutdown signal received; starting graceful shutdown", "signal", sig.String())
		closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		hooksDone := runShutdownHooks()
		if err := server.Shutdown(closeCtx); err != nil {
			return errors.Join(err, server.Close())
		}
		select {
		case <-hooksDone:
		case <-closeCtx.Done():
			slog.Warn("shutdown hooks did not finish in time")
		}
		err := <-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
