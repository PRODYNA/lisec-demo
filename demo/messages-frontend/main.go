package main

import (
	"context"
	"demo/messages-frontend/internal/telemetry"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"

	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "messages-frontend"

// version is "undefined" unless set when building. Go cannot change a
// constant at link time, so it is a variable:
//
//	go build -ldflags "-X main.version=1.2.3"
var version = "undefined"

// serviceFlags are the service's settings. Each one can be given on the
// command line (--topic-name) or through the environment variable derived
// from its name (TOPIC_NAME).
func serviceFlags() []cli.Flag {
	return []cli.Flag{
		stringFlag("log-format", "Log format on stdout: json or text", "json", false),
		stringFlag("auth-enabled", "Require and forward Microsoft Entra ID tokens: true or false", "false", false),
		stringFlag("auth-tenant-id", "Microsoft Entra tenant ID (with auth-enabled)", "", false),
		stringFlag("auth-audience", "Client ID of the API app registration the tokens are issued for (with auth-enabled)", "", false),
		stringFlag("auth-scope", "Scope of the service's own token for calls without a user (default: <auth-audience>/.default)", "", false),
		stringFlag("auth-allowed-clients", "Comma-separated client IDs whose app tokens the API accepts; empty: any client of the tenant", "", false),
		stringFlag("auth-user-scope", "Scope the sign-in asks for (default: api://<auth-audience>/access_as_user)", "", false),
		stringFlag("auth-cookie-domain", "Domain of the sign-in cookie, e.g. demo.example.com for all its hosts; empty: this host", "", false),
		stringFlag("auth-client-secret", "Client secret for the sign-in, for local tests only; empty: the Workload Identity token (AZURE_FEDERATED_TOKEN_FILE)", "", false),
		stringFlag("public-url-pattern", "Public URL of every service with {service} for its name, e.g. https://{service}.demo.example.com; empty: /<service> on this host", "", false),
		stringFlag("public-root-url", "Public URL of the landing page, e.g. https://demo.example.com; empty: this host", "", false),
		stringFlag("http-port", "TCP port the HTTP server listens on", "8080", false),
		stringFlag("main-path", "URL path prefix the service is served under", "/messages", false),
		stringFlag("messages-api-url", "URL of the messages API", "http://messages:8080/messages/api", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "Message feed web frontend",
		Version: version,
		Commands: []*cli.Command{
			{
				Name:  "service",
				Usage: "start the service",
				Flags: serviceFlags(),
				// Report wrong or missing settings through the JSON log below
				// instead of printing usage text.
				OnUsageError: func(_ context.Context, _ *cli.Command, err error, _ bool) error { return err },
				Action: func(_ context.Context, cmd *cli.Command) error {
					exportFlags(cmd)
					if code := telemetry.Run(serviceName, version, run); code != 0 {
						return cli.Exit("", code)
					}
					return nil
				},
			},
			{
				Name:  "version",
				Usage: "print the version",
				Action: func(_ context.Context, cmd *cli.Command) error {
					_, err := fmt.Fprintln(cmd.Root().Writer, version)
					return err
				},
			},
		},
	}
	if err := cmd.Run(context.Background(), os.Args); err != nil {
		slog.Error("service failed", "error", err)
		os.Exit(1)
	}
}

// envName derives a flag's environment variable: topic-name -> TOPIC_NAME.
func envName(flag string) string {
	return strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}

func stringFlag(name, usage, value string, required bool) *cli.StringFlag {
	return &cli.StringFlag{
		Name:     name,
		Usage:    usage,
		Value:    value,
		Required: required,
		Sources:  cli.EnvVars(envName(name)),
	}
}

// exportFlags writes the resolved flag values (command line, then
// environment, then default) back to the environment the service reads.
func exportFlags(cmd *cli.Command) {
	for _, f := range cmd.Flags {
		sf, ok := f.(*cli.StringFlag)
		if !ok {
			continue
		}
		value := cmd.String(sf.Name)
		if value == "" {
			continue
		}
		os.Setenv(envName(sf.Name), value)
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func run() error {
	path := strings.TrimRight(env("MAIN_PATH", "/messages"), "/")
	port := env("HTTP_PORT", "8080")
	api := strings.TrimRight(env("MESSAGES_API_URL", "http://messages:8080/messages/api"), "/")
	events, err := url.Parse(api + "/events")
	if err != nil || events.Host == "" {
		return fmt.Errorf("invalid MESSAGES_API_URL %q", api)
	}
	slog.Info("service configuration", "http_port", port, "main_path", path, "messages_api_url", telemetry.SafeURL(api))
	return telemetry.Serve(":"+port, telemetry.SignIn(routes(path, events), path, nil), path, path, path+"/events")
}

// routes serves the page and relays the messages service's event stream. The
// messages service owns the Service Bus subscriptions and the Valkey store, so
// every frontend replica shows the same feed.
func routes(path string, events *url.URL) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			target := *events
			r.Out.URL = &target
			r.Out.Host = target.Host
		},
		// Flush every event immediately.
		FlushInterval: -1,
		Transport:     telemetry.Transport(),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			telemetry.ActivityError(r.Context())
			slog.ErrorContext(r.Context(), "relay message stream", "error", err)
			http.Error(w, "messages service unavailable", http.StatusBadGateway)
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc(telemetry.IndexPattern(path), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path && r.URL.Path != path+"/" {
			http.NotFound(w, r)
			return
		}
		telemetry.Activity(r.Context(), "View messages", "message", "list", "")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(w, struct{ Path string }{path}); err != nil {
			telemetry.ActivityError(r.Context())
			slog.ErrorContext(r.Context(), "render messages", "error", err)
		}
	})
	mux.HandleFunc("GET "+path+"/events", func(w http.ResponseWriter, r *http.Request) {
		telemetry.Activity(r.Context(), "Stream messages", "message", "subscribe", "")
		proxy.ServeHTTP(w, r)
	})
	return mux
}

var page = template.Must(template.New("messages").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(`<!doctype html>
<html lang="en" data-theme="light">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Messages | DemoComp</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@2.1.1/css/pico.min.css">
  <link rel="stylesheet" href="/assets/demo.css">
  <style>
    .message-content pre { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; font-size: .75rem; }
    .message-business { color: #713f12; background: #fef3c7; font-weight: 600; }
    .message-invalid { color: #9f1239; font-size: .8rem; }
    .message-legend { font-size: .85rem; }
  </style>
</head>
<body data-app="messages">
  <header class="site-header"><nav class="container">
    <a class="brand" href="/"><span class="brand-mark">D</span> DemoComp <span class="brand-sub">/ demo</span></a>
    <ul><li><a href="/customer">Customers</a></li><li><a href="/democomp">History</a></li><li><a href="{{.Path}}" aria-current="page">Messages</a></li></ul>
  </nav></header>
  <main class="container">
    <header class="page-heading"><span class="eyebrow">SERVICE BUS MESSAGE FEED</span><h1>Messages in motion.</h1><p>Customer, product, pricing, calculation, order and DemoComp messages received by the messages service.</p></header>
    <article class="panel">
      <div class="panel-heading"><div><h2>Customer, product, pricing, calculation and order topics</h2><p>The messages service stores the most recent messages in Valkey, shared by all replicas.</p></div><span class="tag" id="status">Connecting</span></div>
      <p class="message-legend">Full CloudEvents JSON. <span class="message-business">Highlighted</span>: business-specific type, source, subject and data. Other envelope fields, including trace context, remain visible.</p>
      <p class="empty" id="empty">No messages received yet.</p>
      <div class="table-wrap"><table id="messages" hidden><thead><tr><th>Received</th><th>Topic</th><th>Message</th></tr></thead><tbody></tbody></table></div>
    </article>
    <noscript><p>Enable JavaScript to see the live message feed.</p></noscript>
  </main>
  <footer class="container site-footer"><span>DemoComp <strong>demo</strong></span><a href="/customer">Manage customers &rarr;</a></footer>
  <script>
    const table = document.getElementById("messages");
    const body = table.querySelector("tbody");
    const empty = document.getElementById("empty");
    const status = document.getElementById("status");
    function appendJSON(parent, value, depth = 0, business = false) {
      if (business) {
        const highlight = document.createElement("span");
        highlight.className = "message-business";
        parent.appendChild(highlight);
        parent = highlight;
      }
      const text = value => parent.appendChild(document.createTextNode(value));
      if (value === null || typeof value !== "object") {
        text(JSON.stringify(value));
        return;
      }
      const array = Array.isArray(value);
      const entries = Object.entries(value);
      text(array ? "[" : "{");
      for (const [index, [key, child]] of entries.entries()) {
        text("\n" + "  ".repeat(depth + 1));
        if (!array) text(JSON.stringify(key) + ": ");
        appendJSON(parent, child, depth + 1,
          depth === 0 && ["type", "source", "subject", "data"].includes(key));
        if (index < entries.length - 1) text(",");
      }
      if (entries.length) text("\n" + "  ".repeat(depth));
      text(array ? "]" : "}");
    }
    function renderMessage(cell, content) {
      const pre = document.createElement("pre");
      let envelope;
      try {
        envelope = JSON.parse(content);
      } catch (error) {
        const warning = document.createElement("p");
        warning.className = "message-invalid";
        warning.textContent = "Invalid JSON; displaying the original message.";
        cell.appendChild(warning);
        pre.textContent = content;
        cell.appendChild(pre);
        return;
      }
      appendJSON(pre, envelope);
      cell.appendChild(pre);
    }
    function showMessage(message) {
      const row = document.createElement("tr");
      for (const [index, text] of [new Date(message.time).toLocaleString(), message.topic, message.content].entries()) {
        const cell = document.createElement("td");
        if (index === 2) {
          cell.className = "message-content";
          renderMessage(cell, text);
        } else {
          cell.textContent = text;
        }
        row.appendChild(cell);
      }
      body.prepend(row);
      table.hidden = false;
      empty.hidden = true;
    }
    const events = new EventSource({{.Path}} + "/events");
    events.onmessage = event => {
      try {
        const update = JSON.parse(event.data);
        if (update.type === "snapshot") {
          body.replaceChildren();
          table.hidden = true;
          empty.hidden = false;
          for (const message of update.messages || []) showMessage(message);
        } else if (update.type === "message") {
          showMessage(update.message);
        }
        status.textContent = !update.connected ? "Service Bus disconnected" : update.gap ? "Live; messages may have been missed" : "Live updates";
      } catch (error) {
        console.error("Invalid message update", error);
        status.textContent = "Update failed";
      }
    };
    events.onerror = () => { status.textContent = "Reconnecting"; };
  </script>
</body></html>`))))
