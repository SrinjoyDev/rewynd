package ingest

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// anyKV builds an OTLP attribute from a Go value: string, int, float64, bool, nil (an empty
// AnyValue, which is how OTLP sends a null) or []any.
func anyKV(k string, v any) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: anyOf(v)}
}

func anyOf(v any) *commonpb.AnyValue {
	switch x := v.(type) {
	case string:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: x}}
	case int:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(x)}}
	case float64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: x}}
	case bool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: x}}
	case []any:
		arr := &commonpb.ArrayValue{}
		for _, e := range x {
			arr.Values = append(arr.Values, anyOf(e))
		}
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: arr}}
	case nil:
		return &commonpb.AnyValue{}
	}
	panic(fmt.Sprintf("anyOf: unsupported %T", v))
}

// queryExport is one CLIENT database span carrying extra, under a GET /users root, as one export.
// Span ids derive from the trace id's last 7 bytes, because the store keys spans by span id alone.
func queryExport(trace []byte, stmt string, extra map[string]any) *coltracepb.ExportTraceServiceRequest {
	rootID, dbID := append([]byte("r"), trace[9:]...), append([]byte("d"), trace[9:]...)
	attrs := []*commonpb.KeyValue{anyKV("db.system.name", "postgresql"), anyKV("db.query.text", stmt)}
	for k, v := range extra {
		attrs = append(attrs, anyKV(k, v))
	}
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{anyKV("service.name", "api")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: trace, SpanId: rootID, Name: "GET /users", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
			Attributes: []*commonpb.KeyValue{anyKV("http.request.method", "GET"), anyKV("url.path", "/users")},
		}, {
			TraceId: trace, SpanId: dbID, ParentSpanId: rootID, Name: "db",
			Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: 2000, EndTimeUnixNano: 3000, Attributes: attrs,
		}}}},
	}}}
}

// decodedQuerySpan decodes one query span with extra attributes and returns its attributes.
func decodedQuerySpan(t *testing.T, extra map[string]any) map[string]any {
	t.Helper()
	b := DecodeTraces(queryExport([]byte("params-decode-01"), "SELECT * FROM users WHERE id = $1", extra))
	for _, sp := range b.Spans {
		if sp.Name == "db" {
			if sp.Type != model.SpanDBQuery {
				t.Fatalf("db span type %q, want %s", sp.Type, model.SpanDBQuery)
			}
			return sp.Attributes
		}
	}
	t.Fatal("no db span decoded")
	return nil
}

// indexed lists n positional parameters "0".."n-1" with the values value(i).
func indexed(n int, value func(int) string) []model.QueryParam {
	out := make([]model.QueryParam, n)
	for i := range out {
		out[i] = model.QueryParam{Key: strconv.Itoa(i), Value: value(i)}
	}
	return out
}

func manyAttrs(n int, form string) map[string]any {
	m := map[string]any{}
	if form == "pg" {
		values := make([]any, n)
		for i := range values {
			values[i] = "v" + strconv.Itoa(i)
		}
		m["db.postgresql.values"] = values
		return m
	}
	for i := range n {
		m["db.query.parameter."+strconv.Itoa(i)] = "v" + strconv.Itoa(i)
	}
	return m
}

func vN(i int) string { return "v" + strconv.Itoa(i) }

func p(key, value string) model.QueryParam { return model.QueryParam{Key: key, Value: value} }

// TestDecodeTracesQueryParams is REQ-040's ingest table: the three attribute forms and their
// precedence (AC-1), truncation and the 100-entry cap (AC-3), and a query without parameters,
// which gets no canonical attribute at all (AC-4).
func TestDecodeTracesQueryParams(t *testing.T) {
	long := strings.Repeat("a", 300)
	cut := strings.Repeat("a", 256) + "…[truncated]"
	for _, tc := range []struct {
		name  string
		attrs map[string]any
		want  []model.QueryParam
	}{
		// AC-1: the forms, and which one wins.
		{"stable positional parameter", map[string]any{"db.query.parameter.0": "42"}, []model.QueryParam{p("0", "42")}},
		{"positional keys in numeric order", map[string]any{
			"db.query.parameter.10": "k", "db.query.parameter.2": "c", "db.query.parameter.1": "b", "db.query.parameter.0": "a",
		}, []model.QueryParam{p("0", "a"), p("1", "b"), p("2", "c"), p("10", "k")}},
		{"positional keys before named keys, names in order", map[string]any{
			"db.query.parameter.name": "Ada", "db.query.parameter.id": "7", "db.query.parameter.1": "b", "db.query.parameter.0": "a",
		}, []model.QueryParam{p("0", "a"), p("1", "b"), p("id", "7"), p("name", "Ada")}},
		{"stable form wins over both legacy forms", map[string]any{
			"db.query.parameter.0": "42", "db.postgresql.values": []any{"1"}, "db.statement.parameters": "(2,)",
		}, []model.QueryParam{p("0", "42")}},
		{"pg array splits by index, in array order", map[string]any{"db.postgresql.values": []any{"b", "a", "10"}},
			[]model.QueryParam{p("0", "b"), p("1", "a"), p("2", "10")}},
		{"pg string is one values entry", map[string]any{"db.postgresql.values": "42, web"}, []model.QueryParam{p("values", "42, web")}},
		{"pg values win over db.statement.parameters", map[string]any{
			"db.postgresql.values": []any{"1"}, "db.statement.parameters": "(2,)",
		}, []model.QueryParam{p("0", "1")}},
		{"db.statement.parameters is one values entry", map[string]any{"db.statement.parameters": "(42, 'web')"},
			[]model.QueryParam{p("values", "(42, 'web')")}},
		{"an empty pg array leaves db.statement.parameters", map[string]any{
			"db.postgresql.values": []any{}, "db.statement.parameters": "(1,)",
		}, []model.QueryParam{p("values", "(1,)")}},
		{"values are stringified like every attribute", map[string]any{
			"db.query.parameter.0": 42, "db.query.parameter.1": 1.5, "db.query.parameter.2": true,
		}, []model.QueryParam{p("0", "42"), p("1", "1.5"), p("2", "true")}},
		{"an empty OTLP value is null", map[string]any{"db.postgresql.values": []any{nil, "x"}},
			[]model.QueryParam{p("0", "null"), p("1", "x")}},

		// AC-3: each value at most 256 characters, at most 100 parameters.
		{"a value of 256 characters is kept whole", map[string]any{"db.query.parameter.0": strings.Repeat("a", 256)},
			[]model.QueryParam{p("0", strings.Repeat("a", 256))}},
		{"a longer value is cut at 256 characters", map[string]any{"db.query.parameter.0": long}, []model.QueryParam{p("0", cut)}},
		{"the cut counts characters, not bytes", map[string]any{"db.query.parameter.0": strings.Repeat("é", 300)},
			[]model.QueryParam{p("0", strings.Repeat("é", 256)+"…[truncated]")}},
		{"pg array elements are cut", map[string]any{"db.postgresql.values": []any{long}}, []model.QueryParam{p("0", cut)}},
		{"a single parameter string is cut", map[string]any{"db.statement.parameters": long}, []model.QueryParam{p("values", cut)}},
		{"100 parameters are all kept", manyAttrs(100, "stable"), indexed(100, vN)},
		{"101 parameters keep 100 and a marker", manyAttrs(101, "stable"),
			append(indexed(100, vN), p("…", "+1 more"))},
		{"the cap keeps the first 100 in numeric order", manyAttrs(150, "stable"),
			append(indexed(100, vN), p("…", "+50 more"))},
		{"a pg array is capped too", manyAttrs(120, "pg"), append(indexed(100, vN), p("…", "+20 more"))},

		// AC-4: nothing to record.
		{"no parameter attributes", nil, nil},
		{"a rewynd.db.params sent by the app is not trusted", map[string]any{"rewynd.db.params": `[{"key":"0","value":"x"}]`}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attrs := decodedQuerySpan(t, tc.attrs)
			got, present := attrs["rewynd.db.params"]
			if tc.want == nil {
				if present {
					t.Fatalf("rewynd.db.params = %v, want no attribute", got)
				}
			} else if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("rewynd.db.params =\n  %v\nwant\n  %v", got, tc.want)
			}
			// AC-3: the canonical attribute is the only copy of the values.
			for k := range attrs {
				if strings.HasPrefix(k, "db.query.parameter.") || k == "db.postgresql.values" || k == "db.statement.parameters" {
					t.Errorf("raw parameter attribute %q is still stored", k)
				}
			}
			if attrs["db.system.name"] != "postgresql" || attrs["db.statement"] != "SELECT * FROM users WHERE id = $1" {
				t.Errorf("other attributes changed: %v", attrs)
			}
		})
	}
}

// openStore opens an empty store in the test's temp directory.
func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestQueryParamsReadBack records parameters through ingest and the store and reads them as
// `rewynd show --json` and get_request serve them: in order on the query (AC-2), with the raw
// attributes gone from the stored span (AC-3), and no params key on a query without them (AC-4).
func TestQueryParamsReadBack(t *testing.T) {
	st := openStore(t)
	trace := []byte("params-readback1")
	if err := st.WriteBatch(DecodeTraces(queryExport(trace, "SELECT * FROM users WHERE id = $1",
		map[string]any{"db.query.parameter.0": "42"}))); err != nil {
		t.Fatal(err)
	}
	r, err := st.GetRequest(hex.EncodeToString(trace))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Queries) != 1 {
		t.Fatalf("queries = %+v, want one", r.Queries)
	}
	b, err := json.Marshal(r.Queries[0])
	if err != nil {
		t.Fatal(err)
	}
	if want := `"params":[{"key":"0","value":"42"}]`; !strings.Contains(string(b), want) {
		t.Errorf("query JSON %s, want it to contain %s", b, want)
	}
	for _, sp := range r.Spans {
		if _, ok := sp.Attributes["db.query.parameter.0"]; ok {
			t.Errorf("span %s still stores db.query.parameter.0: %v", sp.Name, sp.Attributes)
		}
	}

	// A query without parameter attributes.
	plain := []byte("params-readback2")
	if err := st.WriteBatch(DecodeTraces(queryExport(plain, "SELECT 1", nil))); err != nil {
		t.Fatal(err)
	}
	r, err = st.GetRequest(hex.EncodeToString(plain))
	if err != nil {
		t.Fatal(err)
	}
	assertNoParamsKey(t, r)
}

// TestQueryParamsAbsentOnOlderRecordings: a v0.2.1 core stored a span's attributes as they came,
// raw parameter attributes included, and never wrote rewynd.db.params. Such a query has no params
// key in JSON (AC-4).
func TestQueryParamsAbsentOnOlderRecordings(t *testing.T) {
	st := openStore(t)
	id := hex.EncodeToString([]byte("params-v0.2.1-01"))
	err := st.WriteBatch(store.Batch{
		Requests: []model.Request{{ID: id, SchemaVersion: model.SchemaVersion, TraceID: id, Service: "api", Kind: model.KindHTTP,
			Method: "GET", Path: "/users", StatusCode: 200, StartedAt: 1000, EndedAt: 9000, DurationMs: 0.008}},
		Spans: []model.Span{{SpanID: "0102030405060708", RequestID: id, TraceID: id, Name: "db", Type: model.SpanDBQuery,
			StartedAt: 2000, EndedAt: 3000, Attributes: map[string]any{
				"service.name": "api", "db.system": "postgresql", "db.statement": "SELECT * FROM users WHERE id = $1",
				"db.statement.norm": "SELECT * FROM users WHERE id = ?", "db.query.parameter.0": "42",
			}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.GetRequest(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Queries) != 1 {
		t.Fatalf("queries = %+v, want one", r.Queries)
	}
	assertNoParamsKey(t, r)
}

func assertNoParamsKey(t *testing.T, r *model.Request) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Queries []map[string]any `json:"queries"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Queries) == 0 {
		t.Fatalf("no queries in %s", b)
	}
	for _, q := range v.Queries {
		if _, ok := q["params"]; ok {
			t.Errorf("query %v has a params key, want none", q)
		}
	}
}

// TestQueryParamsKeepOneNPlusOneGroup: five runs of one statement with different values are one
// N+1 group, in the detail and in the list (REQ-040 criterion 7, AC-4).
func TestQueryParamsKeepOneNPlusOneGroup(t *testing.T) {
	st := openStore(t)
	trace := []byte("params-nplusone1")
	const stmt = "SELECT id, title FROM posts WHERE user_id = $1"
	export := queryExport(trace, stmt, nil)
	ss := export.ResourceSpans[0].ScopeSpans[0]
	tmpl := ss.Spans[1]
	ss.Spans = ss.Spans[:1]
	for i := range 5 {
		sp := &tracepb.Span{TraceId: trace, SpanId: []byte(fmt.Sprintf("nplus1%02d", i)), ParentSpanId: tmpl.ParentSpanId,
			Name: "db", Kind: tmpl.Kind, StartTimeUnixNano: uint64(2000 + i*100), EndTimeUnixNano: uint64(2050 + i*100),
			Attributes: append([]*commonpb.KeyValue{anyKV("db.query.parameter.0", strconv.Itoa(i+1))}, tmpl.Attributes...)}
		ss.Spans = append(ss.Spans, sp)
	}
	if err := st.WriteBatch(DecodeTraces(export)); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(trace)
	r, err := st.GetRequest(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Queries) != 5 {
		t.Fatalf("queries = %d, want 5", len(r.Queries))
	}
	for i, q := range r.Queries {
		if want := []model.QueryParam{p("0", strconv.Itoa(i+1))}; !reflect.DeepEqual(q.Params, want) {
			t.Errorf("query %d params = %v, want %v", i, q.Params, want)
		}
	}
	nPlusOne := func(ds []model.Detection) []model.Detection {
		var out []model.Detection
		for _, d := range ds {
			if d.Type == model.DetectNPlusOne {
				out = append(out, d)
			}
		}
		return out
	}
	if got := nPlusOne(r.Detections); len(got) != 1 || got[0].Evidence["count"] != 5 {
		t.Errorf("detail N+1 detections = %+v, want one group of 5", got)
	}
	list, err := st.ListRequests(store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("list = %d requests, want 1", len(list))
	}
	got := nPlusOne(list[0].Detections)
	if len(got) != 1 || got[0].Evidence["count"] != 5 || got[0].Evidence["statement_normalized"] != "SELECT id, title FROM posts WHERE user_id = ?" {
		t.Errorf("list N+1 detections = %+v, want one group of 5", got)
	}
}
