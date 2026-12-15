package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
)

// The dashboard fixtures (-fixtures dashboard) are the requests the dashboard's browser tests
// drive (packages/dashboard/test/e2e, Technical Design §12): the prototype's stories, the XSS
// payloads of NFR-005, a 5,000-span trace and secret-bearing parameters. Like the benchmark
// scenarios they are recorded through OTLP/gRPC, with fixed ids and fixed timestamps, so every run
// records the same bytes and the tests can name each request. test/e2e/fixtures.ts mirrors the ids.

// dashBase is when the fixtures start, 2026-10-27T09:00:00Z, one story a second from it.
const dashBase int64 = 1_793_091_600 * 1_000_000_000

// The fixtures' trace ids, oldest first. Their first 8 hex characters differ, so each short id is
// 8 characters, and no first two bytes are consecutive, so no span id (the first 4 bytes of its
// trace id and its index) can meet a benchmark scenario's, whose bytes are.
const (
	bigID      = "f6a0e4c8b2d74f1a9c3e7b5d1f8a2c63" // GET /api/big/5000: 5,000 spans
	xssID      = "0d5e9c3a7f1b4d8e2c6a0f4b8d3e7c16" // NFR-005's markup in every recorded text
	loginID    = "8a2c6e0d4f9b43a7c1e5d9b3f7a0c284" // POST /api/login: secret-bearing parameters
	feedID     = "e9b3d7f1a5c24e8b0d6f2a4c8e1b3d59" // a healthy GET /api/feed
	jobID      = "a13c7e5d0b9f4c2a8e6d1b3f5c7a9e02" // JOB process email.send, failed
	payID      = "5f02d9e8c1b74a3e9d6c8b0a2f4e1d37" // POST /api/pay → 502, its upstream answered 500
	checkoutID = "c4d8a2f6e0b14c7d9a3e5f1b8d2c6a40" // examples/distributed's gateway → billing
	usersID    = "b7e41c09d3a2465f8e1b0c7d9a3f5e21" // GET /api/users: an N+1 of ten
	ordersID   = "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f" // POST /api/orders → 500, the prototype's id
)

// xssMarkup is what NFR-005's fixture records wherever a request carries text.
const xssMarkup = `<img src=x onerror=alert(1)>"><script>alert(1)</script>`

// The secrets POST /api/login's queries bind. The core must store each only as a redaction marker.
// The JSON Web Token, valid for nothing, is put together at run time like the redact package's test
// credentials, so that no line of the source looks like a credential to a secret scanner.
var dashboardSecrets = []string{
	"e2e-pw-hunter2-0001",
	"e2e-session-token-0002",
	"e2e-api-key-0003",
	"Bearer e2e-bearer-0004",
	strings.Join([]string{"eyJhbGciOiJIUzI1NiJ9", "eyJzdWIiOiJlMmUtMDAwNSJ9", "c2lnbmF0dXJlMDAwNQ"}, "."),
	"e2e-named-password-0006",
}

// fixture is one request: its spans, grouped by the service that recorded them, and its logs.
type fixture struct {
	spans []serviceSpans
	logs  []serviceLogs
}

type serviceSpans struct {
	service string
	spans   []*span
}

type serviceLogs struct {
	service, scope string
	records        []*logspb.LogRecord
}

// trace builds the spans of one fixture's trace: span ids from the trace id, times in ms from start.
type trace struct {
	id    []byte
	start int64
	n     uint32
}

func newTrace(hexID string, start int64) *trace {
	id, err := hex.DecodeString(hexID)
	if err != nil || len(id) != 16 {
		panic("trace id " + hexID)
	}
	return &trace{id: id, start: start}
}

// at is start plus a fraction of milliseconds, in unix ns.
func (t *trace) at(msec float64) uint64 { return uint64(t.start + int64(msec*1e6)) }

// span adds a span starting at msec for dur ms under parent (nil for a root).
func (t *trace) span(parent *span, name string, kind tracepb.Span_SpanKind, msec, dur float64, attrs ...*commonpb.KeyValue) *span {
	id := make([]byte, 8)
	copy(id, t.id[:4])
	binary.BigEndian.PutUint32(id[4:], t.n)
	t.n++
	sp := &span{TraceId: t.id, SpanId: id, Name: name, Kind: kind,
		StartTimeUnixNano: t.at(msec), EndTimeUnixNano: t.at(msec + dur), Attributes: attrs}
	if parent != nil {
		sp.ParentSpanId = parent.SpanId
	}
	return sp
}

// failed marks a span as an error, with the exception it raised at its end when typ is set.
func failed(sp *span, typ, msg, stack string) *span {
	sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	if typ != "" {
		sp.Events = append(sp.Events, &tracepb.Span_Event{Name: "exception", TimeUnixNano: sp.EndTimeUnixNano, Attributes: []*commonpb.KeyValue{
			s("exception.type", typ), s("exception.message", msg), s("exception.stacktrace", stack)}})
	}
	return sp
}

// logLine is a log record on a span of t, msec after its start.
func (t *trace) logLine(sp *span, msec float64, level, message string, attrs ...*commonpb.KeyValue) *logspb.LogRecord {
	return &logspb.LogRecord{TimeUnixNano: t.at(msec), SeverityNumber: severity[level], SeverityText: level,
		Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: message}}, Attributes: attrs,
		TraceId: t.id, SpanId: sp.SpanId}
}

var severity = map[string]logspb.SeverityNumber{
	"INFO": logspb.SeverityNumber_SEVERITY_NUMBER_INFO, "info": logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
	"warn": logspb.SeverityNumber_SEVERITY_NUMBER_WARN, "error": logspb.SeverityNumber_SEVERITY_NUMBER_ERROR,
}

func server(method, path, route string, status int64, extra ...*commonpb.KeyValue) []*commonpb.KeyValue {
	return append([]*commonpb.KeyValue{s("http.request.method", method), s("url.path", path), s("http.route", route), i("http.response.status_code", status)}, extra...)
}

// query is a PostgreSQL statement with its positional parameters, as db.query.parameter.<index>.
func query(statement string, params ...string) []*commonpb.KeyValue {
	kv := []*commonpb.KeyValue{s("db.system", "postgresql"), s("db.statement", statement)}
	for k, v := range params {
		kv = append(kv, s(fmt.Sprintf("db.query.parameter.%d", k), v))
	}
	return kv
}

func call(method, url string, status int64) []*commonpb.KeyValue {
	return []*commonpb.KeyValue{s("http.request.method", method), s("url.full", url), i("http.response.status_code", status)}
}

// headers is the JSON object the Node shim records as rewynd.request.headers or
// rewynd.response.headers: the pairs in order, markup kept as is.
func headers(pairs ...string) string {
	var b strings.Builder
	b.WriteByte('{')
	for k := 0; k+1 < len(pairs); k += 2 {
		if k > 0 {
			b.WriteByte(',')
		}
		b.WriteString(jsonString(pairs[k]) + ":" + jsonString(pairs[k+1]))
	}
	b.WriteByte('}')
	return b.String()
}

func jsonString(v string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// orderBody is the JSON body POST /api/orders sends: an integer beyond 2^53 and a card number.
const orderBody = `{"user_id":7,"order_ref":12345678901234567890,"items":[{"sku":"A-1","qty":2,"price":19.99}],"card_number":"4111111111111111","total":null}`

// truncatedBody is a JSON checkout body the Node shim cut at 16 KB.
func truncatedBody() string {
	type item struct {
		SKU   string `json:"sku"`
		Qty   int    `json:"qty"`
		Price int    `json:"price_cents"`
	}
	body := struct {
		OrderID  string `json:"order_id"`
		Currency string `json:"currency"`
		Items    []item `json:"items"`
	}{OrderID: "ord_8812", Currency: "EUR"}
	for k := 0; k < 400; k++ {
		body.Items = append(body.Items, item{SKU: fmt.Sprintf("SKU-%d", 1000+k), Qty: 1 + k%3, Price: 1299 + k})
	}
	full, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(full[:16*1024]) + "...[truncated]"
}

// dashboardFixtures builds the fixtures, oldest first.
func dashboardFixtures() []fixture {
	at := func(k int) int64 { return dashBase + int64(k)*int64(time.Second) }
	return []fixture{
		bigFixture(at(0), 5000),
		xssFixture(at(1)),
		loginFixture(at(2)),
		feedFixture(at(3)),
		jobFixture(at(4)),
		payFixture(at(5)),
		checkoutFixture(at(6)),
		usersFixture(at(7)),
		ordersFixture(at(8)),
	}
}

// bigFixture is one request of n spans (NFR-010): a service call every 50 spans, and under each its
// queries, which repeat in runs (some folded, some N+1) and fail now and then.
func bigFixture(start int64, n int) fixture {
	t := newTrace(bigID, start)
	root := t.span(nil, fmt.Sprintf("GET /api/big/%d", n), tracepb.Span_SPAN_KIND_SERVER, 0, 2000, server("GET", fmt.Sprintf("/api/big/%d", n), "/api/big/:n", 200)...)
	spans := []*span{root}
	var parent *span
	for k := 1; k < n; k++ {
		msec := float64(k) / float64(n) * 1990
		if k%50 == 1 {
			parent = t.span(root, fmt.Sprintf("orders.step %d", (k+49)/50), tracepb.Span_SPAN_KIND_INTERNAL, msec, 49/float64(n)*1990)
			spans = append(spans, parent)
			continue
		}
		q := t.span(parent, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, msec, max(0.05, 1500/float64(n)),
			query(fmt.Sprintf("SELECT * FROM orders_%d WHERE id = $1", (k%50)/6), fmt.Sprint(k))...)
		if k%97 == 0 {
			failed(q, "", "", "")
		}
		spans = append(spans, q)
	}
	return fixture{spans: []serviceSpans{{"api", spans}}}
}

// xssFixture carries NFR-005's markup in its path, span names, statement, parameter, attribute,
// request header (name and value), body, response header, outbound URL, exception and log: the
// dashboard must render all of it as text.
func xssFixture(start int64) fixture {
	x := xssMarkup
	t := newTrace(xssID, start)
	root := t.span(nil, "GET /api/x"+x, tracepb.Span_SPAN_KIND_SERVER, 0, 20, server("GET", "/api/x"+x, "/api/x"+x, 200,
		s("app.note", x),
		s("rewynd.request.headers", headers("x-note", x, x, "header named with markup")),
		s("rewynd.request.body", "note="+x),
		s("rewynd.response.headers", headers("x-echo", x)))...)
	stmt := failed(t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 9, 4, query("SELECT '"+x+"'", x)...),
		"XSSError", x, "XSSError: "+x+"\n    at render (src/"+x+".ts:1:1)")
	return fixture{
		spans: []serviceSpans{{"api", []*span{
			root,
			t.span(root, x, tracepb.Span_SPAN_KIND_INTERNAL, 2, 5),
			stmt,
			t.span(root, "GET", tracepb.Span_SPAN_KIND_CLIENT, 14, 3, call("GET", "http://x.test/"+x, 200)...),
		}}},
		logs: []serviceLogs{{"api", "console", []*logspb.LogRecord{t.logLine(root, 3, "INFO", "rendering "+x, s("app.note", x))}}},
	}
}

// loginFixture binds a secret in every form the core redacts at ingest (REQ-041): a positional
// parameter compared with, set into and inserted into a sensitive column, a named parameter with
// a sensitive name, a Bearer value and a JSON Web Token.
func loginFixture(start int64) fixture {
	sec := dashboardSecrets
	t := newTrace(loginID, start)
	root := t.span(nil, "POST /api/login", tracepb.Span_SPAN_KIND_SERVER, 0, 58, server("POST", "/api/login", "/api/login", 200)...)
	named := append(query("UPDATE users SET last_login = now() WHERE id = :id AND password = :password"),
		s("db.query.parameter.id", "7"), s("db.query.parameter.password", sec[5]))
	return fixture{spans: []serviceSpans{{"api", []*span{
		root,
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 3, 6.1, query("SELECT id, email FROM users WHERE email = $1 AND password = $2", "dev@example.com", sec[0])...),
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 12, 4.4, query("UPDATE sessions SET token = $1 WHERE user_id = $2", sec[1], "7")...),
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 19, 3.8, query("INSERT INTO api_keys (user_id, api_key) VALUES ($1, $2)", "7", sec[2])...),
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 26, 2.9, query("INSERT INTO audit (user_id, note) VALUES ($1, $2)", "7", sec[3])...),
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 33, 3.3, query("SELECT user_id FROM sessions WHERE jwt_hash = sha256($1)", sec[4])...),
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 41, 5.2, named...),
	}}}}
}

// feedFixture is a healthy GET /api/feed: three distinct, quick queries, nothing to diagnose.
func feedFixture(start int64) fixture {
	t := newTrace(feedID, start)
	root := t.span(nil, "GET /api/feed", tracepb.Span_SPAN_KIND_SERVER, 0, 42, server("GET", "/api/feed", "/api/feed", 200)...)
	return fixture{spans: []serviceSpans{{"api", []*span{
		root,
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 3, 5.4, query("SELECT id, title FROM posts ORDER BY created_at DESC LIMIT $1", "20")...),
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 12, 7.9, query("SELECT post_id, count(*) FROM likes WHERE post_id = ANY($1) GROUP BY post_id", "{1,2,3}")...),
		t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 24, 4.6, query("SELECT id, name FROM users WHERE id = ANY($1)", "{4,9}")...),
	}}}}
}

// jobFixture is the prototype's JOB process email.send that failed with SMTPConnectError.
func jobFixture(start int64) fixture {
	t := newTrace(jobID, start)
	job := failed(t.span(nil, "email.send process", tracepb.Span_SPAN_KIND_CONSUMER, 0, 210,
		s("messaging.operation.name", "process"), s("messaging.destination.name", "email.send")),
		"SMTPConnectError", "connect ECONNREFUSED 127.0.0.1:2525", "SMTPConnectError: connect ECONNREFUSED 127.0.0.1:2525\n    at handler (app.js:42:7)")
	return fixture{spans: []serviceSpans{{"worker", []*span{job}}}}
}

// payFixture is the prototype's POST /api/pay → 502: the charge call upstream answered 500.
func payFixture(start int64) fixture {
	t := newTrace(payID, start)
	root := failed(t.span(nil, "POST /api/pay", tracepb.Span_SPAN_KIND_SERVER, 0, 312, server("POST", "/api/pay", "/api/pay", 502)...), "", "", "")
	charge := failed(t.span(root, "POST", tracepb.Span_SPAN_KIND_CLIENT, 12, 280, call("POST", "http://127.0.0.1:9090/charge", 500)...), "", "", "")
	return fixture{spans: []serviceSpans{{"api", []*span{root, charge}}}}
}

// checkoutFixture is examples/distributed's checkout, one trace across two services: gateway's
// server span, with a 16 KB request body the shim cut, and its call to billing, then billing's server
// span under that call and its query, and a log from each service.
func checkoutFixture(start int64) fixture {
	t := newTrace(checkoutID, start)
	root := t.span(nil, "POST /api/checkout", tracepb.Span_SPAN_KIND_SERVER, 0, 188, server("POST", "/api/checkout", "/api/checkout", 200,
		s("rewynd.request.headers", headers("content-type", "application/json", "content-length", "21544", "authorization", "Bearer e2e-not-a-real-token")),
		s("rewynd.request.body", truncatedBody()),
		s("rewynd.response.headers", headers("content-type", "application/json")))...)
	charge := t.span(root, "POST", tracepb.Span_SPAN_KIND_CLIENT, 10, 168, call("POST", "http://localhost:3001/charge", 200)...)
	served := t.span(charge, "POST /charge", tracepb.Span_SPAN_KIND_SERVER, 15, 158, server("POST", "/charge", "/charge", 200)...)
	insert := t.span(served, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 20, 20, query("INSERT INTO charges (order_id) VALUES ($1)")...)
	return fixture{
		spans: []serviceSpans{{"gateway", []*span{root, charge}}, {"billing", []*span{served, insert}}},
		logs: []serviceLogs{
			{"gateway", "console", []*logspb.LogRecord{t.logLine(charge, 11, "info", "forwarding charge to billing")}},
			{"billing", "winston", []*logspb.LogRecord{t.logLine(insert, 21, "info", "charge created for ord_8812")}},
		},
	}
}

// usersFixture is the prototype's GET /api/users: a list query, then ten identical lookups (an
// N+1), each with its parameter.
func usersFixture(start int64) fixture {
	t := newTrace(usersID, start)
	root := t.span(nil, "GET /api/users", tracepb.Span_SPAN_KIND_SERVER, 0, 84, server("GET", "/api/users", "/api/users", 200,
		s("rewynd.request.headers", headers("accept", "application/json", "user-agent", "Mozilla/5.0")),
		s("rewynd.response.headers", headers("content-type", "application/json", "cache-control", "no-store")))...)
	spans := []*span{root, t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 2, 3.1, query("SELECT id, name FROM users ORDER BY id LIMIT $1", "10")...)}
	for k := 0; k < 10; k++ {
		spans = append(spans, t.span(root, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, float64(7+k*7), 6.2+float64(k%3)*0.4,
			query("SELECT id, title FROM posts WHERE user_id = $1", fmt.Sprint(k+1))...))
	}
	spans = append(spans, t.span(root, "render users", tracepb.Span_SPAN_KIND_INTERNAL, 78, 4))
	return fixture{spans: []serviceSpans{{"api", spans}}}
}

// ordersFixture is the prototype's POST /api/orders → 500: the handler's service call, a lookup,
// and an INSERT with its parameters that fails with an exception, with the request's headers and
// body, and its pino logs.
func ordersFixture(start int64) fixture {
	t := newTrace(ordersID, start)
	root := failed(t.span(nil, "POST /api/orders", tracepb.Span_SPAN_KIND_SERVER, 0, 97, server("POST", "/api/orders", "/api/orders", 500,
		s("user_agent.original", "curl/8.5.0"),
		s("rewynd.request.headers", headers("content-type", "application/json", "accept", "application/json",
			"authorization", "Bearer e2e-not-a-real-token", "cookie", "sid=e2e-session", "user-agent", "curl/8.5.0", "x-request-id", "req-7f3a9c")),
		s("rewynd.request.body", orderBody),
		s("rewynd.response.headers", headers("content-type", "application/json; charset=utf-8", "x-request-id", "req-7f3a9c", "set-cookie", "sid=e2e-session; HttpOnly")))...), "", "", "")
	svc := t.span(root, "OrdersService.create", tracepb.Span_SPAN_KIND_INTERNAL, 4, 86)
	lookup := t.span(svc, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 8, 4.2, query("SELECT id, email FROM users WHERE id = $1", "7")...)
	insert := failed(t.span(svc, "pg.query", tracepb.Span_SPAN_KIND_CLIENT, 18, 11.6, query("INSERT INTO orders (user_id, total) VALUES ($1, $2)", "7", "null")...),
		"QueryFailedError", `null value in column "total" of relation "orders" violates not-null constraint`,
		"QueryFailedError: null value in column \"total\" of relation \"orders\" violates not-null constraint\n    at OrdersService.create (src/orders/service.ts:41:13)\n    at async handler (src/orders/routes.ts:18:5)")
	return fixture{
		spans: []serviceSpans{{"api", []*span{root, svc, lookup, insert}}},
		logs: []serviceLogs{{"api", "pino", []*logspb.LogRecord{
			t.logLine(svc, 6.2, "info", "creating order for user 7", i("order.user_id", 7)),
			t.logLine(insert, 17.4, "warn", "total missing; inserting null", i("order.items", 1)),
			t.logLine(root, 31, "error", "order rejected: null value in column \"total\"\n    retry: no\n    user: 7", s("order.id", "ord_8812"), s("password", "hunter2")),
		}}},
	}
}

// seedDashboard records every dashboard fixture through conn, oldest first: each fixture's spans
// as one trace export, then its logs as one log export. It returns how many it recorded and the
// first export error.
func seedDashboard(conn *grpc.ClientConn) (int, error) {
	traces := coltracepb.NewTraceServiceClient(conn)
	logs := collogspb.NewLogsServiceClient(conn)
	resource := func(svc string) *resourcepb.Resource {
		return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{s("service.name", svc)}}
	}
	fixtures := dashboardFixtures()
	for _, f := range fixtures {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		req := &coltracepb.ExportTraceServiceRequest{}
		for _, g := range f.spans {
			req.ResourceSpans = append(req.ResourceSpans, &tracepb.ResourceSpans{Resource: resource(g.service), ScopeSpans: []*tracepb.ScopeSpans{{Spans: g.spans}}})
		}
		_, err := traces.Export(ctx, req)
		if err == nil && len(f.logs) > 0 {
			lreq := &collogspb.ExportLogsServiceRequest{}
			for _, g := range f.logs {
				lreq.ResourceLogs = append(lreq.ResourceLogs, &logspb.ResourceLogs{Resource: resource(g.service),
					ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: g.scope}, LogRecords: g.records}}})
			}
			_, err = logs.Export(ctx, lreq)
		}
		cancel()
		if err != nil {
			return 0, err
		}
	}
	return len(fixtures), nil
}
