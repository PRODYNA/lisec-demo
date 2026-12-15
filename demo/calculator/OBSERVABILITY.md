# Calculator observability

This document describes the OpenTelemetry implementation in the C# calculator
backend and its C# Blazor Server frontend. It documents the configuration in this
repository, including limitations, rather than a generic deployment recipe.

## Contents

- [Architecture](#architecture)
- [How instrumentation was added](#how-instrumentation-was-added)
- [Distributed traces](#distributed-traces)
- [Metrics](#metrics)
- [Logs](#logs)
- [Configuration](#configuration)
- [Collector and OpenObserve](#collector-and-openobserve)
- [Running and verifying](#running-and-verifying)
- [Troubleshooting](#troubleshooting)
- [Operational considerations](#operational-considerations)

## Architecture

The application call path is:

```text
Browser
  -> Traefik
    -> calculator-frontend (ASP.NET Core / Blazor Server)
      -> calculator (ASP.NET Core / Hot Chocolate GraphQL)
        -> product GraphQL backend
        -> pricing GraphQL backend
```

The frontend calls only the calculator API. The calculator backend fetches
products and prices concurrently and joins them by case-sensitive business
product number. Non-empty calculations reload those sources. There is no
message consumer. The backend owns a PostgreSQL `calculator` schema for saved
calculation snapshots; calculation queries themselves do not write to it.
Save/list/delete operations access PostgreSQL through Npgsql.
Each new saved snapshot also commits a creation event to a PostgreSQL outbox.
A background publisher sends it to the Service Bus topic named by
`SERVICEBUS_PUBLISH_TOPIC` (`calculation` in Compose).
Calculator produces these messages but has no message consumer.

The telemetry path is separate:

```text
calculator and calculator-frontend
  -> OpenTelemetry .NET SDK
    -> OTLP/HTTP protobuf on otel-collector:4318
      -> OpenTelemetry Collector processors
        -> OTLP/HTTP to OpenObserve
          -> logs, metrics and traces
```

The Go product/pricing services and Traefik have their own instrumentation.
Calculator does not instrument their internals itself; it propagates context
that allows their spans to join the distributed trace.

## How instrumentation was added

### Source map

Paths below are relative to `demo/`.

| File | Responsibility |
| --- | --- |
| `calculator/Calculator.csproj` | Backend instrumentation dependencies |
| `calculator/Telemetry.cs` | Backend resource, trace, metric and log providers |
| `calculator/Program.cs` | Calls telemetry setup and enables Hot Chocolate diagnostics |
| `calculator/Catalog.cs` | Catalog/calculation spans, outcome counter and application logs |
| `calculator/CalculationStore.cs` | Snapshot validation, saved calculation SQL and persistence spans/logs |
| `calculator/CalculationPublisher.cs` | Retryable outbox publication, producer spans and messaging metrics |
| `calculator-frontend/CalculatorFrontend.csproj` | Frontend instrumentation dependencies |
| `calculator-frontend/Telemetry.cs` | Frontend resource, trace, metric and log providers |
| `calculator-frontend/Components/Pages/Home.razor` | UI-action spans, action counter and error logs |
| `calculator-frontend/CalculatorClient.cs` | Named GraphQL operations sent using instrumented HttpClient |
| `docker-compose.yaml` | Shared exporter environment and collector dependencies |
| `otel-collector/config.yaml` | OTLP receivers, processing and OpenObserve export |
| `openobserve/dashboards/democomp-services.dashboard.json` | Service selection using shared HTTP metrics |
| `calculator-frontend/tests/browser_test.py` | Browser interaction and real OTLP export verification |

### Dependencies

Both projects target .NET 11 and reference these packages at version **1.21.0**:

| Package | Purpose |
| --- | --- |
| `OpenTelemetry.Extensions.Hosting` | Registers SDK providers with the .NET dependency-injection and host lifecycle |
| `OpenTelemetry.Exporter.OpenTelemetryProtocol` | Exports traces, metrics and logs using OTLP |
| `OpenTelemetry.Instrumentation.AspNetCore` | Automatic incoming HTTP instrumentation |
| `OpenTelemetry.Instrumentation.Http` | Automatic outgoing HttpClient instrumentation |
| `OpenTelemetry.Instrumentation.Runtime` | .NET runtime metrics |

The backend also references `HotChocolate.AspNetCore` and
`HotChocolate.Diagnostics`, both at **15.1.22**. Diagnostics integrates GraphQL
execution with OpenTelemetry.
The backend also references `Npgsql.OpenTelemetry` **11.0.0**, which supplies
Npgsql and its tracing integration.
`Azure.Messaging.ServiceBus` **7.21.0** supplies the C# Service Bus client. Messaging
instrumentation is explicit application instrumentation, not HTTP auto-instrumentation.

### SDK-based automatic instrumentation, not a profiler agent

Both `Program.cs` files call `Telemetry.Configure(builder)` before building the
application. The setup registers:

```csharp
builder.Services.AddOpenTelemetry()
    .ConfigureResource(resource => resource.AddService(Name))
    .WithTracing(/* sources, automatic integrations, exporter */)
    .WithMetrics(/* meters, automatic integrations, exporter */);
```

Logging is registered separately using
`builder.Logging.AddOpenTelemetry(...)`.

ASP.NET Core and HttpClient instrumentation automatically observe framework
activities; individual routes and HTTP calls do not need custom tracing
handlers. .NET 11 also emits native activities/meters consumed by these
integrations and the explicitly registered meters.

This is **not** the separate OpenTelemetry .NET Auto-Instrumentation
CLR-profiler agent. No profiler installation, startup hook, or agent environment
variables are needed. Do not layer that agent over this configuration without
deliberately disabling overlapping instrumentation: duplicate providers and
exporters can produce duplicate telemetry.

Automatic HTTP instrumentation is only part of the solution. GraphQL execution
and server-side Blazor event callbacks require additional instrumentation to
show the meaningful work inside a request or circuit.

### Resource identity

Each service owns an independent `Telemetry.cs`. Its `Name` constant is used for
the service resource, custom `ActivitySource`, and custom `Meter`:

| Component | Resource `service.name` | Custom source/meter name |
| --- | --- | --- |
| Backend | `calculator` | `calculator` |
| Frontend | `calculator-frontend` | `calculator-frontend` |

The trace/metric provider and the logging provider both configure their service
resource. This is necessary because logging has a separate provider pipeline.
Default resource detection and `OTEL_RESOURCE_ATTRIBUTES` supply additional
attributes, including the Compose deployment environment.

Service names are explicitly set in code. Do not rely on `OTEL_SERVICE_NAME` to
rename these services; change the resource configuration if a different naming
policy is required. The implementation does not explicitly set a release version
or a stable deployment instance identifier.

## Distributed traces

### Framework and GraphQL spans

The trace providers register the custom source with `.AddSource(Name)`, incoming
HTTP instrumentation, outgoing HttpClient instrumentation and an OTLP exporter.
The backend additionally registers `.AddHotChocolateInstrumentation()`.

The GraphQL server enables:

```csharp
.AddInstrumentation(options => options.Scopes = ActivityScopes.All)
```

The two registrations serve different purposes: Hot Chocolate emits diagnostic
activities, and the tracing provider subscribes to them for export. GraphQL
request execution, parsing/validation and resolver scopes can therefore appear
beneath the HTTP span. The exact names and attributes are owned by Hot Chocolate
15.1.22 and can change when that dependency is upgraded.

The frontend sends named operations:

- `CalculatorProducts`: loads the product list.
- `CalculateTotals`: requests a calculation.

These names make GraphQL operations easier to identify than anonymous queries.
Transport status alone is not enough to determine success: GraphQL can return
HTTP 200 with an `errors` array.

### Application spans

The application uses `System.Diagnostics.ActivitySource`. Each `using var`
activity is disposed when its operation finishes, including asynchronous work.
`Activity.Current` flows across `await`; outgoing calls become children of the
current operation.

| Service | Span | Scope |
| --- | --- | --- |
| Frontend | `View calculator products` | Initial product load or explicit reload |
| Frontend | `Change calculator amount` | Amount validation and calculator API request |
| Backend | `Load calculator catalog` | Concurrent source calls, response validation and join |
| Backend | `Calculate totals` | Input validation, catalog load and decimal calculation |
| Frontend | `View saved calculations` | Loading saved entries independently of the live catalog |
| Frontend | `Save calculator snapshot` | Save mutation and local saved-list update |
| Frontend | `Delete calculator snapshot` | Delete mutation and local saved-list update |
| Backend | `Save calculation` | Validating a signed token and inserting its immutable snapshot |
| Backend | `List saved calculations` | Reading saved snapshots, newest first |
| Backend | `Delete saved calculation` | Validating a UUID and permanently deleting its snapshot |

The backend trace provider registers `.AddNpgsql()` and its metric provider
subscribes to the `Npgsql` meter. Database calls are instrumented automatically.
SQL uses parameters; the application does not enable bound-parameter logging.
The store logs save/delete results and persistence failures inside its activities.
`PERSISTENCE_UNAVAILABLE`, `INVALID_SNAPSHOT` and `INVALID_ID` are explicit
GraphQL errors, with error span status and corresponding application logs.

`Calculate totals` includes `calculator.line.count`, the number of input items.
Custom spans intentionally do not attach product names, identifiers, entered
amounts, unit prices or totals as tags.

An illustrative hierarchy for a valid non-empty calculation is:

```text
Change calculator amount                         [calculator-frontend]
  HTTP POST calculator GraphQL                   [calculator-frontend]
    HTTP request                                 [calculator]
      GraphQL execution / resolver scopes         [calculator]
        Calculate totals                         [calculator]
          Load calculator catalog                [calculator]
            HTTP POST product GraphQL            [calculator]
              HTTP / GraphQL / database work     [product]
            HTTP POST pricing GraphQL            [calculator]
              HTTP / GraphQL / database work     [pricing]
```

Framework scope names and nesting may add levels to this diagram. Product and
pricing calls overlap in time because the backend uses `Task.WhenAll`; adding
their durations does not represent the elapsed time of the parent.

An empty `items` list returns total zero without calling source backends. Initial
frontend loading also constructs zero line totals after fetching the catalog;
it does not issue a separate calculation query until amounts change.

### Blazor circuit boundaries

Blazor Server maintains a SignalR/WebSocket circuit. An amount change is not a
new browser HTTP POST to the GraphQL endpoint. The callback executes in the
frontend process and creates an explicit application activity, which parents
the server-to-server calculator HTTP request.

There is no OpenTelemetry JavaScript browser SDK in this implementation. Do not
expect browser rendering, typing latency or every SignalR frame to have spans.
Also do not assume every later circuit action belongs to the initial page-load
trace or Traefik request. An action starts a new trace if there is no current
parent. The important supported boundary is action -> calculator -> sources.

The frontend uses a revision counter to ignore outdated responses. Rapid edits
can still execute and export multiple calculations; discarded UI responses are
not automatically cancelled or labelled as discarded in telemetry.

### Context propagation and sampling

Incoming HTTP instrumentation extracts W3C context, and outgoing HttpClient
instrumentation propagates it in `traceparent` and, when present, `tracestate`.
Default OpenTelemetry propagation also supports baggage. The application does
not manually copy those headers. The browser integration test verifies
`traceparent` on both source requests and shared trace IDs between frontend and
backend spans.

No sampler is selected in application code. The SDK default is parent-based
always-on sampling: root traces are sampled, while incoming sampling decisions
are respected. Override sampling with `OTEL_TRACES_SAMPLER` and, for ratio-based
sampling, `OTEL_TRACES_SAMPLER_ARG`.

Sampling applies to traces, not the action/outcome counters or log filtering.
With no active recording listener, `StartActivity` may return null; application
code uses null-safe tagging and status updates so calculation does not depend on
trace recording.

### Errors and cancellations

The application explicitly marks custom spans with `ActivityStatusCode.Error`
for handled failures. Hot Chocolate diagnostics supplies GraphQL-level error
instrumentation, while HttpClient observes transport failures.

| Condition | Backend GraphQL code | Application treatment |
| --- | --- | --- |
| Source HTTP/GraphQL failure, invalid source data or timeout | `SOURCE_UNAVAILABLE` | Catalog error span and error log |
| Negative amounts or duplicate product IDs | `INVALID_ITEMS` | Calculation error span and warning log |
| Unknown product UUID | `PRODUCT_UNAVAILABLE` | Calculation error span and warning log |
| Product has no defined price | `PRICE_UNDEFINED` | Calculation error span and warning log |
| Decimal arithmetic overflow | `CALCULATION_OVERFLOW` | Calculation error span and warning log |

GraphQL type coercion can reject requests before the application resolver is
called; those failures are visible in GraphQL diagnostics but do not increment
the custom calculation counter.

Frontend invalid input marks the UI span as erroneous and logs a warning without
calling calculator. API failures mark the UI span as erroneous, log an error and
show a user-visible failure rather than retaining a success-shaped total.

Caller/lifetime cancellation is not treated as an ordinary source outage. The
backend rethrows caller cancellation; the frontend ignores completion after its
component lifetime ends. Such exits are not guaranteed to increment outcome
counters or be marked as application errors.

### Saved-calculation messaging

Saving a new signed snapshot inserts its calculation and an outbox row in one
database transaction. The outbox captures the current save span's W3C
`traceparent` and optional `tracestate` as JSONB; baggage is not persisted.
Idempotent saves reuse the calculation UUID and do not create additional events.

The hosted publisher creates the `CALCULATIONS` stream on `calculation`,
then polls the outbox in sequence order. A PostgreSQL transaction advisory lock
and the outbox lookup run inside an OpenTelemetry `SuppressInstrumentationScope`,
including connection/transaction setup and empty-poll commits. This prevents
parentless database spans on every idle poll. Suppression ends before the
`calculation publish` span starts, retaining message-publication tracing and
the subsequent outbox deletion and commit spans. The advisory lock
serializes publishers. The row remains locked until Service Bus
accepts the message and the row deletion is committed. Failed publishes or database
operations are logged and retried after a one-second delay; idle polls also
wait one second. Committed events survive calculator restarts and broker outages.

Each attempt restores the stored trace context and creates a
`<topic> publish` span (`calculation publish` in Compose) with producer kind,
`messaging.system=servicebus` and `messaging.destination.name=<topic>`. The producer
context is attached to both message application properties and CloudEvent extensions. The Go messages frontend extracts
the extension context, so its `calculation process` span can continue that trace.
The broker itself is not an instrumented span source.

The event contract is:

```json
{
  "specversion": "1.0",
  "id": "<outbox-event-uuid>",
  "source": "urn:democomp:calculator",
  "type": "com.democomp.calculation.created.v1",
  "subject": "calculation/<saved-calculation-uuid>",
  "time": "<outbox-created-utc-time>",
  "datacontenttype": "application/json",
  "data": {"id": "<saved-calculation-uuid>"},
  "traceparent": "<producer-context>"
}
```

The Service Bus `ContentType` is `application/cloudevents+json`, `Subject` is the
CloudEvent subject, and `MessageId` equals the stable outbox event UUID; retries
retain the event ID and timestamp, while producer span IDs may differ. Topic
duplicate detection is bounded by its window (5 minutes in the emulator, 10 in Azure); delivery is at least once, not globally exactly once. Downstream consumers
must handle duplicate event IDs.

Deleting a calculation does not delete its queued creation event or publish a
deletion event. The outbox deliberately has no foreign key to the calculation:
delivery must still succeed after deletion. A consumer may receive an ID that
no longer has a saved calculation. Successful Save means the snapshot and event
are durably committed; it does not wait for delivery to Service Bus.

Publication failures mark producer spans as errors and are explicitly logged.
`calculator.calculations.produced` increments after acknowledged publication
and successful outbox removal. `messaging.operation.duration` records each
publish attempt in seconds with system, destination and operation dimensions.
It includes publication and outbox-removal work, not the age of queued events.
Idle polls/stream management do not increment produced counters. There is no
outbox-depth/age gauge or publisher-readiness health endpoint currently.

### Health probes

Incoming trace instrumentation filters requests whose current path is exactly
`/health`. This is not a general exclusion for `/healthz`, `/ready`, assets,
playground requests or all health-like paths.

The filter is configured on tracing, not metrics or logging. Health requests can
still contribute HTTP metrics and ASP.NET Core logs. Do not assume the broader
Go-service probe exclusions documented elsewhere apply to these C# services.

## Metrics

### Framework and runtime metrics

Both services register ASP.NET Core, HttpClient and runtime instrumentation.
They also subscribe to native meters:

- `Microsoft.AspNetCore.Hosting`
- `Microsoft.AspNetCore.Server.Kestrel`
- `System.Net.Http`

The frontend additionally subscribes to:

- `Microsoft.AspNetCore.Components`
- `Microsoft.AspNetCore.Components.Server.Circuits`

These provide framework HTTP, connection, runtime and available component/circuit
metrics. Subscribing to a meter does not synthesize every possible instrument;
the exact emitted set depends on .NET/package versions and exercised operations.

The integration test verifies `http.server.request.duration`,
`http.client.request.duration` and runtime metric names for both services.
HTTP duration instruments use the .NET semantic-convention units, typically
seconds. Runtime telemetry includes information such as garbage collection,
memory and thread-pool behaviour; consult the exported instrument descriptions
for exact units and dimensions.

### Application counters

| Instrument | Service | Unit | Dimension | Meaning |
| --- | --- | --- | --- | --- |
| `calculator.calculations` | Backend | `{calculation}` | `outcome` | Resolver-level calculation attempts with an accounted outcome |
| `calculator.ui.actions` | Frontend | `{action}` | `action` | Product loads and amount-change callbacks |
| `calculator.persistence.operations` | Backend | `{operation}` | `operation` | Completed save/delete calls (`save`, `delete`) |

Backend outcome values:

- `success`: a completed calculation, including an empty list.
- `invalid`: negative amounts or duplicate input IDs.
- `overflow`: decimal calculation overflow.
- `error`: GraphQL exceptions during source loading or product/price validation.

Frontend action values:

- `load`: initial load or explicit reload.
- `calculate`: every amount-change callback, including invalid input.
- `save`: a save-button operation.
- `delete`: a delete-button operation.

Listing saved calculations has its own span but does not increment the UI-action
counter. Idempotent saves and deletes of already-missing IDs still count completed
persistence calls; this is not a row-change counter. Npgsql metrics describe
available connection/pool/database instruments rather than stored price values.

The frontend counter is not a count of successful backend requests. The backend
counter is not a count of HTTP requests: introspection, product queries, schema
validation failures and cancellations have different paths. No custom duration
histogram, catalog-size gauge, price-value gauge or success counter for UI
actions is implemented.

These labels have deliberately bounded cardinality. Do not put product UUIDs,
prices, quantities, trace IDs or circuit IDs into metric dimensions.

### Export and dashboard naming

The SDK exports metrics periodically. Compose sets the interval to **10 seconds**.
Very short observations may occur before the first metric export.

OpenObserve's Prometheus-style names normalize dots to underscores and expose
histogram series, for example:

```text
http.server.request.duration -> http_server_request_duration_count
calculator.calculations      -> calculator_calculations
calculator.ui.actions        -> calculator_ui_actions
```

Resource attributes are also normalized, such as `service.name` -> `service_name`
and `deployment.environment.name` -> `deployment_environment_name`. Inspect
actual stored series before constructing queries because exporter/backend
normalization and unit suffix behaviour can differ.

The services dashboard selects services from
`http_server_request_duration_count`, rather than `go_goroutine_count`, so the
C# services can appear once they handle requests and export metrics. Go runtime
panels still apply only to Go services. Shared duration panels may combine
frameworks with different instrument units or histogram boundaries; check units
before comparing latency across Go and .NET.

## Logs

Both services register JSON console logging and an OpenTelemetry logging
provider. These are parallel outputs: the Collector receives OTLP log records,
not a scrape of Docker stdout.

The OpenTelemetry logger enables:

```csharp
options.IncludeFormattedMessage = true;
options.IncludeScopes = true;
```

It also assigns the service resource and adds an OTLP exporter. Logs include
severity, category, message/state information and available scope data.
Exceptions passed to `ILogger` are represented in exception information.

When a log is written inside an active activity, the OpenTelemetry record
contains its trace ID and span ID. For example, a source failure is logged
inside `Load calculator catalog`; a corresponding frontend failure is logged
inside `Change calculator amount`. These records can be correlated with traces
without embedding trace IDs into the formatted message manually.

Logs emitted outside an activity, such as some startup messages, need not have
trace context. Sampling or backend retention can also leave a log referencing
a trace that is not available for inspection.

The implementation does not configure custom logging-level filters.
ASP.NET Core hosting/routing and application logging therefore follow the
normal .NET logging configuration/defaults. Instrumenting an operation does not
automatically emit an application success log for it.

## Configuration

### Compose defaults

Both calculator services merge the same YAML environment anchor:

```yaml
x-telemetry-environment: &telemetry-environment
  OTEL_EXPORTER_OTLP_ENDPOINT: http://otel-collector:4318
  OTEL_EXPORTER_OTLP_PROTOCOL: http/protobuf
  OTEL_METRIC_EXPORT_INTERVAL: "10000"
  OTEL_RESOURCE_ATTRIBUTES: deployment.environment.name=local
```

Each service depends on `otel-collector` with `condition: service_started`.
This supplies startup order, not proof that the collector or OpenObserve is
ready to accept exports.

The application HTTP port and API URLs are independent of telemetry:

| Setting | Backend default | Frontend default |
| --- | --- | --- |
| `HTTP_PORT` | `8080` | `8080` |
| `DATABASE_URL` | `Host=localhost;Database=calculator;Username=democomp;Password=democomp;Search Path=calculator` | Not used |
| `SERVICEBUS_CONNECTION_STRING` | Required (emulator in Compose; `.env` with `docker-compose.azure.yaml`) | Not used |
| `SERVICEBUS_PUBLISH_TOPIC` | Required (`calculation` in Compose) | Not used |
| `MAIN_PATH` | `/calculator/api` | `/calculator` |
| `PRODUCT_API_URL` | `http://product:8080/product/api/graphql` | Not used |
| `PRICING_API_URL` | `http://pricing:8080/pricing/api/graphql` | Not used |
| `CALCULATOR_API_URL` | Not used | `http://calculator:8080/calculator/api/graphql` |

Both source and calculator HttpClients have **10-second timeouts**. This is an
application-request timeout, not an OTLP-export timeout.
Compose overrides the database host to `postgres` and waits for PostgreSQL health
before starting calculator. Startup creates the schema/table with idempotent SQL,
retries database failures up to 30 attempts, and fails startup if initialization
cannot complete. Database connection strings are not logged by application code.
Compose also waits for the Service Bus emulator's health endpoint before starting calculator. The background
publisher retries later outages without turning a committed Save into an API
failure; consumers see publication asynchronously.

### Environment controls

The exporter/provider packages process standard supported OpenTelemetry
environment settings. Important controls include:

| Variable | Purpose |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Common destination for all signals |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` or `grpc` |
| `OTEL_EXPORTER_OTLP_HEADERS` | Common exporter headers; treat authentication values as secrets |
| `OTEL_EXPORTER_OTLP_TIMEOUT` | Export timeout in milliseconds |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | Trace-specific destination |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | Metric-specific destination |
| `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` | Log-specific destination |
| `OTEL_RESOURCE_ATTRIBUTES` | Comma-separated resource attributes |
| `OTEL_TRACES_SAMPLER` | Trace sampling policy |
| `OTEL_TRACES_SAMPLER_ARG` | Argument for policies such as ratio sampling |
| `OTEL_METRIC_EXPORT_INTERVAL` | Periodic metric export interval in milliseconds |
| `OTEL_BSP_SCHEDULE_DELAY` | Batch-span export scheduling delay in milliseconds |
| `OTEL_BLRP_SCHEDULE_DELAY` | Batch-log export scheduling delay in milliseconds |

The SDK/exporters also support signal-specific protocol, header and timeout
settings; these override corresponding common exporter settings. Refer to the
pinned package documentation when using additional settings.

For OTLP/HTTP the common endpoint is a base URL: the exporter appends
`/v1/traces`, `/v1/metrics` and `/v1/logs`. Signal-specific endpoints should
include their complete signal path. Do not set the common endpoint to
`http://otel-collector:4318/v1/traces`, which would misconfigure the other signals.

Use `http://otel-collector:4318` from containers on the Compose network and
`http://localhost:4318` from a process running on the host.
`localhost` inside calculator refers to that container, not the collector.

For OTLP/gRPC use protocol `grpc` with `http://otel-collector:4317` in Compose
or `http://localhost:4317` on the host. Do not mix a gRPC protocol with the HTTP
receiver port.

No explicit exporter protocol or endpoint is set in `Telemetry.cs`. Outside
Compose, set these environment values deliberately; the exporter defaults
target a local collector rather than the Docker DNS name.

Changing environment variables requires restarting the process. Compose's YAML
values are literals, not `${...}` substitutions: merely exporting a different
`OTEL_*` value in the host shell does not replace them.

### Example Compose override

Create an override file outside committed configuration, for example
`demo/compose.telemetry.override.yaml`:

```yaml
services:
  calculator:
    environment:
      OTEL_TRACES_SAMPLER: parentbased_traceidratio
      OTEL_TRACES_SAMPLER_ARG: "0.25"
      OTEL_RESOURCE_ATTRIBUTES: deployment.environment.name=local,service.version=local
  calculator-frontend:
    environment:
      OTEL_TRACES_SAMPLER: parentbased_traceidratio
      OTEL_TRACES_SAMPLER_ARG: "0.25"
      OTEL_RESOURCE_ATTRIBUTES: deployment.environment.name=local,service.version=local
```

From `demo/`, apply it with:

```sh
docker compose -f docker-compose.yaml -f compose.telemetry.override.yaml up -d calculator calculator-frontend
```

Parent-based sampling respects a sampled upstream parent; a 25% root ratio
does not guarantee 25% of all calculator requests when Traefik or another caller
already made a sampling decision. Coordinate sampling across services.

### Example host process

After publishing the backend, start it from its publish directory:

```sh
cd demo/calculator/bin/Release/net11.0/publish
OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 \
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \
OTEL_RESOURCE_ATTRIBUTES=deployment.environment.name=local \
HTTP_PORT=8081 \
PRODUCT_API_URL=http://localhost:8080/product/api/graphql \
PRICING_API_URL=http://localhost:8080/pricing/api/graphql \
dotnet Calculator.dll
```

For a host-run frontend set a separate `HTTP_PORT` and
`CALCULATOR_API_URL=http://localhost:8081/calculator/api/graphql`. Run from its
publish directory too, so production Blazor static assets are available.

## Collector and OpenObserve

The collector accepts both OTLP transports:

| Receiver | Container endpoint | Published host endpoint |
| --- | --- | --- |
| gRPC | `0.0.0.0:4317` | `127.0.0.1:4317` |
| HTTP | `0.0.0.0:4318` | `127.0.0.1:4318` |
| Collector health | `0.0.0.0:13133` | `127.0.0.1:13133` |

Its pipelines in `otel-collector/config.yaml` are:

| Signal | Processing chain |
| --- | --- |
| Traces | OTLP receiver -> memory limiter -> batch -> OpenObserve |
| Metrics | OTLP and infrastructure receivers -> memory limiter -> batch -> OpenObserve |
| Logs | OTLP receiver -> memory limiter -> health/access-log filter -> batch -> OpenObserve |

The memory limiter checks every second with a 256 MiB limit and a 64 MiB spike
limit. The batch processor has a one-second timeout and a send batch size of
1024. These settings apply to the shared collector, not just calculator.
Every signal pipeline also uses `resource/demo` to set
`deployment.environment.name=local`, overriding incoming environment values.
The value comes from `DEPLOYMENT_ENVIRONMENT` (`demo` when unset).
This consistently tags all demo telemetry, including Traefik and infrastructure
metrics, for both destinations; Datadog maps it to `env:local`.

The default [EU Datadog configuration](../README.md#additional-datadog-export-eu)
merges `otel-collector/datadog.yaml` through `docker-compose.yaml`.
It adds separate OTLP/HTTP pipelines for **traces, logs and metrics** to
`https://otlp.datadoghq.eu`, authenticated with `DD_API_KEY`. OpenObserve still
receives all three signals through the unchanged pipelines above. Datadog-only
environment resource detection adds `DD_HOST_NAME` without overwriting incoming
attributes. No application settings change, no Datadog Agent is installed, and
application and infrastructure metrics are exported to both destinations.
Datadog's pipeline converts cumulative metrics to delta temporality and maps
resource/scope metadata to metric tags; OpenObserve's pipeline is unchanged.
The exporter sets `compute_stats: "true"` so Datadog's traces intake generates
APM trace statistics for service discovery and service pages. No `span_metrics`
connector is used, and HTTP-metric-based trace-stat calculation stays disabled
to avoid double counting. OpenObserve receives no `compute_stats` header.
Required credentials and startup commands are documented in the linked section.

The log filter matches particular Go-style health access messages and Traefik
observability-route logs. It does not generally remove all ASP.NET Core health
or hosting messages.

The exporter uses:

```yaml
endpoint: http://openobserve:5080/observability/api/default
headers:
  stream-name: default
```

The collector adds Basic authentication through its
`basicauth/openobserve` extension using `OPENOBSERVE_EMAIL` and
`OPENOBSERVE_PASSWORD`. Calculator does not receive these credentials; it sends
telemetry to the collector.

OpenObserve stores telemetry in its own volume; calculator snapshots are stored
separately in PostgreSQL's volume. Access the demo UI through
`http://localhost:8080/observability`. Its automatic demo login exposes
administrative access to anyone who can reach the demo; do not expose it publicly.

Export has multiple asynchronous stages: SDK batching/periodic metrics,
collector batching, and backend ingestion. An immediately executed query may
not yet show the latest event.

## Running and verifying

Commands in this section run from `demo/`.

### Start and inspect the stack

```sh
docker compose up -d --build
docker compose ps
docker compose logs --tail 50 calculator calculator-frontend otel-collector
curl -fsS http://localhost:13133/
```

Open the calculator at `http://localhost:8080/calculator/` and the schema
playground at `http://localhost:8080/calculator/api/graphql`.

Change an amount for a defined-price product. In OpenObserve:

1. Find traces for `calculator-frontend` and the `Change calculator amount` span.
2. Follow the same trace into calculator, then its product and pricing calls.
3. Inspect HTTP, runtime and application metric series for both service names.
4. Use trace/span identifiers to correlate failure logs with the relevant spans.

A direct backend request is also useful:

```sh
curl -fsS http://localhost:8080/calculator/api/graphql \
  -H 'Content-Type: application/json' \
  -H 'traceparent: 00-0123456789abcdef0123456789abcdef-0123456789abcdef-01' \
  -d '{"query":"query ObserveCatalog { products { id productId name price } }"}'
```

This diagnostic request supplies a sampled parent. Find the provided trace ID
in the trace backend. Use fresh IDs for real traffic; fixed IDs are only useful
for a small manual check. Inspect the GraphQL response's `errors` field as well
as its HTTP status.

### API integration test

Both test suites require `DATABASE_URL` set to a dedicated empty PostgreSQL
database. They initialize the calculator schema and exercise saving/deletion.
Never run them against a database containing useful saved calculations.

```sh
dotnet publish calculator/Calculator.csproj -c Release
dotnet publish calculator-frontend/CalculatorFrontend.csproj -c Release
node --test calculator/tests/api.test.cjs
```

The API test verifies schema/introspection, the playground, source API joins,
current-price calculation, error contracts, frontend static assets and SignalR
negotiation. It does not by itself assert all telemetry signals.

### Browser and OTLP integration test

```sh
python3 -m venv .venv
.venv/bin/pip install -r calculator-frontend/tests/requirements.txt
.venv/bin/playwright install chromium
.venv/bin/python calculator-frontend/tests/browser_test.py
```

Publish both services first. The test starts published processes with temporary
ports, mock product/pricing backends and a local OTLP/HTTP receiver. It decodes
real protobuf export requests for all three signals rather than inspecting
console output.

The test sets 200 ms metric, span-batch and log-batch scheduling intervals,
`always_on` sampling and `deployment.environment.name=test`. It waits for
asynchronous exports before checking trace relationships.

Assertions cover:

- Live amount changes, exact totals, zero/undefined prices and price refresh.
- Invalid input, source failure, recovery, reload reset and escaped product names.
- Both services exporting traces, metrics and logs.
- HTTP duration and runtime metrics plus the custom counters.
- Hot Chocolate diagnostic scopes.
- UI-action/backend calculation spans sharing a trace ID.
- W3C context on product and pricing HTTP requests.
- Error spans and trace-correlated error log records.
- Snapshot save, immutable prices despite source changes, reload survival and deletion.
- Persistence operation metrics and Npgsql trace scopes.

Mock source services do not emit their own spans, and this test does not run
Traefik or the real OpenObserve storage pipeline. It verifies calculator-side
propagation and OTLP export, not every infrastructure integration.

The messaging test additionally requires Docker and the `azure-servicebus` dependency
included in the Python test requirements:

```sh
.venv/bin/python calculator/tests/events_test.py
```

It creates its own temporary Service Bus emulator and SQL Edge containers, uses the
dedicated test database, validates structured CloudEvents, `MessageId` and W3C
properties, checks that repeated saves publish only once, and stops/restarts its
broker to verify outbox recovery. Because the emulator starts empty, it then checks
that the event committed during the outage is published exactly once, including
after the calculation was deleted. It does not touch the demo's emulator.

## Troubleshooting

| Symptom | Checks |
| --- | --- |
| No signals from either service | Confirm both containers' effective `OTEL_*` environment, collector reachability and protocol/port pairing. Check collector logs and backend credentials. |
| Logs in Docker but not OpenObserve | Console logging and OTLP are independent. Check the log exporter and collector logs pipeline; stdout visibility is not proof of log export. |
| Metrics appear late | Allow at least the 10-second metric interval plus collector/backend ingestion time. Generate actual HTTP traffic. |
| Calculator absent from service selector | Generate requests and inspect `http_server_request_duration_count`; ensure the updated dashboard was provisioned. Go runtime panels will not list .NET runtime data. |
| HTTP spans but no GraphQL scopes | Check both backend `.AddInstrumentation(...)` and `.AddHotChocolateInstrumentation()` registrations and matching Hot Chocolate package versions. |
| HTTP spans but no UI actions | Blazor events are circuit callbacks, not individual browser HTTP requests. Check explicit `ActivitySource` spans and `.AddSource(Name)` registration. |
| Missing parent/child relationships | Check `traceparent` at service boundaries, upstream sampling and whether the current action has an active parent. Do not assume a later action belongs to initial page navigation. |
| Duplicate spans or records | Check for an additional CLR-profiler auto-instrumentation agent, duplicate provider/exporter registration or overlapping collectors. |
| HTTP 200 with an apparent failure | Inspect the GraphQL `errors` array and application span status; use application outcome metrics instead of HTTP status alone. |
| Calculator page loads but no inputs appear | Inspect the Blazor script and SignalR/WebSocket requests before diagnosing telemetry. A disconnected circuit cannot run UI callbacks. |
| Blazor script returns 404 in Docker | Verify `/app/wwwroot/_framework/blazor.web.js`. The frontend Dockerfile copies Razor sources before restore so a clean build discovers required static assets. |
| Local build works but published process does not | Publish and run from the publish directory. Validate copied schema and frontend static assets, not just compilation. |
| Trace-linked logs but no corresponding trace | Check sampling, export delays, exporter failures and independent log/trace retention. |
| Different latency scales between Go and .NET | Inspect histogram units and backend normalization before comparing or aggregating framework metrics. |

No application health endpoint proves telemetry delivery: `/health` only proves
the HTTP service is responding. Collector health also does not prove successful
OpenObserve authentication or ingestion.

## Operational considerations

### Privacy and cardinality

Custom telemetry avoids business identifiers and monetary values in tags or
metric labels. This is not a blanket guarantee that all exported data is free
of sensitive information:

- HTTP instrumentation records destination/route metadata according to its
  package behaviour.
- Hot Chocolate diagnostics can expose operation/document/resolver information.
  `ActivityScopes.All` enables detailed scopes; it is not a request-data
  redaction policy.
- Logs can contain exception messages, and enabled logging scopes can carry
  additional application state.
- W3C baggage is propagation data, not a safe place for secrets.

Do not add raw GraphQL variables, prices, product data, authorization headers or
credentials to telemetry without an explicit data-handling policy. Add
collector redaction/filtering and retention controls before using sensitive data.

### Cost and performance

Detailed GraphQL scopes increase span count, especially for larger product lists.
Each valid UI change sends a new calculator query, which reloads both sources.
Rapid typing can therefore generate substantial HTTP traffic and telemetry.
Sampling, reduced GraphQL scopes or a deliberately designed debounce policy may
be appropriate outside the demo. Changing those behaviours requires code or
configuration changes; they are not implemented implicitly.

Metrics dimensions are bounded, but framework and GraphQL attributes still need
review when upgrading packages or expanding the schema.

### Export reliability and shutdown

The providers are owned by the .NET host and are disposed during graceful
shutdown. Standard exporters batch work asynchronously and attempt delivery;
they are not a durable audit log and have no application-owned disk queue.
Collector outages, full queues, abrupt termination or failed ingestion can lose
telemetry. A failed export does not intentionally fail a business calculation.
This SDK export limitation is separate from business-event reliability:
calculation events use the durable PostgreSQL outbox described above.

Compose provides a 25-second stop grace period for both services. Prefer graceful
stops so providers can complete shutdown/flush processing; forced termination
does not guarantee export of queued records.

### Production boundary

This setup is designed for the demo. Its collector transport is plaintext on a
local Docker network, the host receiver ports are loopback-bound, and the
playground/introspection are enabled. Production deployment needs explicit
decisions about TLS, exporter authentication, collector access, schema exposure,
sampling, redaction, retention, resource identity and operational alerts.

Framework Data Protection files used by Blazor are unrelated to OpenTelemetry
and protect framework payloads. The backend also uses Data Protection to sign
unsaved calculation snapshots: a save accepts only a server-issued result, not
client-supplied prices, names or totals. Snapshot payloads contain a UUID used for
idempotent saves. If backend keys disappear when its container is replaced,
unsaved tokens become invalid and users must calculate again; saved database
snapshots remain readable without keys. Framework keys' container
lifetime and key-management policy require a separate decision if the frontend
or backend is scaled or deployed beyond the demo.

The `calculator.calculation` table stores immutable snapshot JSONB, a UUID and
creation/update timestamps. Saving does not call product/pricing again, so the
displayed result is preserved even if sources change before Save is clicked.
Delete removes the row permanently. There is no update API, user ownership or
authentication: this demo's saved entries are shared by all clients, who may
delete them by default. PostgreSQL storage/backups, access control and retention
are separate from telemetry configuration.

## Further reading

- [Demo observability and running instructions](../README.md#observability)
- [Backend telemetry configuration](Telemetry.cs)
- [Frontend telemetry configuration](../calculator-frontend/Telemetry.cs)
- [Collector configuration](../otel-collector/config.yaml)
- [OpenTelemetry .NET documentation](https://opentelemetry.io/docs/languages/dotnet/)
- [OpenTelemetry OTLP exporter configuration](https://opentelemetry.io/docs/languages/sdk-configuration/otlp-exporter/)
- [Hot Chocolate instrumentation documentation](https://chillicream.com/docs/hotchocolate/server/instrumentation/)

Upstream documentation may describe newer releases. Use the pinned package
versions and this repository's implementation as the reference for current
behaviour.
