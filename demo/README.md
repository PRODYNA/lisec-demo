# Demo application

This is the demo application for the DemoComp project. It runs with Docker Compose.

## Components

* Frontend root as /
* Frontend democomp-frontend as /democomp
* Service democomp available as /democomp/api
* Frontend hotspot-frontend as /hotspot
* Service hotspot available as /hotspot/api
* Frontend customer-frontend available as /customer
* Frontend product-frontend available as /product
* Frontend pricing-frontend available as /pricing
* C# calculator-frontend (Blazor) available as /calculator
* C# calculator GraphQL API and playground available as /calculator/api/graphql
* Frontend order-frontend available as /order
* Frontend messages-frontend available as /messages
* Service messages available as /messages/api (message feed stored in Valkey)
* Service customer available as /customer/api
* Service product available as /product/api
* Service pricing available as /pricing/api
* Service order available as /order/api
* Traefik as reverse proxy
* Azure Service Bus as message broker: the local emulator by default, or a real
  namespace with `docker-compose.azure.yaml` (see [Message broker](#message-broker))
* PostgreSQL as database
* Valkey for the stored message feed and the calculator frontend's Data Protection keys
* OpenTelemetry Collector for OTLP logs, metrics and traces
* OpenObserve for telemetry storage and exploration, with prepopulated PostgreSQL and DemoComp service dashboards
* Datadog EU for an additional copy of traces, logs and metrics
* `seed` service that populates an empty demo on demand via the source GraphQL APIs

## Starting the demo

From `demo`, copy `.env.example` to `.env` and replace the API-key and hostname
placeholders, or add those settings to your existing `.env`. Then run
`docker compose up -d --build`. OpenObserve and Datadog are both configured by
default; see [Datadog configuration](#additional-datadog-export-eu) for details.
The API key is required, and `.env` is ignored by Git.

### Authentication

Optional and off by default (`--auth-enabled` / `AUTH_ENABLED=true`). With it,
every API (customer, product, pricing, order, democomp, messages, seed,
calculator) accepts a request only with a Microsoft Entra ID v2 access token
for the API app registration (`AUTH_TENANT_ID`, `AUTH_AUDIENCE`), from the
`Authorization: Bearer` header or the sign-in cookie `demo_token`; health checks
stay open. Each check is its own span `auth.check` (`auth.result`,
`auth.token.kind` user or app, `auth.token.source`, `auth.client_id`,
`enduser.id`, `auth.reason`). Every service forwards the caller's token on its
calls; calls that no user started (Service Bus handlers, seed) use a token of
the service's managed identity (span `auth.token`, `AUTH_SCOPE`). App tokens can
be limited to known clients (`AUTH_ALLOWED_CLIENTS`).

The frontends (root, the Go frontends and the calculator frontend) sign the
user in with the authorization code flow and PKCE (`/auth/login`,
`/auth/callback`, `/auth/logout`): they prove their identity to Entra with
their Workload Identity token (`AZURE_FEDERATED_TOKEN_FILE`) instead of a
client secret (`AUTH_CLIENT_SECRET` only for local tests) and keep the access
token in the cookie `demo_token` for `AUTH_COOKIE_DOMAIN`, so one sign-in covers
every host. Pages without a valid token go to the sign-in; every page shows the
signed-in user's name with a sign-out link (`/auth/me`). Every service has its own
copy of this code; the services share none.

### Message broker

Services publish and subscribe through Azure Service Bus topics. Each service
connects with `SERVICEBUS_CONNECTION_STRING` (the emulator or a SAS key) when it
is set, and otherwise to `SERVICEBUS_NAMESPACE` (the namespace's host name) with
its managed identity through Azure Workload Identity (`DefaultAzureCredential`,
so `az login` works locally). Topic and subscription names come from required
settings (there are no built-in defaults):

| Service | Publishes to (`SERVICEBUS_PUBLISH_TOPIC`) | Subscription (`SERVICEBUS_SUBSCRIPTION`) on topics |
|---------|-------------------------------------------|----------------------------------------------------|
| customer | `customer` | – |
| product | `product` | – |
| order | `order` | – |
| pricing | `pricing` | `pricing` on `SERVICEBUS_PRODUCT_TOPIC` (`product`) |
| democomp | `democomp` | `democomp` on `SERVICEBUS_CUSTOMER_TOPIC`, `SERVICEBUS_PRODUCT_TOPIC`, `SERVICEBUS_ORDER_TOPIC`, `SERVICEBUS_PRICING_TOPIC` |
| calculator | `calculation` | – |
| messages | – | `messages` on every topic in `SERVICEBUS_TOPICS` (comma-separated) |

Services never create entities; `servicebus/config.json` is the single
definition of topics and subscriptions. Every topic enables duplicate detection,
and publishers use the CloudEvent ID as `MessageId`, so outbox retries are
dropped by the broker.

**Local emulator (default).** `docker compose up` starts the
[Azure Service Bus emulator](https://learn.microsoft.com/azure/service-bus-messaging/overview-emulator)
with its Azure SQL Edge backend and loads `servicebus/config.json`. A one-shot
`servicebus-ready` container waits for the emulator's health endpoint, because
the emulator image has no shell for a healthcheck. AMQP is published on
`127.0.0.1:5672` for tools on the host, using
`Endpoint=sb://localhost;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=SAS_KEY_VALUE;UseDevelopmentEmulator=true;`.
The emulator recreates its entities on every start, so queued messages do not
survive an emulator restart. It also limits message TTL to one hour, duplicate
detection to five minutes and delivery attempts to ten. The emulator has no
management UI; `/messages` shows the live event stream.

**Azure namespace.** Put the namespace connection string (a SAS rule with
Send and Listen rights) into `.env` as `SERVICEBUS_CONNECTION_STRING`, create
the entities from `servicebus/config.json`, and start with the overlay:

```sh
docker compose -f docker-compose.yaml -f docker-compose.azure.yaml up -d --build
```

The overlay disables the emulator containers and replaces only the connection
string; topic and subscription settings stay the same. Durable subscriptions
there allow 100 delivery attempts and a 10-minute duplicate detection window.
In Azure, use the portal's Service Bus Explorer to inspect messages.

Consumers process one message at a time per subscription. Invalid events are
dead-lettered. Processing failures are retried after 5 seconds by abandoning the
message. Projections order deliveries by a key built from the broker enqueue
time (milliseconds) and the low 20 bits of the sequence number, stored in their
`stream_sequence` columns. Unlike raw sequence numbers, this key keeps
increasing across emulator restarts, a switch between emulator and Azure, and
databases created with the former NATS broker.

### Pinned versions

Latest stable versions checked on 2026-11-22 (release candidates excluded):
Traefik **3.7.19**, PostgreSQL **19.0**, Azure Service Bus emulator **2.0.1**
with Azure SQL Edge **1.0.7** (the newest multi-architecture tag),
OpenObserve **1.1.2**, Collector Contrib **0.165.0**, Valkey **9.2.1** and curl **8.20.0**
(dashboard provisioning and emulator readiness).
OpenObserve's newer `1.2.0-rc*` tags are not stable releases.
All thirteen independent Go modules use Go **1.27.4**, with builder image
`golang:1.27.4-alpine3.24` and runtime image `alpine:3.24.4`. Dependencies were
refreshed with `go get -u all` and `go mod tidy` per module: OTel **1.47.0**,
`otelhttp` **0.72.0**, pgx **5.13.0**, azservicebus **1.11.0**, and gqlgen
**0.17.98** where applicable. GraphQL generated code matches the new generator.
Dependency-owned test/tool graphs can retain their upstream constraints.

PostgreSQL 18+ images use a version-specific data directory beneath
`/var/lib/postgresql`, which is now the volume mount point. Existing PostgreSQL
17 volumes require a dump/restore or an explicitly approved reset before using
this Compose version; changing the image alone is not an in-place migration.

PostgreSQL is available on `127.0.0.1:5432` with username and password
`democomp`. These credentials are for the local demo only. Every service has its
own database, named after it (`customer`, `product`, `pricing`, `order`,
`democomp`, `calculator`, `seed`); `postgres/init.sql` creates them when the
volume is empty. Volumes created with other database names or credentials do not
work with these settings: remove them once, with all their data, with
`docker compose down -v`.

The seed service runs by default but does not seed data on startup. Click
**Seed demo data** on `/democomp`, or send `POST /seed/api` (for example,
`curl -X POST http://localhost:8080/seed/api`).
The request waits for the result. Seeding creates five customers, five products,
defines prices for the first two products (half rounded down), and creates ten
matching orders if the customer, product and order APIs list no records
(deleted records do not count). It skips existing data and never deletes it. A persisted
seed plan lets an interrupted run resume without duplicating its records; check
`docker compose logs seed` on failure and trigger it again to retry. Concurrent
triggers return HTTP 409. This endpoint is unauthenticated and intended for the
demo only.
The `seed.job` table stores this plan and has the same creation/update timestamps
as the other service tables. Resetting the PostgreSQL volume resets the plan.
Seed waits for the pricing service to create price records from product events,
then defines the first two prices as `10.99` and `20.99` through its GraphQL API.
The other three remain undefined. Retries reuse matching defined prices and
reject conflicting values rather than overwriting them. Already completed seed
jobs and existing demo data are still skipped; this does not backfill old seeds.

## Pricing

The pricing service consumes the `product` topic through its `pricing` subscription and fetches each changed
product from the product GraphQL API. `pricing.price` has its own UUID `id`,
a unique `productnumber` (the product service's case-sensitive `productId`),
`price` (`DOUBLE PRECISION` / GraphQL `Float`) and `defined` (default `false`).
New prices start at zero but are not defined until explicitly saved. The pricing
frontend queries the product service directly for product names, matching by
product number, and uses the pricing service to edit prices. It reports name
lookup failures separately so prices can still be edited by number.

Open `/pricing` after adding or seeding products. Saving calls
`updatePrice(id: ID!, price: Float!)`, atomically sets `defined=true` and queues a
CloudEvent on the `pricing` topic. Zero is a valid defined price; no currency or
rounding rule is implied. `prices` lists prices for active products; `price(id:)`
also returns retained prices. Price events follow the reference-only contract:
source `urn:democomp:pricing`, type `com.democomp.price.created.v1` or
`com.democomp.price.updated.v1`, subject `price/<UUID>`, data `{"id":"<UUID>"}`.
A transactional outbox retries publication after failures. Durable subscriptions and
ordering-key guards make replay safe without resetting edited prices.

Prices belong to business product numbers, not product UUIDs. Products sharing a
number share its price. A newly encountered number gets an undefined price;
renaming to a previously priced number reuses its price. Old prices are retained,
but disappear from the editor and available catalog when no active product uses
their number. Product events bootstrap pricing while they are still queued; once a
message has expired or the emulator has restarted, existing products must be
updated to emit new events.

The order backend queries product and pricing APIs through `PRODUCT_API_URL` and
`PRICING_API_URL`. Its `availableProducts { productId name price }` query returns
only active products with a defined price; failures are reported rather than
returning an apparently empty catalog. The order frontend uses this query for
both product selectors and shows the current price. Existing order records and
source mutations retain their existing behavior; prices are not order snapshots.
Two seeded products have defined prices and appear in order selectors; the other
three stay hidden until their prices are saved in `/pricing`.

DemoComp consumes `pricing` events, fetches only the price ID, number and defined
status via `PRICING_API_URL`, and stores these in `democomp.price` (never the price
value). `Product.priceDefined` joins by number and defaults to false when no
pricing event has arrived. Pricing updates publish affected DemoComp product events
and subscription notifications. The DemoComp frontend displays the defined status.
Pricing and product events may arrive in either order.

Pricing persistence and outbox integration tests run with `TEST_DATABASE_URL`
set (see [Database migrations](#database-migrations)): `cd pricing && go test ./...`.
The lifecycle test gets a database of its own with the pricing migrations applied
and checks outbox publication against an in-memory sender.

## Calculator

See [Calculator observability](calculator/OBSERVABILITY.md) for the detailed
OpenTelemetry implementation, configuration, trace flow and troubleshooting.

Open `/calculator` for the C# interactive Blazor Server frontend. It calls only
the calculator GraphQL API, never the product or pricing APIs directly. Each valid
amount change calls `calculate` to refresh line totals and the overall total;
outdated responses cannot overwrite newer amounts. Reloading resets amounts.
After calculating, click **Save calculation** to store the displayed result.
The saved-calculations section shows immutable product/name/price/amount/total
snapshots, newest first, with **Delete calculation** buttons enabled by default.
Saved entries survive reloads and service restarts. Deletion is permanent.
Saving a new snapshot also queues a CloudEvent on the `calculation` topic.
Its type is
`com.democomp.calculation.created.v1`, source `urn:democomp:calculator`, subject
`calculation/<UUID>` and data `{"id":"<UUID>"}`. A transactional
`calculator.event_outbox` commits with the saved calculation and retries
publication until Service Bus accepts it. The event ID/time remain stable
on retry, and the event ID as `MessageId` enables broker duplicate detection. Repeating a save token
does not enqueue another event; deleting a calculation does not emit an event
or cancel an already queued creation event. Consumers must tolerate at-least-once
delivery and IDs that have subsequently been deleted. `/messages` includes the
new topic. Calculator remains a producer only; it does not consume messages.

The C# backend uses Hot Chocolate 15.1.22 with an API-first contract in
`calculator/schema.graphqls`. Open `/calculator/api/graphql` for its built-in
Nitro playground and schema explorer. `products` loads active products and joins
current prices from the product and pricing GraphQL APIs by case-sensitive
business product number. Products sharing a number share a price; undefined
prices are null, not zero. Defined zero prices can be calculated.

`calculate(items: [CalculationItemInput!]!)` takes source product UUIDs and
non-negative integer amounts (up to 2147483647), reloads current source data and
returns `lines { product amount lineTotal }` and `total`. It rejects duplicate
UUIDs, unavailable products, undefined prices, negative amounts and decimal
overflow. The `Decimal` scalar uses C# decimal arithmetic without imposing a
currency or rounding rule; source values outside its range produce an explicit
error. Failure of either source is a GraphQL error, not an empty catalog.

Both services run on .NET 11 and are included in Compose. The backend owns the
`calculator.calculation` PostgreSQL table, with UUID, JSONB snapshot and
creation/update timestamps. The frontend has no database; neither receives
messages. `savedCalculations`, `saveCalculation(snapshot:)` and
`deleteCalculation(id:)` expose listing, saving and deletion through GraphQL.
Calculations return an opaque Data Protection-signed snapshot token. Saving
validates that token rather than trusting client prices or fetching new prices.
Repeated saves of the same token are idempotent. A container replacement may
invalidate unsaved tokens if its Data Protection keys are lost; calculate again
in that case. Stored snapshots do not require those keys to be read.
This demo has no user authentication or ownership: saved calculations are shared,
and anyone with API access can list or delete them.
The backend uses `DATABASE_URL` (Npgsql connection string), `PRODUCT_API_URL`,
`PRICING_API_URL`, `MAIN_PATH` (default `/calculator/api`) and
`HTTP_PORT`, plus the required `SERVICEBUS_CONNECTION_STRING` and
`SERVICEBUS_PUBLISH_TOPIC`; the frontend uses `CALCULATOR_API_URL`, `MAIN_PATH` (default
`/calculator`) and `HTTP_PORT`. Blazor uses a WebSocket/SignalR connection through
Traefik. Its per-browser circuit state disappears when the circuit is discarded.

Both services use OpenTelemetry .NET SDK 1.21.0 with automatic ASP.NET Core and
HttpClient instrumentation, runtime/HTTP metrics and structured OTLP logs.
Hot Chocolate diagnostics adds GraphQL execution spans. Explicit Blazor action
and catalog/calculation spans connect UI changes to downstream requests; W3C
trace context propagates to product and pricing, and errors include trace/span
IDs in logs. Service names are `calculator` and `calculator-frontend`. The shared
Compose OTLP/HTTP environment exports all three signals to `otel-collector`.
This uses SDK-based automatic integrations, not the separate CLR-profiler
auto-instrumentation agent; do not enable both on these services, which would
duplicate telemetry. Standard `OTEL_*` exporter, resource and sampling settings
apply. Calculator metrics include `calculator.calculations` (by outcome) and
`calculator.ui.actions` (by action). Npgsql 11.0.0 instruments database operations;
`calculator.persistence.operations` counts save/delete operations.
The services dashboard's filter uses the shared HTTP metric stream so C# services
appear after receiving requests; Go runtime panels remain Go-specific.

From `demo`, publish both services and run the API integration test:

```sh
dotnet publish calculator/Calculator.csproj -c Release
dotnet publish calculator-frontend/CalculatorFrontend.csproj -c Release
node --test calculator/tests/api.test.cjs
```

Set `DATABASE_URL` to a dedicated empty PostgreSQL test database before running
either test. Tests create the calculator schema and save/delete their own
snapshots; never use a database containing useful saved calculations.
The event integration test uses the same dedicated database and creates/removes
its own temporary Service Bus emulator and SQL Edge containers (allow a few
minutes; the emulator needs about 30 seconds per start). It verifies the CloudEvent contract,
idempotent saves, trace propagation and recovery after a broker outage:
`python calculator/tests/events_test.py` (using the Python test environment below).

The browser test also checks live OTLP traces, metrics and logs, including
frontend/backend trace correlation and downstream W3C headers. It starts its own
mock source backends and collector and requires Python with the dependencies in
`calculator-frontend/tests/requirements.txt` and a Playwright Chromium install:

```sh
python3 -m venv .venv
.venv/bin/pip install -r calculator-frontend/tests/requirements.txt
.venv/bin/playwright install chromium
.venv/bin/python calculator-frontend/tests/browser_test.py
```

## Observability

The default Compose stack includes OpenObserve and an OpenTelemetry Collector.
OpenObserve is available through Traefik at <http://localhost:8080/observability>
(or your configured demo port), with automatic demo login. OpenObserve has no
supported authentication-off mode; the root frontend signs in with the internal
demo account and initializes the browser session. Its direct port is not published.
The internal default account is `admin@example.com` / `DemoComp-demo-only1!`.
Override `OPENOBSERVE_EMAIL` and
`OPENOBSERVE_PASSWORD` in the environment or `demo/.env` before first startup
to use different credentials. These are local-demo defaults, not production
credentials. Changing them later also requires updating the existing OpenObserve
user credentials.

The landing page links to `/observability`; users do not enter credentials.
Anyone who can reach the demo can access OpenObserve as the demo administrator.
Do not expose this stack publicly or use production credentials. The automatic
login uses an HttpOnly cookie scoped to `/observability`; passwords are not sent
to the browser. Dashboard document requests also refresh the demo session, so
bookmarks and fresh-browser deep links do not require a separate login.
The browser session bootstrap is tied to the pinned OpenObserve
version and must be checked when upgrading it.

The collector receives OTLP/gRPC on `localhost:4317` and OTLP/HTTP on
`http://localhost:4318`, then forwards logs, metrics and traces to OpenObserve's
`default` organization and stream. The collector's published ports are bound
to localhost; OpenObserve is reachable through the demo's Traefik listener.
The collector health endpoint is <http://localhost:13133/>.
All pipelines set the resource attribute `deployment.environment.name=local`
before export, so every service (including Traefik) and infrastructure metrics
use Datadog's `env:local`. This overrides any incoming environment value. The
value is the Collector's `DEPLOYMENT_ENVIRONMENT` in `docker-compose.yaml`; without
it the Collector sets `demo`.
OpenObserve stores its data in the `openobserve-data` volume; `docker compose
down --volumes` removes it along with the other demo data.

Applications on the Compose network can export to `otel-collector:4317`
(OTLP/gRPC, without TLS) or `http://otel-collector:4318` (OTLP/HTTP).
All fifteen application services export traces, metrics
and structured logs over OTLP/HTTP.
Each Go service owns its telemetry code in its own `internal/telemetry` package,
dependencies and Docker build context; there is no shared application library.
The two C# calculator services own their .NET telemetry configuration in
`Telemetry.cs`; see [Calculator](#calculator) for their instrumentation.

### Additional Datadog export (EU)

The default Compose setup sends logs and traces to Datadog **in addition to
OpenObserve**, using the standard OTLP/HTTP exporter. It does not install a
Datadog Agent or use the Datadog exporter. Metrics, application and PostgreSQL
alike, go to OpenObserve only.
From `demo`, copy `.env.example` to `.env` (or add its settings to an existing
`.env`) and replace the placeholders:

```dotenv
DD_API_KEY=replace-with-your-datadog-api-key
DD_HOST_NAME=replace-with-your-demo-host-name
DD_SITE=datadoghq.eu
```

`DD_API_KEY` is a Datadog API key, not an application key. `.env` is ignored by
Git; never commit the key. `DD_HOST_NAME` should be a stable, unique name for
the Docker host (on macOS, the Docker VM), not an application service name.
The EU intake is `https://otlp.datadoghq.eu`, using HTTPS and the `dd-api-key`
header. No application exporter settings or published ports change.

Start the demo with both destinations:

```sh
docker compose up -d
```

No override file or opt-in flag is needed. Missing/empty required values fail
Compose configuration; replace the example strings before starting, since they
are not valid credentials.

The Collector merges `otel-collector/datadog.yaml` with its existing configuration.
Separate Datadog pipelines for logs and traces preserve OpenObserve's existing
processing and resource attributes. The exporter sets `compute_stats: "true"`
so Datadog's traces intake generates APM trace statistics for the service list
and service pages; these come from the traces, not from exported metrics.
There is no `span_metrics` connector. The header is interpreted by the traces
intake; OpenObserve does not receive it.
Environment resource
detection adds the configured hostname without overwriting incoming attributes.
No trace sampling is added. Spans already sampled out by applications cannot
contribute to the intake-generated trace metrics.

Datadog export uses zstd compression and a bounded, in-memory sending queue
with retry. Queued data is not persisted across Collector restarts, and a
prolonged outage can fill the queue and lose data. Inspect export failures with:

```sh
docker compose logs otel-collector
```

Collector health alone does not verify remote ingestion.
After supplying real credentials, generate demo traffic and check Datadog traces
and logs for the application service names and `env:local`.

The default setup sends demo telemetry, including logged business activity,
SQL text and GraphQL span attributes, to Datadog. Review it before exporting
sensitive data. Trace and log ingestion can increase usage and billing,
especially with high-cardinality resource tags. This setup adds no host filesystem
mounts or native host/container metric collection, and does not enable
Datadog-specific profiling or application security features.

Reference: [Datadog's recommended Collector OTLP setup](https://docs.datadoghq.com/opentelemetry/setup/collector_exporter/).

The routing integration test uses Docker and Python's standard library:
`python3 otel-collector/tests/datadog_test.py`. It runs the pinned Collector
against local mock destinations with fake credentials, verifies that logs and
traces reach both destinations and metrics only OpenObserve, checks the intake
`compute_stats` header, API-key
header and zstd compression, checks on the OpenObserve side that only Traefik's
client duration histogram is dropped, and removes its temporary container. It sends
nothing to the real Datadog intake.

### Application instrumentation

Traefik exports native OTLP/HTTP traces, metrics, access logs and operational
logs to the collector as service `traefik`. Its proxy spans propagate W3C context
to the application, producing one trace across proxy, frontend, API, database
and messaging. OpenObserve UI/API and automatic-login routes have Traefik tracing
disabled, and the root frontend excludes those requests and its internal
OpenObserve login/dashboard calls from HTTP instrumentation. This avoids
tracing the observability interface itself; other routes remain traced. The
excluded root requests also bypass HTTP request metrics; Traefik access logs
and router metrics remain enabled. Router labels enrich proxy metrics.
Traefik pushes its metrics every 10 seconds, its default.
The collector drops Traefik's `http.client.request.duration`: it carries the
address of each backend container, and Traefik keeps exporting every address until
it restarts; `traefik_service_*` has the same durations per service.
Traefik's OTLP log integration requires the explicitly enabled experimental
`OTLPLogs` feature in 3.7.19.
Request headers are excluded from access logs and trace query values remain
redacted by default. Exact health-probe paths use an untraced router; their
existing root-service response behavior is unchanged.

HTTP servers and clients use `otelhttp` to record request/response spans, sizes,
status and duration metrics. W3C `traceparent`, `tracestate` and baggage propagate
through outgoing requests; responses also include trace context. Health-probe
paths `/health`, `/healthz`, `/ready`, `/readyz`, `/live`, and `/livez` (including
trailing slashes and query strings) bypass incoming and outgoing HTTP tracing
and its request metrics; the endpoints still execute normally. PostgreSQL
connections and queries are traced through pgx, including transactions, with
query-duration metrics. Database spans include SQL statements in `db.query.text`
(shown as `db_query_text` in OpenObserve trace attributes), retaining placeholders
such as `$1`. Bound arguments and HTTP bodies are not recorded. SQL text is not
sanitized: literals embedded in a statement are visible, so keep sensitive values
in bound parameters and use this setup only for the demo. `BEGIN` and `COMMIT`
statements do not produce query spans or query-duration metrics; SQL inside the
transaction remains traced. Database connections and queries create spans only
inside an existing trace, so startup migrations and idle DemoComp outbox polling
create no spans; publishing a found outbox event continues its stored trace
context. Untraced queries still record duration metrics. Metrics, Go runtime
metrics included, are exported every `OTEL_METRIC_EXPORT_INTERVAL`: 10 seconds in
Compose. Application logs still go to stdout and are also exported to OpenObserve,
with trace and span IDs when a request or message context is available. All Go
HTTP services log completed requests (method, path, and duration). Query strings and
request bodies are not included in access logs. The collector drops access logs
for health-probe paths and Traefik access logs for `/observability` requests
before export to OpenObserve; Go service access logs still appear on stdout. On startup, services log their
effective application settings with endpoint credentials, paths, and query
strings omitted, and log the received signal before graceful shutdown. Once the
HTTP listener is bound, each service logs `HTTP server listening` with the
listen address, port, base path, internal base URL and endpoint paths.

Logs also describe business activity:

- `message sent` and `message received` include the topic, CloudEvent ID,
  type, source and subject, and the full message payload (only entity
  references). Received messages also include the subscription, sequence
  number, ordering key and delivery count.
- `database query executed` includes the operation, the SQL text with
  placeholders, rows affected and duration. It is logged only for queries inside
  a trace, matching database spans. `database query failed` is always logged,
  with the same fields and the error.
- `GraphQL operation completed` (or `failed`) includes the operation type, the
  root field, argument names, the client operation name and the duration.

Bound SQL parameters and GraphQL argument values are never logged, because they
contain personal data.

Server spans describe UI-backed activities such as `Create customer`, `Update
order`, `View customer history`, and `Seed demo data`. Custom attributes
`app.activity.name`, `app.entity.type`, `app.operation.name`, `app.ui.control`
(when a control is associated with the route), and `app.activity.outcome` provide
searchable context; an `app.activity.started` event marks request handling.
Activities are inferred from server routes, not browser click tracking: opening
an edit panel or failing browser-side validation creates no span. Form values
and button-supplied headers are not captured as activity metadata. Activity
failures mark spans as errors even when the UI renders an HTTP 200 error page.

Each GraphQL API uses `github.com/ravilushqa/otelgqlgen` to create operation
spans containing the complete query in `gql.request.query` and supplied variable
values in `gql.request.variables.<name>`. OpenObserve flattens these to
`gql_request_query` and `gql_request_variables_<name>`. Query literals and variable
values are intentionally exposed for this demo; they may contain personal data
or credentials, so do not use real sensitive input. The extension also records
GraphQL response errors. Its per-field spans are disabled to avoid duplicating
our existing schema root-field activity spans, such as `Mutation.createCustomer`
and `Query.customerHistory`, and to avoid scalar-field noise. Those child spans
retain operation type, field name and outcome. Database and producer spans are
children of these business-operation spans. DemoComp
consumer spans identify projection activity and validated event type, for
example `Project customer updated`. All helpers remain local to each service.

Service Bus producers embed W3C `traceparent` and optional `tracestate` in the CloudEvent
JSON using the distributed tracing extension. They describe the active producer
span. Consumers extract context from the payload, so correlation survives losing
transport headers. The same context is also set as message application
properties; baggage is not copied into events. DemoComp persists the originating
carrier in `event_outbox.trace_context` before committing a projection, so later
publication and retries retain the original trace even after a restart. Startup
adds this column to existing databases without resetting data; older queued
events without context start new traces. Messaging duration metrics cover
publication and processing.

Producers create `<topic> publish` spans and consumers create
`<topic> process` spans (`messaging.system=servicebus`) that continue the
producer's trace. The broker itself does not emit spans.

SDKs flush on graceful shutdown. Compose keeps the collector running until the
applications stop and allows 25 seconds for requests and exporters to drain.
To run a service outside Compose, set
`OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318` and optionally
`OTEL_METRIC_EXPORT_INTERVAL=10000` (milliseconds). Infrastructure container
stdout is not automatically collected; the instrumentation above covers the Go
applications and Traefik, not the third-party PostgreSQL or dashboard
processes, or the Service Bus emulator's stdout.

### Infrastructure metrics and dashboards

The collector scrapes infrastructure metrics every 15 seconds:

* PostgreSQL through the Collector Contrib `postgresql` receiver (every
  service's database), including the optional block, tuple and deadlock metrics, as
  `postgresql_*` streams.

The Service Bus emulator exposes no metrics endpoint; in Azure, use the
namespace's Azure Monitor metrics.

The one-shot `openobserve-dashboards` service imports every
`openobserve/dashboards/*.dashboard.json` into the `default` folder after
OpenObserve starts. Dashboards whose title already exists are skipped, so
edits made in OpenObserve survive restarts; delete a dashboard to reimport it.
The import points the dashboards' environment filter at `DEPLOYMENT_ENVIRONMENT`.

* **PostgreSQL** comes unchanged from the
  Apache-2.0 [OpenObserve dashboard catalog](https://github.com/openobserve/dashboards)
  (`PostgreSQL Metrics (opentelemetry-contrib)`). OpenObserve keeps a previously
  imported NATS dashboard until it is deleted there.
* **DemoComp Services (OpenTelemetry)** covers the Go services' own metrics,
  filterable by service: business counters, HTTP server and client rate,
  errors and p95 latency, Go runtime memory, goroutines and allocations,
  PostgreSQL client and Service Bus messaging rate and p95 latency. The catalog has no
  generic dashboard for OpenTelemetry HTTP or Go runtime metrics.
  Database and messaging duration histograms use the OpenTelemetry
  second-based bucket boundaries so percentiles are meaningful.

### Business metrics

The services export counters named `democomp.<service>.<entity>.<action>`
(`democomp_<service>_<entity>_<action>` in OpenObserve). All counters start at
zero when the service starts.

| Service | Entities | Actions |
|---------|----------|---------|
| customer | customer | created, updated, deleted, produced |
| product | product | created, updated, deleted, produced |
| pricing | price; product | created, updated, produced (price); consumed (product) |
| order | order | created, updated, deleted, produced |
| democomp | customer, product, order; price | created, updated, deleted, produced, consumed (entities); consumed (price) |

Source services count `created`, `updated` and `deleted` after the database
commit and `produced` after the event is published to Service Bus. DemoComp counts
`consumed` for every decoded delivery (including redeliveries), `produced` after
an outbox event is published, and the change action once the outbox entry is
removed. Gauges `democomp.<service>.<entity>.count` report the available
(not deleted) entities; DemoComp counts a customer as available while it has an
active source record or order. They are queried on every metric export,
outside any trace, so they create no spans.
Pricing counts price changes when their outbox entries are published and removed.
Its price gauge counts prices with active products; DemoComp pricing deliveries
increment the consumed counter and publish updates for affected product entities.

## Business logic

### CloudEvents message contract

Go services use the official Go CloudEvents SDK; the C# calculator serializes the
same CloudEvents **1.0 structured JSON** contract, with Service Bus
`ContentType: application/cloudevents+json`, `MessageId` set to the event ID and
`Subject` set to the CloudEvent subject. The Compose topics are `customer`, `product`,
`pricing`, `calculation`, `order` and `democomp`.
For example:

```json
{
  "specversion": "1.0",
  "id": "ef30c760-0595-41e1-8c4c-a8ea5137cc55",
  "source": "urn:democomp:customer",
  "type": "com.democomp.customer.created.v1",
  "subject": "customer/1cf8d696-887b-4bf4-b620-f115e6d692a8",
  "time": "2026-11-22T12:00:00Z",
  "datacontenttype": "application/json",
  "traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
  "data": {"id": "1cf8d696-887b-4bf4-b620-f115e6d692a8"}
}
```

Envelope `id` identifies the event, not the entity. `type` identifies entity,
operation (`created`, `updated`, `deleted`) and contract version; `source`
identifies the emitting service. `subject` is `<entity>/<data.id>`. Source-service
events use fresh UUIDs and timestamps; outbox events reuse persisted identity and
time across retries. `data` contains only the entity ID, never a business snapshot.
Each service remains independently buildable with no shared application module.
The Messages frontend shows the entire pretty-printed JSON envelope, highlighting
the business-specific `type`, `source`, `subject` values and all of `data`.
Standard metadata and trace extensions stay visible without highlighting.
Event text is rendered as text nodes, never interpreted as HTML.

This is a breaking wire-format change with no migration or legacy-format
compatibility. Start fresh with `docker compose down --volumes` followed by
`docker compose up -d --build --wait` from this directory. This deletes PostgreSQL,
emulator and OpenObserve data together, including projection sequence checkpoints.
DemoComp rejects proprietary/legacy messages and dead-letters them with an
error log.

* **Source systems:** Customers have a name, email and phone; products have a business product ID and name; orders have an email, product business ID and positive integer quantity. The order backend combines product names and IDs from the product service with defined prices from pricing. Both order selectors show only that priced catalog. The recorded product ID is a snapshot and does not change when the product is edited or deleted.
* **Pricing:** The pricing frontend edits prices and looks up names directly from the product service. Saving defines a price and publishes a pricing event. DemoComp keeps only the defined status, exposed as `Product.priceDefined`; see [Pricing](#pricing) for lifecycle and replay behavior.
* **Events and projection:** Source services soft-delete records and publish CloudEvents 1.0 structured JSON change notifications with `data.id`, not business snapshots. DemoComp consumes them durably, fetches the latest source data over GraphQL and stores its own IDs alongside the source identifiers. Rapid changes can produce history entries containing a later source state.
* **Customers and orders:** DemoComp groups source customers by exact, case-sensitive email. An order for an unknown email creates an email-only customer; a later customer record with that email joins it. Multiple source customer IDs can belong to the same DemoComp customer. If a source customer or order changes email, it moves to the customer for the new email; other orders remain with their recorded email. A customer is shown as deleted only when it has no active source records and no active orders.
* **Products:** DemoComp stores product IDs but not names. An order links to an internal product only when its recorded business product ID matches exactly one active product. Otherwise the link remains unresolved; it is recalculated when products change. The order retains its recorded product ID regardless.
* **History and live view:** DemoComp retains customer change history and displays each customer with its orders and source IDs, including deleted entries. GraphQL subscriptions trigger live refreshes; queries are used to catch up after reconnecting.

### Component interactions

The diagram shows the services currently included in Compose. Hotspot is
listed above as a planned component and is not yet implemented.

```mermaid
flowchart LR
    Browser["User browser"]
    Proxy["Traefik"]
    Root["Root frontend"]
    CustomerUI["Customer frontend"]
    ProductUI["Product frontend"]
    PricingUI["Pricing frontend"]
    OrderUI["Order frontend"]
    DemoCompUI["DemoComp frontend"]
    MessagesUI["Messages frontend"]
    Messages["Messages service"]
    Valkey["Valkey<br/>messages:feed stream"]
    Customer["Customer service"]
    Product["Product service"]
    Pricing["Pricing service"]
    Seed["Seed service"]
    Order["Order service"]
    DemoComp["DemoComp service"]
    Broker["Azure Service Bus (emulator or Azure)<br/>customer, product, pricing, order and democomp topics"]
    Collector["OpenTelemetry Collector"]
    OpenObserve["OpenObserve"]
    DashboardSetup["Dashboard provisioning"]
    subgraph DB["PostgreSQL"]
        CustomerDB["customer schema"]
        ProductDB["product schema"]
        PricingDB["pricing schema"]
        OrderDB["order schema"]
        DemoCompDB["democomp schema"]
    end

    Browser -->|"HTTP and GraphQL WebSocket"| Proxy
    Proxy -->|"/"| Root
    Proxy -->|"/customer"| CustomerUI
    Proxy -->|"/product"| ProductUI
    Proxy -->|"/pricing"| PricingUI
    Proxy -->|"/order"| OrderUI
    Proxy -->|"/democomp"| DemoCompUI
    Proxy -->|"/messages"| MessagesUI
    Proxy -->|"/messages/api"| Messages
    Proxy -->|"/customer/api"| Customer
    Proxy -->|"/product/api"| Product
    Proxy -->|"/pricing/api"| Pricing
    Proxy -->|"/seed/api"| Seed
    Proxy -->|"/order/api"| Order
    Proxy -->|"/democomp/api"| DemoComp
    Proxy -->|"/observability"| OpenObserve
    Collector -->|"Logs, metrics and traces"| OpenObserve
    Collector -->|"PostgreSQL metrics"| DB
    DashboardSetup -->|"Import dashboards"| OpenObserve
    CustomerUI -->|"GraphQL"| Customer
    ProductUI -->|"GraphQL"| Product
    PricingUI -->|"Edit prices via GraphQL"| Pricing
    PricingUI -->|"Product names via GraphQL"| Product
    Pricing -->|"Fetch changed products via GraphQL"| Product
    Seed -->|"Create demo customers"| Customer
    Seed -->|"Create demo products"| Product
    Seed -->|"Define prices for first two of five products"| Pricing
    Seed -->|"Create demo orders"| Order
    OrderUI -->|"Orders and availableProducts via GraphQL"| Order
    Order -->|"Product catalog via GraphQL"| Product
    Order -->|"Defined prices via GraphQL"| Pricing
    DemoCompUI -->|"GraphQL"| DemoComp
    DemoCompUI -->|"Customer details via GraphQL"| Customer
    DemoCompUI -->|"Order details via GraphQL"| Order
    DemoCompUI -->|"Product names via GraphQL"| Product
    Customer -->|"CRUD"| CustomerDB
    Product -->|"CRUD"| ProductDB
    Pricing -->|"Prices, product projection and outbox"| PricingDB
    Order -->|"CRUD"| OrderDB
    Customer -->|"Customer change"| Broker
    Product -->|"Product change"| Broker
    Broker -->|"pricing subscription on product"| Pricing
    Pricing -->|"Price change"| Broker
    Order -->|"Order change"| Broker
    Broker -->|"democomp subscriptions on customer, product, pricing and order"| DemoComp
    DemoComp -->|"DemoComp entity events"| Broker
    Broker -->|"messages subscriptions on all topics"| Messages
    Messages -->|"Append and tail stream"| Valkey
    MessagesUI -->|"Relay event stream"| Messages
    DemoComp -->|"Fetch customer via GraphQL"| Customer
    DemoComp -->|"Fetch product ID via GraphQL"| Product
    DemoComp -->|"Fetch price-defined status via GraphQL"| Pricing
    DemoComp -->|"Fetch order via GraphQL"| Order
    DemoComp -->|"Write and query history"| DemoCompDB
    classDef customer fill:#fff8df,stroke:#b99a43,color:#20283e
    classDef product fill:#e8f7e9,stroke:#69a16e,color:#20283e
    classDef pricing fill:#fff1df,stroke:#e1c49b,color:#20283e
    classDef order fill:#fff0ef,stroke:#c6837d,color:#20283e
    classDef democomp fill:#eaf3ff,stroke:#7d9ec9,color:#20283e
    classDef messages fill:#f3edff,stroke:#9b85c9,color:#20283e
    class CustomerUI,Customer,CustomerDB customer
    class ProductUI,Product,ProductDB product
    class PricingUI,Pricing,PricingDB pricing
    class OrderUI,Order,OrderDB order
    class DemoCompUI,DemoComp,DemoCompDB democomp
    class MessagesUI messages
```

### GraphQL dependencies

Arrows point from the caller to the GraphQL service. The browser uses the DemoComp subscription through Traefik; Service Bus delivery is separate from these calls.

```mermaid
flowchart LR
    Browser["DemoComp browser"]
    CustomerUI["Customer frontend"]
    ProductUI["Product frontend"]
    PricingUI["Pricing frontend"]
    OrderUI["Order frontend"]
    DemoCompUI["DemoComp frontend"]
    Customer["Customer service"]
    Product["Product service"]
    Pricing["Pricing service"]
    Order["Order service"]
    DemoComp["DemoComp service"]
    Browser -->|"Subscriptions via Traefik"| DemoComp
    Seed["Seed service"]
    Seed -->|"Create demo customers"| Customer
    Seed -->|"Create demo products"| Product
    Seed -->|"Read prices; define first two of five"| Pricing
    Seed -->|"Create demo orders"| Order
    CustomerUI -->|"Customer queries and mutations"| Customer
    ProductUI -->|"Product queries and mutations"| Product
    PricingUI -->|"Price queries and mutations"| Pricing
    PricingUI -->|"Product names"| Product
    Pricing -->|"Changed product by ID"| Product
    OrderUI -->|"Orders and availableProducts"| Order
    Order -->|"Product catalog"| Product
    Order -->|"Defined prices"| Pricing
    DemoCompUI -->|"Customers, history, products and orders"| DemoComp
    DemoCompUI -->|"Customer details by source ID"| Customer
    DemoCompUI -->|"Order quantity by source ID"| Order
    DemoCompUI -->|"Product name by source ID"| Product
    DemoComp -->|"Customer by ID"| Customer
    DemoComp -->|"Product by ID"| Product
    DemoComp -->|"Price-defined status by ID"| Pricing
    DemoComp -->|"Order by ID"| Order
    classDef customer fill:#fff8df,stroke:#b99a43,color:#20283e
    classDef product fill:#e8f7e9,stroke:#69a16e,color:#20283e
    classDef pricing fill:#fff1df,stroke:#e1c49b,color:#20283e
    classDef order fill:#fff0ef,stroke:#c6837d,color:#20283e
    classDef democomp fill:#eaf3ff,stroke:#7d9ec9,color:#20283e
    class CustomerUI,Customer customer
    class ProductUI,Product product
    class PricingUI,Pricing pricing
    class OrderUI,Order order
    class Browser,DemoCompUI,DemoComp democomp
```

### Customer, product, pricing, order and DemoComp messages

Open `/messages` to see the topic and content of messages received on `customer`, `product`, `pricing`, `calculation`, `order` and `democomp`.
The `messages` service reads its own `messages` subscription on each topic,
independently of DemoComp, and appends every message to the Valkey stream
`messages:feed`, capped at the newest `MESSAGES_HISTORY_LIMIT` entries
(default 1000). It completes a message only after storing it, so a failed write
leaves the message on the subscription for a retry, and a per-delivery key keeps
redeliveries out of the stream. Replicas compete for deliveries and share the
stream, so the service scales horizontally and the history survives restarts.
`GET /messages/api/messages` returns the stored messages as JSON;
`GET /messages/api/events` streams a snapshot followed by live messages as
server-sent events, from whichever replica serves the request. The frontend
only renders the page and relays that event stream at `/messages/events`.
Messages published while the service was stopped are stored when it starts if
they are less than an hour old (the subscriptions' time to live). If receiving
from Service Bus or reading Valkey fails, the page shows the feed as
disconnected.

There is no separate broker dashboard. The emulator has no management UI or
metrics; in Azure, use the namespace's Service Bus Explorer and metrics in the
Azure portal.

### Creating a customer

This sequence shows the successful creation path. The customer frontend
supports creating, editing and deleting customers. The history page receives
live events when it is open.

```mermaid
sequenceDiagram
    actor User
    participant Proxy as Traefik
    box rgb(255, 248, 223) Customer application
    participant UI as Customer frontend
    participant Customer as Customer service
    participant CustomerDB as PostgreSQL customer schema
    end
    participant Bus as Azure Service Bus
    box rgb(234, 243, 255) DemoComp application
    participant DemoComp as DemoComp service
    participant HistoryDB as PostgreSQL democomp schema
    participant HistoryBrowser as Open history page
    participant HistoryUI as DemoComp frontend
    end

    User->>Proxy: Submit customer form
    Proxy->>UI: Forward HTMX request
    UI->>Customer: GraphQL createCustomer
    Customer->>CustomerDB: Insert customer
    CustomerDB-->>Customer: Customer record
    Customer->>Bus: Publish event type, entity type and ID
    Bus-->>Customer: Send accepted
    Customer-->>UI: Mutation response
    UI->>Customer: Query customer list
    Customer-->>UI: Customer list
    UI-->>Proxy: Updated page
    Proxy-->>User: Display customer list
    Note over Bus,DemoComp: Delivery is asynchronous
    Bus->>DemoComp: Deliver via democomp subscription
    DemoComp->>Customer: GraphQL customer by ID
    Customer-->>DemoComp: Customer data
    DemoComp->>HistoryDB: Store timestamped history and origin
    HistoryDB-->>DemoComp: Saved
    opt History page is open
        DemoComp-->>Proxy: GraphQL subscription result
        Proxy-->>HistoryBrowser: Forward event
        HistoryBrowser->>Proxy: Refresh history panel
        Proxy->>HistoryUI: Forward page request
        HistoryUI->>DemoComp: Query current customers
        DemoComp->>HistoryDB: Read latest records
        HistoryDB-->>DemoComp: Latest customer records
        DemoComp-->>HistoryUI: Current and deleted customers
        HistoryUI-->>Proxy: Updated page
        Proxy-->>HistoryBrowser: Replace history panel
    end
```

### Pricing lifecycle

The pricing frontend looks up names directly from the product API. The pricing
backend fetches product identifiers after durable event delivery; product names
are not replicated into its database. Product and price writes queue events in
the same transaction as the corresponding pricing changes. Publication and
DemoComp projection happen asynchronously.

```mermaid
sequenceDiagram
    actor User
    participant UI as Pricing frontend
    participant Product as Product service
    participant Pricing as Pricing service
    participant DB as PostgreSQL pricing schema
    participant Bus as Azure Service Bus
    participant DemoComp as DemoComp service
    participant HubDB as PostgreSQL democomp schema
    participant Order as Order service

    Product->>Bus: Publish product change (source product UUID)
    Bus->>Pricing: Deliver via pricing subscription
    Pricing->>Product: GraphQL product(id) identifiers and deleted flag
    Product-->>Pricing: id, productId, deleted
    Pricing->>DB: Store product projection; create missing price and outbox atomically
    Note over Pricing,DB: New price: price=0, defined=false
    DB-->>Pricing: Commit
    Pricing->>Bus: Complete product delivery
    Pricing->>DB: Read pending price event
    Pricing->>Bus: Publish price.created on pricing; remove outbox after confirmation
    Bus->>DemoComp: Deliver via democomp subscription
    DemoComp->>Pricing: GraphQL price(id) ID, number and defined status
    Pricing-->>DemoComp: Defined status, never the price value
    DemoComp->>HubDB: Store status and queue affected product updates atomically
    HubDB-->>DemoComp: Commit
    DemoComp->>Bus: Complete pricing delivery

    User->>UI: Open pricing
    UI->>Pricing: GraphQL prices
    Pricing-->>UI: Active product prices and defined flags
    UI->>Product: GraphQL products (productId, name)
    Product-->>UI: Product names
    UI-->>User: Prices joined with names by product number
    User->>UI: Save price (including zero)
    UI->>Pricing: GraphQL updatePrice(id, price)
    Pricing->>DB: Set price and defined=true; queue price.updated atomically
    DB-->>Pricing: Commit
    Pricing-->>UI: Updated price
    Note over Pricing,Bus: Outbox worker publishes asynchronously with retries
    Pricing->>Bus: Publish price.updated on pricing
    Bus-->>Pricing: Send accepted
    Pricing->>DB: Remove published outbox entry
    Bus->>DemoComp: Deliver pricing event
    DemoComp->>Pricing: GraphQL price(id) ID, number and defined status
    Pricing-->>DemoComp: defined=true
    DemoComp->>HubDB: Store status and queue affected product updates atomically
    HubDB-->>DemoComp: Commit
    DemoComp->>Bus: Complete pricing delivery
    Note over DemoComp,Bus: DemoComp outbox publishes product.updated; productChanged refreshes the UI

    Order->>Product: GraphQL products (productId, name)
    Product-->>Order: Active products
    Order->>Pricing: GraphQL prices (productnumber, price, defined)
    Pricing-->>Order: Current prices and flags
    Note over Order: availableProducts returns only products with defined=true
```

### Pricing database schema

`pricing.product` is a local projection of product identifiers and deletion state.
The dashed relationship joins `productnumber` logically; it is not a foreign key
to the product service or to the local projection. Several product records can
share a number. The outbox's `price_id` is a real foreign key to `pricing.price`.

```mermaid
%%{init: {"themeVariables": {"mainBkg": "#fff1df", "nodeBorder": "#e1c49b", "attributeBackgroundColorOdd": "#fff1df", "attributeBackgroundColorEven": "#fff8ef", "textColor": "#20283e"}}}%%
erDiagram
    price o|..o{ product : "logical product number match"
    price ||--o{ event_outbox : "queues changes"
    price {
        uuid id PK
        text productnumber UK
        double_precision price "default 0"
        boolean defined "default false"
        timestamptz created
        timestamptz updated
    }
    product {
        uuid id PK "source product UUID"
        text productnumber
        boolean deleted
        bigint stream_sequence
        timestamptz created
        timestamptz updated
    }
    event_outbox {
        bigserial sequence PK
        uuid id UK
        uuid price_id FK
        text operation
        jsonb trace_context
        timestamptz created
        timestamptz updated
    }
```

### DemoComp database schema

Customer history refers to the DemoComp customer ID. This history relationship is maintained by the application, not a database foreign key. Order customer and product references and customer-origin references are database foreign keys; an order's product reference can be unresolved.
The dashed price-to-product relationship is a logical match on
`price.productnumber = product.product_id`, not a foreign key. One price status
can apply to several product records sharing a business number. Missing status
is exposed as `Product.priceDefined = false`; no monetary value is stored here.

```mermaid
%%{init: {"themeVariables": {"mainBkg": "#eaf3ff", "nodeBorder": "#7d9ec9", "attributeBackgroundColorOdd": "#eaf3ff", "attributeBackgroundColorEven": "#f5f9ff", "textColor": "#20283e"}}}%%
erDiagram
    customer ||--o{ customer_origin : "has origins"
    customer ||--o{ customer_history : "has history"
    customer ||--o{ order : "has orders"
    product o|--o{ order : "matches product"
    price o|..o{ product : "logical product number match"
    customer {
        uuid id PK
        text email UK
        timestamptz created
        timestamptz updated
    }
    customer_origin {
        uuid origin_id PK
        uuid customer_id FK
        boolean deleted
        bigint stream_sequence
        timestamptz created
        timestamptz updated
    }
    customer_history {
        bigserial id PK
        uuid customer_id
        uuid origin_id
        text email
        text operation
        text origin
        timestamptz timestamp
        timestamptz created
        timestamptz updated
    }
    product {
        uuid id PK
        uuid source_id UK
        text product_id
        boolean deleted
        bigint stream_sequence
        timestamptz created
        timestamptz updated
    }
    price {
        uuid source_id PK
        text productnumber UK
        boolean defined "default false"
        bigint stream_sequence
        timestamptz created
        timestamptz updated
    }
    order {
        uuid id PK
        uuid origin_id UK
        uuid customer_id FK
        uuid product_id FK
        text product_origin_id
        boolean deleted
        bigint stream_sequence
        timestamptz created
        timestamptz updated
    }
    event_outbox {
        bigserial sequence PK
        uuid id UK
        text entity_type
        uuid entity_id
        text event_type
        jsonb trace_context
        timestamptz created
        timestamptz updated
    }
```

## Generelly

* Go is used for programming
* Docker is used for containerization
* Docker Compose is used for orchestration
* Dockerfiles with multi-stage builds are used for building images
* Go services and frontends use `log/slog` for structured logging
* Service Bus publishers log successful sends, and subscribers log each received delivery with its topic, CloudEvent metadata and payload
* The path for mounting is configurable
* Use https://cli.urfave.org/v3/examples/subcommands/basics/ for CLI parsing
* Use https://gqlgen.com/getting-started/ for GraphQL
* Use API first approach
* Each service has its own database with one schema named after it; table names are singular (`order` is quoted because it is reserved). The Go services manage their schemas with versioned migrations (see [Database migrations](#database-migrations)); the calculator creates its schema itself on startup
* Every service table has `created` and `updated` PostgreSQL `timestamptz` columns. Both default to the insertion time; a database trigger sets `updated` on every row update. They are not exposed by GraphQL. Customer `updated_at` and DemoComp history `timestamp` retain their existing meanings.

### Database migrations

The Go services with a database (customer, product, pricing, order, democomp and
seed) manage their schemas with [goose](https://github.com/pressly/goose):

* `migrations/` holds the service's migrations as numbered SQL files, embedded
  into the binary (`migrations/migrations.go`).
* `internal/migrate` applies the pending migrations on start, before the
  service does anything else. Every service has an identical copy; change them
  together. Replicas starting together take turns under a PostgreSQL advisory
  lock, so only the first one applies anything.
* goose records the applied versions in `goose.goose_db_version` in the
  service's database. That table is in a schema of its own because the apps'
  roles may not create tables in `public`.

To change a schema, add a file with the next number to the service's
`migrations/`, for example `00002_add_customer_note.sql`:

```sql
-- +goose Up
ALTER TABLE customer.customer ADD COLUMN note TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE customer.customer DROP COLUMN note;
```

Never edit a migration that has been deployed: goose would not run it again.
Each migration runs in one transaction. Wrap statements that contain
semicolons, such as function bodies, in `-- +goose StatementBegin` and
`-- +goose StatementEnd`. `go run github.com/pressly/goose/v3/cmd/goose@v3.30.2
-s -dir migrations create add_customer_note sql` creates an empty, numbered
file.

The first migration of every service, `00001_create_schema.sql`, creates its
schema. A database whose schema was created before the services used
migrations has to be emptied once by hand (`DROP SCHEMA <service> CASCADE`);
until then, the service stops at start because the schema already exists.

Tests that need PostgreSQL run when `TEST_DATABASE_URL` points to a database
whose user may create databases, for example
`TEST_DATABASE_URL=postgres://democomp:democomp@localhost:5432/postgres?sslmode=disable go test ./...`
with Compose running. Each test creates a database of its own with the
migrations applied (`internal/migrate/migratetest`) and drops it afterwards.
`migrations/migrations_test.go` checks that the migrations apply to an empty
database, that a second run changes nothing, and that they roll back and apply
again.

## Services

Services expose a GraphQL API with playground available at /api/graphql. The main path is configurable.
The playgrounds support schema introspection. DemoComp exposes
`currentCustomers`, which returns each customer's DemoComp-generated `id`,
source-system `originIds`, email and deletion status, including deleted customers.
`customerHistory(customerId: ID)` takes the DemoComp ID and returns all
recorded email changes for a customer; omit `customerId` to list the latest 500
entries across all customers. The `customerHistoryChanged` subscription emits the saved
history record over WebSocket using the `graphql-transport-ws` protocol.
Subscriptions provide live notifications, not a replay of past events; query
history after connecting or reconnecting to catch up.
`orders` returns internal and source order IDs, the source product identifier,
deletion status, and relationships to its customer and nullable product. `orderChanged`
notifies subscribers of order changes.

Customers also expose their associated `orders`, and each order exposes its linked `product`:

```graphql
query {
  currentCustomers {
    id
    email
    orders {
      id
      originId
      deleted
      product { id originId productId deleted }
    }
  }
}
```

The relationship includes deleted orders, consistent with the top-level `orders` query.
`product` is `null` when the product identifier is unresolved or ambiguous; product names
remain in the product service and are not stored by DemoComp. `Order.customer` provides the
reverse relationship. The internal customer and product foreign keys are not exposed as
order fields; select `customer { id }` or `product { id }` when needed.
Order quantities remain in the order service and are not stored or exposed by DemoComp.

### Service customer

* Uses PostgreSQL database schema "customer"
* Allows CRUD operations on customers
* A customer has a id, name, email and phone number
* Every time a customer is created, updated or deleted, a CloudEvent with type `com.democomp.customer.created|updated|deleted.v1`, source `urn:democomp:customer`, and `data.id` is sent on the `customer` Service Bus topic.
* Deletion marks the customer as `deleted`; deleted customers are excluded from `customers`, cannot be updated or deleted again, and remain retrievable by `customer(id:)` with their `deleted` flag so consumers can fetch their final data.

### Service product

* Uses PostgreSQL schema `product` and exposes `product(id:)` and `products`.
* Products have an internal UUID `id`, a user-editable `productId`, and a name.
* Create, update and soft-delete publish CloudEvents of type `com.democomp.product.created|updated|deleted.v1`, source `urn:democomp:product`, and `data.id` on the `product` subject.
* Deleted products remain retrievable by ID with `deleted: true`, but are excluded from the product list.

### Service order

* Uses PostgreSQL schema `order` and exposes `order(id:)` and `orders`.
* Orders have a UUID `id`, email, the product's business `productId`, and a positive integer `amount` (quantity). The product ID is a snapshot: changing or deleting a product does not change existing orders.
* Create, update and soft-delete publish CloudEvents of type `com.democomp.order.created|updated|deleted.v1`, source `urn:democomp:order`, and `data.id` on the `order` subject. Deleted orders remain retrievable by ID but are excluded from the order list.

### Service democomp

* Uses PostgreSQL database schema "democomp"
* Assigns each distinct email a DemoComp customer ID and stores all matching source customer IDs; email is the only customer attribute stored, with historic changes and timestamps
* Allows querying a customer's history by its DemoComp ID
* Listens on the topic "customer" as durable subscriber
* When receiving a message, it requests the customer's email and deletion status from the customer service and stores the email history with timestamp and origin. Because events contain no snapshot, rapid changes can cause multiple history records to contain the same later customer state.
* Consumes product events, fetches the product by source ID, and stores a DemoComp ID, source ID, business `productId` and deletion status without the product name. Current and deleted products are exposed via `products` and `productChanged`.
* Consumes order events, fetches the current order, assigns it an internal ID and stores its source ID. It matches the order email exactly to a DemoComp customer, creating an email-only customer when needed. Multiple customer-service records with the same email share that customer. When a source customer or order changes email, it is associated with the customer for the new email; the previous email's orders remain with that email. A customer is deleted only when it has no active source records or active orders.
* Publishes CloudEvents with source `urn:democomp:democomp`, type `com.democomp.<customer|product|order>.<created|updated|deleted>.v1`, and the DemoComp UUID in `data.id` on `democomp` for directly processed entities and affected customer or order relationships. Customer reactivation is an update; an order product reconciliation is an update. Each projection transaction records its events in an outbox, which retries publication after failures. CloudEvent `id` and `time` use the persisted outbox UUID and creation time, remaining stable across retries. Delivery is at least once; consumers should handle duplicates.
* Matches an order's recorded product business ID to an active product. The internal product reference remains null if there are zero or multiple matches and is reconciled when products change. The recorded business ID is retained even when a product is renamed or deleted.
* Serves the GraphQL subscriptions `customerHistoryChanged`, `productChanged` and `orderChanged` from every replica. Each replica consumes only its share of the messages, so each projection transaction announces the changed row with PostgreSQL `NOTIFY` on channel `democomp_changes` (delivered only on commit), and every replica `LISTEN`s on its own connection, loads the row and forwards it to its subscribers. While a replica reconnects its listener, its subscribers miss changes; the page shows them on its next load.

## Frontends

The customer, product, order and DemoComp frontends use HTMX. The messages frontend uses a
server-sent event stream for live updates.

The frontends use Pico CSS from jsDelivr and a shared stylesheet served by the
root frontend at `/assets/demo.css`. The landing page's visual overviews render
without JavaScript. The DemoComp frontend loads the `graphql-ws` client from
jsDelivr for live subscriptions. Pico CSS, HTMX and graphql-ws require
internet access in the browser.
Customer, product, order, DemoComp and messages pages have distinct light backgrounds.
The order form's product selectors use the product page's green to show their source.

### Frontend root

Shows a static HTML page with a description and links to the other frontends.

### Frontend democomp-frontend

* Shows email, DemoComp ID, origin IDs and associated orders for each customer in a combined active/deleted list. Customer IDs, order numbers and product IDs are green for active records and red for deleted records, with text labels.
* Fetches every associated source customer by origin ID from the customer service, including name, email, phone, update time and deletion status; source records are shown in the customer application's color. Customers created from orders can have no source customer record. Unavailable source records are indicated explicitly.
* Shows each order's source order number, current quantity from the order service and product name from the product service. The values use their source application colors. A missing or ambiguous product link is shown as unresolved; source-service failures are shown explicitly.
* Opens an individual history for each customer
* Shows current and deleted product identifiers; product names are not stored by DemoComp
* Uses a subscription to the democomp service to get updates when a customer is created, updated or deleted
* Shows a diagram of its GraphQL dependencies, database projection and consumed Service Bus message format.

### Frontend customer-frontend

* Lists customers and allows creating, editing and deleting them.
* Shows a diagram of its GraphQL backend, PostgreSQL customer schema and Service Bus customer message format.

### Frontend messages-frontend

* Lists received topics and message contents, live, from the messages service (`MESSAGES_API_URL`)

### Service messages

* Subscribes to the topics in `SERVICEBUS_TOPICS` (`customer`, `product`, `pricing`, `calculation`, `order` and `democomp`) with `SERVICEBUS_SUBSCRIPTION` and stores the messages in Valkey (`VALKEY_ADDRESS`)
* Serves `/messages/api/messages` (JSON) and `/messages/api/events` (server-sent events)

### Frontend product-frontend

* Lists products and allows creating, editing and deleting them.
* Shows a diagram of its GraphQL backend, PostgreSQL product schema and Service Bus product message format.

### Frontend order-frontend

* Lists orders and allows creating, editing and deleting them.
* Fetches the product catalog from the product service and lets users select products by name and business ID. Existing orders retain their recorded product ID if a product changes or is deleted.
* Shows a diagram of its product lookup, GraphQL backend, PostgreSQL order schema and Service Bus order message format.
