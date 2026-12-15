package ingest

import (
	"reflect"
	"strings"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/redact"
)

// Test credentials, shaped like the real thing and valid for nothing, put together at run time so
// that no line of the source looks like a credential to a secret scanner.
var (
	redactJWT = "eyJhbGciOiJIUzI1NiJ9" + "." + "eyJzdWIiOiI0MiJ9" + "." + "aW5nZXN0LXNpZ25hdHVyZQ"
	redactAWS = "AKIA" + "INGESTEXAMPLE000"
	redactPEM = "-----" + "BEGIN PRIVATE KEY-----\n" + "MIIBfakeIngestRedactionTestKeyMaterial0123456789AbCdEfGhIjKlMnOp" +
		"\n-----" + "END PRIVATE KEY-----"
)

// DecodeTraces redacts what every query-parameter form becomes (REWYND-006's rewynd.db.params):
// a named parameter by its name, positional ones by the column the statement binds them to, and
// a driver's single string as a whole.
func TestDecodeTracesRedactsQueryParams(t *testing.T) {
	for _, c := range []struct {
		name  string
		stmt  string
		extra map[string]any
		want  []model.QueryParam
	}{
		{"db.query.parameter.<name>", "SELECT * FROM users WHERE id = :id",
			map[string]any{"db.query.parameter.password": "hunter2", "db.query.parameter.id": "42"},
			[]model.QueryParam{p("id", "42"), p("password", redact.Marker)}},
		{"db.query.parameter.<index>", "SELECT id FROM users WHERE email = $1 AND password = $2",
			map[string]any{"db.query.parameter.0": "a@b.example", "db.query.parameter.1": "hunter2"},
			[]model.QueryParam{p("0", "a@b.example"), p("1", redact.Marker)}},
		{"db.postgresql.values array", "INSERT INTO users (email, password_hash) VALUES ($1, $2)",
			map[string]any{"db.postgresql.values": []any{"a@b.example", "$2b$10$hash"}},
			[]model.QueryParam{p("0", "a@b.example"), p("1", redact.Marker)}},
		{"db.statement.parameters string", "UPDATE users SET token = %s WHERE id = %s",
			map[string]any{"db.statement.parameters": "('t0k', 42)"},
			[]model.QueryParam{p("values", redact.Marker)}},
		{"a bearer value bound to no sensitive column", "SELECT * FROM t WHERE header = $1",
			map[string]any{"db.query.parameter.0": "Bearer abc"},
			[]model.QueryParam{p("0", redact.MarkerAuth)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := DecodeTraces(queryExport([]byte("redact-params-01"), c.stmt, c.extra))
			sp := b.Spans[1]
			if got := sp.Attributes[paramsAttr]; !reflect.DeepEqual(got, c.want) {
				t.Errorf("rewynd.db.params = %v, want %v", got, c.want)
			}
		})
	}
}

// A request from an SDK with no rewynd shim: OpenTelemetry's own header attributes, a JWT in
// the URL and in the SQL text, and exception events on the spans.
func TestDecodeTracesRedactsPlainSDK(t *testing.T) {
	trace, root, db := []byte("redact-plain-sdk"), []byte("rootspan"), []byte("dbspan01")
	stmt := "SELECT * FROM sessions WHERE note = '" + redactJWT + "' AND id = $1"
	req := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{anyKV("service.name", "java-api")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: trace, SpanId: root, Name: "GET /callback", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
			Attributes: []*commonpb.KeyValue{
				anyKV("http.request.method", "GET"), anyKV("url.path", "/callback"),
				anyKV("url.full", "https://app.example/callback?id_token="+redactJWT),
				anyKV("http.request.header.authorization", []any{"Bearer opaque-1"}),
				anyKV("http.request.header.x-api-key", []any{"key-1"}),
				anyKV("http.request.header.x-forwarded-authorization", []any{"Basic dXNlcjpwYXNz"}),
				anyKV("http.response.header.set-cookie", []any{"sid=1", "csrf=2"}),
				anyKV("http.response.status_code", 500),
			},
			Events: []*tracepb.Span_Event{{Name: "exception", TimeUnixNano: 5000, Attributes: []*commonpb.KeyValue{
				anyKV("exception.type", "java.lang.IllegalStateException"),
				anyKV("exception.message", "bad key "+redactAWS),
				anyKV("exception.stacktrace", "java.lang.IllegalStateException: bad\n"+redactPEM+"\n\tat App.main(App.java:3)"),
			}}},
		}, {
			TraceId: trace, SpanId: db, ParentSpanId: root, Name: "SELECT sessions", Kind: tracepb.Span_SPAN_KIND_CLIENT,
			StartTimeUnixNano: 2000, EndTimeUnixNano: 3000,
			Attributes: []*commonpb.KeyValue{anyKV("db.system.name", "postgresql"), anyKV("db.query.text", stmt)},
		}}}},
	}}}
	b := DecodeTraces(req)

	server := b.Spans[0].Attributes
	for k, want := range map[string]any{
		"url.full":                                      "https://app.example/callback?id_token=" + redact.MarkerJWT,
		"http.request.header.authorization":             redact.Marker,
		"http.request.header.x-api-key":                 redact.Marker,
		"http.request.header.x-forwarded-authorization": []any{redact.MarkerAuth},
		"http.response.header.set-cookie":               redact.Marker,
	} {
		if got := server[k]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", k, got, want)
		}
	}
	query := b.Spans[1].Attributes
	wantStmt := "SELECT * FROM sessions WHERE note = '" + redact.MarkerJWT + "' AND id = $1"
	if query["db.statement"] != wantStmt || query["db.query.text"] != wantStmt {
		t.Errorf("statement = %q, %q; want %q", query["db.statement"], query["db.query.text"], wantStmt)
	}
	if norm := query["db.statement.norm"].(string); strings.Contains(norm, "eyJ") {
		t.Errorf("normalized statement kept the token: %q", norm)
	}
	e := b.Exceptions[0]
	if e.Message != "bad key "+redact.MarkerAWS {
		t.Errorf("exception message = %q", e.Message)
	}
	if want := "java.lang.IllegalStateException: bad\n" + redact.MarkerPEM + "\n\tat App.main(App.java:3)"; e.Stack != want {
		t.Errorf("stack = %q, want %q", e.Stack, want)
	}
}

// The Node shim's carriers: the headers it did not redact itself, the body keys outside its own
// list, and the request payload ingest builds from them.
func TestDecodeTracesRedactsShimPayload(t *testing.T) {
	headers := `{"authorization":"[redacted]","x-auth-token":"Bearer t-1","cookie":"[redacted]","x-request-id":"r1"}`
	body := `{"email":"a@b.example","card_number":"4111111111111111","cvv":"123","note":"jwt ` + redactJWT + `"}`
	req := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: []byte("redact-shim-0001"), SpanId: []byte("shimroot"), Name: "POST /pay",
			Kind: tracepb.Span_SPAN_KIND_SERVER, StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
			Attributes: []*commonpb.KeyValue{
				anyKV("http.method", "POST"), anyKV("http.target", "/pay"),
				anyKV("rewynd.request.headers", headers), anyKV("rewynd.request.body", body),
				anyKV("rewynd.response.headers", `{"set-cookie":["sid=1"],"content-type":"text/plain"}`),
			},
		}}}},
	}}}
	b := DecodeTraces(req)
	wantHeaders := `{"authorization":"[redacted]","x-auth-token":"[redacted:auth]","cookie":"[redacted]","x-request-id":"r1"}`
	wantBody := `{"email":"a@b.example","card_number":"[redacted]","cvv":"[redacted]","note":"jwt [redacted:jwt]"}`
	a := b.Spans[0].Attributes
	if a["rewynd.request.headers"] != wantHeaders || a["rewynd.request.body"] != wantBody {
		t.Errorf("carriers =\n%s\n%s", a["rewynd.request.headers"], a["rewynd.request.body"])
	}
	if a["rewynd.response.headers"] != `{"set-cookie":"[redacted]","content-type":"text/plain"}` {
		t.Errorf("response carrier = %s", a["rewynd.response.headers"])
	}
	r := b.Requests[0]
	if r.Request.Body != wantBody || r.Request.Headers["x-auth-token"] != redact.MarkerAuth || r.Request.Headers["x-request-id"] != "r1" {
		t.Errorf("request payload = %+v", r.Request)
	}
	if r.Response.Headers["set-cookie"] != redact.Marker {
		t.Errorf("response payload = %+v", r.Response)
	}
}

func TestDecodeLogsRedacts(t *testing.T) {
	kv := func(k string, v *commonpb.AnyValue) *commonpb.KeyValue { return &commonpb.KeyValue{Key: k, Value: v} }
	structured := &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: []*commonpb.KeyValue{
		kv("event", anyOf("login")), kv("password", anyOf("hunter2")), kv("refreshToken", anyOf("r-1")),
	}}}}
	req := &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{anyKV("service.name", "api")}},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "@rewynd/shim/console"}, LogRecords: []*logspb.LogRecord{
			{TimeUnixNano: 1, Body: anyOf("login ok token=" + redactJWT)},
			{TimeUnixNano: 2, Body: structured},
			{TimeUnixNano: 3, Body: anyOf("ok"), Attributes: []*commonpb.KeyValue{
				anyKV("user", "ada"), anyKV("api_key", "k-1"), anyKV("aws", "key "+redactAWS), anyKV("auth", "Bearer z"),
			}},
		}}},
	}}}
	b := DecodeLogs(req)
	if got := b.Logs[0].Message; got != "login ok token="+redact.MarkerJWT {
		t.Errorf("message = %q", got)
	}
	if got := b.Logs[1].Message; strings.Contains(got, "hunter2") || strings.Contains(got, "r-1") || !strings.Contains(got, "login") {
		t.Errorf("structured body = %q", got)
	}
	want := map[string]any{"user": "ada", "api_key": redact.Marker, "aws": "key " + redact.MarkerAWS, "auth": redact.MarkerAuth, "service.name": "api"}
	if got := b.Logs[2].Attributes; !reflect.DeepEqual(got, want) {
		t.Errorf("log attributes = %v, want %v", got, want)
	}
}
