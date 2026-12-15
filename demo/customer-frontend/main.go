package main

import (
	"bytes"
	"context"
	"demo/customer-frontend/internal/telemetry"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "customer-frontend"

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
		stringFlag("main-path", "URL path prefix the service is served under", "/customer", false),
		stringFlag("customer-api-url", "URL of the customer GraphQL API", "http://customer:8080/customer/api/graphql", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "Customer web frontend",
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
					if code := telemetry.Run(serviceName, version, runMain); code != 0 {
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

type customer struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
}

type pageData struct {
	Path      string
	Customers []customer
	Error     string
	Editing   *customer
}

var page = template.Must(template.New("customers").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(pageHTML))))
var client = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func runMain() error {
	path := strings.TrimRight(env("MAIN_PATH", "/customer"), "/")
	api := env("CUSTOMER_API_URL", "http://customer:8080/customer/api/graphql")
	port := env("HTTP_PORT", "8080")
	slog.Info("service configuration", "http_port", port, "main_path", path, "customer_api", telemetry.SafeURL(api))
	if err := telemetry.Serve(":"+port, telemetry.SignIn(routes(api, path), path, nil), path,
		path, path+"/create", path+"/update/{id}", path+"/delete/{id}"); err != nil {
		slog.Error("customer frontend stopped", "error", err)
		return err
	}
	return nil
}

func routes(api, path string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(telemetry.IndexPattern(path), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path && r.URL.Path != path+"/" {
			http.NotFound(w, r)
			return
		}
		telemetry.Activity(r.Context(), "View customers", "customer", "list", "")
		render(r.Context(), w, api, path, nil)
	})
	mux.HandleFunc(path+"/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		telemetry.Activity(r.Context(), "Create customer", "customer", "create", "Add customer")
		err := r.ParseForm()
		if err == nil {
			err = query(r.Context(), api, `mutation($n:String!,$e:String!,$p:String!){createCustomer(name:$n,email:$e,phone:$p){id}}`,
				map[string]interface{}{"n": r.FormValue("name"), "e": r.FormValue("email"), "p": r.FormValue("phone")}, nil)
		}
		render(r.Context(), w, api, path, err)
	})
	mux.HandleFunc(path+"/delete/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, path+"/delete/")
		telemetry.Activity(r.Context(), "Delete customer", "customer", "delete", "Delete")
		err := query(r.Context(), api, `mutation($id:ID!){deleteCustomer(id:$id)}`, map[string]interface{}{"id": id}, nil)
		render(r.Context(), w, api, path, err)
	})
	mux.HandleFunc(path+"/update/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		editing := &customer{ID: strings.TrimPrefix(r.URL.Path, path+"/update/")}
		telemetry.Activity(r.Context(), "Update customer", "customer", "update", "Save changes")
		err := r.ParseForm()
		if err == nil {
			editing.Name, editing.Email, editing.Phone = r.FormValue("name"), r.FormValue("email"), r.FormValue("phone")
			if editing.ID == "" || strings.TrimSpace(editing.Name) == "" || strings.TrimSpace(editing.Email) == "" || strings.TrimSpace(editing.Phone) == "" {
				err = fmt.Errorf("customer ID, name, email and phone are required")
			} else {
				var result struct {
					Customer *customer `json:"updateCustomer"`
				}
				err = query(r.Context(), api, `mutation($id:ID!,$name:String,$email:String,$phone:String){updateCustomer(id:$id,name:$name,email:$email,phone:$phone){id}}`,
					map[string]interface{}{"id": editing.ID, "name": editing.Name, "email": editing.Email, "phone": editing.Phone}, &result)
				if err == nil && result.Customer == nil {
					err = fmt.Errorf("customer %s no longer exists", editing.ID)
				}
			}
		}
		if err == nil {
			editing = nil
		}
		renderPage(r.Context(), w, api, path, err, editing)
	})
	return mux
}

func query(ctx context.Context, api, query string, variables map[string]interface{}, data interface{}) error {
	body, err := json.Marshal(map[string]interface{}{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("customer API returned %s", resp.Status)
	}
	var result struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if len(result.Errors) > 0 {
		return fmt.Errorf("customer API: %s", result.Errors[0].Message)
	}
	if data != nil {
		return json.Unmarshal(result.Data, data)
	}
	return nil
}

func render(ctx context.Context, w http.ResponseWriter, api, path string, operationErr error) {
	renderPage(ctx, w, api, path, operationErr, nil)
}

func renderPage(ctx context.Context, w http.ResponseWriter, api, path string, operationErr error, editing *customer) {
	var result struct {
		Customers []customer `json:"customers"`
	}
	err := query(ctx, api, "query { customers { id name email phone } }", nil, &result)
	data := pageData{Path: path, Customers: result.Customers, Editing: editing}
	if operationErr != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "customer operation failed", "error", operationErr)
		data.Error = "The customer operation failed. Please try again."
	}
	if err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load customers", "error", err)
		data.Error = "Customers could not be loaded. Please try again."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, data); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "render customers", "error", err)
	}
}

const pageHTML = `<!doctype html>
<html lang="en" data-theme="light">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Customers | DemoComp</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@2.1.1/css/pico.min.css">
  <link rel="stylesheet" href="/assets/demo.css">
  <script src="https://unpkg.com/htmx.org@2.0.4"></script>
</head>
<body data-app="customer">
  <header class="site-header"><nav class="container">
    <a class="brand" href="/"><span class="brand-mark">D</span> DemoComp <span class="brand-sub">/ demo</span></a>
    <ul><li><a href="{{.Path}}" aria-current="page">Customers</a></li><li><a href="/democomp">History</a></li></ul>
  </nav></header>
  <main class="container">
    <header class="page-heading"><span class="eyebrow">CUSTOMER SERVICE</span><h1>People behind the data.</h1><p>Manage your customer records and watch their changes flow into DemoComp.</p></header>
    {{if .Error}}<article class="panel" role="alert">{{.Error}}</article>{{end}}
    <article class="panel">
      <div class="panel-heading"><div><h2>Add a customer</h2><p>New records are published to the data hub.</p></div></div>
      <form class="form-grid" hx-post="{{.Path}}/create" hx-target="body" hx-swap="outerHTML">
        <label>Name<input name="name" placeholder="Jane Smith" required></label>
        <label>Email<input name="email" placeholder="jane@example.com" required></label>
        <label>Phone<input name="phone" placeholder="+1 555 0100" required></label>
        <button type="submit">Add customer &rarr;</button>
      </form>
    </article>
    <article class="panel">
      <div class="panel-heading"><div><h2>Customer directory</h2><p>Your current records at a glance.</p></div><span class="tag">{{len .Customers}} customers</span></div>
      {{if .Customers}}<div class="table-wrap"><table><thead><tr><th>Name</th><th>Email</th><th>Phone</th><th>Customer ID</th><th><span class="visually-hidden">Actions</span></th></tr></thead><tbody>
      {{range .Customers}}<tr><td><strong>{{.Name}}</strong></td><td>{{.Email}}</td><td>{{.Phone}}</td><td class="identifier">{{.ID}}</td><td>
        <details class="customer-edit" {{if and $.Editing (eq $.Editing.ID .ID)}}open{{end}}>
          <summary role="button" class="outline secondary">Edit</summary>
          <form class="edit-form" method="post" action="{{$.Path}}/update/{{.ID}}" hx-post="{{$.Path}}/update/{{.ID}}" hx-target="body" hx-swap="outerHTML">
            {{if and $.Editing (eq $.Editing.ID .ID)}}
            <label>Name<input name="name" value="{{$.Editing.Name}}" required></label>
            <label>Email<input name="email" value="{{$.Editing.Email}}" required></label>
            <label>Phone<input name="phone" value="{{$.Editing.Phone}}" required></label>
            {{else}}
            <label>Name<input name="name" value="{{.Name}}" required></label>
            <label>Email<input name="email" value="{{.Email}}" required></label>
            <label>Phone<input name="phone" value="{{.Phone}}" required></label>
            {{end}}
            <button type="submit">Save changes</button>
          </form>
        </details>
        <button class="outline secondary delete-button" hx-post="{{$.Path}}/delete/{{.ID}}" hx-target="body" hx-swap="outerHTML">Delete</button>
      </td></tr>{{end}}
      </tbody></table></div>{{else if not .Error}}<p class="empty">No customers yet. Add your first customer above.</p>{{end}}
    </article>
    <details class="panel diagram-panel" aria-labelledby="customer-architecture-title">
      <summary><div class="panel-heading"><div><h2 id="customer-architecture-title">Customer service architecture</h2><p>How customer records are stored and changes are published.</p></div></div></summary>
      <div class="diagram-scroll">
        <svg viewBox="0 0 1000 480" role="img" aria-labelledby="customer-diagram-title customer-diagram-description" xmlns="http://www.w3.org/2000/svg">
          <title id="customer-diagram-title">Customer service architecture</title>
          <desc id="customer-diagram-description">The customer frontend queries and changes records through the customer backend's GraphQL API. The backend stores customer records in PostgreSQL and publishes customer change messages to the customer Service Bus topic.</desc>
          <defs><marker id="customer-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#806b35"/></marker></defs>
          <g font-family="system-ui, sans-serif" fill="#20283e">
            <g stroke="#806b35" stroke-width="2" fill="none" marker-end="url(#customer-arrow)">
              <path d="M 205 203 H 270"/>
              <path d="M 485 185 H 545 V 120 H 620"/>
              <path d="M 485 221 H 545 V 362 H 620"/>
            </g>
            <g font-size="15" fill="#806b35"><text x="211" y="191">GraphQL</text><text x="515" y="108">SQL</text><text x="512" y="345">Publish</text></g>
            <rect x="20" y="155" width="185" height="96" rx="12" fill="#fff8df" stroke="#d4b86e" stroke-width="2"/>
            <text x="112" y="193" font-size="19" font-weight="700" text-anchor="middle">Customer frontend</text>
            <text x="112" y="221" font-size="15" text-anchor="middle">Customer UI</text>
            <rect x="270" y="155" width="215" height="96" rx="12" fill="#fff8df" stroke="#d4b86e" stroke-width="2"/>
            <text x="377" y="193" font-size="19" font-weight="700" text-anchor="middle">Customer backend</text>
            <text x="377" y="221" font-size="15" text-anchor="middle">GraphQL API</text>
            <rect x="620" y="10" width="355" height="230" rx="12" fill="#f5f9ff" stroke="#7d9ec9" stroke-width="2"/>
            <text x="640" y="40" font-size="19" font-weight="700">PostgreSQL: customer schema</text>
            <text x="640" y="67" font-size="16" font-weight="700">customer.customer</text>
            <g font-family="ui-monospace, monospace" font-size="15"><text x="640" y="94">id          UUID PRIMARY KEY</text><text x="640" y="118">name        TEXT NOT NULL</text><text x="640" y="142">email       TEXT NOT NULL</text><text x="640" y="166">phone       TEXT NOT NULL</text><text x="640" y="190">updated_at  TIMESTAMPTZ NOT NULL</text><text x="640" y="214">deleted     BOOLEAN NOT NULL</text></g>
            <rect x="620" y="280" width="355" height="172" rx="12" fill="#f3edff" stroke="#aa8dcb" stroke-width="2"/>
            <text x="640" y="310" font-size="19" font-weight="700">Service Bus topic: customer</text>
            <g font-family="ui-monospace, monospace" font-size="11"><text x="640" y="337">CloudEvents 1.0 (excerpt)</text><text x="640" y="360">"type": "com.democomp.customer.created.v1"</text><text x="640" y="383">"source": "urn:democomp:customer"</text><text x="640" y="406">"data": {"id": "&lt;customer UUID&gt;"}</text><text x="640" y="429">"traceparent": "00-..."</text></g>
          </g>
        </svg>
      </div>
      <p>The table also has <code>created</code> and <code>updated</code> timestamps. Events use <code>created</code>, <code>updated</code> or <code>deleted</code> as their event type. The message contains the customer record ID, not the name, email or phone.</p>
    </details>
  </main>
  <footer class="container site-footer"><span>DemoComp <strong>demo</strong></span><a href="{{.Path}}/api/graphql">Customer GraphQL API &rarr;</a></footer>
</body></html>`
