package mcp

import (
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestDuplicateOutbound is agent-loop REQ-163 criterion 6 through the real `rewynd mcp`: a request
// whose charge call failed with 502 and was sent again carries one duplicate_outbound detection in
// get_request and diagnose, and list_requests leaves it out. The contract seed has no duplicate
// outbound calls on purpose, so this test records its own request.
func TestDuplicateOutbound(t *testing.T) {
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	s := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	n := func(k string, v int64) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
	}
	const charge = "https://payments.example/v1/charge"
	trace, root := []byte("mcp-dup-charge01"), []byte("mcpdup00")
	attempt := func(id string, startMs, ms uint64, status int64) *tracepb.Span {
		sp := &tracepb.Span{TraceId: trace, SpanId: []byte(id), ParentSpanId: root, Name: "POST", Kind: tracepb.Span_SPAN_KIND_CLIENT,
			StartTimeUnixNano: startMs * 1_000_000, EndTimeUnixNano: (startMs + ms) * 1_000_000,
			Attributes: []*commonpb.KeyValue{s("http.request.method", "POST"), s("url.full", charge), n("http.response.status_code", status)}}
		if status >= 500 {
			sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
		}
		return sp
	}
	contracttest.Record(t, st).Traces("api",
		&tracepb.Span{TraceId: trace, SpanId: root, Name: "POST /api/checkout", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: 1_000_000, EndTimeUnixNano: 400_000_000,
			Attributes: []*commonpb.KeyValue{s("http.request.method", "POST"), s("url.path", "/api/checkout"), n("http.response.status_code", 200)}},
		attempt("mcpdup01", 10, 120, 502),
		attempt("mcpdup02", 200, 80, 201),
	)
	id := hex.EncodeToString(trace)
	title := "Duplicate outbound call — POST " + charge + " ×2"
	summary := "2 identical calls to POST " + charge + " totalling 200.0ms in one request, including 1 failed attempts — likely retries."
	suggestion := "The same call ran 2 times in one request. If that is not intended, remove the repeat or cache the result; for writes, check for double submission and send an idempotency key."

	cs := connect(t, db)
	got := oneOfType(t, contracttest.At(output(t, cs, "get_request", map[string]any{"id": id[:8]}), "request")["detections"], "duplicate_outbound")
	want := map[string]any{
		"request_id": id, "type": "duplicate_outbound", "severity": "high", "title": title, "summary": summary,
		"evidence": map[string]any{"method": "POST", "url": charge, "count": json.Number("2"),
			"statuses": []any{json.Number("502"), json.Number("201")}, "total_ms": json.Number("200")},
		"suggestion": suggestion,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("get_request duplicate_outbound detection =\n  %v\nwant\n  %v", got, want)
	}

	problem := oneOfType(t, contracttest.At(output(t, cs, "diagnose", map[string]any{"id": id[:8]}))["problems"], "duplicate_outbound")
	if want := map[string]any{"type": "duplicate_outbound", "summary": summary, "suggestion": suggestion}; !reflect.DeepEqual(problem, want) {
		t.Errorf("diagnose duplicate_outbound problem = %v, want %v", problem, want)
	}

	list := call(t, cs, "list_requests", map[string]any{})
	if list.IsError || strings.Contains(text(list), "duplicate_outbound") || !strings.Contains(text(list), id) {
		t.Errorf("list_requests must list the request without its duplicate_outbound detection:\n%s", text(list))
	}
}

// oneOfType returns the one element of a decoded JSON array whose "type" is typ, and fails the
// test when there is none or more than one, so a missing detection reads as a failure, not a panic.
func oneOfType(t *testing.T, list any, typ string) map[string]any {
	t.Helper()
	var found []map[string]any
	items, _ := list.([]any)
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["type"] == typ {
			found = append(found, m)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one %s, got %d in %v", typ, len(found), list)
	}
	return found[0]
}
