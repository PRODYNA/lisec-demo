package main

import (
	"bytes"
	"context"
	"demo/order-frontend/internal/telemetry"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "order-frontend"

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
		stringFlag("main-path", "URL path prefix the service is served under", "/order", false),
		stringFlag("order-api-url", "URL of the order GraphQL API", "http://order:8080/order/api/graphql", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "Order web frontend",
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

type product struct {
	ProductID string  `json:"productId"`
	Name      string  `json:"name"`
	Price     float64 `json:"price"`
}

type order struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	ProductID string `json:"productId"`
	Amount    int    `json:"amount"`
}

type pageData struct {
	Path          string
	Products      []product
	Orders        []order
	Editing       *order
	Creating      order
	Error         string
	ProductsError bool
}

var page = template.Must(template.New("orders").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(pageHTML))))
var client = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func runMain() error {
	path := strings.TrimRight(env("MAIN_PATH", "/order"), "/")
	port := env("HTTP_PORT", "8080")
	orderAPI := env("ORDER_API_URL", "http://order:8080/order/api/graphql")
	slog.Info("service configuration", "http_port", port, "main_path", path,
		"order_api", telemetry.SafeURL(orderAPI))
	if err := telemetry.Serve(":"+port, telemetry.SignIn(routes(orderAPI, path), path, nil), path,
		path, path+"/create", path+"/update/{id}", path+"/delete/{id}"); err != nil {
		slog.Error("order frontend stopped", "error", err)
		return err
	}
	return nil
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

func routes(orderAPI, path string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(telemetry.IndexPattern(path), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path && r.URL.Path != path+"/" {
			http.NotFound(w, r)
			return
		}
		telemetry.Activity(r.Context(), "View orders", "order", "list", "")
		render(r.Context(), w, orderAPI, path, order{}, nil, nil)
	})
	for _, action := range []string{"create", "update", "delete"} {
		action := action
		prefix := path + "/" + action
		if action != "create" {
			prefix += "/"
		}
		mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			id := ""
			if action == "create" {
				if r.URL.Path != prefix {
					http.NotFound(w, r)
					return
				}
			} else {
				id = strings.TrimPrefix(r.URL.Path, prefix)
				if id == "" || strings.Contains(id, "/") {
					http.NotFound(w, r)
					return
				}
			}
			var creating order
			controls := map[string]string{"create": "Add order", "update": "Save changes", "delete": "Delete"}
			telemetry.Activity(r.Context(), strings.ToUpper(action[:1])+action[1:]+" order", "order", action, controls[action])
			var editing *order
			var err error
			if action == "delete" {
				var result struct {
					Deleted bool `json:"deleteOrder"`
				}
				err = query(r.Context(), orderAPI, `mutation($id:ID!){deleteOrder(id:$id)}`, map[string]interface{}{"id": id}, &result)
				if err == nil && !result.Deleted {
					err = fmt.Errorf("order %s no longer exists", id)
				}
			} else {
				entry := order{ID: id}
				err = r.ParseForm()
				if err == nil {
					entry.Email, entry.ProductID = r.FormValue("email"), r.FormValue("productId")
					var amount int64
					amount, err = strconv.ParseInt(r.FormValue("amount"), 10, 32)
					if err == nil && (amount <= 0 || strings.TrimSpace(entry.Email) == "" || strings.TrimSpace(entry.ProductID) == "") {
						err = fmt.Errorf("email, product and a positive quantity are required")
					}
					entry.Amount = int(amount)
				}
				if err == nil {
					var result struct {
						Create *order `json:"createOrder"`
						Update *order `json:"updateOrder"`
					}
					variables := map[string]interface{}{"email": entry.Email, "productId": entry.ProductID, "amount": entry.Amount}
					operation := `mutation($email:String!,$productId:String!,$amount:Int!){createOrder(email:$email,productId:$productId,amount:$amount){id}}`
					if action == "update" {
						variables["id"] = id
						operation = `mutation($id:ID!,$email:String,$productId:String,$amount:Int){updateOrder(id:$id,email:$email,productId:$productId,amount:$amount){id}}`
					}
					err = query(r.Context(), orderAPI, operation, variables, &result)
					if err == nil && ((action == "create" && result.Create == nil) || (action == "update" && result.Update == nil)) {
						err = fmt.Errorf("order operation returned no order")
					}
				}
				if err != nil {
					if action == "create" {
						creating = entry
					} else {
						editing = &entry
					}
				}
			}
			render(r.Context(), w, orderAPI, path, creating, editing, err)
		})
	}
	return mux
}

func render(ctx context.Context, w http.ResponseWriter, orderAPI, path string, creating order, editing *order, operationErr error) {
	data := pageData{Path: path, Creating: creating, Editing: editing}
	if operationErr != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "order operation failed", "error", operationErr)
		data.Error = "The order operation failed. Check the fields and try again."
	}
	var orders struct {
		Orders []order `json:"orders"`
	}
	if err := query(ctx, orderAPI, `{ orders { id email productId amount } }`, nil, &orders); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load orders", "error", err)
		data.Error = "Orders could not be loaded. Please try again."
	} else {
		data.Orders = orders.Orders
	}
	var products struct {
		Products []product `json:"availableProducts"`
	}
	if err := query(ctx, orderAPI, `{ availableProducts { productId name price } }`, nil, &products); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load products for orders", "error", err)
		data.ProductsError = true
	} else {
		data.Products = products.Products
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, data); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "render orders", "error", err)
	}
}

const pageHTML = `<!doctype html>
<html lang="en" data-theme="light">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Orders | DemoComp</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@2.1.1/css/pico.min.css">
  <link rel="stylesheet" href="/assets/demo.css">
  <script src="https://unpkg.com/htmx.org@2.0.4"></script>
</head>
<body data-app="order">
  <header class="site-header"><nav class="container">
    <a class="brand" href="/"><span class="brand-mark">D</span> DemoComp <span class="brand-sub">/ demo</span></a>
    <ul><li><a href="/product">Products</a></li><li><a href="/pricing">Pricing</a></li><li><a href="{{.Path}}" aria-current="page">Orders</a></li><li><a href="/democomp">History</a></li></ul>
  </nav></header>
  <main class="container">
    <header class="page-heading"><span class="eyebrow">ORDER SERVICE</span><h1>Orders in focus.</h1><p>Manage orders using the product catalog.</p></header>
    {{if .Error}}<article class="panel" role="alert">{{.Error}}</article>{{end}}
    {{if .ProductsError}}<article class="panel" role="alert">Products could not be loaded. Please try again.</article>{{end}}
    <article class="panel"><div class="panel-heading"><div><h2>Add an order</h2><p>New records are published to the order topic.</p></div></div>
      {{if .Products}}<form class="form-grid" method="post" action="{{.Path}}/create" hx-post="{{.Path}}/create" hx-target="body" hx-swap="outerHTML">
        <label>Email<input type="email" name="email" value="{{.Creating.Email}}" required></label>
        <label>Product<select class="product-source" name="productId" required><option value="">Select a product</option>{{range .Products}}<option value="{{.ProductID}}" {{if eq .ProductID $.Creating.ProductID}}selected{{end}}>{{.Name}} ({{.ProductID}}) - {{.Price}}</option>{{end}}</select></label>
        <label>Quantity<input type="number" name="amount" min="1" max="2147483647" value="{{if .Creating.Amount}}{{.Creating.Amount}}{{else}}1{{end}}" required></label>
        <button type="submit">Add order &rarr;</button>
      </form>{{else if not .ProductsError}}<p class="empty">Add a product and <a href="/pricing">define its price</a> before creating an order.</p>{{end}}
    </article>
    <article class="panel"><div class="panel-heading"><div><h2>Orders</h2><p>Your current orders.</p></div><span class="tag">{{len .Orders}} orders</span></div>
      {{if .Orders}}<div class="table-wrap"><table><thead><tr><th>Email</th><th>Product ID</th><th>Quantity</th><th>Order ID</th><th>Actions</th></tr></thead><tbody>
      {{range .Orders}}<tr><td>{{.Email}}</td><td>{{.ProductID}}</td><td>{{.Amount}}</td><td class="identifier">{{.ID}}</td><td>
        <details class="customer-edit" {{if and $.Editing (eq $.Editing.ID .ID)}}open{{end}}><summary role="button" class="outline secondary">Edit</summary>
          {{$entry := .}}{{if and $.Editing (eq $.Editing.ID .ID)}}{{$entry = $.Editing}}{{end}}
          <form class="edit-form" method="post" action="{{$.Path}}/update/{{.ID}}" hx-post="{{$.Path}}/update/{{.ID}}" hx-target="body" hx-swap="outerHTML">
            <label>Email<input type="email" name="email" value="{{$entry.Email}}" required></label>
            <label>Product<select class="product-source" name="productId" required>
              <option value="">Select a priced product</option>
              {{range $.Products}}<option value="{{.ProductID}}" {{if eq .ProductID $entry.ProductID}}selected{{end}}>{{.Name}} ({{.ProductID}}) - {{.Price}}</option>{{end}}
            </select></label>
            <label>Quantity<input type="number" name="amount" min="1" max="2147483647" value="{{$entry.Amount}}" required></label>
            <button type="submit">Save changes</button>
          </form>
        </details>
        <button class="outline secondary delete-button" hx-post="{{$.Path}}/delete/{{.ID}}" hx-target="body" hx-swap="outerHTML">Delete</button>
      </td></tr>{{end}}
      </tbody></table></div>{{else if not .Error}}<p class="empty">No orders yet.</p>{{end}}
    </article>
    <details class="panel diagram-panel" aria-labelledby="order-architecture-title">
      <summary><div class="panel-heading"><div><h2 id="order-architecture-title">Order service architecture</h2><p>How orders use the product catalog, store records and publish changes.</p></div></div></summary>
      <div class="diagram-scroll">
        <svg viewBox="0 0 1000 560" role="img" aria-labelledby="order-diagram-title order-diagram-description" xmlns="http://www.w3.org/2000/svg">
          <title id="order-diagram-title">Order service architecture</title>
          <desc id="order-diagram-description">The order frontend uses the order backend for orders and available products. The order backend queries the product and pricing services over GraphQL, showing only products with defined prices. It stores orders in PostgreSQL and publishes to the order Service Bus topic.</desc>
          <defs><marker id="order-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#79534e"/></marker></defs>
          <g font-family="system-ui, sans-serif" fill="#20283e">
            <g stroke="#79534e" stroke-width="2" fill="none" marker-end="url(#order-arrow)">
              <path d="M 205 283 H 270"/>
              <path d="M 325 235 V 205 H 125 V 155"/>
              <path d="M 420 235 V 155"/>
              <path d="M 485 265 H 545 V 224 H 620"/>
              <path d="M 485 302 H 545 V 452 H 620"/>
            </g>
            <g font-size="15" fill="#79534e"><text x="211" y="270">GraphQL</text><text x="30" y="193">GraphQL: products</text><text x="432" y="190">prices</text><text x="515" y="212">SQL</text><text x="512" y="435">Publish</text></g>
            <rect x="20" y="235" width="185" height="96" rx="12" fill="#fff0ef" stroke="#c6837d" stroke-width="2"/>
            <text x="112" y="273" font-size="19" font-weight="700" text-anchor="middle">Order frontend</text>
            <text x="112" y="301" font-size="15" text-anchor="middle">Order UI</text>
            <rect x="25" y="55" width="200" height="100" rx="12" fill="#e8f7e9" stroke="#96c59b" stroke-width="2"/>
            <text x="125" y="93" font-size="18" font-weight="700" text-anchor="middle">Product service</text>
            <text x="125" y="120" font-size="15" text-anchor="middle">Names and product IDs</text>
            <rect x="270" y="55" width="215" height="100" rx="12" fill="#fff1df" stroke="#e1c49b" stroke-width="2"/>
            <text x="377" y="93" font-size="18" font-weight="700" text-anchor="middle">Pricing service</text>
            <text x="377" y="120" font-size="15" text-anchor="middle">Prices and defined status</text>
            <rect x="270" y="235" width="215" height="96" rx="12" fill="#fff0ef" stroke="#c6837d" stroke-width="2"/>
            <text x="377" y="273" font-size="19" font-weight="700" text-anchor="middle">Order backend</text>
            <text x="377" y="301" font-size="15" text-anchor="middle">GraphQL: availableProducts</text>
            <rect x="620" y="115" width="355" height="216" rx="12" fill="#f5f9ff" stroke="#7d9ec9" stroke-width="2"/>
            <text x="640" y="145" font-size="19" font-weight="700">PostgreSQL: order schema</text>
            <text x="640" y="172" font-size="16" font-weight="700">"order"."order"</text>
            <g font-family="ui-monospace, monospace" font-size="15"><text x="640" y="199">id          UUID PRIMARY KEY</text><text x="640" y="223">email       TEXT NOT NULL</text><text x="640" y="247">product_id  TEXT NOT NULL</text><text x="640" y="271">amount      INTEGER NOT NULL</text><text x="640" y="295">            CHECK (amount &gt; 0)</text><text x="640" y="319">deleted     BOOLEAN NOT NULL</text></g>
            <rect x="620" y="370" width="355" height="172" rx="12" fill="#f3edff" stroke="#aa8dcb" stroke-width="2"/>
            <text x="640" y="400" font-size="19" font-weight="700">Service Bus topic: order</text>
            <g font-family="ui-monospace, monospace" font-size="11"><text x="640" y="427">CloudEvents 1.0 (excerpt)</text><text x="640" y="450">"type": "com.democomp.order.created.v1"</text><text x="640" y="473">"source": "urn:democomp:order"</text><text x="640" y="496">"data": {"id": "&lt;order UUID&gt;"}</text><text x="640" y="519">"traceparent": "00-..."</text></g>
          </g>
        </svg>
      </div>
      <p>The order backend joins product and pricing data by product number. <code>availableProducts</code> returns only products with <code>defined=true</code>, including zero prices; the frontend uses it for both selectors. Prices are current catalog values, not stored order snapshots.</p>
      <p>The table also has <code>created</code> and <code>updated</code> timestamps. Events use <code>created</code>, <code>updated</code> or <code>deleted</code> as their event type. The message contains the order record ID, not its email, product ID or quantity.</p>
    </details>
  </main>
  <footer class="container site-footer"><span>DemoComp <strong>demo</strong></span><a href="{{.Path}}/api/graphql">Order GraphQL API &rarr;</a></footer>
</body></html>`
