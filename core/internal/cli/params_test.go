package cli

import (
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// Query parameters in `rewynd show` (dashboard REQ-040 criteria 3 and 4). The contract seed has
// no parameters on purpose, so these tests record their own request.

var paramsTrace = []byte("cli-query-params")

// paramsFixture records one GET /users/42 whose queries carry parameters in each shape `show`
// prints, through an in-process OTLP receiver as a running core records it.
func paramsFixture(t *testing.T) (fixture, string) {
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
	root := []byte("cliroot0")
	span := func(n int, name string, kind tracepb.Span_SpanKind, attrs ...*commonpb.KeyValue) *tracepb.Span {
		id := root
		if n > 0 {
			id = []byte("cliqry0" + strconv.Itoa(n))
		}
		sp := &tracepb.Span{TraceId: paramsTrace, SpanId: id, Name: name, Kind: kind,
			StartTimeUnixNano: uint64(1_000_000 * (n + 1)), EndTimeUnixNano: uint64(1_000_000*(n+1) + 500_000), Attributes: attrs}
		if n > 0 {
			sp.ParentSpanId = root
		}
		return sp
	}
	client := tracepb.Span_SPAN_KIND_CLIENT
	var many []*commonpb.KeyValue
	for i := range 30 {
		many = append(many, s("db.query.parameter."+strconv.Itoa(i), "value-"+strconv.Itoa(i)))
	}
	contracttest.Record(t, st).Traces("api",
		span(0, "GET /users/:id", tracepb.Span_SPAN_KIND_SERVER,
			s("http.request.method", "GET"), s("url.path", "/users/42"), s("http.route", "/users/:id")),
		span(1, "SELECT users", client, s("db.system.name", "postgresql"),
			s("db.query.text", "SELECT * FROM users WHERE id = $1"), s("db.query.parameter.0", "42")),
		span(2, "UPDATE users", client, s("db.system.name", "postgresql"),
			s("db.query.text", "UPDATE users SET name = :name WHERE id = :id"),
			s("db.query.parameter.name", "Ada\nLovelace"), s("db.query.parameter.id", "7")),
		span(3, "SELECT 1", client, s("db.system.name", "postgresql"), s("db.query.text", "SELECT 1")),
		span(4, "SELECT many", client, append([]*commonpb.KeyValue{s("db.system.name", "postgresql"),
			s("db.query.text", "SELECT * FROM t WHERE a IN ($1, $2, $3)")}, many...)...),
	)
	return fixture{st: st, db: db, home: t.TempDir()}, hex.EncodeToString(paramsTrace)
}

// TestShowJSONQueryParams is REQ-040 criterion 3 through the real `rewynd show <id> --json`.
func TestShowJSONQueryParams(t *testing.T) {
	f, id := paramsFixture(t)
	res := f.run(t, "show", id, "--json")
	if res.exit != 0 {
		t.Fatalf("show --json exit %d: %s", res.exit, res.stderr)
	}
	var out struct {
		Queries []map[string]any `json:"queries"`
	}
	if err := json.Unmarshal(res.stdout, &out); err != nil {
		t.Fatalf("decode %s: %v", res.stdout, err)
	}
	if len(out.Queries) != 4 {
		t.Fatalf("%d queries, want 4: %s", len(out.Queries), res.stdout)
	}
	want := []any{map[string]any{"key": "0", "value": "42"}}
	if got := out.Queries[0]["params"]; !reflect.DeepEqual(got, want) {
		t.Errorf("queries[0].params = %v, want %v", got, want)
	}
	if got := out.Queries[1]["params"]; !reflect.DeepEqual(got, []any{
		map[string]any{"key": "id", "value": "7"}, map[string]any{"key": "name", "value": "Ada\nLovelace"},
	}) {
		t.Errorf("queries[1].params = %v, want id then name", got)
	}
	if got, ok := out.Queries[2]["params"]; ok {
		t.Errorf("queries[2] (no parameters) has params %v, want no key", got)
	}
}

// TestShowTextQueryParams is REQ-040 criterion 4: the line after each statement lists its
// parameters, positional ones 1-based as $n and named ones as name=value, through oneLine.
func TestShowTextQueryParams(t *testing.T) {
	f, id := paramsFixture(t)
	res := f.run(t, "show", id)
	if res.exit != 0 {
		t.Fatalf("show exit %d: %s", res.exit, res.stderr)
	}
	lines := strings.Split(string(res.stdout), "\n")
	after := func(stmt string) string {
		t.Helper()
		for i, l := range lines {
			if strings.HasSuffix(l, "  "+stmt) && i+1 < len(lines) {
				return lines[i+1]
			}
		}
		t.Fatalf("no line for %q in:\n%s", stmt, res.stdout)
		return ""
	}
	const indent = "           " // under the statement column of "  %7s  "
	if got, want := after("SELECT * FROM users WHERE id = $1"), indent+"params: $1=42"; got != want {
		t.Errorf("line after the positional query = %q, want %q", got, want)
	}
	if got, want := after("UPDATE users SET name = :name WHERE id = :id"), indent+"params: id=7, name=Ada Lovelace"; got != want {
		t.Errorf("line after the named query = %q, want %q", got, want)
	}
	if got := after("SELECT 1"); strings.Contains(got, "params:") {
		t.Errorf("a query without parameters printed %q", got)
	}
	got := after("SELECT * FROM t WHERE a IN ($1, $2, $3)")
	list, ok := strings.CutPrefix(got, indent+"params: $1=value-0, $2=value-1, ")
	if !ok || !strings.HasSuffix(list, "...") || len(got) != len(indent+"params: ")+100+len("...") {
		t.Errorf("30 parameters printed %q, want the list cut by oneLine at 100 characters", got)
	}
}
