# Architecture

MetricsPanel233 is a single-node Go service with a first-party browser workspace and a command-line client. The browser and CLI use the same HTTP API; the service coordinates Prometheus-compatible collection, queries and metric persistence. Optional Grafana compatibility is an adapter concern, not the foundation of the product UI.

## Runtime flow

```mermaid
flowchart LR
  Exporters[Prometheus and OpenMetrics endpoints] --> Collector[Collectors]
  Apps[OTel applications] -->|OTLP metrics / traces / logs| Ingest[Authenticated OTLP API]
  Clients[Business clients] --> Ingest
  Collector --> Store[Storage]
  Ingest --> Store
  Ingest --> Telemetry[SQLite traces and logs]
  Browser[React workspace] --> API[Go HTTP API]
  CLI[metricspanel CLI] --> API
  API --> Store
  API --> Compat[Optional Grafana compatibility adapters]
  Store --> SQLite[SQLite control metadata]
  Telemetry --> TelemetryDB[SQLite OTLP events]
  Store --> TSDB[Embedded XOR and Zstd time-series storage]
  Store --> Vectors[Embedded Badger and HNSW vectors]
  Store --> ClickHouse[Optional ClickHouse metric storage]
  Vite[Vite development server] -->|proxy| API
```

In production, Vite output is embedded in the Go executable when it is built with the webui build tag. During local development, Vite serves the UI and proxies API, metrics, Prometheus and plugin asset requests to the Go service. Product pages use first-party `web/src/ui` primitives; Grafana-specific plugin and resource behavior belongs behind a replaceable compatibility boundary.

## Source ownership

| Path | Responsibility |
| --- | --- |
| cmd/metricspanel | CLI commands, server startup and composition |
| internal/server | HTTP route registration, handlers and API contracts |
| internal/store | SQLite control data, metric persistence and transactions |
| internal/collector | Scheduled scraping and direct database/service collection |
| internal/identity, internal/instance | Users, password hashes, browser sessions and organization membership |
| internal/localauth | HTTP wiring for `--auth=local`: setup, login/logout, session cookie use, role matrix and user administration |
| internal/querycontext, internal/promcompat, internal/expressions, internal/sqlframes | Query evaluation and result conversion |
| internal/grafana | Optional Grafana dashboard, annotation and resource compatibility |
| internal/plugins | Optional Grafana plugin catalog, package validation and runtime lifecycle |
| web/src/features | Browser product pages |
| web/src/grafana | Grafana compatibility and plugin runtime adapters; not the product design system |
| tests/integration | Real service integration against isolated Docker dependencies |

Tests are also colocated with Go packages and in web/test and web/e2e.

Product chrome, forms and dialogs use the first-party primitives in `web/src/ui`. Feature pages are loaded on demand;
opening business onboarding does not eagerly load the alert editor, SQL editor or plugin catalog. The retained SDK
theme and time/query contracts still use `@grafana/data`; this is a measured migration boundary, not a claim of zero
Grafana dependencies. Built-in panels render through `web/src/render` with direct uPlot, HTML and Canvas. Large
time-series models use a transferable Worker and min/max decimation. The optional plugin host and resource adapters
remain behind `web/src/grafana`. See the [project goals](project-goals.md).

## Authentication boundary

The existing single-workspace handlers remain unchanged. In `--auth=local` mode the CLI wraps them with
`internal/localauth`, which authenticates the request first, injects the current principal, applies the global
Admin/Editor/Viewer route matrix, and then forwards the request. Static SPA assets stay public so the login page can
load; `/api/`, `/prometheus/`, `/metrics` and plugin assets are protected. Browser sessions use an HttpOnly
SameSite=Lax cookie scoped to `/`; a configured Bearer token remains valid for CLI automation. The identity catalog is
a separate SQLite file so metric retention and control-plane migrations never touch credentials.

## Storage boundary

Embedded XOR/Zstd time series and local Badger/HNSW vectors are the zero-configuration default; SQLite stores
control metadata, an adjacent `telemetry.db` for bounded OTLP spans/logs, and the separate identity catalog. Trace/log
retention follows the configured metric retention (15 days by default). Explicit SQLite metrics remain a compatibility
backend; ClickHouse is optional for metrics only. Back up embedded metric/vector directories, control/telemetry/identity
databases, adjacent encryption key and plugins together; include ClickHouse data when selected. Backend switches do
not migrate data.
See [embedded durability/migration](embedded-storage.md) and the [README storage section](../README.md#storage-and-performance).

## Compatibility claims

Grafana compatibility is version-scoped to the open-source Grafana 13.2.3 baseline. The [compatibility matrix](grafana-compatibility.md), [product parity status](grafana-product-parity.md) and narrower contract pages are the source for implemented behavior and outstanding gaps. A passing unit or API test does not by itself establish rendered browser or full-product compatibility.
