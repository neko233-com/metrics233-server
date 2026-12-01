package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	collectorlog "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

const (
	maxOTLPSignalRecords = 10000
	maxOTLPAttributes    = 256
	maxOTLPRecordBytes   = 256 << 10
	maxOTLPResourceBytes = 64 << 10
	maxTelemetryPageSize = 100
)

// TelemetryTraceSpansLimit bounds one trace-detail response and its decoded span attributes.
const TelemetryTraceSpansLimit = 1000

// TelemetryStore isolates high-volume OTel events from the control and metric stores.
type TelemetryStore struct {
	DB   *sql.DB
	Path string
}

// TelemetryFilter bounds trace and log searches to one time window and page.
type TelemetryFilter struct {
	FromMS  int64
	ToMS    int64
	Search  string
	TraceID string
	Service string
	Limit   int
	Offset  int
}

// TelemetryTraceSummary is the searchable root-level view of a trace.
type TelemetryTraceSummary struct {
	TraceID    string  `json:"traceId"`
	Service    string  `json:"service"`
	Name       string  `json:"name"`
	StartMS    int64   `json:"startTime"`
	DurationMS float64 `json:"durationMs"`
	Status     string  `json:"status"`
	SpanCount  int     `json:"spanCount"`
}

// TelemetrySpan is one decoded span with the attributes needed for trace detail.
type TelemetrySpan struct {
	TraceID       string           `json:"traceId"`
	SpanID        string           `json:"spanId"`
	ParentSpanID  string           `json:"parentSpanId,omitempty"`
	Service       string           `json:"service"`
	Name          string           `json:"name"`
	Kind          string           `json:"kind"`
	StartMS       int64            `json:"startTime"`
	DurationMS    float64          `json:"durationMs"`
	Status        string           `json:"status"`
	StatusMessage string           `json:"statusMessage,omitempty"`
	Scope         string           `json:"scope"`
	Attributes    map[string]any   `json:"attributes,omitempty"`
	Resource      map[string]any   `json:"resource,omitempty"`
	Events        []TelemetryEvent `json:"events,omitempty"`
}

// TelemetryEvent preserves the named events attached to a span.
type TelemetryEvent struct {
	Name       string         `json:"name"`
	TimeMS     int64          `json:"time"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// TelemetryLog is one decoded OTel log record.
type TelemetryLog struct {
	ID             int64          `json:"id"`
	TimeMS         int64          `json:"time"`
	Service        string         `json:"service"`
	SeverityText   string         `json:"severityText"`
	SeverityNumber int32          `json:"severityNumber"`
	Body           any            `json:"body,omitempty"`
	BodyText       string         `json:"bodyText"`
	TraceID        string         `json:"traceId,omitempty"`
	SpanID         string         `json:"spanId,omitempty"`
	Scope          string         `json:"scope"`
	Attributes     map[string]any `json:"attributes,omitempty"`
	Resource       map[string]any `json:"resource,omitempty"`
}

// TelemetryStats reports retained event counts and the event database footprint.
type TelemetryStats struct {
	Traces int   `json:"traces"`
	Spans  int64 `json:"spans"`
	Logs   int64 `json:"logs"`
	Bytes  int64 `json:"bytes"`
}

func openTelemetryStore(path string) (*TelemetryStore, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &TelemetryStore{DB: db, Path: path}
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON; PRAGMA synchronous=NORMAL;
CREATE TABLE IF NOT EXISTS otel_resources(id BLOB PRIMARY KEY CHECK(length(id)=32),service_name TEXT NOT NULL,instance_id TEXT NOT NULL,payload BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS otel_scopes(id BLOB PRIMARY KEY CHECK(length(id)=32),name TEXT NOT NULL,version TEXT NOT NULL,payload BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS otel_spans(
	trace_id TEXT NOT NULL CHECK(length(trace_id)=32),span_id TEXT NOT NULL CHECK(length(span_id)=16),parent_span_id TEXT NOT NULL DEFAULT '',
	resource_id BLOB NOT NULL REFERENCES otel_resources(id),scope_id BLOB NOT NULL REFERENCES otel_scopes(id),service_name TEXT NOT NULL,name TEXT NOT NULL,kind INTEGER NOT NULL,
	status_code INTEGER NOT NULL,status_message TEXT NOT NULL,start_unix_nano INTEGER NOT NULL,end_unix_nano INTEGER NOT NULL,payload BLOB NOT NULL,
	PRIMARY KEY(trace_id,span_id));
CREATE INDEX IF NOT EXISTS otel_spans_time ON otel_spans(start_unix_nano DESC,trace_id);
CREATE INDEX IF NOT EXISTS otel_spans_service_time ON otel_spans(service_name,start_unix_nano DESC);
CREATE INDEX IF NOT EXISTS otel_spans_trace_time ON otel_spans(trace_id,start_unix_nano);
CREATE TABLE IF NOT EXISTS otel_logs(
	id INTEGER PRIMARY KEY AUTOINCREMENT,time_unix_nano INTEGER NOT NULL,trace_id TEXT NOT NULL DEFAULT '',span_id TEXT NOT NULL DEFAULT '',
	resource_id BLOB NOT NULL REFERENCES otel_resources(id),scope_id BLOB NOT NULL REFERENCES otel_scopes(id),service_name TEXT NOT NULL,
	severity_number INTEGER NOT NULL,severity_text TEXT NOT NULL,body_text TEXT NOT NULL,payload BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS otel_logs_time ON otel_logs(time_unix_nano DESC,id DESC);
CREATE INDEX IF NOT EXISTS otel_logs_service_time ON otel_logs(service_name,time_unix_nano DESC,id DESC);
CREATE INDEX IF NOT EXISTS otel_logs_trace_time ON otel_logs(trace_id,time_unix_nano DESC,id DESC);
CREATE VIRTUAL TABLE IF NOT EXISTS otel_logs_fts USING fts5(body_text,content='otel_logs',content_rowid='id',tokenize='unicode61');
CREATE TRIGGER IF NOT EXISTS otel_logs_ai AFTER INSERT ON otel_logs BEGIN INSERT INTO otel_logs_fts(rowid,body_text) VALUES(new.id,new.body_text); END;
CREATE TRIGGER IF NOT EXISTS otel_logs_ad AFTER DELETE ON otel_logs BEGIN INSERT INTO otel_logs_fts(otel_logs_fts,rowid,body_text) VALUES('delete',old.id,old.body_text); END;`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// Close releases the event database after its final batch has been committed.
func (s *TelemetryStore) Close() error {
	if s == nil || s.DB == nil {
		return nil
	}
	return s.DB.Close()
}

// IngestTraces validates and durably stores one bounded OTLP trace batch.
func (s *TelemetryStore) IngestTraces(ctx context.Context, request *collectortrace.ExportTraceServiceRequest) (int64, int64, string, error) {
	if s == nil || s.DB == nil || request == nil {
		return 0, 0, "", errors.New("telemetry storage unavailable")
	}
	rows := make([]traceRow, 0)
	var rejected int64
	reason := ""
	total := 0
	reject := func(message string) {
		rejected++
		if reason == "" {
			reason = message
		}
	}
	for _, resourceSpans := range request.GetResourceSpans() {
		resource := resourceSpans.GetResource()
		if resource == nil {
			resource = &resourcepb.Resource{}
		}
		resourcePayload, err := marshalOTLP(resource)
		if err != nil || len(resourcePayload) > maxOTLPResourceBytes || len(resource.GetAttributes()) > maxOTLPAttributes {
			for _, scope := range resourceSpans.GetScopeSpans() {
				for range scope.GetSpans() {
					total++
					if total > maxOTLPSignalRecords {
						return 0, 0, "", errors.New("OTLP trace batch exceeds 10000 spans")
					}
					reject("resource attributes exceed the supported limit")
				}
			}
			continue
		}
		resourceID := sha256.Sum256(resourcePayload)
		serviceName := otlpStringAttribute(resource.GetAttributes(), "service.name")
		instanceID := otlpStringAttribute(resource.GetAttributes(), "service.instance.id")
		for _, scopeSpans := range resourceSpans.GetScopeSpans() {
			scope := scopeSpans.GetScope()
			if scope == nil {
				scope = &commonpb.InstrumentationScope{}
			}
			scopePayload, err := marshalOTLP(scope)
			if err != nil || len(scopePayload) > maxOTLPResourceBytes {
				for range scopeSpans.GetSpans() {
					total++
					if total > maxOTLPSignalRecords {
						return 0, 0, "", errors.New("OTLP trace batch exceeds 10000 spans")
					}
					reject("instrumentation scope exceeds the supported limit")
				}
				continue
			}
			scopeID := sha256.Sum256(scopePayload)
			for _, span := range scopeSpans.GetSpans() {
				total++
				if total > maxOTLPSignalRecords {
					return 0, 0, "", errors.New("OTLP trace batch exceeds 10000 spans")
				}
				if err := validateOTLPSpan(span); err != nil {
					reject(err.Error())
					continue
				}
				payload, err := proto.Marshal(span)
				if err != nil || len(payload) > maxOTLPRecordBytes {
					reject("span exceeds the supported size limit")
					continue
				}
				status := span.GetStatus()
				rows = append(rows, traceRow{
					traceID: hex.EncodeToString(span.GetTraceId()), spanID: hex.EncodeToString(span.GetSpanId()), parentSpanID: hex.EncodeToString(span.GetParentSpanId()),
					resourceID: resourceID[:], resourcePayload: resourcePayload, serviceName: boundedText(serviceName, 256), instanceID: boundedText(instanceID, 256),
					scopeID: scopeID[:], scopeName: boundedText(scope.GetName(), 256), scopeVersion: boundedText(scope.GetVersion(), 128), scopePayload: scopePayload,
					name: boundedText(span.GetName(), 512), kind: int32(span.GetKind()), statusCode: int32(status.GetCode()), statusMessage: boundedText(status.GetMessage(), 4096),
					start: int64(span.GetStartTimeUnixNano()), end: int64(span.GetEndTimeUnixNano()), payload: payload,
				})
			}
		}
	}
	if total > maxOTLPSignalRecords {
		return 0, 0, "", errors.New("OTLP trace batch exceeds 10000 spans")
	}
	if len(rows) == 0 {
		return 0, rejected, reason, nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer tx.Rollback()
	resourceStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO otel_resources(id,service_name,instance_id,payload) VALUES(?,?,?,?)`)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer resourceStmt.Close()
	scopeStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO otel_scopes(id,name,version,payload) VALUES(?,?,?,?)`)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer scopeStmt.Close()
	spanStmt, err := tx.PrepareContext(ctx, `INSERT INTO otel_spans(trace_id,span_id,parent_span_id,resource_id,scope_id,service_name,name,kind,status_code,status_message,start_unix_nano,end_unix_nano,payload)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(trace_id,span_id) DO UPDATE SET parent_span_id=excluded.parent_span_id,resource_id=excluded.resource_id,scope_id=excluded.scope_id,service_name=excluded.service_name,name=excluded.name,kind=excluded.kind,status_code=excluded.status_code,status_message=excluded.status_message,start_unix_nano=excluded.start_unix_nano,end_unix_nano=excluded.end_unix_nano,payload=excluded.payload`)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer spanStmt.Close()
	for _, row := range rows {
		if _, err = resourceStmt.ExecContext(ctx, row.resourceID, row.serviceName, row.instanceID, row.resourcePayload); err != nil {
			return 0, rejected, reason, err
		}
		if _, err = scopeStmt.ExecContext(ctx, row.scopeID, row.scopeName, row.scopeVersion, row.scopePayload); err != nil {
			return 0, rejected, reason, err
		}
		if _, err = spanStmt.ExecContext(ctx, row.traceID, row.spanID, row.parentSpanID, row.resourceID, row.scopeID, row.serviceName, row.name, row.kind, row.statusCode, row.statusMessage, row.start, row.end, row.payload); err != nil {
			return 0, rejected, reason, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, rejected, reason, err
	}
	return int64(len(rows)), rejected, reason, nil
}

// IngestLogs validates and durably stores one bounded OTLP log batch.
func (s *TelemetryStore) IngestLogs(ctx context.Context, request *collectorlog.ExportLogsServiceRequest) (int64, int64, string, error) {
	if s == nil || s.DB == nil || request == nil {
		return 0, 0, "", errors.New("telemetry storage unavailable")
	}
	rows := make([]logRow, 0)
	var rejected int64
	reason := ""
	total := 0
	reject := func(message string) {
		rejected++
		if reason == "" {
			reason = message
		}
	}
	for _, resourceLogs := range request.GetResourceLogs() {
		resource := resourceLogs.GetResource()
		if resource == nil {
			resource = &resourcepb.Resource{}
		}
		resourcePayload, err := marshalOTLP(resource)
		if err != nil || len(resourcePayload) > maxOTLPResourceBytes || len(resource.GetAttributes()) > maxOTLPAttributes {
			for _, scope := range resourceLogs.GetScopeLogs() {
				for range scope.GetLogRecords() {
					total++
					if total > maxOTLPSignalRecords {
						return 0, 0, "", errors.New("OTLP log batch exceeds 10000 records")
					}
					reject("resource attributes exceed the supported limit")
				}
			}
			continue
		}
		resourceID := sha256.Sum256(resourcePayload)
		serviceName := boundedText(otlpStringAttribute(resource.GetAttributes(), "service.name"), 256)
		instanceID := boundedText(otlpStringAttribute(resource.GetAttributes(), "service.instance.id"), 256)
		for _, scopeLogs := range resourceLogs.GetScopeLogs() {
			scope := scopeLogs.GetScope()
			if scope == nil {
				scope = &commonpb.InstrumentationScope{}
			}
			scopePayload, err := marshalOTLP(scope)
			if err != nil || len(scopePayload) > maxOTLPResourceBytes {
				for range scopeLogs.GetLogRecords() {
					total++
					if total > maxOTLPSignalRecords {
						return 0, 0, "", errors.New("OTLP log batch exceeds 10000 records")
					}
					reject("instrumentation scope exceeds the supported limit")
				}
				continue
			}
			scopeID := sha256.Sum256(scopePayload)
			for _, record := range scopeLogs.GetLogRecords() {
				total++
				if total > maxOTLPSignalRecords {
					return 0, 0, "", errors.New("OTLP log batch exceeds 10000 records")
				}
				if err := validateOTLPLog(record); err != nil {
					reject(err.Error())
					continue
				}
				payload, err := proto.Marshal(record)
				if err != nil || len(payload) > maxOTLPRecordBytes {
					reject("log record exceeds the supported size limit")
					continue
				}
				timestamp := record.GetTimeUnixNano()
				if timestamp == 0 {
					timestamp = record.GetObservedTimeUnixNano()
				}
				if timestamp == 0 {
					timestamp = uint64(time.Now().UnixNano())
				}
				traceID, spanID := "", ""
				if len(record.GetTraceId()) > 0 {
					traceID = hex.EncodeToString(record.GetTraceId())
					spanID = hex.EncodeToString(record.GetSpanId())
				}
				bodyText := otlpAnyText(record.GetBody())
				rows = append(rows, logRow{timestamp: int64(timestamp), traceID: traceID, spanID: spanID, resourceID: resourceID[:], resourcePayload: resourcePayload,
					serviceName: serviceName, instanceID: instanceID, scopeID: scopeID[:], scopeName: boundedText(scope.GetName(), 256), scopeVersion: boundedText(scope.GetVersion(), 128), scopePayload: scopePayload,
					severityNumber: int32(record.GetSeverityNumber()), severityText: boundedText(record.GetSeverityText(), 64), bodyText: boundedText(bodyText, maxOTLPRecordBytes), payload: payload})
			}
		}
	}
	if total > maxOTLPSignalRecords {
		return 0, 0, "", errors.New("OTLP log batch exceeds 10000 records")
	}
	if len(rows) == 0 {
		return 0, rejected, reason, nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer tx.Rollback()
	resourceStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO otel_resources(id,service_name,instance_id,payload) VALUES(?,?,?,?)`)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer resourceStmt.Close()
	scopeStmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO otel_scopes(id,name,version,payload) VALUES(?,?,?,?)`)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer scopeStmt.Close()
	logStmt, err := tx.PrepareContext(ctx, `INSERT INTO otel_logs(time_unix_nano,trace_id,span_id,resource_id,scope_id,service_name,severity_number,severity_text,body_text,payload) VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, rejected, reason, err
	}
	defer logStmt.Close()
	for _, row := range rows {
		if _, err = resourceStmt.ExecContext(ctx, row.resourceID, row.serviceName, row.instanceID, row.resourcePayload); err != nil {
			return 0, rejected, reason, err
		}
		if _, err = scopeStmt.ExecContext(ctx, row.scopeID, row.scopeName, row.scopeVersion, row.scopePayload); err != nil {
			return 0, rejected, reason, err
		}
		if _, err = logStmt.ExecContext(ctx, row.timestamp, row.traceID, row.spanID, row.resourceID, row.scopeID, row.serviceName, row.severityNumber, row.severityText, row.bodyText, row.payload); err != nil {
			return 0, rejected, reason, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, rejected, reason, err
	}
	return int64(len(rows)), rejected, reason, nil
}

// ListTraces returns a bounded, newest-first trace summary page.
func (s *TelemetryStore) ListTraces(ctx context.Context, filter TelemetryFilter) ([]TelemetryTraceSummary, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("telemetry storage unavailable")
	}
	filter = normalizeTelemetryFilter(filter)
	from, to := telemetryWindow(filter)
	query := `SELECT trace_id,COALESCE(MAX(CASE WHEN parent_span_id='' THEN service_name END),''),COALESCE(MAX(CASE WHEN parent_span_id='' THEN name END),''),MIN(start_unix_nano),MAX(end_unix_nano)-MIN(start_unix_nano),MAX(status_code),COUNT(*) FROM otel_spans WHERE start_unix_nano>=? AND start_unix_nano<=?`
	args := []any{from, to}
	if filter.Service != "" {
		query += ` AND service_name=?`
		args = append(args, filter.Service)
	}
	if filter.TraceID != "" {
		query += ` AND trace_id=?`
		args = append(args, strings.ToLower(filter.TraceID))
	}
	if filter.Search != "" {
		query += ` AND (instr(lower(trace_id),lower(?))>0 OR instr(lower(name),lower(?))>0 OR instr(lower(service_name),lower(?))>0)`
		args = append(args, filter.Search, filter.Search, filter.Search)
	}
	query += ` GROUP BY trace_id ORDER BY MIN(start_unix_nano) DESC LIMIT ? OFFSET ?`
	args = append(args, filter.Limit, filter.Offset)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]TelemetryTraceSummary, 0, filter.Limit)
	for rows.Next() {
		var item TelemetryTraceSummary
		var start, duration int64
		var status int32
		if err := rows.Scan(&item.TraceID, &item.Service, &item.Name, &start, &duration, &status, &item.SpanCount); err != nil {
			return nil, err
		}
		item.StartMS = start / int64(time.Millisecond)
		item.DurationMS = float64(duration) / float64(time.Millisecond)
		item.Status = telemetryStatus(status)
		result = append(result, item)
	}
	return result, rows.Err()
}

// Trace returns every retained span for one validated trace ID in start order.
func (s *TelemetryStore) Trace(ctx context.Context, traceID string) ([]TelemetrySpan, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("telemetry storage unavailable")
	}
	traceID = strings.ToLower(traceID)
	if !validTelemetryID(traceID, 32) {
		return nil, errors.New("trace ID must contain 32 hexadecimal characters")
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT s.trace_id,s.span_id,s.parent_span_id,s.service_name,s.name,s.kind,s.status_code,s.status_message,s.start_unix_nano,s.end_unix_nano,s.payload,r.payload,c.name
FROM otel_spans s JOIN otel_resources r ON r.id=s.resource_id JOIN otel_scopes c ON c.id=s.scope_id WHERE s.trace_id=? ORDER BY s.start_unix_nano,s.span_id LIMIT ?`, traceID, TelemetryTraceSpansLimit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]TelemetrySpan, 0)
	for rows.Next() {
		var item TelemetrySpan
		var kind, status int32
		var start, end int64
		var payload, resourcePayload []byte
		if err := rows.Scan(&item.TraceID, &item.SpanID, &item.ParentSpanID, &item.Service, &item.Name, &kind, &status, &item.StatusMessage, &start, &end, &payload, &resourcePayload, &item.Scope); err != nil {
			return nil, err
		}
		var span tracepb.Span
		var resource resourcepb.Resource
		if err := proto.Unmarshal(payload, &span); err != nil {
			return nil, fmt.Errorf("decode retained span: %w", err)
		}
		if err := proto.Unmarshal(resourcePayload, &resource); err != nil {
			return nil, fmt.Errorf("decode retained resource: %w", err)
		}
		item.Kind = span.GetKind().String()
		item.StartMS = start / int64(time.Millisecond)
		item.DurationMS = float64(end-start) / float64(time.Millisecond)
		item.Status = telemetryStatus(status)
		item.Attributes = otlpAttributeMap(span.GetAttributes())
		item.Resource = otlpAttributeMap(resource.GetAttributes())
		for _, event := range span.GetEvents() {
			item.Events = append(item.Events, TelemetryEvent{Name: event.GetName(), TimeMS: int64(event.GetTimeUnixNano()) / int64(time.Millisecond), Attributes: otlpAttributeMap(event.GetAttributes())})
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ListLogs returns a bounded, newest-first log page with optional literal text search.
func (s *TelemetryStore) ListLogs(ctx context.Context, filter TelemetryFilter) ([]TelemetryLog, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("telemetry storage unavailable")
	}
	filter = normalizeTelemetryFilter(filter)
	from, to := telemetryWindow(filter)
	query := `SELECT l.id,l.time_unix_nano,l.service_name,l.severity_text,l.severity_number,l.trace_id,l.span_id,l.payload,r.payload,c.name FROM otel_logs l JOIN otel_resources r ON r.id=l.resource_id JOIN otel_scopes c ON c.id=l.scope_id`
	args := []any{}
	if filter.Search != "" {
		query += ` JOIN otel_logs_fts f ON f.rowid=l.id`
	}
	query += ` WHERE l.time_unix_nano>=? AND l.time_unix_nano<=?`
	args = append(args, from, to)
	if filter.Search != "" {
		query += ` AND otel_logs_fts MATCH ?`
		args = append(args, ftsLiteral(filter.Search))
	}
	if filter.Service != "" {
		query += ` AND l.service_name=?`
		args = append(args, filter.Service)
	}
	if filter.TraceID != "" {
		query += ` AND l.trace_id=?`
		args = append(args, strings.ToLower(filter.TraceID))
	}
	query += ` ORDER BY l.time_unix_nano DESC,l.id DESC LIMIT ? OFFSET ?`
	args = append(args, filter.Limit, filter.Offset)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]TelemetryLog, 0, filter.Limit)
	for rows.Next() {
		var item TelemetryLog
		var timestamp int64
		var severity int32
		var payload, resourcePayload []byte
		if err := rows.Scan(&item.ID, &timestamp, &item.Service, &item.SeverityText, &severity, &item.TraceID, &item.SpanID, &payload, &resourcePayload, &item.Scope); err != nil {
			return nil, err
		}
		var record logspb.LogRecord
		var resource resourcepb.Resource
		if err := proto.Unmarshal(payload, &record); err != nil {
			return nil, fmt.Errorf("decode retained log: %w", err)
		}
		if err := proto.Unmarshal(resourcePayload, &resource); err != nil {
			return nil, fmt.Errorf("decode retained resource: %w", err)
		}
		item.TimeMS = timestamp / int64(time.Millisecond)
		item.SeverityNumber = severity
		item.Body = otlpAnyValue(record.GetBody())
		item.BodyText = otlpAnyText(record.GetBody())
		item.Attributes = otlpAttributeMap(record.GetAttributes())
		item.Resource = otlpAttributeMap(resource.GetAttributes())
		result = append(result, item)
	}
	return result, rows.Err()
}

// Prune removes expired events and then drops resource/scope rows no longer referenced.
func (s *TelemetryStore) Prune(ctx context.Context, cutoff time.Time) error {
	if s == nil || s.DB == nil {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cutoffNS := cutoff.UnixNano()
	if _, err := tx.ExecContext(ctx, `DELETE FROM otel_logs WHERE time_unix_nano<?`, cutoffNS); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM otel_spans WHERE start_unix_nano<?`, cutoffNS); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM otel_resources WHERE NOT EXISTS(SELECT 1 FROM otel_spans WHERE resource_id=otel_resources.id) AND NOT EXISTS(SELECT 1 FROM otel_logs WHERE resource_id=otel_resources.id)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM otel_scopes WHERE NOT EXISTS(SELECT 1 FROM otel_spans WHERE scope_id=otel_scopes.id) AND NOT EXISTS(SELECT 1 FROM otel_logs WHERE scope_id=otel_scopes.id)`); err != nil {
		return err
	}
	return tx.Commit()
}

// Stats returns retained event counts and the database's current on-disk size.
func (s *TelemetryStore) Stats(ctx context.Context) (TelemetryStats, error) {
	if s == nil || s.DB == nil {
		return TelemetryStats{}, nil
	}
	var result TelemetryStats
	err := s.DB.QueryRowContext(ctx, `SELECT (SELECT COUNT(DISTINCT trace_id) FROM otel_spans),(SELECT COUNT(*) FROM otel_spans),(SELECT COUNT(*) FROM otel_logs)`).Scan(&result.Traces, &result.Spans, &result.Logs)
	if err != nil {
		return result, err
	}
	for _, path := range []string{s.Path, s.Path + "-wal", s.Path + "-shm"} {
		if info, err := os.Stat(path); err == nil {
			result.Bytes += info.Size()
		}
	}
	return result, nil
}

type traceRow struct {
	traceID, spanID, parentSpanID string
	resourceID, resourcePayload   []byte
	serviceName, instanceID       string
	scopeID, scopePayload         []byte
	scopeName, scopeVersion       string
	name, statusMessage           string
	kind, statusCode              int32
	start, end                    int64
	payload                       []byte
}

type logRow struct {
	timestamp                   int64
	traceID, spanID             string
	resourceID, resourcePayload []byte
	serviceName, instanceID     string
	scopeID, scopePayload       []byte
	scopeName, scopeVersion     string
	severityNumber              int32
	severityText, bodyText      string
	payload                     []byte
}

func validateOTLPSpan(span *tracepb.Span) error {
	if span == nil || !validOTLPID(span.GetTraceId(), 16) || !validOTLPID(span.GetSpanId(), 8) {
		return errors.New("span has a missing or invalid trace/span ID")
	}
	if len(span.GetParentSpanId()) != 0 && !validOTLPID(span.GetParentSpanId(), 8) {
		return errors.New("span has an invalid parent span ID")
	}
	if len(span.GetAttributes()) > maxOTLPAttributes {
		return errors.New("span has too many attributes")
	}
	if len(span.GetEvents()) > maxOTLPAttributes || len(span.GetLinks()) > maxOTLPAttributes {
		return errors.New("span has too many events or links")
	}
	start, end := span.GetStartTimeUnixNano(), span.GetEndTimeUnixNano()
	if start == 0 || end < start || start > math.MaxInt64 || end > math.MaxInt64 {
		return errors.New("span has an invalid time range")
	}
	if len(span.GetName()) > 512 {
		return errors.New("span name exceeds 512 bytes")
	}
	return nil
}

func validateOTLPLog(record *logspb.LogRecord) error {
	if record == nil {
		return errors.New("log record is missing")
	}
	if len(record.GetAttributes()) > maxOTLPAttributes {
		return errors.New("log record has too many attributes")
	}
	if len(record.GetTraceId()) != 0 && (!validOTLPID(record.GetTraceId(), 16) || !validOTLPID(record.GetSpanId(), 8)) {
		return errors.New("log record has an invalid trace/span ID")
	}
	if len(record.GetSpanId()) != 0 && len(record.GetTraceId()) == 0 {
		return errors.New("log record has a span ID without a trace ID")
	}
	if record.GetTimeUnixNano() > math.MaxInt64 || record.GetObservedTimeUnixNano() > math.MaxInt64 {
		return errors.New("log record timestamp is out of range")
	}
	return nil
}

func validTelemetryID(value string, length int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == length/2 && !allZeroBytes(decoded)
}

func validOTLPID(value []byte, length int) bool { return len(value) == length && !allZeroBytes(value) }

func allZeroBytes(value []byte) bool {
	for _, item := range value {
		if item != 0 {
			return false
		}
	}
	return true
}

func marshalOTLP(message proto.Message) ([]byte, error) {
	if message == nil {
		return nil, nil
	}
	return proto.Marshal(message)
}

func otlpStringAttribute(attributes []*commonpb.KeyValue, name string) string {
	for _, attribute := range attributes {
		if attribute.GetKey() == name && attribute.GetValue().GetStringValue() != "" {
			return attribute.GetValue().GetStringValue()
		}
	}
	return ""
}

func otlpAttributeMap(attributes []*commonpb.KeyValue) map[string]any {
	if len(attributes) == 0 {
		return nil
	}
	result := make(map[string]any, len(attributes))
	for _, attribute := range attributes {
		if attribute == nil || attribute.GetKey() == "" {
			continue
		}
		result[attribute.GetKey()] = otlpAnyValue(attribute.GetValue())
	}
	return result
}

func otlpAnyValue(value *commonpb.AnyValue) any {
	if value == nil {
		return nil
	}
	switch typed := value.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return typed.StringValue
	case *commonpb.AnyValue_BoolValue:
		return typed.BoolValue
	case *commonpb.AnyValue_IntValue:
		return typed.IntValue
	case *commonpb.AnyValue_DoubleValue:
		return typed.DoubleValue
	case *commonpb.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(typed.BytesValue)
	case *commonpb.AnyValue_ArrayValue:
		items := make([]any, 0, len(typed.ArrayValue.GetValues()))
		for _, item := range typed.ArrayValue.GetValues() {
			items = append(items, otlpAnyValue(item))
		}
		return items
	case *commonpb.AnyValue_KvlistValue:
		return otlpAttributeMap(typed.KvlistValue.GetValues())
	default:
		return nil
	}
}

func otlpAnyText(value *commonpb.AnyValue) string {
	if value == nil {
		return ""
	}
	if text, ok := value.GetValue().(*commonpb.AnyValue_StringValue); ok {
		return text.StringValue
	}
	encoded, err := json.Marshal(otlpAnyValue(value))
	if err != nil {
		return ""
	}
	return string(encoded)
}

func normalizeTelemetryFilter(filter TelemetryFilter) TelemetryFilter {
	if filter.Limit < 1 {
		filter.Limit = maxTelemetryPageSize
	}
	if filter.Limit > maxTelemetryPageSize {
		filter.Limit = maxTelemetryPageSize
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	if filter.Offset > 100000 {
		filter.Offset = 100000
	}
	filter.Search = boundedText(strings.TrimSpace(filter.Search), 256)
	filter.Service = boundedText(strings.TrimSpace(filter.Service), 256)
	filter.TraceID = strings.ToLower(strings.TrimSpace(filter.TraceID))
	return filter
}

func telemetryWindow(filter TelemetryFilter) (int64, int64) {
	now := time.Now()
	oldest := now.Add(-3650 * 24 * time.Hour).UnixMilli()
	latest := now.Add(5 * time.Minute).UnixMilli()
	to := filter.ToMS
	if to <= 0 {
		to = now.UnixMilli()
	}
	if to > latest {
		to = latest
	}
	if to < oldest {
		to = oldest
	}
	from := filter.FromMS
	if from <= 0 {
		from = now.Add(-time.Hour).UnixMilli()
	}
	if from < oldest {
		from = oldest
	}
	if from > latest {
		from = latest
	}
	if from > to {
		from, to = to, from
	}
	if to-from > int64((3650*24*time.Hour)/time.Millisecond) {
		from = to - int64((3650*24*time.Hour)/time.Millisecond)
	}
	// Both endpoints are inclusive buckets in Unix milliseconds.
	const nanosPerMillisecond = int64(time.Millisecond)
	return from * nanosPerMillisecond, to*nanosPerMillisecond + nanosPerMillisecond - 1
}

func telemetryStatus(status int32) string {
	switch status {
	case int32(tracepb.Status_STATUS_CODE_ERROR):
		return "error"
	case int32(tracepb.Status_STATUS_CODE_OK):
		return "ok"
	default:
		return "unset"
	}
}

func boundedText(value string, max int) string {
	if len(value) <= max {
		return value
	}
	value = value[:max]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}

func ftsLiteral(value string) string { return `"` + strings.ReplaceAll(value, `"`, `""`) + `"` }
