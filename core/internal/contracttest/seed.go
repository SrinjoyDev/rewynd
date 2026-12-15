// Package contracttest pins rewynd's JSON contracts (dashboard REQ-060, agent-loop REQ-170): a
// fixed recorded buffer, golden files for every CLI JSON output and every MCP tool output, and
// the allowance list of the additive fields later cards may introduce. Only tests import it.
package contracttest

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/SrinjoyDev/rewynd/core/internal/otlp"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// Base is the fixed clock every seeded timestamp hangs off (unix ns), the same base
// cmd/eval-seed uses. Nothing in the seed reads the wall clock.
const Base int64 = 1_000_000_000_000

// SeededRequest is one request Seed records.
type SeededRequest struct {
	Name string // also the variant in golden file names, e.g. show.checkout-500.json
	ID   string // trace id = request id
}

// Seeded lists the requests Seed records, oldest first. Each starts 10 s after the previous one,
// so every list is in one total order. The first four are cmd/eval-seed's benchmark scenarios
// (bench/agent-eval); the last two fill every model field those four leave empty.
var Seeded = []SeededRequest{
	{"checkout-500", hexID(evalID(10, 16))},
	{"users-nplus1", hexID(evalID(50, 16))},
	{"pay-502", hexID(evalID(200, 16))},
	{"email-job", hexID(evalID(300, 16))},
	{"orders-update", "c0ffee010000000000000000000000aa"},
	{"order-not-found", "c0ffee020000000000000000000000bb"},
}

// Seed records the fixed buffer into a new database in a temp directory, through an in-process
// OTLP/HTTP receiver, exactly as a running core records it. It returns the open store and the
// database path, which tests pass to the CLI and MCP server as REWYND_DB. The developer's own
// recording is never touched.
func Seed(t testing.TB) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("contracttest: open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	r := Record(t, st)
	recordCheckout500(r, Base)
	recordUsersNPlusOne(r, Base+sec(10))
	recordPay502(r, Base+sec(20))
	recordEmailJob(r, Base+sec(30))
	recordOrdersUpdate(r, Base+sec(40))
	recordOrderNotFound(r, Base+sec(50))
	return st, path
}

// Recorder posts OTLP exports to an in-process OTLP/HTTP receiver that writes into one store.
type Recorder struct {
	t   testing.TB
	srv *httptest.Server
}

// Record starts an in-process receiver on a free loopback port, writing into st. It stops when
// the test ends.
func Record(t testing.TB, st *store.Store) *Recorder {
	t.Helper()
	srv := httptest.NewServer(otlp.NewReceiver(st).Handler())
	t.Cleanup(srv.Close)
	return &Recorder{t: t, srv: srv}
}

// Traces exports spans under one service, as one OTLP/HTTP trace export.
func (r *Recorder) Traces(service string, spans ...*tracepb.Span) {
	r.t.Helper()
	r.post("/v1/traces", &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   resource(service),
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}})
}

// Logs exports log records under one service and instrumentation scope.
func (r *Recorder) Logs(service, scope string, records ...*logspb.LogRecord) {
	r.t.Helper()
	r.post("/v1/logs", &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: resource(service),
		ScopeLogs: []*logspb.ScopeLogs{{
			Scope:      &commonpb.InstrumentationScope{Name: scope},
			LogRecords: records,
		}},
	}}})
}

// Probe records one more single-span HTTP request, with fixed ids derived from n, starting after
// every seeded request, for tests that need a request recorded after Seed (tail, baselines).
// Its trace id is ProbeID(n).
func (r *Recorder) Probe(n int, method, path string, status int) {
	r.t.Helper()
	start := Base + sec(100) + sec(int64(n))
	r.Traces("api", httpServer(mustHex(ProbeID(n)), mustHex(fmt.Sprintf("feed%04x00000001", n)), nil,
		method, path, "", status, start, start+ms(12)))
}

// ProbeID is the trace id of the request Probe(n) records.
func ProbeID(n int) string { return fmt.Sprintf("feed%04x000000000000000000000000", n) }

func (r *Recorder) post(path string, msg proto.Message) {
	r.t.Helper()
	body, err := proto.Marshal(msg)
	if err != nil {
		r.t.Fatalf("contracttest: marshal %s: %v", path, err)
	}
	resp, err := http.Post(r.srv.URL+path, "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		r.t.Fatalf("contracttest: POST %s: %v", path, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		r.t.Fatalf("contracttest: POST %s: status %d", path, resp.StatusCode)
	}
}

// The four benchmark scenarios, as cmd/eval-seed records them (same spans, attributes, ids and
// relative timings); only each scenario's start differs, so the list order is total.

// Task 1 — checkout-500: a 500 whose trace has the failing INSERT and the not-null exception.
func recordCheckout500(r *Recorder, t0 int64) {
	root := evalHTTPRoot(10, "POST", "/api/checkout", 500, t0, 95)
	root.Events = []*tracepb.Span_Event{evalException("DatabaseError",
		`null value in column "total" of relation "orders" violates not-null constraint`,
		"at Query.run (db.ts:88)\nat async createOrder (checkout.ts:34)", t0+ms(80))}
	r.Traces("api", root,
		evalDBSpan(10, 30, "SELECT id, price FROM items WHERE cart_id = $1", t0, 5, 8),
		evalDBSpan(10, 31, "INSERT INTO orders (user_id, total) VALUES ($1, $2)", t0, 70, 18))
}

// Task 2 — users-nplus1: a slow endpoint whose trace shows one query per user.
func recordUsersNPlusOne(r *Recorder, t0 int64) {
	spans := []*tracepb.Span{evalHTTPRoot(50, "GET", "/api/users", 200, t0, 940)}
	spans = append(spans, evalDBSpan(50, 70, "SELECT id, name FROM users ORDER BY id", t0, 2, 4))
	for k := 0; k < 50; k++ {
		spans = append(spans, evalDBSpan(50, 100+k, "SELECT id, title FROM posts WHERE user_id = $1", t0, int64(8+k*18), 16))
	}
	r.Traces("api", spans...)
}

// Task 3 — pay-502: a 502 caused by the payments API answering 500.
func recordPay502(r *Recorder, t0 int64) {
	root := evalHTTPRoot(200, "POST", "/api/pay", 502, t0, 310)
	out := &tracepb.Span{TraceId: evalID(200, 16), SpanId: evalID(201+1, 8), ParentSpanId: evalID(201, 8), Name: "POST charge",
		Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: uint64(t0 + ms(20)), EndTimeUnixNano: uint64(t0 + ms(300)),
		Attributes: []*commonpb.KeyValue{str("http.request.method", "POST"), str("url.full", "https://payments.acme.com/v1/charge"), num("http.response.status_code", 500)},
		Status:     &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}}
	r.Traces("api", root, out)
}

// Task 4 — email-job: a background job (no HTTP request) that fails with an SMTP exception.
func recordEmailJob(r *Recorder, t0 int64) {
	job := &tracepb.Span{TraceId: evalID(300, 16), SpanId: evalID(301, 8), Name: "email.send process", Kind: tracepb.Span_SPAN_KIND_CONSUMER,
		StartTimeUnixNano: uint64(t0), EndTimeUnixNano: uint64(t0 + ms(40)),
		Attributes: []*commonpb.KeyValue{str("messaging.system", "redis"), str("messaging.destination.name", "email.send"), str("messaging.operation", "process")},
		Status:     &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR},
		Events:     []*tracepb.Span_Event{evalException("SMTPConnectError", "connection refused: smtp.mailer.internal:587", "at sendMail (mailer.ts:51)\nat processJob (worker.ts:22)", t0+ms(35))}}
	r.Traces("worker", job)
}

// orders-update is a slow, successful distributed request that fills the fields the benchmark
// scenarios leave empty: route, request and response payload, a span with status ok, an internal
// span, a slow query, a failed query, a successful outbound call into a second instrumented
// service, and logs from both services. The downstream export arrives first, so the entry
// service must still win as the request's root. No value in it is sensitive or credential-shaped,
// so redaction (dashboard REQ-041) leaves it unchanged.
func recordOrdersUpdate(r *Recorder, t0 int64) {
	trace := mustHex(Seeded[4].ID)
	span := func(n int) []byte { return mustHex(fmt.Sprintf("c0ffee01%08x", n)) }

	inventoryRoot := httpServer(trace, span(6), span(5), "GET", "/v1/items/42", "/v1/items/:id", 200, t0+ms(210), t0+ms(1090))
	r.Traces("inventory", inventoryRoot,
		dbSpan(trace, span(7), span(6), "mysql", "SELECT qty FROM stock WHERE item_id = ?", t0+ms(220), t0+ms(235), nil))

	root := httpServer(trace, span(1), nil, "PUT", "/api/orders/42", "/api/orders/:id", 200, t0, t0+ms(1250))
	root.Attributes = append(root.Attributes,
		num("server.port", 8080),
		str("rewynd.request.headers", `{"content-type":"application/json","x-request-id":"req-42"}`),
		str("rewynd.request.body", `{"status":"shipped","notify":true}`),
		str("rewynd.response.headers", `{"content-type":"application/json","x-request-id":"req-42"}`))
	root.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_OK}
	validate := &tracepb.Span{TraceId: trace, SpanId: span(2), ParentSpanId: span(1), Name: "validate order",
		Kind: tracepb.Span_SPAN_KIND_INTERNAL, StartTimeUnixNano: uint64(t0 + ms(5)), EndTimeUnixNano: uint64(t0 + ms(8))}
	out := &tracepb.Span{TraceId: trace, SpanId: span(5), ParentSpanId: span(1), Name: "GET inventory",
		Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: uint64(t0 + ms(200)), EndTimeUnixNano: uint64(t0 + ms(1100)),
		Attributes: []*commonpb.KeyValue{str("http.request.method", "GET"), str("url.full", "http://inventory.internal/v1/items/42"), num("http.response.status_code", 200)}}
	r.Traces("orders", root, validate,
		dbSpan(trace, span(3), span(1), "postgresql", "SELECT id, status FROM orders WHERE id = $1", t0+ms(10), t0+ms(130), nil),
		dbSpan(trace, span(4), span(1), "postgresql", "UPDATE orders SET status = 'shipped' WHERE id = 42", t0+ms(140), t0+ms(170),
			&tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "deadlock detected"}),
		out)

	r.Logs("orders", "@opentelemetry/instrumentation-pino",
		&logspb.LogRecord{TimeUnixNano: uint64(t0 + ms(6)), TraceId: trace, SpanId: span(1),
			SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, Body: strValue("updating order 42"),
			Attributes: []*commonpb.KeyValue{num("order_id", 42)}},
		&logspb.LogRecord{TimeUnixNano: uint64(t0 + ms(175)), TraceId: trace, SpanId: span(4),
			SeverityText: "WARN", Body: strValue("order 42: status update failed (deadlock detected), retrying")})
	r.Logs("inventory", "@opentelemetry/instrumentation-pino",
		&logspb.LogRecord{TimeUnixNano: uint64(t0 + ms(225)), TraceId: trace, SpanId: span(7),
			SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG, Body: strValue("stock lookup item 42")})
}

// order-not-found is a fast, clean 4xx with one query.
func recordOrderNotFound(r *Recorder, t0 int64) {
	trace := mustHex(Seeded[5].ID)
	span := func(n int) []byte { return mustHex(fmt.Sprintf("c0ffee02%08x", n)) }
	r.Traces("orders",
		httpServer(trace, span(1), nil, "GET", "/api/orders/999", "/api/orders/:id", 404, t0, t0+ms(4)),
		dbSpan(trace, span(2), span(1), "postgresql", "SELECT id, status FROM orders WHERE id = $1", t0+ms(1), t0+ms(2), nil))
}

// cmd/eval-seed's span builders, with the scenario start passed in.

func evalID(n, sz int) []byte {
	b := make([]byte, sz)
	for j := range b {
		b[j] = byte(n + j)
	}
	return b
}

func evalHTTPRoot(tid int, method, path string, status int, t0, dur int64) *tracepb.Span {
	sp := &tracepb.Span{TraceId: evalID(tid, 16), SpanId: evalID(tid+1, 8), Name: method + " " + path, Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: uint64(t0), EndTimeUnixNano: uint64(t0 + ms(dur)),
		Attributes: []*commonpb.KeyValue{str("http.request.method", method), str("url.path", path), num("http.response.status_code", int64(status))}}
	if status >= 500 {
		sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	}
	return sp
}

func evalDBSpan(tid, sid int, stmt string, t0, start, dur int64) *tracepb.Span {
	return &tracepb.Span{TraceId: evalID(tid, 16), SpanId: evalID(sid, 8), ParentSpanId: evalID(tid+1, 8), Name: "query", Kind: tracepb.Span_SPAN_KIND_CLIENT,
		StartTimeUnixNano: uint64(t0 + ms(start)), EndTimeUnixNano: uint64(t0 + ms(start+dur)),
		Attributes: []*commonpb.KeyValue{str("db.system", "postgresql"), str("db.statement", stmt)}}
}

func evalException(typ, msg, stack string, at int64) *tracepb.Span_Event {
	return &tracepb.Span_Event{Name: "exception", TimeUnixNano: uint64(at), Attributes: []*commonpb.KeyValue{
		str("exception.type", typ), str("exception.message", msg), str("exception.stacktrace", stack)}}
}

// Builders for the coverage scenarios, on the current semantic conventions.

func httpServer(trace, span, parent []byte, method, path, route string, status int, start, end int64) *tracepb.Span {
	attrs := []*commonpb.KeyValue{str("http.request.method", method), str("url.path", path), num("http.response.status_code", int64(status))}
	if route != "" {
		attrs = append(attrs, str("http.route", route))
	}
	sp := &tracepb.Span{TraceId: trace, SpanId: span, ParentSpanId: parent, Name: method + " " + path, Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: uint64(start), EndTimeUnixNano: uint64(end), Attributes: attrs}
	if route != "" {
		sp.Name = method + " " + route
	}
	return sp
}

func dbSpan(trace, span, parent []byte, system, stmt string, start, end int64, status *tracepb.Status) *tracepb.Span {
	return &tracepb.Span{TraceId: trace, SpanId: span, ParentSpanId: parent, Name: "query", Kind: tracepb.Span_SPAN_KIND_CLIENT,
		StartTimeUnixNano: uint64(start), EndTimeUnixNano: uint64(end), Status: status,
		Attributes: []*commonpb.KeyValue{str("db.system", system), str("db.query.text", stmt)}}
}

func resource(service string) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", service)}}
}

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: strValue(v)}
}

func strValue(v string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}
}

func num(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func ms(n int64) int64  { return n * 1_000_000 }
func sec(n int64) int64 { return n * 1_000_000_000 }

func hexID(b []byte) string { return hex.EncodeToString(b) }

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("contracttest: bad hex id " + s)
	}
	return b
}
