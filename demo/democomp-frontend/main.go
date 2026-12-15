package main

import (
	"bytes"
	"context"
	"demo/democomp-frontend/internal/telemetry"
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
const serviceName = "democomp-frontend"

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
		stringFlag("main-path", "URL path prefix the service is served under", "/democomp", false),
		stringFlag("democomp-api-url", "URL of the democomp GraphQL API", "http://democomp:8080/democomp/api/graphql", false),
		stringFlag("customer-api-url", "URL of the customer GraphQL API", "http://customer:8080/customer/api/graphql", false),
		stringFlag("order-api-url", "URL of the order GraphQL API", "http://order:8080/order/api/graphql", false),
		stringFlag("product-api-url", "URL of the product GraphQL API", "http://product:8080/product/api/graphql", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "DemoComp web frontend",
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

type history struct {
	Email     string `json:"email"`
	Operation string `json:"operation"`
	Origin    string `json:"origin"`
	Timestamp string `json:"timestamp"`
}

type customer struct {
	ID              string   `json:"id"`
	OriginIDs       []string `json:"originIds"`
	Email           string   `json:"email"`
	Deleted         bool     `json:"deleted"`
	Orders          []order
	SourceCustomers []sourceCustomer
}

type order struct {
	OriginID        string   `json:"originId"`
	Product         *product `json:"product"`
	ProductOriginID string   `json:"productOriginId"`
	Deleted         bool     `json:"deleted"`
	Amount          *int
	ProductName     string
}

type pageData struct {
	Path                string
	Customers           customerList
	Products            []product
	Error               string
	SourceError         string
	CustomerSourceError string
}

type product struct {
	ID           string `json:"id"`
	OriginID     string `json:"originId"`
	ProductID    string `json:"productId"`
	Deleted      bool   `json:"deleted"`
	PriceDefined bool   `json:"priceDefined"`
}

type customerList struct {
	Path      string
	Customers []customer
}

var page = template.Must(template.New("history").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(pageHTML))))
var historyPage = template.Must(template.New("customer-history").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(historyHTML))))
var client = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func runMain() error {
	path := strings.TrimRight(env("MAIN_PATH", "/democomp"), "/")
	api := env("DEMOCOMP_API_URL", "http://democomp:8080/democomp/api/graphql")
	customerAPI := env("CUSTOMER_API_URL", "http://customer:8080/customer/api/graphql")
	orderAPI := env("ORDER_API_URL", "http://order:8080/order/api/graphql")
	productAPI := env("PRODUCT_API_URL", "http://product:8080/product/api/graphql")
	port := env("HTTP_PORT", "8080")
	slog.Info("service configuration", "http_port", port, "main_path", path,
		"democomp_api", telemetry.SafeURL(api), "customer_api", telemetry.SafeURL(customerAPI),
		"order_api", telemetry.SafeURL(orderAPI), "product_api", telemetry.SafeURL(productAPI))
	if err := telemetry.Serve(":"+port, telemetry.SignIn(routes(api, customerAPI, orderAPI, productAPI, path), path, nil), path,
		path, path+"/history/{id}"); err != nil {
		slog.Error("democomp frontend stopped", "error", err)
		return err
	}
	return nil
}

func routes(api, customerAPI, orderAPI, productAPI, path string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(telemetry.IndexPattern(path), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path && r.URL.Path != path+"/" {
			http.NotFound(w, r)
			return
		}
		telemetry.Activity(r.Context(), "View data hub", "projection", "list", "")
		render(r.Context(), w, api, customerAPI, orderAPI, productAPI, path)
	})
	mux.HandleFunc(path+"/history/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, path+"/history/")
		if r.Method != http.MethodGet || id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		telemetry.Activity(r.Context(), "View customer history", "customer", "history", "View history")
		renderHistory(r.Context(), w, api, id)
	})
	return mux
}

func query(ctx context.Context, api, query string, variables map[string]string, data interface{}) error {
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
		return fmt.Errorf("GraphQL API returned %s", resp.Status)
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
		return fmt.Errorf("GraphQL API: %s", result.Errors[0].Message)
	}
	if len(result.Data) == 0 || string(result.Data) == "null" {
		return fmt.Errorf("GraphQL API returned no data")
	}
	return json.Unmarshal(result.Data, data)
}

func render(ctx context.Context, w http.ResponseWriter, api, customerAPI, orderAPI, productAPI, path string) {
	var result struct {
		Customers []customer `json:"currentCustomers"`
		Products  []product  `json:"products"`
	}
	err := query(ctx, api, `query { currentCustomers { id originIds email deleted orders { originId productOriginId deleted product { originId } } } products { id originId productId deleted priceDefined } }`, nil, &result)
	data := pageData{Path: path}
	if err == nil {
		if sourceErr := enrichCustomers(ctx, customerAPI, result.Customers); sourceErr != nil {
			telemetry.ActivityError(ctx)
			slog.ErrorContext(ctx, "load source customer details", "error", sourceErr)
			data.CustomerSourceError = "Some customer details could not be loaded from the customer service."
		}
		var orders []order
		for _, customer := range result.Customers {
			orders = append(orders, customer.Orders...)
		}
		if sourceErr := enrichOrders(ctx, orderAPI, productAPI, orders); sourceErr != nil {
			telemetry.ActivityError(ctx)
			slog.ErrorContext(ctx, "load order details", "error", sourceErr)
			data.SourceError = "Some order details could not be loaded from their source services."
		}
		index := 0
		for i := range result.Customers {
			for j := range result.Customers[i].Orders {
				result.Customers[i].Orders[j] = orders[index]
				index++
			}
		}
	}
	data.Customers = customerList{Path: path, Customers: result.Customers}
	data.Products = result.Products
	if err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load customers", "error", err)
		data.Error = "Customers, orders and products could not be loaded. Please try again."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, data); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "render history", "error", err)
	}
}

func renderHistory(ctx context.Context, w http.ResponseWriter, api, id string) {
	var result struct {
		History []history `json:"customerHistory"`
	}
	err := query(ctx, api, `query($id: ID!) { customerHistory(customerId:$id) { email operation origin timestamp } }`, map[string]string{"id": id}, &result)
	data := struct {
		History []history
		Error   string
	}{History: result.History}
	if err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load customer history", "customer_id", id, "error", err)
		data.Error = "History could not be loaded. Please try again."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := historyPage.Execute(w, data); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "render customer history", "error", err)
	}
}

const historyHTML = `{{if .Error}}<p role="alert">{{.Error}}</p>{{else if .History}}<div class="table-wrap"><table><thead><tr><th>Change</th><th>Email</th><th>Origin</th><th>Timestamp</th></tr></thead><tbody>
{{range .History}}<tr><td><span class="tag">{{.Operation}}</span></td><td>{{.Email}}</td><td>{{.Origin}}</td><td>{{.Timestamp}}</td></tr>{{end}}
</tbody></table></div>{{else}}<p>No history found.</p>{{end}}`

const pageHTML = `<!doctype html>
<html lang="en" data-theme="light">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>History | DemoComp</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@2.1.1/css/pico.min.css">
  <link rel="stylesheet" href="/assets/demo.css">
  <script src="https://unpkg.com/htmx.org@2.0.4"></script>
</head>
<body data-app="democomp">
  <header class="site-header"><nav class="container">
    <a class="brand" href="/"><span class="brand-mark">D</span> DemoComp <span class="brand-sub">/ demo</span></a>
    <ul><li><a href="/customer">Customers</a></li><li><a href="{{.Path}}" aria-current="page">History</a></li></ul>
  </nav></header>
  <main class="container">
    <header class="page-heading"><span class="eyebrow">DEMOCOMP DATA HUB</span><h1>Data, in context.</h1><p>Explore customers, their orders and product identifiers.</p></header>
    <button type="button" class="secondary" id="seed-demo">Seed demo data</button>
    <p id="seed-status" role="status"></p>
    <div id="history-panel">
      {{if .SourceError}}<article class="panel" role="alert">{{.SourceError}}</article>{{end}}
      {{if .CustomerSourceError}}<article class="panel" role="alert">{{.CustomerSourceError}}</article>{{end}}
      <article class="panel">
        <div class="panel-heading"><div><h2>Customers</h2><p>Active and deleted records with their history and orders.</p></div><span class="tag"><span class="status-dot"></span><span id="status">Connecting</span></span></div>
        {{if .Error}}<p role="alert">{{.Error}}</p>{{else if .Customers.Customers}}{{template "customers" .Customers}}{{else}}<p class="empty">No customers recorded.</p>{{end}}
      </article>
      <article class="panel">
        <div class="panel-heading"><div><h2>Products</h2><p>Active and deleted product identifiers recorded by DemoComp.</p></div></div>
        {{if .Error}}<p role="alert">{{.Error}}</p>{{else if .Products}}{{template "products" .Products}}{{else}}<p class="empty">No products recorded.</p>{{end}}
      </article>
    </div>
    <details class="panel diagram-panel" aria-labelledby="democomp-architecture-title">
      <summary><div class="panel-heading"><div><h2 id="democomp-architecture-title">DemoComp service architecture</h2><p>How source events and GraphQL lookups build and display the DemoComp projection.</p></div></div></summary>
      <div class="diagram-scroll">
        <svg viewBox="0 0 1240 1100" role="img" aria-labelledby="democomp-diagram-title democomp-diagram-description" xmlns="http://www.w3.org/2000/svg">
          <title id="democomp-diagram-title">DemoComp service architecture</title>
          <desc id="democomp-diagram-description">The DemoComp frontend queries the DemoComp backend and the customer, product and order services over GraphQL. Only the backend queries pricing, storing the price source ID, product number and defined status, never the price value. The backend consumes customer, product, pricing and order Service Bus messages, fetches source records over GraphQL, stores its projection and event outbox in PostgreSQL, and publishes DemoComp entity messages. Pricing changes update Product.priceDefined and notify productChanged subscribers. The browser receives GraphQL subscriptions through the DemoComp backend.</desc>
          <defs><marker id="democomp-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#46617f"/></marker></defs>
          <g font-family="system-ui, sans-serif" fill="#20283e">
            <g stroke="#46617f" stroke-width="2" fill="none" marker-end="url(#democomp-arrow)">
              <path d="M 205 148 H 300"/>
              <path d="M 112 104 V 48 H 590 V 104"/>
              <path d="M 485 148 H 590"/>
              <path d="M 392 198 V 430 H 685"/>
              <path d="M 685 880 H 560 V 180 H 485"/>
              <path d="M 300 180 H 245 V 1020 H 685"/>
            </g>
            <g font-size="15" fill="#46617f"><text x="211" y="136">GraphQL</text><text x="211" y="175" font-size="12">subscriptions</text><text x="270" y="39">Frontend: GraphQL source details</text><text x="494" y="136">GraphQL</text><text x="403" y="418">SQL</text><text x="570" y="865">Consume</text><text x="260" y="1010">Publish DemoComp events</text></g>
            <rect x="20" y="104" width="185" height="88" rx="12" fill="#eaf3ff" stroke="#7d9ec9" stroke-width="2"/>
            <text x="112" y="138" font-size="19" font-weight="700" text-anchor="middle">DemoComp frontend</text>
            <text x="112" y="165" font-size="15" text-anchor="middle">Customer overview</text>
            <rect x="300" y="104" width="185" height="94" rx="12" fill="#eaf3ff" stroke="#7d9ec9" stroke-width="2"/>
            <text x="392" y="138" font-size="19" font-weight="700" text-anchor="middle">DemoComp backend</text>
            <text x="392" y="165" font-size="15" text-anchor="middle">GraphQL API</text>
            <rect x="590" y="104" width="200" height="94" rx="12" fill="#fff8df" stroke="#d4b86e" stroke-width="2"/>
            <text x="690" y="139" font-size="18" font-weight="700" text-anchor="middle">Customer service</text><text x="690" y="166" font-size="15" text-anchor="middle">GraphQL</text>
            <rect x="805" y="104" width="195" height="94" rx="12" fill="#e8f7e9" stroke="#96c59b" stroke-width="2"/>
            <text x="902" y="139" font-size="18" font-weight="700" text-anchor="middle">Product service</text><text x="902" y="166" font-size="15" text-anchor="middle">GraphQL</text>
            <rect x="1015" y="104" width="195" height="94" rx="12" fill="#fff0ef" stroke="#c6837d" stroke-width="2"/>
            <text x="1112" y="139" font-size="18" font-weight="700" text-anchor="middle">Order service</text><text x="1112" y="166" font-size="15" text-anchor="middle">GraphQL</text>
            <g stroke="#46617f" stroke-width="2" fill="none" marker-end="url(#democomp-arrow)"><path d="M 590 48 H 902 V 104"/><path d="M 902 48 H 1112 V 104"/><path d="M 450 198 V 215 H 902 V 198"/><path d="M 470 198 V 225 H 1112 V 198"/></g>
            <path d="M 430 198 V 300 H 1015" stroke="#46617f" stroke-width="2" fill="none" marker-end="url(#democomp-arrow)"/>
            <text x="590" y="288" font-size="15" fill="#46617f">Backend: GraphQL pricing status</text>
            <rect x="1015" y="250" width="195" height="94" rx="12" fill="#fff1df" stroke="#e1c49b" stroke-width="2"/>
            <text x="1112" y="286" font-size="18" font-weight="700" text-anchor="middle">Pricing service</text>
            <text x="1112" y="313" font-size="15" text-anchor="middle">Defined status only</text>
            <rect x="685" y="390" width="525" height="390" rx="12" fill="#f5f9ff" stroke="#7d9ec9" stroke-width="2"/>
            <text x="705" y="420" font-size="19" font-weight="700">PostgreSQL: democomp schema</text>
            <g font-family="ui-monospace, monospace" font-size="13">
              <text x="705" y="450">customer: id UUID PK, email TEXT UNIQUE</text>
              <text x="705" y="477">customer_origin: origin_id UUID PK, customer_id UUID FK,</text><text x="705" y="500">  deleted BOOLEAN, stream_sequence BIGINT</text>
              <text x="705" y="527">customer_history: id BIGSERIAL PK, customer_id UUID,</text><text x="705" y="550">  origin_id UUID, email/operation/origin TEXT,</text><text x="705" y="573">  timestamp TIMESTAMPTZ</text>
              <text x="705" y="600">product: id UUID PK, source_id UUID UNIQUE, product_id TEXT,</text><text x="705" y="623">  deleted BOOLEAN, stream_sequence BIGINT</text>
              <text x="705" y="650">order: id UUID PK, origin_id UUID UNIQUE, customer_id UUID FK,</text><text x="705" y="673">  product_id UUID FK, product_origin_id TEXT,</text><text x="705" y="696">  deleted BOOLEAN, stream_sequence BIGINT</text>
              <text x="705" y="723">price: source_id UUID PK, productnumber TEXT UNIQUE,</text><text x="705" y="746">  defined BOOLEAN DEFAULT FALSE, stream_sequence BIGINT</text>
              <text x="705" y="769">event_outbox: sequence BIGSERIAL PK (details below)</text>
            </g>
            <rect x="685" y="815" width="525" height="240" rx="12" fill="#f3edff" stroke="#aa8dcb" stroke-width="2"/>
            <text x="705" y="845" font-size="18" font-weight="700">ASB topics: customer, product, pricing, order, democomp</text>
            <g font-family="ui-monospace, monospace" font-size="13"><text x="705" y="875">CloudEvents 1.0 (DemoComp output excerpt)</text><text x="705" y="900">"type": "com.democomp.product.updated.v1"</text><text x="705" y="925">"source": "urn:democomp:democomp"</text><text x="705" y="950">"data": {"id": "&lt;record UUID&gt;"}</text><text x="705" y="975">"traceparent": "00-..."</text></g>
            <text x="705" y="1005" font-size="15">Source topics use source IDs; democomp uses DemoComp IDs.</text>
            <text x="705" y="1030" font-size="15">Pricing changes publish affected product updates.</text>
          </g>
        </svg>
      </div>
      <p>All tables also have <code>created</code> and <code>updated</code> timestamps. The backend fetches current source records after consuming events and publishes DemoComp entity events from a transactional outbox. The frontend fetches source customer details, order quantities and product names directly. Product names and order quantities are not stored by DemoComp; order product links can be unresolved.</p>
      <p>The <code>price</code> projection stores only the source ID, product number, defined flag and sequence; it never stores the price value. The logical match <code>price.productnumber = product.product_id</code> exposes <code>Product.priceDefined</code> (false by default). Pricing updates trigger <code>productChanged</code> notifications. The frontend does not call the pricing API.</p>
      <p>The browser receives live GraphQL subscription notifications from the DemoComp backend. Customer history refers to its customer ID without a database foreign key. The <code>event_outbox</code> stores <code>sequence BIGSERIAL PK</code>, <code>id UUID UNIQUE</code>, <code>entity_type TEXT</code>, <code>entity_id UUID</code>, <code>event_type TEXT</code> and <code>trace_context JSONB</code> to preserve the originating trace across asynchronous publication and retries.</p>
    </details>
  </main>
  <footer class="container site-footer"><span>DemoComp <strong>demo</strong></span><a href="{{.Path}}/api/graphql">DemoComp GraphQL API &rarr;</a></footer>
  <script>
    const seedButton = document.getElementById("seed-demo");
    const seedStatus = document.getElementById("seed-status");
    seedButton.addEventListener("click", async () => {
      seedButton.disabled = true;
      seedStatus.textContent = "Seeding demo data...";
      try {
        // With one hostname per service, seed is a sibling host: "include"
        // sends the sign-in cookie there too.
        const response = await fetch("/seed/api", { method: "POST", credentials: "include" });
        if (!response.ok && response.status !== 409 && response.status !== 500) {
          throw new Error("Seed service returned " + response.status);
        }
        seedStatus.textContent = await response.text();
      } catch (error) {
        console.error("Could not trigger seeding", error);
        seedStatus.textContent = "Could not reach the seed service. Try again.";
      } finally {
        seedButton.disabled = false;
      }
    });
  </script>
  <script type="module">
    import { createClient } from "https://cdn.jsdelivr.net/npm/graphql-ws@5.16.2/+esm";

    let connectionStatus = "Connecting";
    let refreshing = false;
    let refreshPending = false;
    function setStatus(text) {
      connectionStatus = text;
      document.getElementById("status").textContent = text;
    }
    async function refreshHistory() {
      refreshPending = true;
      if (refreshing) return;
      refreshing = true;
      try {
        while (refreshPending) {
          refreshPending = false;
          const response = await fetch(window.location.href, { cache: "no-store" });
          if (!response.ok) throw new Error("History page returned " + response.status);
          const html = new DOMParser().parseFromString(await response.text(), "text/html");
          const panel = html.getElementById("history-panel");
          if (!panel) throw new Error("History panel missing from response");
          const openCustomers = new Set(Array.from(document.querySelectorAll("#history-panel details[open]"), element => element.dataset.customerId));
          document.getElementById("history-panel").replaceWith(panel);
          htmx.process(panel);
          for (const details of panel.querySelectorAll("details[data-customer-id]")) {
            if (openCustomers.has(details.dataset.customerId)) {
              details.open = true;
              htmx.ajax("GET", details.dataset.historyUrl, { target: details.querySelector(".history-content"), swap: "innerHTML" });
            }
          }
          setStatus(connectionStatus);
        }
      } catch (error) {
        console.error("Could not refresh history", error);
        setStatus("Refresh failed");
      } finally {
        refreshing = false;
      }
    }

    const url = new URL({{.Path}} + "/api/graphql", window.location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    const client = createClient({
      url: url.href,
      retryAttempts: Infinity,
      shouldRetry: () => true,
      on: {
        connected: () => { setStatus("Live updates"); refreshHistory(); },
        closed: () => setStatus("Reconnecting"),
      },
    });
    function subscribe(query) {
      client.subscribe({ query }, {
        next: result => {
          if (result.errors) {
            console.error("History subscription error", result.errors);
            setStatus("Subscription failed");
          } else {
            refreshHistory();
          }
        },
        error: error => { console.error("History subscription error", error); setStatus("Subscription failed"); },
        complete: () => { setStatus("Reconnecting"); setTimeout(() => subscribe(query), 1000); },
      });
    }
    subscribe("subscription { customerHistoryChanged { id } }");
    subscribe("subscription { productChanged { id } }");
    subscribe("subscription { orderChanged { id } }");
  </script>
</body></html>
{{define "customers"}}<div class="table-wrap"><table><thead><tr><th>Email</th><th>DemoComp ID</th><th>Source customers</th><th>Orders</th><th>History</th></tr></thead><tbody>
{{range .Customers}}<tr><td>{{.Email}}</td><td><span class="identifier entity-status {{if .Deleted}}entity-deleted{{else}}entity-active{{end}}">{{.ID}} <span>({{if .Deleted}}deleted{{else}}active{{end}})</span></span></td><td>
{{range .SourceCustomers}}<div class="source-value customer-value"><span class="identifier">{{.ID}}</span>{{if .Unavailable}}<br>Unavailable{{else}}{{if .Deleted}} (deleted){{end}}<br>Name: {{.Name}}<br>Email: {{.Email}}<br>Phone: {{.Phone}}<br>Updated: {{.UpdatedAt}}{{end}}</div>{{else}}&mdash;{{end}}
</td><td>
{{if .Orders}}<ul class="customer-orders">{{range .Orders}}<li><span class="identifier entity-status {{if .Deleted}}entity-deleted{{else}}entity-active{{end}}">Order {{.OriginID}} <span>({{if .Deleted}}deleted{{else}}active{{end}})</span></span><br><span class="source-value order-value">Quantity: {{if .Amount}}{{.Amount}}{{else}}Unavailable{{end}}</span> <span class="source-value product-value">Product: {{.ProductName}}</span></li>{{end}}</ul>{{else}}&mdash;{{end}}
</td><td>
<details data-customer-id="{{.ID}}" data-history-url="{{$.Path}}/history/{{.ID}}">
  <summary hx-get="{{$.Path}}/history/{{.ID}}" hx-target="next .history-content" hx-swap="innerHTML">View history</summary>
  <div class="history-content">Loading history...</div>
</details></td></tr>{{end}}
</tbody></table></div>{{end}}
{{define "products"}}<div class="table-wrap"><table><thead><tr><th>Product ID</th><th>Price defined</th><th>DemoComp ID</th><th>Origin ID</th></tr></thead><tbody>
{{range .}}<tr><td><span class="entity-status {{if .Deleted}}entity-deleted{{else}}entity-active{{end}}">{{.ProductID}} <span>({{if .Deleted}}deleted{{else}}active{{end}})</span></span></td><td>{{if .PriceDefined}}Yes{{else}}No{{end}}</td><td class="identifier">{{.ID}}</td><td class="identifier">{{.OriginID}}</td></tr>{{end}}
</tbody></table></div>{{end}}`
