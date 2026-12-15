package mcp

import (
	"encoding/hex"
	"path/filepath"
	"reflect"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestGetRequestQueryParams is dashboard REQ-040 criterion 3 through the real `rewynd mcp`: a span
// with db.query.text "SELECT * FROM users WHERE id = $1" and db.query.parameter.0 = "42" comes
// back from get_request with params [{"key":"0","value":"42"}], and a query without parameters
// has no params key. The contract seed has no parameters on purpose, so this test records its own.
func TestGetRequestQueryParams(t *testing.T) {
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	s := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	trace, root := []byte("mcp-query-params"), []byte("mcproot0")
	contracttest.Record(t, st).Traces("api",
		&tracepb.Span{TraceId: trace, SpanId: root, Name: "GET /users/:id", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: 1_000_000, EndTimeUnixNano: 9_000_000,
			Attributes: []*commonpb.KeyValue{s("http.request.method", "GET"), s("url.path", "/users/42")}},
		&tracepb.Span{TraceId: trace, SpanId: []byte("mcpqry01"), ParentSpanId: root, Name: "SELECT users",
			Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: 2_000_000, EndTimeUnixNano: 3_000_000,
			Attributes: []*commonpb.KeyValue{s("db.system.name", "postgresql"),
				s("db.query.text", "SELECT * FROM users WHERE id = $1"), s("db.query.parameter.0", "42")}},
		&tracepb.Span{TraceId: trace, SpanId: []byte("mcpqry02"), ParentSpanId: root, Name: "SELECT 1",
			Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: 4_000_000, EndTimeUnixNano: 5_000_000,
			Attributes: []*commonpb.KeyValue{s("db.system.name", "postgresql"), s("db.query.text", "SELECT 1")}},
	)

	cs := connect(t, db)
	out := output(t, cs, "get_request", map[string]any{"id": hex.EncodeToString(trace)[:8]})
	first, second := contracttest.At(out, "request", "queries", 0), contracttest.At(out, "request", "queries", 1)
	want := []any{map[string]any{"key": "0", "value": "42"}}
	if got := first["params"]; !reflect.DeepEqual(got, want) {
		t.Errorf("request.queries[0].params = %v, want %v", got, want)
	}
	if got, ok := second["params"]; ok {
		t.Errorf("request.queries[1] (no parameters) has params %v, want no key", got)
	}
}
