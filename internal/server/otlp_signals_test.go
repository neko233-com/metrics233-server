package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	collectlog "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collecttrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var (
	fixtureTraceID = []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	fixtureSpanID  = []byte{1, 2, 3, 4, 5, 6, 7, 8}
)

func TestOTLPSignalsAcceptJSONAndProtobufAndAreQueryable(t *testing.T) {
	for _, format := range []struct {
		name        string
		contentType string
		marshal     func(proto.Message) ([]byte, error)
	}{
		{"protobuf", "application/x-protobuf", proto.Marshal},
		{"json", "application/json", func(message proto.Message) ([]byte, error) { return protojson.Marshal(message) }},
	} {
		t.Run(format.name, func(t *testing.T) {
			_, handler := setup(t, "")
			bucket := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
			now := uint64(bucket.Add(900 * time.Microsecond).UnixNano())
			window := fmt.Sprintf("from=%d&to=%d", bucket.UnixMilli(), bucket.UnixMilli())
			traceRequest := traceFixture(now)
			traceBody, err := format.marshal(traceRequest)
			require.NoError(t, err)
			traceResponse := postOTLP(t, handler, "/v1/traces", format.contentType, traceBody)
			require.Equal(t, http.StatusOK, traceResponse.Code, traceResponse.Body.String())
			require.Equal(t, "1", traceResponse.Header().Get("X-Accepted-Spans"))
			require.Empty(t, decodeTraceResponse(t, format.contentType, traceResponse.Body.Bytes()).GetPartialSuccess())

			traceList := httptest.NewRecorder()
			handler.ServeHTTP(traceList, httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/traces?"+window, nil))
			require.Equal(t, http.StatusOK, traceList.Code, traceList.Body.String())
			var traceResult struct {
				Traces []map[string]any `json:"traces"`
			}
			require.NoError(t, json.Unmarshal(traceList.Body.Bytes(), &traceResult))
			require.Len(t, traceResult.Traces, 1)

			traceID := fmt.Sprintf("%x", fixtureTraceID)
			tracePath := "/api/v1/telemetry/traces/" + traceID
			traceDetail := httptest.NewRecorder()
			handler.ServeHTTP(traceDetail, httptest.NewRequest(http.MethodGet, tracePath, nil))
			require.Equal(t, http.StatusOK, traceDetail.Code, traceDetail.Body.String())
			var detail struct {
				Spans []map[string]any `json:"spans"`
			}
			require.NoError(t, json.Unmarshal(traceDetail.Body.Bytes(), &detail))
			require.Len(t, detail.Spans, 1)
			require.Equal(t, "GET /orders", detail.Spans[0]["name"])

			logRequest := logFixture(now)
			logBody, err := format.marshal(logRequest)
			require.NoError(t, err)
			logResponse := postOTLP(t, handler, "/otlp/v1/logs", format.contentType, logBody)
			require.Equal(t, http.StatusOK, logResponse.Code, logResponse.Body.String())
			require.Equal(t, "1", logResponse.Header().Get("X-Accepted-Log-Records"))
			require.Empty(t, decodeLogResponse(t, format.contentType, logResponse.Body.Bytes()).GetPartialSuccess())

			logsPath := "/api/v1/telemetry/logs?service=sfgo-gateway&traceId=" + url.QueryEscape(traceID) + "&search=payment&" + window
			logs := httptest.NewRecorder()
			handler.ServeHTTP(logs, httptest.NewRequest(http.MethodGet, logsPath, nil))
			require.Equal(t, http.StatusOK, logs.Code, logs.Body.String())
			var logResult struct {
				Logs []map[string]any `json:"logs"`
			}
			require.NoError(t, json.Unmarshal(logs.Body.Bytes(), &logResult))
			require.Len(t, logResult.Logs, 1)
			require.Equal(t, traceID, logResult.Logs[0]["traceId"])
			require.Equal(t, "payment failed", logResult.Logs[0]["bodyText"])
		})
	}
}

func TestOTLPSignalsReturnPartialSuccessAndEnforcePost(t *testing.T) {
	_, handler := setup(t, "")
	now := uint64(time.Now().UnixNano())
	traceRequest := traceFixture(now)
	traceRequest.ResourceSpans[0].ScopeSpans[0].Spans = append(traceRequest.ResourceSpans[0].ScopeSpans[0].Spans,
		&tracepb.Span{TraceId: make([]byte, 16), SpanId: fixtureSpanID, StartTimeUnixNano: now, EndTimeUnixNano: now + 1})
	traceBody, err := proto.Marshal(traceRequest)
	require.NoError(t, err)
	traceResponse := postOTLP(t, handler, "/otlp/v1/traces", "application/x-protobuf", traceBody)
	require.Equal(t, http.StatusOK, traceResponse.Code, traceResponse.Body.String())
	require.Equal(t, "1", traceResponse.Header().Get("X-Accepted-Spans"))
	require.EqualValues(t, 1, decodeTraceResponse(t, "application/x-protobuf", traceResponse.Body.Bytes()).GetPartialSuccess().GetRejectedSpans())

	logRequest := logFixture(now)
	logRequest.ResourceLogs[0].ScopeLogs[0].LogRecords = append(logRequest.ResourceLogs[0].ScopeLogs[0].LogRecords,
		&logspb.LogRecord{TraceId: make([]byte, 16), SpanId: fixtureSpanID, TimeUnixNano: now})
	logBody, err := proto.Marshal(logRequest)
	require.NoError(t, err)
	logResponse := postOTLP(t, handler, "/v1/logs", "application/x-protobuf", logBody)
	require.Equal(t, http.StatusOK, logResponse.Code, logResponse.Body.String())
	require.Equal(t, "1", logResponse.Header().Get("X-Accepted-Log-Records"))
	require.EqualValues(t, 1, decodeLogResponse(t, "application/x-protobuf", logResponse.Body.Bytes()).GetPartialSuccess().GetRejectedLogRecords())

	for _, path := range []string{"/v1/traces", "/otlp/v1/traces", "/v1/logs", "/otlp/v1/logs"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusMethodNotAllowed, response.Code, path)
		require.Equal(t, http.MethodPost, response.Header().Get("Allow"), path)
	}
}

func traceFixture(now uint64) *collecttrace.ExportTraceServiceRequest {
	span := &tracepb.Span{
		TraceId: fixtureTraceID, SpanId: fixtureSpanID, Name: "GET /orders", Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: now, EndTimeUnixNano: now + uint64(5*time.Millisecond),
		Attributes: []*commonpb.KeyValue{{Key: "http.route", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "/orders"}}}},
		Status:     &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK},
	}
	scope := &tracepb.ScopeSpans{Scope: &commonpb.InstrumentationScope{Name: "gateway.test", Version: "1"}, Spans: []*tracepb.Span{span}}
	resourceSpans := &tracepb.ResourceSpans{Resource: telemetryResource(), ScopeSpans: []*tracepb.ScopeSpans{scope}}
	return &collecttrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{resourceSpans}}
}

func logFixture(now uint64) *collectlog.ExportLogsServiceRequest {
	record := &logspb.LogRecord{
		TimeUnixNano: now, ObservedTimeUnixNano: now, SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_WARN, SeverityText: "WARN",
		TraceId: fixtureTraceID, SpanId: fixtureSpanID,
		Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "payment failed"}},
	}
	scope := &logspb.ScopeLogs{Scope: &commonpb.InstrumentationScope{Name: "gateway.test", Version: "1"}, LogRecords: []*logspb.LogRecord{record}}
	resourceLogs := &logspb.ResourceLogs{Resource: telemetryResource(), ScopeLogs: []*logspb.ScopeLogs{scope}}
	return &collectlog.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{resourceLogs}}
}

func telemetryResource() *resourcepb.Resource {
	serviceName := &commonpb.KeyValue{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "sfgo-gateway"}}}
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{serviceName}}
}

func postOTLP(t *testing.T, handler http.Handler, path, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func decodeTraceResponse(t *testing.T, contentType string, body []byte) *collecttrace.ExportTraceServiceResponse {
	t.Helper()
	var response collecttrace.ExportTraceServiceResponse
	if contentType == "application/json" {
		require.NoError(t, protojson.Unmarshal(body, &response))
	} else {
		require.NoError(t, proto.Unmarshal(body, &response))
	}
	return &response
}

func decodeLogResponse(t *testing.T, contentType string, body []byte) *collectlog.ExportLogsServiceResponse {
	t.Helper()
	var response collectlog.ExportLogsServiceResponse
	if contentType == "application/json" {
		require.NoError(t, protojson.Unmarshal(body, &response))
	} else {
		require.NoError(t, proto.Unmarshal(body, &response))
	}
	return &response
}
