package ingest

import (
	"crypto/rand"
	"encoding/hex"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/redact"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// newID returns a log/exception id that stays unique across core restarts on the same DB:
// 128 random bits in hex. Its 32-character suffix can never equal an older core's counter id
// ("log_N", at most 20 digits), so rows written before the upgrade never swallow new ones.
func newID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("ingest: crypto/rand: " + err.Error()) // never fall back to a guessable id
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}

// DecodeTraces decodes a trace export into a batch for the store, with every secret in it already
// redacted (REQ-041): both OTLP receivers write only what this returns.
func DecodeTraces(req *coltracepb.ExportTraceServiceRequest) store.Batch {
	b := decodeTraces(req)
	redact.Batch(&b)
	return b
}

// decodeTraces is DecodeTraces before redaction, kept apart only so the benchmark can measure
// what redaction adds.
func decodeTraces(req *coltracepb.ExportTraceServiceRequest) store.Batch {
	var b store.Batch
	for _, rs := range req.ResourceSpans {
		service := resourceService(rs.Resource)
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				decodeSpan(service, sp, &b)
			}
		}
	}
	return b
}

func decodeSpan(service string, sp *tracepb.Span, b *store.Batch) {
	attrs := attrsToMap(sp.Attributes)
	if attrs == nil {
		attrs = map[string]any{}
	}
	// Carry the resource's service on the span so it survives in attrs_json; this is what makes
	// a distributed trace (many services, one trace id) legible per service downstream.
	if service != "" {
		attrs["service.name"] = service
	}
	traceID := hexID(sp.TraceId)
	spanID := hexID(sp.SpanId)
	typ := classify(sp.Kind, attrs)
	statusErr := sp.Status != nil && sp.Status.Code == tracepb.Status_STATUS_CODE_ERROR

	switch typ {
	case model.SpanDBQuery:
		stmt := dbStatement(attrs)
		attrs["db.statement"] = stmt
		attrs["db.statement.norm"] = normalizeSQL(stmt)
		if params := takeParams(attrs); params != nil {
			attrs[paramsAttr] = params
		}
		// The store reads db.system; the stable convention renamed it db.system.name.
		if firstAttr(attrs, "db.system") == "" {
			if sys := firstAttr(attrs, "db.system.name"); sys != "" {
				attrs["db.system"] = sys
			}
		}
	case model.SpanHTTPClient:
		attrs["http.method"] = firstAttr(attrs, "http.method", "http.request.method")
		attrs["http.url"] = firstAttr(attrs, "http.url", "url.full")
		attrs["http.status_code"] = firstAttrInt(attrs, "http.status_code", "http.response.status_code")
	}

	started, ended := int64(sp.StartTimeUnixNano), int64(sp.EndTimeUnixNano)
	b.Spans = append(b.Spans, model.Span{
		SpanID: spanID, RequestID: traceID, TraceID: traceID, ParentSpanID: hexID(sp.ParentSpanId),
		Service: service, Name: sp.Name, Type: typ, StartedAt: started, EndedAt: ended,
		DurationMs: durationMs(started, ended), Status: statusString(sp.Status), Attributes: attrs,
	})

	switch typ {
	case model.SpanHTTPServer:
		method := firstAttr(attrs, "http.method", "http.request.method")
		route := firstAttr(attrs, "http.route")
		path := firstAttr(attrs, "url.path", "http.target")
		if path == "" {
			path = route
		}
		status := firstAttrInt(attrs, "http.status_code", "http.response.status_code")
		req := model.Request{
			ID: traceID, SchemaVersion: model.SchemaVersion, TraceID: traceID, Service: service,
			Kind: model.KindHTTP, Method: method, Path: path, Route: route, StatusCode: status,
			StartedAt: started, EndedAt: ended, DurationMs: durationMs(started, ended),
			Error: statusErr || status >= 500,
		}
		reqHeaders := parseHeaders(firstAttr(attrs, "rewynd.request.headers"))
		reqBody := firstAttr(attrs, "rewynd.request.body")
		if reqHeaders != nil || reqBody != "" {
			req.Request = &model.HTTPPayload{Headers: reqHeaders, Body: reqBody}
		}
		if h := parseHeaders(firstAttr(attrs, "rewynd.response.headers")); h != nil {
			req.Response = &model.HTTPPayload{Headers: h}
		}
		b.Requests = append(b.Requests, req)
	case model.SpanConsumer:
		// A queue/job consumer (or RPC server) — a flow with no HTTP root. Label it from the
		// messaging/RPC attributes, falling back to the span name.
		b.Requests = append(b.Requests, model.Request{
			ID: traceID, SchemaVersion: model.SchemaVersion, TraceID: traceID, Service: service,
			Kind: model.KindJob, Method: jobOperation(attrs), Path: jobLabel(attrs, sp.Name),
			StartedAt: started, EndedAt: ended, DurationMs: durationMs(started, ended),
			Error: statusErr,
		})
	}

	for _, ev := range sp.Events {
		if ev.Name != "exception" {
			continue
		}
		ea := attrsToMap(ev.Attributes)
		b.Exceptions = append(b.Exceptions, model.Exception{
			ID: newID("exc"), RequestID: traceID, SpanID: spanID,
			Type:    firstAttr(ea, "exception.type"),
			Message: firstAttr(ea, "exception.message"),
			Stack:   firstAttr(ea, "exception.stacktrace"),
			At:      int64(ev.TimeUnixNano),
		})
	}
}

func resourceService(r *resourcepb.Resource) string {
	if r == nil {
		return ""
	}
	return firstAttr(attrsToMap(r.Attributes), "service.name")
}

// jobOperation labels what a non-HTTP flow did: the messaging operation or RPC method.
func jobOperation(m map[string]any) string {
	if op := firstAttr(m, "messaging.operation.name", "messaging.operation.type", "messaging.operation"); op != "" {
		return op
	}
	if rpc := firstAttr(m, "rpc.method"); rpc != "" {
		return rpc
	}
	return "JOB"
}

// jobLabel names the flow: the queue/topic it consumed, the RPC service, or the span name.
func jobLabel(m map[string]any, spanName string) string {
	if d := firstAttr(m, "messaging.destination.name", "messaging.destination", "messaging.source.name"); d != "" {
		return d
	}
	if svc := firstAttr(m, "rpc.service"); svc != "" {
		return svc
	}
	return spanName
}

func durationMs(start, end int64) float64 {
	if end <= start {
		return 0
	}
	return float64(end-start) / 1e6
}

func statusString(s *tracepb.Status) string {
	if s == nil {
		return "unset"
	}
	switch s.Code {
	case tracepb.Status_STATUS_CODE_OK:
		return "ok"
	case tracepb.Status_STATUS_CODE_ERROR:
		return "error"
	}
	return "unset"
}
