import { useEffect, useMemo, useState, type FormEvent } from "react";
import { ArrowDown, ChevronDown, ChevronRight, RefreshCw, Search } from "lucide-react";
import { api, message, ranges } from "../api";
import { getLocale } from "../i18n";
import { resolveTimeRange } from "../grafana/time-range";
import { formatTimestamp } from "../display-format";
import { spanTree, traceDuration, type TraceSpan } from "../render/traces/trace-detail";
import "./TelemetryExplore.css";

type Kind = "traces" | "logs";
type TraceSummary = { traceId: string; service: string; name: string; startTime: number; durationMs: number; status: string; spanCount: number };
type Span = { traceId: string; spanId: string; parentSpanId?: string; service: string; name: string; kind: string; startTime: number; durationMs: number; status: string; statusMessage?: string; scope: string; attributes?: Record<string, unknown>; resource?: Record<string, unknown>; events?: { name: string; time: number; attributes?: Record<string, unknown> }[] };
type LogRecord = { id: number; time: number; service: string; severityText: string; severityNumber: number; body?: unknown; bodyText: string; traceId?: string; spanId?: string; scope: string; attributes?: Record<string, unknown>; resource?: Record<string, unknown> };
type TelemetryStats = { traces: number; spans: number; logs: number; bytes: number };
const pageSize = 100;
const text = (en: string, zh: string) => getLocale() === "zh" ? zh : en;
const formatBytes = (value: number) => {
  if (value < 1024) return `${value} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let size = value / 1024;
  let unit = 0;
  while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit += 1; }
  return `${size.toFixed(1)} ${units[unit]}`;
};

export function TelemetryExplore({ kind, onOpenTrace }: { kind: Kind; onOpenTrace: (traceID: string) => void }) {
  const initialTrace = new URLSearchParams(location.search).get("traceId") || "";
  const [range, setRange] = useState("30m");
  const [searchInput, setSearchInput] = useState("");
  const [search, setSearch] = useState("");
  const [serviceInput, setServiceInput] = useState("");
  const [service, setService] = useState("");
  const [page, setPage] = useState(0);
  const [traces, setTraces] = useState<TraceSummary[]>([]);
  const [logs, setLogs] = useState<LogRecord[]>([]);
  const [spans, setSpans] = useState<Span[]>([]);
  const [traceTruncated, setTraceTruncated] = useState(false);
  const [selectedTrace, setSelectedTrace] = useState(initialTrace);
  const [selectedSpan, setSelectedSpan] = useState("");
  const [collapsed, setCollapsed] = useState<Set<string>>(() => new Set());
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [detailLoading, setDetailLoading] = useState(false);
  const [hasMore, setHasMore] = useState(false);
  const [stats, setStats] = useState<TelemetryStats | null>(null);
  const [refreshSequence, setRefreshSequence] = useState(0);

  const time = useMemo(() => resolveTimeRange(range), [range]);
  const treeSpans = useMemo<TraceSpan[]>(() => spans.map((span) => ({
    id: span.spanId,
    parent: span.parentSpanId || "",
    traceID: span.traceId,
    service: span.service,
    name: span.name,
    start: span.startTime,
    duration: span.durationMs,
    status: span.status,
    message: span.statusMessage || "",
    kind: span.kind,
    tags: JSON.stringify(span.attributes || {}),
  })), [spans]);
  const rows = useMemo(() => spanTree(treeSpans, collapsed), [treeSpans, collapsed]);
  const selected = spans.find((span) => span.spanId === selectedSpan);
  const traceBounds = useMemo(() => {
    if (!spans.length) return { start: 0, duration: 0, errors: 0 };
    let start = Infinity, end = -Infinity, errors = 0;
    for (const span of spans) {
      start = Math.min(start, span.startTime);
      end = Math.max(end, span.startTime + span.durationMs);
      if (span.status === "error") errors += 1;
    }
    return { start, duration: end - start, errors };
  }, [spans]);

  useEffect(() => {
    const controller = new AbortController();
    void api<TelemetryStats>("/api/v1/telemetry/stats", { signal: controller.signal })
      .then((result) => { if (!controller.signal.aborted) setStats(result); })
      .catch(() => {});
    return () => controller.abort();
  }, []);

  useEffect(() => {
    setSelectedTrace(initialTrace);
  }, [initialTrace]);

  useEffect(() => {
    const timer = window.setInterval(() => {
      if (page === 0) setRefreshSequence((value) => value + 1);
    }, 15_000);
    return () => window.clearInterval(timer);
  }, [page]);

  useEffect(() => {
    const controller = new AbortController();
    const params = new URLSearchParams({ from: String(time.start), to: String(time.end), limit: String(pageSize), offset: String(page * pageSize) });
    if (search) params.set("search", search);
    if (service) params.set("service", service);
    if (kind === "traces" && initialTrace) params.set("traceId", initialTrace);
    if (kind === "logs" && initialTrace) params.set("traceId", initialTrace);
    setLoading(true);
    setError("");
    const path = kind === "traces" ? "/api/v1/telemetry/traces" : "/api/v1/telemetry/logs";
    void api<{ traces?: TraceSummary[]; logs?: LogRecord[] }>(`${path}?${params}`, { signal: controller.signal })
      .then((result) => {
        if (controller.signal.aborted) return;
        const items = kind === "traces" ? result.traces || [] : result.logs || [];
        if (kind === "traces") setTraces((current) => page === 0 ? items as TraceSummary[] : [...current, ...(items as TraceSummary[])]);
        else setLogs((current) => page === 0 ? items as LogRecord[] : [...current, ...(items as LogRecord[])]);
        setHasMore(items.length === pageSize);
      })
      .catch((reason: unknown) => { if (!controller.signal.aborted) setError(message(reason)); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [initialTrace, kind, page, range, refreshSequence, search, service, time.end, time.start]);

  useEffect(() => {
    if (kind !== "traces" || !selectedTrace) { setSpans([]); setTraceTruncated(false); return; }
    const controller = new AbortController();
    setDetailLoading(true);
    setCollapsed(new Set());
    setSelectedSpan("");
    void api<{ spans: Span[]; truncated?: boolean }>(`/api/v1/telemetry/traces/${encodeURIComponent(selectedTrace)}`, { signal: controller.signal })
      .then((result) => { if (!controller.signal.aborted) { setSpans(result.spans || []); setTraceTruncated(Boolean(result.truncated)); } })
      .catch((reason: unknown) => { if (!controller.signal.aborted) setError(message(reason)); })
      .finally(() => { if (!controller.signal.aborted) setDetailLoading(false); });
    return () => controller.abort();
  }, [kind, refreshSequence, selectedTrace]);

  const submit = (event: FormEvent) => {
    event.preventDefault();
    setPage(0);
    setSearch(searchInput.trim());
    setService(serviceInput.trim());
  };
  const chooseTrace = (traceID: string) => {
    setSelectedTrace(traceID);
    const url = new URL(location.href);
    url.searchParams.set("traceId", traceID);
    window.history.replaceState(null, "", url.pathname + url.search + url.hash);
  };
  const clearTrace = () => {
    setSelectedTrace("");
    const url = new URL(location.href);
    url.searchParams.delete("traceId");
    window.history.replaceState(null, "", url.pathname + url.search + url.hash);
  };

  return <section className="telemetry-explore" aria-label={kind === "traces" ? text("Traces", "链路") : text("Logs", "日志")}>
    <p className="telemetry-explore-help">{text("OTLP data is stored and queried by this Metrics233 instance. No Tempo or Loki service is required.", "OTLP 数据由当前 Metrics233 实例接收、保存和查询，无需单独部署 Tempo 或 Loki。")}</p>
    {stats && <div className="telemetry-storage-summary" aria-label={text("Retained telemetry", "保留的监控数据")}>
      <span><strong>{stats.traces.toLocaleString()}</strong>{text(" traces", "条链路")}</span>
      <span><strong>{stats.spans.toLocaleString()}</strong>{text(" spans", "个 Span")}</span>
      <span><strong>{stats.logs.toLocaleString()}</strong>{text(" log records", "条日志")}</span>
      <span><strong>{formatBytes(stats.bytes)}</strong>{text(" on disk", "磁盘占用")}</span>
    </div>}
    <form className="telemetry-query" onSubmit={submit}>
      <label><span>{text("Time range", "时间范围")}</span><select value={range} onChange={(event) => { setRange(event.target.value); setPage(0); }}>{ranges.map((item) => <option key={item.value} value={item.value}>{text(item.label, ({ "Last 15 minutes": "最近 15 分钟", "Last 30 minutes": "最近 30 分钟", "Last hour": "最近 1 小时", "Last 6 hours": "最近 6 小时", "Last 24 hours": "最近 24 小时", "Last 7 days": "最近 7 天" } as Record<string, string>)[item.label] || item.label)}</option>)}</select></label>
      <label><span>{text("Service", "服务")}</span><input value={serviceInput} onChange={(event) => setServiceInput(event.target.value)} placeholder={text("Any service", "全部服务")} /></label>
      <label className="telemetry-search"><span>{kind === "traces" ? text("Search trace ID, service or operation", "搜索 Trace ID、服务或操作") : text("Search log text", "搜索日志正文")}</span><input type="search" value={searchInput} onChange={(event) => setSearchInput(event.target.value)} placeholder={kind === "traces" ? "trace ID / login / gateway" : text("error, timeout…", "错误、超时…")} /></label>
      <button className="primary" type="submit"><Search size={16} />{text("Search", "查询")}</button>
      <button type="button" className="text-button telemetry-refresh" aria-label={text("Refresh telemetry", "刷新监控数据")} title={text("Auto refresh every 15 seconds", "每 15 秒自动刷新")} onClick={() => { setPage(0); setRefreshSequence((value) => value + 1); }}><RefreshCw size={15} />{text("Refresh", "刷新")}</button>
    </form>
    {error && <p className="form-error" role="alert">{error}</p>}
    {kind === "traces" ? <>
      {selectedTrace && <section className="telemetry-trace-detail">
        <header><div><strong>{text("Trace detail", "链路详情")}</strong><code>{selectedTrace}</code></div><button type="button" className="text-button" onClick={clearTrace}>{text("Back to results", "返回列表")}</button></header>
        {detailLoading ? <p role="status">{text("Loading spans…", "正在加载 Span…")}</p> : !spans.length ? <p role="status">{text("No spans found for this trace.", "没有找到该链路的 Span。")}</p> : <>
          <p className="telemetry-trace-summary">{spans.length} {text("spans", "个 Span")} · {traceDuration(traceBounds.duration)} · {traceBounds.errors} {text("errors", "个错误")}</p>
          {traceTruncated && <p className="telemetry-trace-truncated" role="status">{text("This trace is larger than the 1,000-span detail limit; showing the earliest 1,000 spans.", "该链路超过 1,000 个 Span 的详情上限，当前显示最早的 1,000 个。")}</p>}
          <div className="telemetry-table-scroll"><table className="telemetry-span-table"><thead><tr><th>{text("Service / operation", "服务 / 操作")}</th><th>{text("Timeline", "时间线")}</th><th>{text("Duration", "耗时")}</th><th>{text("Status", "状态")}</th></tr></thead><tbody>{rows.map(({ span, depth, hasChildren }) => {
            const left = traceBounds.duration > 0 ? (span.start - traceBounds.start) / traceBounds.duration * 100 : 0;
            const width = traceBounds.duration > 0 ? span.duration / traceBounds.duration * 100 : 0;
            return <tr key={span.id} data-depth={depth} data-status={span.status}>
              <td><div className="telemetry-operation" style={{ paddingLeft: Math.min(depth, 12) * 12 }}>{hasChildren ? <button type="button" className="icon-button" aria-label={collapsed.has(span.id) ? text("Expand", "展开") : text("Collapse", "折叠")} onClick={() => setCollapsed((current) => { const next = new Set(current); if (next.has(span.id)) next.delete(span.id); else next.add(span.id); return next; })}>{collapsed.has(span.id) ? <ChevronRight size={13} /> : <ChevronDown size={13} />}</button> : <span className="telemetry-span-leaf" />}<button type="button" className="telemetry-span-name" onClick={() => setSelectedSpan(span.id)}><span>{span.service || "—"}</span><strong>{span.name || span.id}</strong></button></div></td>
              <td><div className="native-trace-track" aria-label={`${span.name}: ${traceDuration(span.start - traceBounds.start)}, ${traceDuration(span.duration)}`}><span style={{ left: `${Math.max(0, left)}%`, width: `${Math.max(0, Math.min(100 - left, width))}%` }} /></div></td>
              <td className="mono">{traceDuration(span.duration)}</td><td><span className={span.status === "error" ? "native-traces-status" : ""}>{span.status}</span></td>
            </tr>;
          })}</tbody></table></div>
          {selected && <aside className="telemetry-span-attributes"><div><strong>{selected.name}</strong><code>{selected.spanId}</code></div>{selected.statusMessage && <p role={selected.status === "error" ? "alert" : undefined}>{selected.statusMessage}</p>}<details open><summary>{text("Span attributes", "Span 属性")}</summary><pre>{JSON.stringify({ ...selected.attributes, resource: selected.resource, scope: selected.scope }, null, 2)}</pre></details>{selected.events?.length ? <details><summary>{text("Events", "事件")} · {selected.events.length}</summary><pre>{JSON.stringify(selected.events, null, 2)}</pre></details> : null}</aside>}
        </>}
      </section>}
      <div className="telemetry-table-scroll"><table className="telemetry-results"><thead><tr><th>{text("Trace ID", "Trace ID")}</th><th>{text("Service", "服务")}</th><th>{text("Operation", "操作")}</th><th>{text("Start time", "开始时间")}</th><th>{text("Duration", "耗时")}</th><th>{text("Status", "状态")}</th><th>{text("Spans", "Span 数")}</th></tr></thead><tbody>{traces.map((trace) => <tr key={trace.traceId}>
        <td><button type="button" className="telemetry-link mono" onClick={() => chooseTrace(trace.traceId)}>{trace.traceId}</button></td><td>{trace.service || "—"}</td><td>{trace.name || "—"}</td><td>{formatTimestamp(trace.startTime)}</td><td>{traceDuration(trace.durationMs)}</td><td><span className={trace.status === "error" ? "native-traces-status" : ""}>{trace.status}</span></td><td>{trace.spanCount}</td>
      </tr>)}</tbody></table>{!loading && traces.length === 0 && <p className="telemetry-empty">{text("No traces in this time range.", "此时间范围没有链路数据。")}</p>}</div>
      {hasMore && <button type="button" className="text-button telemetry-more" disabled={loading} onClick={() => setPage((value) => value + 1)}>{loading ? text("Loading…", "正在加载…") : text("Load older traces", "加载更早的链路")} <ArrowDown size={14} /></button>}
    </> : <>
      <div className="telemetry-table-scroll"><table className="telemetry-results telemetry-log-table"><thead><tr><th>{text("Time", "时间")}</th><th>{text("Severity", "级别")}</th><th>{text("Service", "服务")}</th><th>{text("Message", "日志")}</th><th>{text("Trace", "链路")}</th></tr></thead><tbody>{logs.map((log) => <tr key={log.id}>
        <td>{formatTimestamp(log.time)}</td><td><span className={`telemetry-severity severity-${log.severityText.toLowerCase()}`}>{log.severityText || log.severityNumber}</span></td><td>{log.service || "—"}</td><td className="telemetry-log-body">{typeof log.body === "string" ? log.body : JSON.stringify(log.body ?? log.bodyText)}</td><td>{log.traceId ? <button className="telemetry-link mono" type="button" onClick={() => onOpenTrace(log.traceId!)}>{text("Open", "查看")}</button> : "—"}</td>
      </tr>)}</tbody></table>{!loading && logs.length === 0 && <p className="telemetry-empty">{text("No logs in this time range.", "此时间范围没有日志。")}</p>}</div>
      {hasMore && <button type="button" className="text-button telemetry-more" disabled={loading} onClick={() => setPage((value) => value + 1)}>{loading ? text("Loading…", "正在加载…") : text("Load older logs", "加载更早的日志")} <ArrowDown size={14} /></button>}
    </>}
  </section>;
}
