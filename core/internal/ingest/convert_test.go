package ingest

import (
	"encoding/hex"
	"path/filepath"
	"testing"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

func TestNormalizeSQL(t *testing.T) {
	cases := map[string]string{
		"SELECT * FROM posts WHERE user_id = $1": "SELECT * FROM posts WHERE user_id = ?",
		"SELECT * FROM t WHERE id = 42":          "SELECT * FROM t WHERE id = ?",
		"INSERT INTO a VALUES ('x', 1)":          "INSERT INTO a VALUES (?, ?)",
		"SELECT  a,\n  b":                        "SELECT a, b",
	}
	for in, want := range cases {
		if got := normalizeSQL(in); got != want {
			t.Errorf("normalizeSQL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name  string
		kind  tracepb.Span_SpanKind
		attrs map[string]any
		want  model.SpanType
	}{
		{"db query", tracepb.Span_SPAN_KIND_CLIENT, map[string]any{"db.system": "postgresql", "db.statement": "SELECT 1"}, model.SpanDBQuery},
		{"db connect (no statement)", tracepb.Span_SPAN_KIND_CLIENT, map[string]any{"db.system": "postgresql"}, model.SpanInternal},
		{"http server", tracepb.Span_SPAN_KIND_SERVER, map[string]any{"http.method": "GET", "url.path": "/x"}, model.SpanHTTPServer},
		{"http client", tracepb.Span_SPAN_KIND_CLIENT, map[string]any{"http.method": "GET", "http.url": "http://x"}, model.SpanHTTPClient},
		{"plain internal", tracepb.Span_SPAN_KIND_INTERNAL, map[string]any{"express.type": "middleware"}, model.SpanInternal},
		{"db query (stable names)", tracepb.Span_SPAN_KIND_CLIENT, map[string]any{"db.system.name": "postgresql", "db.query.text": "SELECT 1"}, model.SpanDBQuery},
		{"db query summary, no text (stable names)", tracepb.Span_SPAN_KIND_CLIENT, map[string]any{"db.system.name": "mssql", "db.query.summary": "SELECT users"}, model.SpanDBQuery},
		{"db connect (stable name, no statement)", tracepb.Span_SPAN_KIND_CLIENT, map[string]any{"db.system.name": "postgresql"}, model.SpanInternal},
	}
	for _, c := range cases {
		if got := classify(c.kind, c.attrs); got != c.want {
			t.Errorf("%s: classify = %s, want %s", c.name, got, c.want)
		}
	}
}

// TestDBSpanConventions records one database span per case under an HTTP root and reads the
// request back as GetRequest serves it, because db_system only exists once the store fills it.
// The old names (db.system, db.statement) and the stable ones (db.system.name, db.query.text,
// db.query.summary) are both read, the old ones first; a span with a system but no statement (a
// connection or pool span) stays internal.
func TestDBSpanConventions(t *testing.T) {
	client, internal := tracepb.Span_SPAN_KIND_CLIENT, tracepb.Span_SPAN_KIND_INTERNAL
	cases := []struct {
		name       string
		kind       tracepb.Span_SpanKind
		attrs      map[string]string
		query      bool
		wantSystem string
		wantStmt   string
	}{
		{"AC-1 stable system name and query text", client, map[string]string{"db.system.name": "postgresql", "db.query.text": "SELECT 1"}, true, "postgresql", "SELECT 1"},
		{"AC-2 query summary without text", client, map[string]string{"db.system.name": "mssql", "db.query.summary": "SELECT users"}, true, "mssql", "SELECT users"},
		{"AC-3 old system name alone stays internal", client, map[string]string{"db.system": "postgresql"}, false, "", ""},
		{"stable system name alone stays internal", client, map[string]string{"db.system.name": "postgresql"}, false, "", ""},
		{"old names", client, map[string]string{"db.system": "postgresql", "db.statement": "SELECT 1"}, true, "postgresql", "SELECT 1"},
		{"old system name wins when both are sent", client, map[string]string{"db.system": "mssql", "db.system.name": "microsoft.sql_server", "db.query.text": "SELECT 1"}, true, "mssql", "SELECT 1"},
		{"query text wins over summary", client, map[string]string{"db.system.name": "postgresql", "db.query.text": "SELECT * FROM users WHERE id = $1", "db.query.summary": "SELECT users"}, true, "postgresql", "SELECT * FROM users WHERE id = $1"},
		{"summary on an in-memory database span", internal, map[string]string{"db.system.name": "h2", "db.query.summary": "SELECT users"}, true, "h2", "SELECT users"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := recordDBSpan(t, c.kind, c.attrs)
			var typ model.SpanType // stays "" if the db span was not stored at all
			for _, sp := range r.Spans {
				if sp.Name == "db" {
					typ = sp.Type
				}
			}
			if !c.query {
				if typ != model.SpanInternal || len(r.Queries) != 0 {
					t.Fatalf("db span type %q, queries %+v; want %s and no query", typ, r.Queries, model.SpanInternal)
				}
				return
			}
			if typ != model.SpanDBQuery || len(r.Queries) != 1 {
				t.Fatalf("db span type %q, queries %+v; want %s and one query", typ, r.Queries, model.SpanDBQuery)
			}
			q := r.Queries[0]
			if q.DBSystem != c.wantSystem || q.Statement != c.wantStmt || q.StatementNormalized != normalizeSQL(c.wantStmt) {
				t.Errorf("query = {db_system %q, statement %q, normalized %q}, want {%q, %q, %q}",
					q.DBSystem, q.Statement, q.StatementNormalized, c.wantSystem, c.wantStmt, normalizeSQL(c.wantStmt))
			}
		})
	}
}

// recordDBSpan stores one span named "db" under a GET /users root, as an app's export arrives,
// and returns the request as GetRequest serves it.
func recordDBSpan(t *testing.T, kind tracepb.Span_SpanKind, attrs map[string]string) *model.Request {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	str := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	var dbAttrs []*commonpb.KeyValue
	for k, v := range attrs {
		dbAttrs = append(dbAttrs, str(k, v))
	}
	trace := []byte("db-conventions01")
	export := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", "api")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: trace, SpanId: []byte("rootspan"), Name: "GET /users", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
			Attributes: []*commonpb.KeyValue{str("http.request.method", "GET"), str("url.path", "/users")},
		}, {
			TraceId: trace, SpanId: []byte("dbspan01"), ParentSpanId: []byte("rootspan"), Name: "db", Kind: kind,
			StartTimeUnixNano: 2000, EndTimeUnixNano: 3000, Attributes: dbAttrs,
		}}}},
	}}}
	if err := st.WriteBatch(DecodeTraces(export)); err != nil {
		t.Fatal(err)
	}
	r, err := st.GetRequest(hex.EncodeToString(trace))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestParseHeaders(t *testing.T) {
	m := parseHeaders(`{"content-type":"application/json","authorization":"«redacted»"}`)
	if m["content-type"] != "application/json" {
		t.Errorf("content-type = %q", m["content-type"])
	}
	if m["authorization"] != "«redacted»" {
		t.Errorf("redacted value not preserved: %q", m["authorization"])
	}
	if parseHeaders("") != nil || parseHeaders("not json") != nil {
		t.Error("empty/invalid input should yield nil")
	}
}

func TestFirstAttrInt(t *testing.T) {
	m := map[string]any{"a": float64(200), "b": "404", "c": int64(500)}
	for k, want := range map[string]int{"a": 200, "b": 404, "c": 500} {
		if got := firstAttrInt(m, k); got != want {
			t.Errorf("firstAttrInt(%q) = %d, want %d", k, got, want)
		}
	}
	st := map[string]any{"http.status_code": 0, "http.response.status_code": float64(200)}
	if got := firstAttrInt(st, "http.status_code", "http.response.status_code"); got != 200 {
		t.Errorf("zero should fall through to next key, got %d", got)
	}
}
