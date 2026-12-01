package server

import (
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/neko233-com/metrics233-server/internal/store"
	collectorlog "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func (s *Server) otlpTraces(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		otlpFail(w, r, http.StatusMethodNotAllowed, errors.New("OTLP traces endpoint accepts POST only"))
		return
	}
	body, jsonRequest, ok := readOTLPSignal(w, r)
	if !ok {
		return
	}
	var request collectortrace.ExportTraceServiceRequest
	if err := unmarshalOTLPSignal(body, jsonRequest, &request); err != nil {
		otlpFail(w, r, http.StatusBadRequest, errors.New("invalid OTLP trace request"))
		return
	}
	accepted, rejected, reason, err := s.Store.Telemetry.IngestTraces(r.Context(), &request)
	if err != nil {
		status := http.StatusServiceUnavailable
		if strings.Contains(err.Error(), "exceeds 10000") {
			status = http.StatusRequestEntityTooLarge
		}
		otlpFail(w, r, status, errors.New("trace storage unavailable or request exceeds limits; retry only storage failures"))
		return
	}
	noteTelemetryIngest(r, accepted, traceServiceName(&request))
	w.Header().Set("X-Accepted-Spans", strconv.FormatInt(accepted, 10))
	response := &collectortrace.ExportTraceServiceResponse{}
	if rejected > 0 {
		response.PartialSuccess = &collectortrace.ExportTracePartialSuccess{RejectedSpans: rejected, ErrorMessage: reason}
	}
	writeOTLPSignal(w, jsonRequest, response)
}

func (s *Server) otlpLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		otlpFail(w, r, http.StatusMethodNotAllowed, errors.New("OTLP logs endpoint accepts POST only"))
		return
	}
	body, jsonRequest, ok := readOTLPSignal(w, r)
	if !ok {
		return
	}
	var request collectorlog.ExportLogsServiceRequest
	if err := unmarshalOTLPSignal(body, jsonRequest, &request); err != nil {
		otlpFail(w, r, http.StatusBadRequest, errors.New("invalid OTLP log request"))
		return
	}
	accepted, rejected, reason, err := s.Store.Telemetry.IngestLogs(r.Context(), &request)
	if err != nil {
		status := http.StatusServiceUnavailable
		if strings.Contains(err.Error(), "exceeds 10000") {
			status = http.StatusRequestEntityTooLarge
		}
		otlpFail(w, r, status, errors.New("log storage unavailable or request exceeds limits; retry only storage failures"))
		return
	}
	noteTelemetryIngest(r, accepted, logServiceName(&request))
	w.Header().Set("X-Accepted-Log-Records", strconv.FormatInt(accepted, 10))
	response := &collectorlog.ExportLogsServiceResponse{}
	if rejected > 0 {
		response.PartialSuccess = &collectorlog.ExportLogsPartialSuccess{RejectedLogRecords: rejected, ErrorMessage: reason}
	}
	writeOTLPSignal(w, jsonRequest, response)
}

func noteTelemetryIngest(r *http.Request, accepted int64, service string) {
	batch, ok := r.Context().Value(reportingBatchKey{}).(*reportingBatch)
	if !ok || accepted <= 0 {
		return
	}
	batch.accepted += int(accepted)
	if batch.service == "" && len(service) > 0 && len(service) <= 128 && strings.IndexFunc(service, func(character rune) bool { return character < 0x20 || character == 0x7f }) < 0 {
		batch.service = service
	}
}

func traceServiceName(request *collectortrace.ExportTraceServiceRequest) string {
	for _, resourceSpans := range request.GetResourceSpans() {
		if name := telemetryResourceService(resourceSpans.GetResource()); name != "" {
			return name
		}
	}
	return ""
}

func logServiceName(request *collectorlog.ExportLogsServiceRequest) string {
	for _, resourceLogs := range request.GetResourceLogs() {
		if name := telemetryResourceService(resourceLogs.GetResource()); name != "" {
			return name
		}
	}
	return ""
}

func telemetryResourceService(resource *resourcepb.Resource) string {
	return otlpAttributes(resource)["service.name"]
}

func readOTLPSignal(w http.ResponseWriter, r *http.Request) ([]byte, bool, bool) {
	media, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Header.Get("Content-Type") != "" && (mediaErr != nil || (media != "application/json" && media != "application/x-protobuf")) {
		otlpFail(w, r, http.StatusUnsupportedMediaType, errors.New("OTLP requires application/json or application/x-protobuf"))
		return nil, false, false
	}
	body, err := readOTLPBody(r)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errOTLPBodyLimit) {
			status = http.StatusRequestEntityTooLarge
		}
		if errors.Is(err, errOTLPEncoding) {
			status = http.StatusUnsupportedMediaType
		}
		otlpFail(w, r, status, err)
		return nil, false, false
	}
	return body, media == "application/json", true
}

func unmarshalOTLPSignal(body []byte, jsonRequest bool, destination proto.Message) error {
	if jsonRequest {
		return (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(body, destination)
	}
	return proto.Unmarshal(body, destination)
}

func writeOTLPSignal(w http.ResponseWriter, jsonResponse bool, response proto.Message) {
	if jsonResponse {
		w.Header().Set("Content-Type", "application/json")
		body, err := protojson.Marshal(response)
		if err != nil {
			http.Error(w, "OTLP response encoding failed", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	body, err := proto.Marshal(response)
	if err != nil {
		http.Error(w, "OTLP response encoding failed", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func (s *Server) telemetryTraces(w http.ResponseWriter, r *http.Request) {
	filter, err := telemetryFilterFromRequest(r)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	traces, err := s.Store.Telemetry.ListTraces(r.Context(), filter)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, errors.New("trace query unavailable"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"traces": traces, "limit": filter.Limit, "offset": filter.Offset})
}

func (s *Server) telemetryTrace(w http.ResponseWriter, r *http.Request) {
	spans, err := s.Store.Telemetry.Trace(r.Context(), r.PathValue("traceID"))
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	truncated := len(spans) > store.TelemetryTraceSpansLimit
	if truncated {
		spans = spans[:store.TelemetryTraceSpansLimit]
	}
	writeJSON(w, http.StatusOK, map[string]any{"spans": spans, "truncated": truncated})
}

func (s *Server) telemetryLogs(w http.ResponseWriter, r *http.Request) {
	filter, err := telemetryFilterFromRequest(r)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	logs, err := s.Store.Telemetry.ListLogs(r.Context(), filter)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, errors.New("log query unavailable"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs, "limit": filter.Limit, "offset": filter.Offset})
}

func (s *Server) telemetryStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.Store.Telemetry.Stats(r.Context())
	if err != nil {
		fail(w, http.StatusServiceUnavailable, errors.New("telemetry stats unavailable"))
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func telemetryFilterFromRequest(r *http.Request) (store.TelemetryFilter, error) {
	query := r.URL.Query()
	filter := store.TelemetryFilter{Search: query.Get("search"), Service: query.Get("service"), TraceID: query.Get("traceId"), Limit: 200}
	for key, target := range map[string]*int64{"from": &filter.FromMS, "to": &filter.ToMS} {
		if value := query.Get(key); value != "" {
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return filter, errors.New("from/to must be Unix milliseconds")
			}
			*target = parsed
		}
	}
	for key, target := range map[string]*int{"limit": &filter.Limit, "offset": &filter.Offset} {
		if value := query.Get(key); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 {
				return filter, errors.New("limit/offset must be nonnegative integers")
			}
			*target = parsed
		}
	}
	return filter, nil
}
