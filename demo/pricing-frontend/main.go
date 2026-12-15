package main

import (
	"bytes"
	"context"
	"demo/pricing-frontend/internal/telemetry"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "pricing-frontend"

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
		stringFlag("main-path", "URL path prefix the service is served under", "/pricing", false),
		stringFlag("pricing-api-url", "URL of the pricing GraphQL API", "http://pricing:8080/pricing/api/graphql", false),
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
		Usage:   "Pricing web frontend",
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

type price struct {
	ID            string  `json:"id"`
	Productnumber string  `json:"productnumber"`
	Price         float64 `json:"price"`
	Defined       bool    `json:"defined"`
	ProductName   string  `json:"-"`
}

type pageData struct {
	Path         string
	Prices       []price
	Error        string
	ProductError string
}

var page = template.Must(template.New("pricing").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(pageHTML))))
var client = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func run() error {
	path := strings.TrimRight(env("MAIN_PATH", "/pricing"), "/")
	port := env("HTTP_PORT", "8080")
	api := env("PRICING_API_URL", "http://pricing:8080/pricing/api/graphql")
	productAPI := env("PRODUCT_API_URL", "http://product:8080/product/api/graphql")
	slog.Info("service configuration", "http_port", port, "main_path", path,
		"pricing_api", telemetry.SafeURL(api), "product_api", telemetry.SafeURL(productAPI))
	return telemetry.Serve(":"+port, telemetry.SignIn(routes(api, productAPI, path), path, nil), path, path, path+"/update/{id}")
}

func query(ctx context.Context, api, operation string, variables map[string]interface{}, data interface{}) error {
	body, err := json.Marshal(map[string]interface{}{"query": operation, "variables": variables})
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
		return fmt.Errorf("API returned %s", resp.Status)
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

func routes(api, productAPI, path string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(telemetry.IndexPattern(path), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path && r.URL.Path != path+"/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		telemetry.Activity(r.Context(), "View prices", "price", "list", "")
		render(r.Context(), w, api, productAPI, path, nil)
	})
	mux.HandleFunc(path+"/update/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, path+"/update/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		telemetry.Activity(r.Context(), "Update price", "price", "update", "Save price")
		err := r.ParseForm()
		if err == nil {
			var value float64
			value, err = strconv.ParseFloat(r.FormValue("price"), 64)
			if err == nil && (math.IsNaN(value) || math.IsInf(value, 0)) {
				err = fmt.Errorf("price must be finite")
			}
			if err == nil {
				var result struct {
					Price *price `json:"updatePrice"`
				}
				err = query(r.Context(), api, `mutation($id:ID!,$price:Float!){updatePrice(id:$id,price:$price){id defined}}`,
					map[string]interface{}{"id": id, "price": value}, &result)
				if err == nil && (result.Price == nil || !result.Price.Defined) {
					err = fmt.Errorf("price was not updated")
				}
			}
		}
		render(r.Context(), w, api, productAPI, path, err)
	})
	return mux
}

func render(ctx context.Context, w http.ResponseWriter, api, productAPI, path string, operationErr error) {
	var result struct {
		Prices []price `json:"prices"`
	}
	err := query(ctx, api, `{prices{id productnumber price defined}}`, nil, &result)
	data := pageData{Path: path, Prices: result.Prices}
	if operationErr != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "update price failed", "error", operationErr)
		data.Error = "The price could not be saved. Check the value and try again."
	}
	if err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load prices", "error", err)
		data.Error = "Prices could not be loaded. Please try again."
	}
	var products struct {
		Products []struct {
			ProductID string `json:"productId"`
			Name      string `json:"name"`
		} `json:"products"`
	}
	names := make(map[string][]string)
	if err := query(ctx, productAPI, `{products{productId name}}`, nil, &products); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load product names for pricing", "error", err)
		data.ProductError = "Product names could not be loaded. Prices can still be edited by product number."
	} else {
		for _, p := range products.Products {
			names[p.ProductID] = append(names[p.ProductID], p.Name)
		}
	}
	for i := range data.Prices {
		data.Prices[i].ProductName = strings.Join(names[data.Prices[i].Productnumber], ", ")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, data); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "render prices", "error", err)
	}
}

const pageHTML = `<!doctype html>
<html lang="en" data-theme="light">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Pricing | DemoComp</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@2.1.1/css/pico.min.css">
  <link rel="stylesheet" href="/assets/demo.css">
  <script src="https://unpkg.com/htmx.org@2.0.4"></script>
</head>
<body data-app="pricing">
  <header class="site-header"><nav class="container">
    <a class="brand" href="/"><span class="brand-mark">D</span> DemoComp <span class="brand-sub">/ demo</span></a>
    <ul><li><a href="/product">Products</a></li><li><a href="{{.Path}}" aria-current="page">Pricing</a></li><li><a href="/order">Orders</a></li></ul>
  </nav></header>
  <main class="container">
    <header class="page-heading"><span class="eyebrow">PRICING SERVICE</span><h1>Prices in focus.</h1><p>Set a price to make a product available for ordering. Zero is a valid defined price.</p></header>
    {{if .Error}}<article class="panel" role="alert">{{.Error}}</article>{{end}}
    {{if .ProductError}}<article class="panel" role="alert">{{.ProductError}}</article>{{end}}
    <article class="panel"><div class="panel-heading"><div><h2>Product prices</h2><p>Products arrive from the product topic with an undefined price. Saving publishes to the pricing topic.</p></div><span class="tag">{{len .Prices}} prices</span></div>
      {{if .Prices}}<div class="table-wrap"><table><thead><tr><th>Product number</th><th>Product name</th><th>Status</th><th>Price</th><th>Price ID</th></tr></thead><tbody>
      {{range .Prices}}<tr><td>{{.Productnumber}}</td><td class="product-value">{{if .ProductName}}{{.ProductName}}{{else}}Product name unavailable{{end}}</td><td>{{if .Defined}}Defined{{else}}Not defined{{end}}</td><td>
        <form class="edit-form" method="post" action="{{$.Path}}/update/{{.ID}}" hx-post="{{$.Path}}/update/{{.ID}}" hx-target="body" hx-swap="outerHTML">
          <label>Price<input type="number" step="any" name="price" value="{{if .Defined}}{{.Price}}{{end}}" required></label>
          <button type="submit">Save price</button>
        </form>
      </td><td class="identifier">{{.ID}}</td></tr>{{end}}
      </tbody></table></div>{{else if not .Error}}<p class="empty">No products yet. <a href="/product">Add a product</a>, then refresh this page.</p>{{end}}
    </article>
    <details class="panel diagram-panel" aria-labelledby="pricing-architecture-title">
      <summary><div class="panel-heading"><div><h2 id="pricing-architecture-title">Pricing service architecture</h2><p>Product names stay in the product service; prices and their defined status belong to pricing.</p></div></div></summary>
      <div class="diagram-scroll">
        <svg viewBox="0 0 1200 840" role="img" aria-labelledby="pricing-diagram-title pricing-diagram-description" xmlns="http://www.w3.org/2000/svg">
          <title id="pricing-diagram-title">Pricing service architecture</title>
          <desc id="pricing-diagram-description">The pricing frontend queries the product service directly for product names and the pricing backend for price queries and edits. The backend durably consumes the product topic, fetches changed products over GraphQL and stores prices, a product projection and a transactional outbox in PostgreSQL. Prices start undefined. Saving sets defined to true and queues a price change for publication on the pricing topic. DemoComp consumes pricing events and stores only defined status; the order backend queries pricing for defined product prices.</desc>
          <defs><marker id="pricing-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#795523"/></marker></defs>
          <g font-family="system-ui, sans-serif" fill="#20283e">
            <g stroke="#795523" stroke-width="2" fill="none" marker-end="url(#pricing-arrow)">
              <path d="M 120 120 V 35 H 445 V 80"/>
              <path d="M 120 208 V 365 H 340"/>
              <path d="M 445 320 V 180"/>
              <path d="M 675 110 H 600 V 345 H 550"/>
              <path d="M 550 385 H 675"/>
              <path d="M 445 420 V 685 H 675"/>
            </g>
            <g font-size="15" fill="#795523">
              <text x="155" y="25">GraphQL: product names</text><text x="135" y="352">GraphQL: prices / save</text>
              <text x="240" y="245">GraphQL: product by ID</text><text x="610" y="225" transform="rotate(90 610 225)">Consume product</text>
              <text x="600" y="373">SQL</text><text x="460" y="670">Publish outbox</text>
            </g>
            <rect x="20" y="120" width="200" height="88" rx="12" fill="#fff1df" stroke="#e1c49b" stroke-width="2"/>
            <text x="120" y="155" font-size="19" font-weight="700" text-anchor="middle">Pricing frontend</text>
            <text x="120" y="182" font-size="15" text-anchor="middle">Names and price editor</text>
            <rect x="340" y="80" width="210" height="100" rx="12" fill="#e8f7e9" stroke="#96c59b" stroke-width="2"/>
            <text x="445" y="119" font-size="19" font-weight="700" text-anchor="middle">Product service</text>
            <text x="445" y="148" font-size="15" text-anchor="middle">Names and product IDs</text>
            <rect x="340" y="320" width="210" height="100" rx="12" fill="#fff1df" stroke="#e1c49b" stroke-width="2"/>
            <text x="445" y="359" font-size="19" font-weight="700" text-anchor="middle">Pricing backend</text>
            <text x="445" y="388" font-size="14" text-anchor="middle">GraphQL + subscription</text>
            <rect x="675" y="35" width="500" height="150" rx="12" fill="#f3edff" stroke="#aa8dcb" stroke-width="2"/>
            <text x="695" y="68" font-size="19" font-weight="700">Service Bus topic: product</text>
            <text x="695" y="98" font-size="15">subscription pricing on topic product</text>
            <text x="695" y="128" font-size="15">Create, update and delete notifications; product ID only.</text>
            <text x="695" y="158" font-size="15">Replay creates missing prices without resetting edits.</text>
            <rect x="675" y="260" width="500" height="300" rx="12" fill="#f5f9ff" stroke="#7d9ec9" stroke-width="2"/>
            <text x="695" y="293" font-size="19" font-weight="700">PostgreSQL: pricing schema</text>
            <g font-family="ui-monospace, monospace" font-size="13">
              <text x="695" y="325">price: id UUID PK, productnumber TEXT UNIQUE,</text>
              <text x="695" y="350">  price DOUBLE PRECISION DEFAULT 0,</text>
              <text x="695" y="375">  defined BOOLEAN DEFAULT FALSE</text>
              <text x="695" y="410">product: id UUID PK, productnumber TEXT,</text>
              <text x="695" y="435">  deleted BOOLEAN, stream_sequence BIGINT</text>
              <text x="695" y="470">event_outbox: sequence BIGSERIAL PK, id UUID UNIQUE,</text>
              <text x="695" y="495">  price_id UUID FK, operation TEXT, trace_context JSONB</text>
            </g>
            <text x="695" y="532" font-size="15">Saving atomically sets defined=true and queues an event.</text>
            <rect x="675" y="610" width="500" height="205" rx="12" fill="#f3edff" stroke="#aa8dcb" stroke-width="2"/>
            <text x="695" y="643" font-size="19" font-weight="700">Service Bus topic: pricing</text>
            <g font-family="ui-monospace, monospace" font-size="13">
              <text x="695" y="673">CloudEvents 1.0 (excerpt)</text>
              <text x="695" y="698">"type": "com.democomp.price.updated.v1"</text>
              <text x="695" y="723">"source": "urn:democomp:pricing"</text>
              <text x="695" y="748">"data": {"id": "&lt;price UUID&gt;"}</text>
            </g>
            <text x="695" y="785" font-size="15">DemoComp consumes pricing via democomp-pricing.</text>
          </g>
        </svg>
      </div>
      <p><code>productnumber</code> matches the product service's <code>productId</code>; this is a logical relationship, not a cross-service database foreign key. All pricing tables have <code>created</code> and <code>updated</code> timestamps. The frontend fetches names directly from the product API, never from pricing storage.</p>
      <p>The order backend queries pricing and products to show only products with defined prices, including zero. DemoComp fetches only the price ID, number and defined flag and emits affected product updates. Price events contain only the price ID; the outbox retries publication with stable event IDs.</p>
    </details>
  </main>
  <footer class="container site-footer"><span>DemoComp <strong>demo</strong></span><a href="{{.Path}}/api/graphql">Pricing GraphQL API &rarr;</a></footer>
</body></html>`
