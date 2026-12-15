package main

import (
	"bytes"
	"context"
	"demo/product-frontend/internal/telemetry"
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
const serviceName = "product-frontend"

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
		stringFlag("main-path", "URL path prefix the service is served under", "/product", false),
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
		Usage:   "Product web frontend",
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
	ID        string `json:"id"`
	ProductID string `json:"productId"`
	Name      string `json:"name"`
}

type pageData struct {
	Path     string
	Products []product
	Editing  *product
	Error    string
}

var page = template.Must(template.New("products").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(pageHTML))))
var client = &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func runMain() error {
	path := strings.TrimRight(env("MAIN_PATH", "/product"), "/")
	port := env("HTTP_PORT", "8080")
	api := env("PRODUCT_API_URL", "http://product:8080/product/api/graphql")
	slog.Info("service configuration", "http_port", port, "main_path", path, "product_api", telemetry.SafeURL(api))
	if err := telemetry.Serve(":"+port, telemetry.SignIn(routes(api, path), path, nil), path,
		path, path+"/create", path+"/update/{id}", path+"/delete/{id}"); err != nil {
		slog.Error("product frontend stopped", "error", err)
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
		telemetry.Activity(r.Context(), "View products", "product", "list", "")
		render(r.Context(), w, api, path, nil, nil)
	})
	mux.HandleFunc(path+"/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		telemetry.Activity(r.Context(), "Create product", "product", "create", "Add product")
		err := r.ParseForm()
		if err == nil {
			err = query(r.Context(), api, `mutation($productId:String!,$name:String!){createProduct(productId:$productId,name:$name){id}}`,
				map[string]string{"productId": r.FormValue("productId"), "name": r.FormValue("name")}, nil)
		}
		render(r.Context(), w, api, path, nil, err)
	})
	mux.HandleFunc(path+"/update/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		editing := &product{ID: strings.TrimPrefix(r.URL.Path, path+"/update/")}
		telemetry.Activity(r.Context(), "Update product", "product", "update", "Save changes")
		err := r.ParseForm()
		if err == nil {
			editing.ProductID, editing.Name = r.FormValue("productId"), r.FormValue("name")
			if editing.ID == "" || strings.TrimSpace(editing.ProductID) == "" || strings.TrimSpace(editing.Name) == "" {
				err = fmt.Errorf("product ID, productId and name are required")
			} else {
				var result struct {
					Product *product `json:"updateProduct"`
				}
				err = query(r.Context(), api, `mutation($id:ID!,$productId:String,$name:String){updateProduct(id:$id,productId:$productId,name:$name){id}}`,
					map[string]string{"id": editing.ID, "productId": editing.ProductID, "name": editing.Name}, &result)
				if err == nil && result.Product == nil {
					err = fmt.Errorf("product %s no longer exists", editing.ID)
				}
			}
		}
		if err == nil {
			editing = nil
		}
		render(r.Context(), w, api, path, editing, err)
	})
	mux.HandleFunc(path+"/delete/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, path+"/delete/")
		telemetry.Activity(r.Context(), "Delete product", "product", "delete", "Delete")
		var result struct {
			Deleted bool `json:"deleteProduct"`
		}
		err := query(r.Context(), api, `mutation($id:ID!){deleteProduct(id:$id)}`, map[string]string{"id": id}, &result)
		if err == nil && !result.Deleted {
			err = fmt.Errorf("product %s no longer exists", id)
		}
		render(r.Context(), w, api, path, nil, err)
	})
	return mux
}

func query(ctx context.Context, api, operation string, variables map[string]string, data interface{}) error {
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
		return fmt.Errorf("product API returned %s", resp.Status)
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
		return fmt.Errorf("product API: %s", result.Errors[0].Message)
	}
	if data != nil {
		return json.Unmarshal(result.Data, data)
	}
	return nil
}

func render(ctx context.Context, w http.ResponseWriter, api, path string, editing *product, operationErr error) {
	var result struct {
		Products []product `json:"products"`
	}
	err := query(ctx, api, `{ products { id productId name } }`, nil, &result)
	data := pageData{Path: path, Products: result.Products, Editing: editing}
	if operationErr != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "product operation failed", "error", operationErr)
		data.Error = "The product operation failed. Please try again."
	}
	if err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "load products", "error", err)
		data.Error = "Products could not be loaded. Please try again."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, data); err != nil {
		telemetry.ActivityError(ctx)
		slog.ErrorContext(ctx, "render products", "error", err)
	}
}

const pageHTML = `<!doctype html>
<html lang="en" data-theme="light">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Products | DemoComp</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@2.1.1/css/pico.min.css">
  <link rel="stylesheet" href="/assets/demo.css">
  <script src="https://unpkg.com/htmx.org@2.0.4"></script>
</head>
<body data-app="product">
  <header class="site-header"><nav class="container">
    <a class="brand" href="/"><span class="brand-mark">D</span> DemoComp <span class="brand-sub">/ demo</span></a>
    <ul><li><a href="/customer">Customers</a></li><li><a href="{{.Path}}" aria-current="page">Products</a></li><li><a href="/pricing">Pricing</a></li><li><a href="/democomp">History</a></li></ul>
  </nav></header>
  <main class="container">
    <header class="page-heading"><span class="eyebrow">PRODUCT SERVICE</span><h1>Products in focus.</h1><p>Manage your product catalog and publish changes.</p></header>
    {{if .Error}}<article class="panel" role="alert">{{.Error}}</article>{{end}}
    <article class="panel"><div class="panel-heading"><div><h2>Add a product</h2><p>New records are published to the product topic.</p></div></div>
      <form class="form-grid" method="post" action="{{.Path}}/create" hx-post="{{.Path}}/create" hx-target="body" hx-swap="outerHTML">
        <label>Product ID<input name="productId" required></label>
        <label>Name<input name="name" required></label>
        <button type="submit">Add product &rarr;</button>
      </form>
    </article>
    <article class="panel"><div class="panel-heading"><div><h2>Product catalog</h2><p>Your current products.</p></div><span class="tag">{{len .Products}} products</span></div>
      {{if .Products}}<div class="table-wrap"><table><thead><tr><th>Product ID</th><th>Name</th><th>Record ID</th><th>Actions</th></tr></thead><tbody>
      {{range .Products}}<tr><td>{{.ProductID}}</td><td><strong>{{.Name}}</strong></td><td class="identifier">{{.ID}}</td><td>
        <details class="customer-edit" {{if and $.Editing (eq $.Editing.ID .ID)}}open{{end}}>
          <summary role="button" class="outline secondary">Edit</summary>
          <form class="edit-form" method="post" action="{{$.Path}}/update/{{.ID}}" hx-post="{{$.Path}}/update/{{.ID}}" hx-target="body" hx-swap="outerHTML">
            {{if and $.Editing (eq $.Editing.ID .ID)}}
            <label>Product ID<input name="productId" value="{{$.Editing.ProductID}}" required></label><label>Name<input name="name" value="{{$.Editing.Name}}" required></label>
            {{else}}
            <label>Product ID<input name="productId" value="{{.ProductID}}" required></label><label>Name<input name="name" value="{{.Name}}" required></label>
            {{end}}
            <button type="submit">Save changes</button>
          </form>
        </details>
        <button class="outline secondary delete-button" hx-post="{{$.Path}}/delete/{{.ID}}" hx-target="body" hx-swap="outerHTML">Delete</button>
      </td></tr>{{end}}
      </tbody></table></div>{{else if not .Error}}<p class="empty">No products yet. Add your first product above.</p>{{end}}
    </article>
    <details class="panel diagram-panel" aria-labelledby="product-architecture-title">
      <summary><div class="panel-heading"><div><h2 id="product-architecture-title">Product service architecture</h2><p>How the catalog stores products and publishes changes.</p></div></div></summary>
      <div class="diagram-scroll">
        <svg viewBox="0 0 1000 410" role="img" aria-labelledby="product-diagram-title product-diagram-description" xmlns="http://www.w3.org/2000/svg">
          <title id="product-diagram-title">Product service architecture</title>
          <desc id="product-diagram-description">The product frontend queries and changes products through the product backend's GraphQL API. The backend stores product records in PostgreSQL and publishes product change messages to the product Service Bus topic.</desc>
          <defs><marker id="product-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#46634b"/></marker></defs>
          <g font-family="system-ui, sans-serif" fill="#20283e">
            <g stroke="#46634b" stroke-width="2" fill="none" marker-end="url(#product-arrow)">
              <path d="M 205 163 H 270"/>
              <path d="M 485 145 H 545 V 99 H 620"/>
              <path d="M 485 181 H 545 V 295 H 620"/>
            </g>
            <g font-size="15" fill="#46634b"><text x="211" y="151">GraphQL</text><text x="515" y="88">SQL</text><text x="512" y="278">Publish</text></g>
            <rect x="20" y="115" width="185" height="96" rx="12" fill="#e8f7e9" stroke="#96c59b" stroke-width="2"/>
            <text x="112" y="153" font-size="19" font-weight="700" text-anchor="middle">Product frontend</text>
            <text x="112" y="181" font-size="15" text-anchor="middle">Catalog UI</text>
            <rect x="270" y="115" width="215" height="96" rx="12" fill="#e8f7e9" stroke="#96c59b" stroke-width="2"/>
            <text x="377" y="153" font-size="19" font-weight="700" text-anchor="middle">Product backend</text>
            <text x="377" y="181" font-size="15" text-anchor="middle">GraphQL API</text>
            <rect x="620" y="10" width="355" height="183" rx="12" fill="#f5f9ff" stroke="#7d9ec9" stroke-width="2"/>
            <text x="640" y="40" font-size="19" font-weight="700">PostgreSQL: product schema</text>
            <text x="640" y="67" font-size="16" font-weight="700">product.product</text>
            <g font-family="ui-monospace, monospace" font-size="15"><text x="640" y="94">id          UUID PRIMARY KEY</text><text x="640" y="118">product_id  TEXT NOT NULL</text><text x="640" y="142">name        TEXT NOT NULL</text><text x="640" y="166">deleted     BOOLEAN NOT NULL</text></g>
            <rect x="620" y="225" width="355" height="172" rx="12" fill="#f3edff" stroke="#aa8dcb" stroke-width="2"/>
            <text x="640" y="255" font-size="19" font-weight="700">Service Bus topic: product</text>
            <g font-family="ui-monospace, monospace" font-size="11"><text x="640" y="282">CloudEvents 1.0 (excerpt)</text><text x="640" y="305">"type": "com.democomp.product.created.v1"</text><text x="640" y="328">"source": "urn:democomp:product"</text><text x="640" y="351">"data": {"id": "&lt;product UUID&gt;"}</text><text x="640" y="374">"traceparent": "00-..."</text></g>
          </g>
        </svg>
      </div>
      <p>The table also has <code>created</code> and <code>updated</code> timestamps. Events use <code>created</code>, <code>updated</code> or <code>deleted</code> as their event type. The ID identifies the product record; the message does not contain its name or business product ID.</p>
    </details>
  </main>
  <footer class="container site-footer"><span>DemoComp <strong>demo</strong></span><a href="{{.Path}}/api/graphql">Product GraphQL API &rarr;</a></footer>
</body></html>`
