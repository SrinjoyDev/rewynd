package cli

import (
	"bytes"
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

// duplicate_outbound in `rewynd show`, `diagnose` and `export`, and never in `ls` (agent-loop
// REQ-163 criterion 6). The contract seed has no duplicate outbound calls on purpose, so these
// tests record their own request.

const (
	dupCharge     = "https://payments.example/v1/charge"
	dupTitle      = "Duplicate outbound call — POST " + dupCharge + " ×2"
	dupSummary    = "2 identical calls to POST " + dupCharge + " totalling 200.0ms in one request, including 1 failed attempts — likely retries."
	dupSuggestion = "The same call ran 2 times in one request. If that is not intended, remove the repeat or cache the result; for writes, check for double submission and send an idempotency key."
)

// dupFixture records POST /api/checkout whose charge call failed with 502 and was sent again,
// through an in-process OTLP receiver as a running core records it.
func dupFixture(t *testing.T) (fixture, string) {
	t.Helper()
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
	trace, root := []byte("cli-dup-charge01"), []byte("clidup00")
	charge := func(id string, startMs, ms uint64, status int64) *tracepb.Span {
		sp := &tracepb.Span{TraceId: trace, SpanId: []byte(id), ParentSpanId: root, Name: "POST", Kind: tracepb.Span_SPAN_KIND_CLIENT,
			StartTimeUnixNano: startMs * 1_000_000, EndTimeUnixNano: (startMs + ms) * 1_000_000,
			Attributes: []*commonpb.KeyValue{s("http.request.method", "POST"), s("url.full", dupCharge), n("http.response.status_code", status)}}
		if status >= 500 {
			sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
		}
		return sp
	}
	contracttest.Record(t, st).Traces("api",
		&tracepb.Span{TraceId: trace, SpanId: root, Name: "POST /api/checkout", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: 1_000_000, EndTimeUnixNano: 400_000_000,
			Attributes: []*commonpb.KeyValue{s("http.request.method", "POST"), s("url.path", "/api/checkout"), n("http.response.status_code", 200)}},
		charge("clidup01", 10, 120, 502),
		charge("clidup02", 200, 80, 201),
	)
	return fixture{st: st, db: db, home: t.TempDir()}, hex.EncodeToString(trace)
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

func TestShowDuplicateOutbound(t *testing.T) {
	f, id := dupFixture(t)
	res := f.run(t, "show", id)
	if res.exit != 0 {
		t.Fatalf("show exit %d: %s", res.exit, res.stderr)
	}
	if want := "\n  ! duplicate_outbound — " + dupTitle + "\n"; !strings.Contains(string(res.stdout), want) {
		t.Errorf("show does not print %q:\n%s", want, res.stdout)
	}

	got := f.json(t, "show", id, "--json")
	want := map[string]any{
		"request_id": id, "type": "duplicate_outbound", "severity": "high", "title": dupTitle, "summary": dupSummary,
		"evidence": map[string]any{"method": "POST", "url": dupCharge, "count": json.Number("2"),
			"statuses": []any{json.Number("502"), json.Number("201")}, "total_ms": json.Number("200")},
		"suggestion": dupSuggestion,
	}
	if d := oneOfType(t, contracttest.At(got)["detections"], "duplicate_outbound"); !reflect.DeepEqual(d, want) {
		t.Errorf("show --json duplicate_outbound detection =\n  %v\nwant\n  %v", d, want)
	}
}

func TestDiagnoseDuplicateOutbound(t *testing.T) {
	f, id := dupFixture(t)
	got := f.json(t, "diagnose", id, "--json")
	want := map[string]any{"type": "duplicate_outbound", "summary": dupSummary, "suggestion": dupSuggestion}
	if p := oneOfType(t, contracttest.At(got)["problems"], "duplicate_outbound"); !reflect.DeepEqual(p, want) {
		t.Errorf("diagnose --json duplicate_outbound problem = %v, want %v", p, want)
	}

	res := f.run(t, "diagnose", id)
	if want := "  - " + dupSummary + "\n    -> " + dupSuggestion + "\n"; res.exit != 0 || !strings.Contains(string(res.stdout), want) {
		t.Errorf("diagnose (exit %d) does not print %q:\n%s", res.exit, want, res.stdout)
	}
}

func TestExportDuplicateOutbound(t *testing.T) {
	f, id := dupFixture(t)
	res := f.run(t, "export", id)
	if res.exit != 0 {
		t.Fatalf("export exit %d: %s", res.exit, res.stderr)
	}
	for _, want := range []string{
		`<div class="detection"><div class="d-title">` + dupTitle + `</div>`,
		`<div class="d-sugg">` + dupSuggestion + `</div>`,
	} {
		if !strings.Contains(string(res.stdout), want) {
			t.Errorf("export HTML missing %q", want)
		}
	}
}

// TestLsLeavesDuplicateOutboundOut: list summaries carry only the N+1 flag (REQ-163 criterion 6).
func TestLsLeavesDuplicateOutboundOut(t *testing.T) {
	f, id := dupFixture(t)
	res := f.run(t, "ls", "--json")
	if res.exit != 0 {
		t.Fatalf("ls --json exit %d: %s", res.exit, res.stderr)
	}
	got, err := contracttest.Decode(res.stdout)
	if err != nil {
		t.Fatal(err)
	}
	summary := contracttest.At(got, 0)
	if summary["id"] != id || contracttest.At(summary, "counts")["outbound"] != json.Number("2") {
		t.Fatalf("ls --json = %v, want the request with 2 outbound calls", got)
	}
	if _, ok := summary["detections"]; ok || bytes.Contains(res.stdout, []byte("duplicate_outbound")) {
		t.Errorf("ls --json carries a detection:\n%s", res.stdout)
	}
}
