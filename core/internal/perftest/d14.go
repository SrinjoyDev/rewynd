package perftest

// D-14's average request, the one request every performance check of the dashboard seeds
// (NFR-010, Technical Design §10.2): 20 spans (its server span, 10 identical queries, so every
// request is N+1-flagged, the worst case, 4 outbound calls and 5 internal spans) and 5 logs.
// Requests are numbered from 0 and request i is the same on every run, with fixed ids and
// timestamps, so the first 1,000 of the 50,000-request set are the 1,000-request set.
//
// Model renders requests as the store's types, the way ingest decodes them, for the performance
// tests that write a store directly. Export renders the same requests as OTLP, which
// `eval-seed -fixtures perf` sends to a core. d14_test.go proves that both record the same
// requests.

import (
	"encoding/hex"
	"fmt"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// D-14's request, per request.
const (
	Spans    = 20 // the server span, Queries, Outbound and 5 internal spans
	Queries  = 10
	Outbound = 4
	Logs     = 5
)

// Sizes are NFR-010's two buffers: the default 1,000 requests and the raised 50,000.
var Sizes = []int{1000, 50000}

// BatchSize is how many requests one batch or export holds.
const BatchSize = 500

// Base is when request 0 starts, 2026-10-27T00:00:00Z. Each request starts Spacing after the one
// before, so 50,000 requests cover 83 minutes: D-14's long session at 10 requests a second.
const (
	Base    int64 = 1_793_059_200 * 1_000_000_000
	Spacing int64 = 100 * 1_000_000
)

// Every query runs Statement, which ingest normalizes to Norm.
const (
	Statement = "SELECT * FROM posts WHERE user_id = $1"
	Norm      = "SELECT * FROM posts WHERE user_id = ?"
)

// Services are the entry services the requests rotate over. Every sixth request is a gateway
// trace whose last five queries ran in billing, so the any-span service filter has work to do.
var Services = []string{"gateway", "billing", "orders"}

// The 40 endpoints: 8 resources under 5 methods.
var (
	resources = []string{"users", "orders", "items", "carts", "invoices", "payments", "products", "reviews"}
	methods   = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	upstreams = []string{"inventory", "pricing", "accounts", "reviews"}
)

// TraceID is request i's trace id: 32 hex characters spread over the whole key space, as random
// trace ids are, and different for every i.
func TraceID(i int) string {
	n := uint64(i) + 1
	return fmt.Sprintf("%016x%016x", n*0x9e3779b97f4a7c15, n*0xc2b2ae3d27d4eb4f)
}

// spanID is span n of request i: 16 hex characters, different for every span of every request.
func spanID(i, n int) string {
	k := uint64(i)*Spans + uint64(n) + 1
	return fmt.Sprintf("%016x", k*0xd6e8feb86659fd93)
}

// Start is when request i starts, in unix nanoseconds.
func Start(i int) int64 { return Base + int64(i)*Spacing }

type spanKind int

const (
	serverSpan spanKind = iota
	querySpan
	outboundSpan
	internalSpan
)

type span struct {
	id, service, name string
	kind              spanKind
	start, end        int64
	url               string // an outbound call's
}

type logLine struct {
	span           string
	at             int64
	level, message string
}

// request is request i, the one definition Model and Export both render.
type request struct {
	traceID, service, method, route, path string
	status                                int
	start, end                            int64
	spans                                 []span
	logs                                  []logLine
}

func build(i int) request {
	res, method := resources[i%len(resources)], methods[(i/len(resources))%len(methods)]
	r := request{
		traceID: TraceID(i), service: Services[i%len(Services)], method: method,
		route: "/api/" + res + "/:id", path: fmt.Sprintf("/api/%s/%d", res, i), status: 200, start: Start(i),
	}
	switch i % 10 {
	case 8:
		r.status = 404
	case 9:
		r.status = 500
	}
	dur := int64(5+(i*7919)%995) * 1_000_000 // 5 ms to 999 ms
	if i%50 == 49 {
		dur = 1500 * 1_000_000 // one in fifty is slow
	}
	r.end = r.start + dur
	at := func(k, of int64) int64 { return r.start + dur*k/of }

	r.spans = append(r.spans, span{id: spanID(i, 0), service: r.service, name: method + " " + r.route, kind: serverSpan, start: r.start, end: r.end})
	for q := 1; q <= Queries; q++ {
		svc := r.service
		if i%6 == 0 && q > Queries/2 {
			svc = "billing"
		}
		r.spans = append(r.spans, span{id: spanID(i, q), service: svc, name: "pg.query", kind: querySpan, start: at(int64(q), 24), end: at(int64(q), 24) + dur/48})
	}
	for o := 0; o < Outbound; o++ {
		start := at(int64(11+2*o), 24)
		r.spans = append(r.spans, span{id: spanID(i, 1+Queries+o), service: r.service, name: "GET", kind: outboundSpan, start: start, end: start + dur/24,
			url: fmt.Sprintf("http://%s.internal/v1/%s/%d", upstreams[o], res, i)})
	}
	for k := 0; k < Spans-1-Queries-Outbound; k++ {
		start := at(int64(19+k), 24)
		r.spans = append(r.spans, span{id: spanID(i, 1+Queries+Outbound+k), service: r.service, name: fmt.Sprintf("step %d", k+1), kind: internalSpan, start: start, end: start + dur/48})
	}
	for k := 0; k < Logs; k++ {
		level := "info"
		if k == Logs-1 && r.status == 500 {
			level = "error"
		} else if k == Logs-1 && r.status == 404 {
			level = "warn"
		}
		step := r.spans[1+Queries+Outbound+k]
		r.logs = append(r.logs, logLine{span: step.id, at: step.start, level: level, message: fmt.Sprintf("%s %s: step %d done", method, r.path, k+1)})
	}
	return r
}

// Batch is requests as the store's types: the fields of store.Batch, which this package cannot
// name, because the store's own tests import it.
type Batch struct {
	Requests []model.Request
	Spans    []model.Span
	Logs     []model.Log
}

// Model is requests from to to-1 as ingest decodes their Export, except that each log has a fixed
// id where ingest draws a random one.
func Model(from, to int) Batch {
	var b Batch
	for i := from; i < to; i++ {
		r := build(i)
		b.Requests = append(b.Requests, model.Request{ID: r.traceID, SchemaVersion: model.SchemaVersion, TraceID: r.traceID,
			Service: r.service, Kind: model.KindHTTP, Method: r.method, Path: r.path, Route: r.route, StatusCode: r.status,
			StartedAt: r.start, EndedAt: r.end, DurationMs: millis(r.end - r.start), Error: r.status >= 500})
		for _, sp := range r.spans {
			attrs := map[string]any{"service.name": sp.service}
			m := model.Span{SpanID: sp.id, RequestID: r.traceID, TraceID: r.traceID, Service: sp.service, Name: sp.name,
				StartedAt: sp.start, EndedAt: sp.end, DurationMs: millis(sp.end - sp.start), Status: "unset", Attributes: attrs}
			switch sp.kind {
			case serverSpan:
				m.Type = model.SpanHTTPServer
				attrs["http.request.method"], attrs["url.path"], attrs["http.route"] = r.method, r.path, r.route
				attrs["http.response.status_code"] = int64(r.status)
				if r.status >= 500 {
					m.Status = "error"
				}
			case querySpan:
				m.Type, m.ParentSpanID = model.SpanDBQuery, r.spans[0].id
				attrs["db.system"], attrs["db.statement"], attrs["db.statement.norm"] = "postgresql", Statement, Norm
			case outboundSpan:
				m.Type, m.ParentSpanID = model.SpanHTTPClient, r.spans[0].id
				attrs["http.request.method"], attrs["url.full"], attrs["http.response.status_code"] = "GET", sp.url, int64(200)
				attrs["http.method"], attrs["http.url"], attrs["http.status_code"] = "GET", sp.url, 200
			case internalSpan:
				m.Type, m.ParentSpanID = model.SpanInternal, r.spans[0].id
			}
			b.Spans = append(b.Spans, m)
		}
		for k, l := range r.logs {
			b.Logs = append(b.Logs, model.Log{ID: fmt.Sprintf("log_%s%02d", r.traceID, k), RequestID: r.traceID, Service: r.service,
				TraceID: r.traceID, SpanID: l.span, At: l.at, Level: l.level, Message: l.message, Source: "pino",
				Attributes: map[string]any{"service.name": r.service}})
		}
	}
	return b
}

// Seed hands requests 0 to n-1 to write, BatchSize at a time, oldest first.
func Seed(n int, write func(Batch) error) error {
	for from := 0; from < n; from += BatchSize {
		if err := write(Model(from, min(from+BatchSize, n))); err != nil {
			return err
		}
	}
	return nil
}

// Export is requests from to to-1 as one OTLP trace export and one log export, each grouped by the
// service that recorded it, as a Node app under the rewynd shim sends them (pino logs).
func Export(from, to int) (*coltracepb.ExportTraceServiceRequest, *collogspb.ExportLogsServiceRequest) {
	spans := map[string][]*tracepb.Span{}
	logs := map[string][]*logspb.LogRecord{}
	for i := from; i < to; i++ {
		r := build(i)
		traceID := mustHex(r.traceID)
		root := mustHex(r.spans[0].id)
		for _, sp := range r.spans {
			o := &tracepb.Span{TraceId: traceID, SpanId: mustHex(sp.id), Name: sp.name,
				StartTimeUnixNano: uint64(sp.start), EndTimeUnixNano: uint64(sp.end)}
			switch sp.kind {
			case serverSpan:
				o.Kind = tracepb.Span_SPAN_KIND_SERVER
				o.Attributes = []*commonpb.KeyValue{str("http.request.method", r.method), str("url.path", r.path),
					str("http.route", r.route), num("http.response.status_code", int64(r.status))}
				if r.status >= 500 {
					o.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
				}
			case querySpan:
				o.Kind, o.ParentSpanId = tracepb.Span_SPAN_KIND_CLIENT, root
				o.Attributes = []*commonpb.KeyValue{str("db.system", "postgresql"), str("db.statement", Statement)}
			case outboundSpan:
				o.Kind, o.ParentSpanId = tracepb.Span_SPAN_KIND_CLIENT, root
				o.Attributes = []*commonpb.KeyValue{str("http.request.method", "GET"), str("url.full", sp.url), num("http.response.status_code", 200)}
			case internalSpan:
				o.Kind, o.ParentSpanId = tracepb.Span_SPAN_KIND_INTERNAL, root
			}
			spans[sp.service] = append(spans[sp.service], o)
		}
		for _, l := range r.logs {
			logs[r.service] = append(logs[r.service], &logspb.LogRecord{TimeUnixNano: uint64(l.at), SeverityNumber: severity[l.level], SeverityText: l.level,
				Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: l.message}}, TraceId: traceID, SpanId: mustHex(l.span)})
		}
	}
	traces, logReq := &coltracepb.ExportTraceServiceRequest{}, &collogspb.ExportLogsServiceRequest{}
	for _, svc := range Services {
		if len(spans[svc]) > 0 {
			traces.ResourceSpans = append(traces.ResourceSpans, &tracepb.ResourceSpans{Resource: resource(svc),
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans[svc]}}})
		}
		if len(logs[svc]) > 0 {
			logReq.ResourceLogs = append(logReq.ResourceLogs, &logspb.ResourceLogs{Resource: resource(svc),
				ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "@opentelemetry/instrumentation-pino"}, LogRecords: logs[svc]}}})
		}
	}
	return traces, logReq
}

var severity = map[string]logspb.SeverityNumber{
	"info": logspb.SeverityNumber_SEVERITY_NUMBER_INFO, "warn": logspb.SeverityNumber_SEVERITY_NUMBER_WARN,
	"error": logspb.SeverityNumber_SEVERITY_NUMBER_ERROR,
}

func millis(ns int64) float64 { return float64(ns) / 1e6 }

func resource(svc string) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", svc), str("telemetry.sdk.language", "nodejs")}}
}

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func num(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("perftest: id " + s)
	}
	return b
}
