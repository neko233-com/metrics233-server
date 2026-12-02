# Instance directory and network observations

The first-party console uses Geist fonts, neutral dark surfaces, and shared control tokens. Visualization palettes stay independent:
native time-series retain Grafana classic colors, and gauges keep their numeric threshold bands. Frame-local
SDK series indexes are normalized across a plot on cloned metadata; authored fixed/threshold colors remain intact.

`GET /api/v1/business/directory` is a Viewer read over at most 4096 observed identities. `q` searches actual identity
values, reported/observed addresses and operator descriptions. `environment`, `platform`,
`role=all|game|gateway|sdk|center`, `report=recent|overdue` and `sort=server|recent|host`
apply before pagination. Limits are 1–100. Platform, role and reporting counts each apply the other filters
and count the complete filtered set. A recent report arrived within 90 seconds. The filter measures report freshness.

After 48 hours without an accepted report, an instance leaves the directory and the instance search results,
including template-scoped results. The cutoff uses the receiver's last observed arrival time. History, direct
instance links, notes and bindings remain available under the same ID. A new report restores the instance to list
results. Catalog capacity still counts retained identities.

Cursors are tied to filters and sorting. Recent-report ordering can change when new observations arrive, and a
cursor can expire when its instance leaves the list. Default natural server sorting is stable.

The read-only `platform` field groups known channel aliases (for example `minigame-wechat` and `wechat`),
keeps original channel labels on the identity, and exposes an unknown channel as `custom:<reported channel>`.
Missing channels are `unassigned`. The UI discovers additional platforms automatically and offers them under
More platforms. The legacy `intranet` platform is labeled `dev` in the console and retains its existing filter key. It uses one row per instance at every width and windows rows within larger result pages.
Center server cards and detail headings show the reported channel and environment, such as
`taptap-release`. The shared Center uses its reported instance ID and the shared SDK uses
the title `sdk-server`. Details label the reported `instance` field as the instance ID.

For an in-place reporting name change, set `METRICSPANEL_BUSINESS_INSTANCE_RENAMES` before startup
to a JSON array of entries with a complete original `identity` and a new `name`.

```json
[{"identity":{"service":"example","role":"sdk","serverId":"shared","environment":"shared","channel":"shared","instance":"old-sdk","implementation":"go"},"name":"new-sdk"}]
```

Both sender names update the original directory ID, dashboard binding and notes. New metric samples
use the configured name. The built-in `business_scope` selector includes samples under both names.
Exact PromQL label filters select their corresponding series. Configure the receiver before changing the sender.

Cards query bounded numeric summaries in a fixed number of engine queries, independently of card count. Host
resources require an explicit managed-host or exporter association; NAT/label addresses never infer that association.
Missing, stale or failed observations remain unknown. Refresh preserves mounted cards for the same filter scope;
a changed scope discards the old view and aborts old requests. Observation times are distinct from the browser clock.

Current directory readings expire even when automatic refresh is off: host meters and capacity tooltips follow
the server's `host_expires_at`, while service rates and the report indicator follow the 90-second report window.
The UI wakes at the next meaningful expiry boundary and rechecks on visibility/pageshow; it does not poll the API
or rerender all charts every second. Expired readings show unknown, not zero. A later fresh response updates the
same card nodes without discarding an unsaved search or description. Historical chart data is not removed.
With automatic refresh enabled, returning after a suspended timer performs one overdue refresh; repeated foreground
events do not duplicate it. The Off setting still performs no automatic API refresh.

`PUT /api/v1/business/instances/{id}/note` requires Editor and `{version,description}`. Descriptions allow multiline
UTF-8 up to 4096 bytes, rendered as plain text. Their own SQLite CAS revision is independent of reporting identity,
host binding and template changes. HTTP 409 preserves the draft and requires an explicit review of the latest text.
Ingest-only credentials cannot read or mutate notes. Discovery advertises these native HTTP contracts.

`GET /api/v1/business/instances/{id}/network?device=...&language=zh` returns scoped native business and optional
host-interface dashboards. Service receive/send use `service_payload_received_bytes_total` and
`service_payload_sent_bytes_total`, with legacy game/gateway counters as alternatives, never additive aliases.
SDK traffic means actually read/written HTTP body bytes. These are separate from whole-host NIC bytes and omit
other processes and protocol headers. Rate uses a 2-minute counter window; last-hour increases are estimates,
including reset handling. More than one fresh generation for an identity is ambiguous and hidden instead of summed.

Host agents emit bounded (64 interfaces) `host_network_receive_bytes_total`, `host_network_transmit_bytes_total`,
their `_bytes_per_second` gauges, and packet/error/drop counters, each labeled `device`. First observation, reset,
interface reappearance, read failure or nonpositive sampling interval establishes a new rate baseline. Genuine idle
rates remain zero. `host_resource_collection_success{resource="network"}` records availability independently.
Snapshots store only the latest bounded projection; history uses the compressed metric store.

Exporter hosts require `netdev` and use `node_network_*_bytes_total`. Automatic selection prefers a fresh interface
with positive observed receive/send traffic, then a conventional physical interface within that active set. With
no useful rate yet, it falls back to a conventional physical interface, a nonvirtual name, then the first name.
The first useful automatic choice stays pinned through idle/bursty refreshes while that interface remains present;
an explicit manual choice never silently changes. The selector offers Automatic to discard that manual choice.
Physical, bridge and tunnel interfaces remain separate and must not be summed. This name/rate heuristic does not
claim to discover the operating system's default route or to identify the Internet uplink in every topology.

The network response includes `recommended_device` and `recommendation_has_traffic` separately from the requested
`device`. Exporter discovery and ranking exclude counter observations older than max(90 seconds, 3 scrape intervals).
Stale/paused host rates cannot rank a recommendation. An explicit device is one UTF-8 name of at most 128 bytes,
with no surrounding whitespace or control characters; duplicate query parameters are rejected with HTTP 400.
If a manually selected interface disappears, its exact history remains selected and current rate panels are hidden.
The UI labels the missing observation rather than showing a different NIC under the old choice. On a new NIC scope,
the business view hides the prior NIC until the matching response arrives; service traffic and the chosen historical
window remain separate. Same-scope refreshes preserve the existing chart node and choice.

Host instruments use their content container's width: three columns when roomy, two below 900px (the third spans
the row), and one below 600px. The user's Large setting remains one column. This also covers a tablet with an open
sidebar; viewport width alone must not shrink three gauges into an unreadable narrow content area.
Collectors and historical/custom host dashboards are upgraded separately; provisioning preserves customized boards.

## 0.2.24 historical rendered acceptance

The console palette uses a darker `#010409` navigation/header against the `#0d1117` page, `#161b22` cards,
`#21262d` controls and `#30363d` borders. Current locations use a neutral selection with a coral indicator;
links and keyboard focus are blue, primary actions green. These UI tokens do not set chart-series, gauge
needle or threshold-band colors. Semantic pending/warning states keep their own amber color.

The directory and network-view concepts were generated before implementation, then compared directly with the
final 0.2.24 production Edge render. The review covered five points:

1. Navigation and layout: retained grouped navigation and a 224px desktop sidebar, with three aligned service
   cards per row and a stacked single-column layout at 390px.
2. Palette: GitHub Dark canvas `#0d1117`, card `#161b22`, elevated control `#21262d`, border `#30363d`, green
   actions and blue links replace the concept's residual cyan accents. Chart classic colors and threshold bands
   remain independent, as requested.
3. Hierarchy and type: service identity, environment, editable note, physical-host meters, service traffic and
   absolute report time appear in that order. Stable server ordering and actual identity lengths replace
   illustrative names and concept ordering.
4. Containers and controls: search, sorting, environment and category selection share one toolbar flow. Card
   note slots preserve alignment. Network rate and estimated last-hour volume use separate native panels to
   preserve their different units and query semantics; this intentionally takes more height than the concept's
   combined tiles. Host NICs are selected explicitly rather than adding interface totals.
5. Responsive behavior and refresh: no horizontal overflow at 390px, real card/canvas node identity retained
   across same-scope refresh, and selected NIC/search drafts retained. New filter scopes still wait for their own
   result instead of presenting previous-scope cards.

Production acceptance used seven real identities. Chinese multiline notes were saved, searched and reopened,
then restored to their original value. Real service body traffic, Linux NIC throughput and LAN NIC switching were
observed; zero idle business rates were not replaced with invented traffic. These checks do not certify gameplay
Login/Ready/Ping, optional plugin parity or long-duration capacity.
