package main

import (
	"bytes"
	"context"
	"demo/root/internal/telemetry"
	_ "embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "root"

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
		stringFlag("openobserve-url", "URL of OpenObserve behind /observability", "http://openobserve:5080/observability", false),
		stringFlag("openobserve-email", "OpenObserve login email", "", false),
		stringFlag("openobserve-password", "OpenObserve login password", "", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "Demo landing page",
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

//go:embed style.css
var style string

var landingTemplate = template.Must(template.New("landing").Funcs(telemetry.LinkFuncs()).Funcs(telemetry.SignInFuncs()).Parse(telemetry.UserBadge(telemetry.PublicLinks(page))))

func landingHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		var body bytes.Buffer
		if err := landingTemplate.Execute(&body, nil); err != nil {
			slog.ErrorContext(r.Context(), "render landing page", "error", err)
			http.Error(w, "Could not render landing page.", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(body.Bytes())
	}
}

func runMain() error {
	port := os.Getenv("HTTP_PORT")
	if port == "" {
		port = "8080"
	}
	openobserveURL := os.Getenv("OPENOBSERVE_URL")
	if openobserveURL == "" {
		openobserveURL = "http://openobserve:5080/observability"
	}
	slog.Info("service configuration", "http_port", port,
		"openobserve_endpoint", openobserveURL)
	http.HandleFunc("/assets/demo.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		fmt.Fprint(w, style)
	})
	http.HandleFunc("/", landingHandler())
	observability := observabilityHandler(openobserveURL,
		os.Getenv("OPENOBSERVE_EMAIL"), os.Getenv("OPENOBSERVE_PASSWORD"))
	for _, pattern := range observabilityPatterns() {
		http.HandleFunc(pattern, observability)
	}
	if err := telemetry.Serve(":"+port, telemetry.SignIn(nil, "", openWithoutSignIn), "/", "/", "/assets/demo.css", "/observability", "/observability/login"); err != nil {
		slog.Error("root frontend stopped", "error", err)
		return err
	}
	return nil
}

const page = `<!doctype html>
<html lang="en" data-theme="light">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>DemoComp Demo</title>
  <link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@2.1.1/css/pico.min.css">
  <link rel="stylesheet" href="/assets/demo.css">
</head>
<body>
  <header class="site-header"><nav class="container">
    <a class="brand" href="/"><span class="brand-mark">D</span> DemoComp <span class="brand-sub">/ demo</span></a>
    <ul><li><a href="/customer">Customers</a></li><li><a href="/democomp">History</a></li></ul>
  </nav></header>
  <main class="container">
    <section class="hero">
      <span class="eyebrow"><span class="status-dot"></span> DATA IN MOTION</span>
      <h1>One view of<br><span class="gradient-text">every change.</span></h1>
      <p>Explore how customer data flows into DemoComp and becomes a traceable history of changes.</p>
      <div class="hero-actions"><a href="/customer" role="button">Explore customers &rarr;</a><a href="/democomp" class="quiet-link">View change history &rarr;</a></div>
    </section>
    <section class="section">
      <div class="section-heading"><div><span class="eyebrow">EXPLORE THE DEMO</span><h2>Start anywhere.</h2></div><p>Follow the data from source to history.</p></div>
      <div class="card-grid">
        <article class="feature-card" data-app="customer"><div class="card-icon">01</div><h3>Customers</h3><p>Create and manage customer records at the source.</p><div class="card-links"><a href="/customer">Open customers &rarr;</a><a href="/customer/api/graphql">GraphQL API</a></div></article>
        <article class="feature-card" data-app="democomp"><div class="card-icon">02</div><h3>DemoComp</h3><p>Follow customer changes as they arrive in the data hub.</p><div class="card-links"><a href="/democomp">Open history &rarr;</a><a href="/democomp/api/graphql">GraphQL API</a></div></article>
        <article class="feature-card" data-app="product"><div class="card-icon">03</div><h3>Products</h3><p>Create and manage products at the source.</p><div class="card-links"><a href="/product">Open products &rarr;</a><a href="/product/api/graphql">GraphQL API</a></div></article>
        <article class="feature-card" data-app="pricing"><div class="card-icon">P</div><h3>Pricing</h3><p>Define product prices to make products available for ordering.</p><div class="card-links"><a href="/pricing">Open pricing &rarr;</a><a href="/pricing/api/graphql">GraphQL API</a></div></article>
        <article class="feature-card"><div class="card-icon">C</div><h3>Calculator</h3><p>Calculate totals from current prices and save immutable calculation snapshots.</p><div class="card-links"><a href="/calculator">Open calculator &rarr;</a><a href="/calculator/api/graphql">GraphQL API</a></div></article>
        <article class="feature-card" data-app="order"><div class="card-icon">04</div><h3>Orders</h3><p>Create and manage orders using the product catalog.</p><div class="card-links"><a href="/order">Open orders &rarr;</a><a href="/order/api/graphql">GraphQL API</a></div></article>
        <article class="feature-card" data-app="messages"><div class="card-icon">05</div><h3>Messages</h3><p>Watch source and DemoComp changes as they are published.</p><div class="card-links"><a href="/messages">Open messages &rarr;</a></div></article>
        <article class="feature-card"><div class="card-icon">06</div><h3>OpenObserve</h3><p>Explore logs, metrics and traces received by the OpenTelemetry Collector.</p><p class="credential-warning">Automatic demo login. Anyone who can reach this demo has access.</p><div class="card-links"><a href="/observability">Open OpenObserve &rarr;</a></div></article>
      </div>
    </section>
    <section class="section" aria-labelledby="business-title">
      <div class="section-heading"><div><span class="eyebrow">HOW THE DEMO WORKS</span><h2 id="business-title">Business logic.</h2></div></div>
      <article class="panel">
        <ul>
          <li><strong>Source systems:</strong> Customers have a name, email and phone; products have a business product ID and name; orders have an email, product business ID and positive integer quantity. Pricing consumes product events and creates an undefined price per product number (the business product ID). Save a price in the pricing frontend to define it. The order backend combines the product and pricing APIs; order selectors show only products with defined prices, including zero. Existing orders retain their recorded product ID when a product is edited or deleted.</li>
          <li><strong>Events and projection:</strong> Source services soft-delete records and publish create, update and delete events containing only event type, entity type and ID. DemoComp consumes them durably, fetches the latest data over GraphQL and stores its own IDs alongside source identifiers. It publishes affected DemoComp entities on the <code>democomp</code> topic using a retryable transactional outbox. Rapid changes can produce history entries containing a later source state.</li>
          <li><strong>Customers and orders:</strong> DemoComp groups source customers by exact, case-sensitive email. An order for an unknown email creates an email-only customer; later matching customer records join it. Several source customer IDs can share one customer. When a customer or order changes email, it moves to the customer for the new email; other orders remain with their recorded email. A customer is deleted only when it has no active source records or active orders.</li>
          <li><strong>Products:</strong> DemoComp stores product IDs, not names. An order links to an internal product only when its recorded business product ID matches exactly one active product. Otherwise the link remains unresolved and is recalculated when products change; the recorded ID is retained.</li>
          <li><strong>Pricing:</strong> Price changes are published on the <code>pricing</code> topic. DemoComp stores only the price source ID, product number and defined status, not the monetary value. Its product view exposes <code>priceDefined</code> and refreshes when pricing changes. Renaming a product creates an undefined price for its new number; old prices are retained, but prices without active products are hidden from the editor and order catalog.</li>
          <li><strong>History and live view:</strong> DemoComp retains customer history and displays customers with their orders and source IDs, including deleted entries. Source customer details are fetched from the customer service. Each order shows its source ID, quantity from the order service and product name from the product service, colored by source. Unresolved products and source failures are shown explicitly. GraphQL subscriptions trigger live refreshes; queries catch up after reconnecting.</li>
        </ul>
      </article>
    </section>
    <section class="section" aria-labelledby="architecture-title">
      <div class="section-heading"><div><span class="eyebrow">UNDER THE HOOD</span><h2 id="architecture-title">How it fits together.</h2></div><p>Components currently included in Compose.</p></div>
      <article class="panel overview-panel" aria-labelledby="system-overview-title">
        <div class="overview-heading">
          <div><span class="overview-kicker">01 / THE BIG PICTURE</span><h3 id="system-overview-title">From source to shared view</h3></div>
          <p>Changes move through the broker; DemoComp fetches the latest source data and builds a history.</p>
        </div>
        <div class="system-flow" aria-label="Source systems publish changes to Azure Service Bus topics, which deliver them to DemoComp">
          <div class="flow-stage">
            <span class="stage-label">SOURCE SYSTEMS</span>
            <div class="source-stack">
              <div class="overview-node customer-node"><span class="node-icon">C</span><span><strong>Customers</strong><small>People &amp; contact details</small></span></div>
              <div class="overview-node product-node"><span class="node-icon">P</span><span><strong>Products</strong><small>Catalog &amp; product IDs</small></span></div>
              <div class="overview-node pricing-node"><span class="node-icon">$</span><span><strong>Pricing</strong><small>Prices &amp; defined status</small></span></div>
              <div class="overview-node order-node"><span class="node-icon">O</span><span><strong>Orders</strong><small>Purchases &amp; quantities</small></span></div>
            </div>
          </div>
          <div class="flow-connector" aria-hidden="true"><span>events</span><b>&rarr;</b></div>
          <div class="flow-stage">
            <span class="stage-label">EVENT STREAM</span>
            <div class="overview-node broker-node"><span class="node-icon">SB</span><span><strong>Azure Service Bus</strong><small>Durable topics and subscriptions for change events</small></span></div>
            <p class="stage-note">Event type, entity type and source ID &mdash; not a data snapshot. Pricing also consumes product events and fetches changed products before creating missing prices.</p>
          </div>
          <div class="flow-connector" aria-hidden="true"><span>consume</span><b>&rarr;</b></div>
          <div class="flow-stage">
            <span class="stage-label">UNIFIED VIEW</span>
            <div class="overview-node democomp-node"><span class="node-icon">D</span><span><strong>DemoComp</strong><small>Projection, relationships &amp; history</small></span></div>
            <p class="stage-note">Fetches current records over GraphQL and publishes DemoComp events via an outbox.</p>
          </div>
        </div>
        <div class="overview-footer"><span><strong>PostgreSQL</strong> stores source records and the DemoComp projection in separate schemas.</span><span><strong>Messages</strong> exposes the event stream.</span><span><strong>Traefik</strong> routes browser traffic to the frontends and APIs.</span></div>
      </article>
      <article class="panel overview-panel" aria-labelledby="graphql-overview-title">
        <div class="overview-heading">
          <div><span class="overview-kicker">02 / CONNECTED APIS</span><h3 id="graphql-overview-title">Who talks to whom?</h3></div>
          <p>GraphQL calls go from each client to the services listed below. Event delivery is separate.</p>
        </div>
        <div class="dependency-grid">
          <div class="dependency-row"><div><strong>Customer frontend</strong><small>Manage customer records</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip customer-chip">Customer API</span></div></div>
          <div class="dependency-row"><div><strong>Product frontend</strong><small>Manage the catalog</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip product-chip">Product API</span></div></div>
          <div class="dependency-row"><div><strong>Pricing frontend</strong><small>Edit prices and look up product names</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip pricing-chip">Pricing API</span><span class="overview-chip product-chip">Product API</span></div></div>
          <div class="dependency-row"><div><strong>Calculator frontend</strong><small>Interactive Blazor quantity editor</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip">Calculator API</span></div></div>
          <div class="dependency-row"><div><strong>Calculator service</strong><small>Load current products and prices and calculate totals</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip product-chip">Product API</span><span class="overview-chip pricing-chip">Pricing API</span></div></div>
          <div class="dependency-row"><div><strong>Pricing service</strong><small>Fetch changed products after consuming events</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip product-chip">Product API</span></div></div>
          <div class="dependency-row"><div><strong>Order frontend</strong><small>Orders and priced product lookup</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip order-chip">Order API</span></div></div>
          <div class="dependency-row"><div><strong>Order service</strong><small>Only products with defined prices</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip product-chip">Product API</span><span class="overview-chip pricing-chip">Pricing API</span></div></div>
          <div class="dependency-row"><div><strong>DemoComp frontend</strong><small>History and source details</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip democomp-chip">DemoComp API</span><span class="overview-chip customer-chip">Customer API</span><span class="overview-chip product-chip">Product API</span><span class="overview-chip order-chip">Order API</span></div></div>
          <div class="dependency-row"><div><strong>DemoComp service</strong><small>Fetches changed source records</small></div><span class="dependency-arrow" aria-hidden="true">&rarr;</span><div class="dependency-targets"><span class="overview-chip customer-chip">Customer API</span><span class="overview-chip product-chip">Product API</span><span class="overview-chip pricing-chip">Pricing API</span><span class="overview-chip order-chip">Order API</span></div></div>
        </div>
        <p class="overview-caption">The browser also subscribes to DemoComp updates through Traefik and refreshes the history view.</p>
      </article>
      <article class="panel overview-panel" aria-labelledby="journey-overview-title">
        <div class="overview-heading">
          <div><span class="overview-kicker">03 / A CHANGE IN MOTION</span><h3 id="journey-overview-title">A customer&rsquo;s journey</h3></div>
          <p>What happens after someone creates a customer.</p>
        </div>
        <ol class="journey">
          <li><span class="journey-number">01</span><strong>Create</strong><p>The customer frontend sends a GraphQL mutation to the customer service.</p><span class="overview-chip customer-chip">Customer</span></li>
          <li><span class="journey-number">02</span><strong>Publish</strong><p>The service saves the record and publishes a change event to a Service Bus topic.</p><span class="overview-chip messages-chip">Service Bus</span></li>
          <li><span class="journey-number">03</span><strong>Project</strong><p>DemoComp consumes the event, fetches the customer and records the origin and history.</p><span class="overview-chip democomp-chip">DemoComp</span></li>
          <li><span class="journey-number">04</span><strong>Refresh</strong><p>An open history page receives a subscription notification and queries the latest view.</p><span class="overview-chip democomp-chip">History</span></li>
        </ol>
        <p class="overview-caption">Event delivery and the history update happen asynchronously after publication.</p>
      </article>
      <article class="panel overview-panel" aria-labelledby="data-overview-title">
        <div class="overview-heading">
          <div><span class="overview-kicker">04 / DATA MODEL</span><h3 id="data-overview-title">What DemoComp keeps</h3></div>
          <p>A compact view of the projection. Source details remain in their original services.</p>
        </div>
        <div class="model-grid">
          <div class="model-card model-primary"><span class="model-type">CORE</span><strong>customer</strong><p>One customer per exact email, with a DemoComp ID.</p><span class="model-relation">Has origins, history and orders</span></div>
          <div class="model-card"><span class="model-type">PROVENANCE</span><strong>customer_origin</strong><p>Links source customer IDs and deletion state to a customer.</p><span class="model-relation">Foreign key &rarr; customer</span></div>
          <div class="model-card"><span class="model-type">AUDIT</span><strong>customer_history</strong><p>Timestamped customer changes and source identifiers.</p><span class="model-relation">Customer ID; no foreign key</span></div>
          <div class="model-card"><span class="model-type">RELATIONSHIP</span><strong>order</strong><p>Source order ID, customer and recorded product ID.</p><span class="model-relation">Customer FK &middot; optional product FK</span></div>
          <div class="model-card"><span class="model-type">REFERENCE</span><strong>product</strong><p>Source and business IDs with deletion state; not product names.</p><span class="model-relation">May be matched by orders</span></div>
          <div class="model-card"><span class="model-type">PRICING STATUS</span><strong>price</strong><p>Price source ID, product number and defined status; no monetary value.</p><span class="model-relation">Logical link by product number</span></div>
          <div class="model-card"><span class="model-type">DELIVERY</span><strong>event_outbox</strong><p>DemoComp entity events stored for retryable publication.</p><span class="model-relation">Transactional outbox</span></div>
        </div>
        <p class="overview-caption">Product links remain unresolved when a business ID has zero or multiple active matches. All tables include creation and update timestamps.</p>
      </article>
    </section>
  </main>
  <footer class="container site-footer"><span>DemoComp <strong>demo</strong></span><span>From source to history.</span></footer>
</body></html>`
