package telemetry

import (
	"bytes"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSafeURL(t *testing.T) {
	for _, tc := range []struct {
		input, want string
	}{
		{"postgres://user:example@db:5432/name?password=example", "postgres://db:5432"},
		{"https://api.example.com/private/token?secret=value", "https://api.example.com"},
		{"not a URL password=example", "[redacted]"},
	} {
		if got := SafeURL(tc.input); got != tc.want {
			t.Errorf("SafeURL result = %q, want %q", got, tc.want)
		}
	}
}

func TestAccessLogIncludesUntracedRequests(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	handler := Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, path := range []string{"/health?secret=value", "/observability?secret=value", "/customer?secret=value"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	for _, path := range []string{"/health", "/observability", "/customer"} {
		if !strings.Contains(logs.String(), `"path":"`+path+`"`) {
			t.Errorf("missing access log for %s", path)
		}
	}
	if strings.Contains(logs.String(), "secret") {
		t.Error("access logs exposed query string")
	}
}

func TestGracefulShutdownSignal(t *testing.T) {
	if addr := os.Getenv("TEST_SHUTDOWN_ADDR"); addr != "" {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
		// Work that must finish on shutdown, like a message being handled.
		OnShutdown(func() {
			time.Sleep(300 * time.Millisecond)
			slog.Info("shutdown hook finished")
		})
		if err := Serve(addr, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}), "/test", "/test"); err != nil {
			t.Fatal(err)
		}
		return
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestGracefulShutdownSignal$")
	cmd.Env = append(os.Environ(), "TEST_SHUTDOWN_ADDR="+addr)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	client := &http.Client{Timeout: 200 * time.Millisecond}
	ready := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		response, err := client.Get("http://" + addr)
		if err == nil {
			response.Body.Close()
			ready = true
			break
		}
	}
	if !ready {
		t.Fatal("server did not start")
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("server shutdown: %v; output: %s", err, output.String())
	}
	for _, part := range []string{`"msg":"HTTP server listening"`, `"base_path":"/test"`, `"endpoints":["/test"]`, `"port":"`} {
		if !strings.Contains(output.String(), part) {
			t.Errorf("listening log missing %s: %s", part, output.String())
		}
	}
	if !strings.Contains(output.String(), `"msg":"shutdown hook finished"`) {
		t.Errorf("Serve returned before its shutdown hook finished: %s", output.String())
	}
	if !strings.Contains(output.String(), `"msg":"shutdown signal received; starting graceful shutdown"`) ||
		!strings.Contains(output.String(), `"signal":"terminated"`) {
		t.Errorf("missing shutdown signal log: %s", output.String())
	}
}
