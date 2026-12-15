package contracttest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

func decode(t *testing.T, s string) any {
	t.Helper()
	v, err := Decode([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A show-shaped golden: the comparison's rules are checked on it, at the "cli/show" surface.
const showDoc = `{"id":"ab","status_code":500,"duration_ms":95.5,"error":true,
	"queries":[{"statement":"SELECT 1","duration_ms":8}],
	"spans":[{"span_id":"s1","attributes":{"db.statement":"SELECT 1"}},{"span_id":"s2"}]}`

func TestDiffFailsOnEveryBreakingChange(t *testing.T) {
	cases := []struct {
		name string
		edit func(v any)
		want string // a fragment of the reported difference
	}{
		{"drop a field", func(v any) { delete(At(v, "queries", 0), "statement") }, "removed: queries[0].statement"},
		{"rename a field", func(v any) {
			m := At(v)
			m["duration"] = m["duration_ms"]
			delete(m, "duration_ms")
		}, "removed: duration_ms"},
		{"retype a field", func(v any) { At(v)["status_code"] = "500" }, "type changed at status_code: number -> string"},
		{"array to null", func(v any) { At(v)["queries"] = nil }, "type changed at queries: array -> null"},
		{"change a value", func(v any) { At(v)["status_code"] = json.Number("502") }, "value changed at status_code: 500 -> 502"},
		{"change a float", func(v any) { At(v)["duration_ms"] = json.Number("95.25") }, "value changed at duration_ms"},
		{"change a boolean", func(v any) { At(v)["error"] = false }, "value changed at error: true -> false"},
		{"drop an element", func(v any) { At(v)["spans"] = At(v)["spans"].([]any)[:1] }, "length changed at spans: 2 -> 1"},
		{"reorder elements", func(v any) {
			s := At(v)["spans"].([]any)
			s[0], s[1] = s[1], s[0]
		}, `value changed at spans[0].span_id: "s1" -> "s2"`},
		{"change a dotted attribute", func(v any) { At(v, "spans", 0, "attributes")["db.statement"] = "SELECT 2" }, `spans[0].attributes["db.statement"]`},
		{"add an unlisted field", func(v any) { At(v)["cursor"] = "rc1.x.1" }, "added (not in contracttest.AllowedAdditions): cursor"},
		{"add an unlisted nested field", func(v any) { At(v, "queries", 0)["rows"] = json.Number("3") }, "added (not in contracttest.AllowedAdditions): queries[0].rows"},
		{"add an allowed field at another path", func(v any) { At(v, "spans", 0)["params"] = []any{} }, "added (not in contracttest.AllowedAdditions): spans[0].params"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := decode(t, showDoc)
			got := Clone(want)
			c.edit(got)
			diffs := Diff("cli/show", want, got)
			if !strings.Contains(strings.Join(diffs, "\n"), c.want) {
				t.Errorf("want a difference containing %q, got %q", c.want, diffs)
			}
		})
	}
}

func TestDiffAllowsOnlyListedAdditions(t *testing.T) {
	want := decode(t, showDoc)
	if d := Diff("cli/show", want, Clone(want)); len(d) > 0 {
		t.Fatalf("identical documents differ: %v", d)
	}

	// Query.params (REQ-040) may be present at queries[].params of cli/show...
	got := Clone(want)
	At(got, "queries", 0)["params"] = []any{map[string]any{"key": "0", "value": "42"}}
	if d := Diff("cli/show", want, got); len(d) > 0 {
		t.Errorf("an allowed addition failed: %v", d)
	}
	// ...or absent, also when the golden was recorded with it.
	if d := Diff("cli/show", got, want); len(d) > 0 {
		t.Errorf("an allowed field that went absent failed: %v", d)
	}
	// It is allowed only on the surfaces listed: ls prints summaries, which never carry it.
	if d := Diff("cli/ls", want, got); len(d) == 0 {
		t.Error("queries[].params was accepted on cli/ls, which does not list it")
	}
	// A listed key is ignored only at its path: a change next to it still fails.
	At(got, "queries", 0)["statement"] = "SELECT 2"
	if d := Diff("cli/show", want, got); len(d) != 1 {
		t.Errorf("want exactly the statement change, got %v", d)
	}
}

func TestDiffToolsDocument(t *testing.T) {
	// A tools document as TestGoldenMCPTools writes it.
	doc := `{
	  "wait_for_request": {
	    "stated_inputs": ["path", "status"],
	    "input_schema": {"type": "object", "additionalProperties": false,
	      "properties": {"path": {"type": "string"}, "status": {"type": "string"}}},
	    "output_schema": {"type": "object", "required": ["request"],
	      "properties": {"request": {"type": "object", "properties": {
	        "queries": {"type": ["null", "array"], "items": {"type": "object", "required": ["statement"],
	          "properties": {"statement": {"type": "string"}}}}}}}}
	  },
	  "get_stats": {
	    "stated_inputs": [],
	    "input_schema": {"type": "object", "additionalProperties": false},
	    "output_schema": {"type": "object", "required": ["total"], "properties": {"total": {"type": "integer"}}}
	  }
	}`
	wait := func(v any) map[string]any { return At(v, "wait_for_request") }
	inputProps := func(v any) map[string]any { return At(v, "wait_for_request", "input_schema", "properties") }
	cases := []struct {
		name string
		edit func(v any)
		ok   bool
	}{
		{"a listed new optional input", func(v any) {
			inputProps(v)["since"] = map[string]any{"type": "string"}
			wait(v)["stated_inputs"] = []any{"since", "path", "status"}
		}, true},
		{"a listed new input made required", func(v any) {
			inputProps(v)["since"] = map[string]any{"type": "string"}
			At(v, "wait_for_request", "input_schema")["required"] = []any{"since"}
		}, false},
		{"an unlisted new input", func(v any) { inputProps(v)["foo"] = map[string]any{"type": "string"} }, false},
		{"a first input on a tool that had none", func(v any) {
			At(v, "get_stats", "input_schema")["properties"] = map[string]any{"service": map[string]any{"type": "string"}}
		}, true},
		{"an input retyped", func(v any) { At(v, "wait_for_request", "input_schema", "properties", "status")["type"] = "integer" }, false},
		{"an input removed", func(v any) { delete(inputProps(v), "status") }, false},
		{"a stated input dropped from the description", func(v any) { wait(v)["stated_inputs"] = []any{"path"} }, false},
		{"stated inputs reordered", func(v any) { wait(v)["stated_inputs"] = []any{"status", "path"} }, true},
		{"a tool renamed", func(v any) {
			m := At(v)
			m["get_overview"] = m["get_stats"]
			delete(m, "get_stats")
		}, false},
		{"a new tool", func(v any) { At(v)["get_cursor"] = map[string]any{} }, false},
		{"a listed output field, always present", func(v any) {
			o := At(v, "get_stats", "output_schema")
			o["properties"].(map[string]any)["cursor"] = map[string]any{"type": "string"}
			o["required"] = []any{"cursor", "total"}
		}, true},
		{"a listed nested output field", func(v any) {
			At(v, "wait_for_request", "output_schema", "properties", "request", "properties", "queries", "items", "properties")["params"] =
				map[string]any{"type": "array"}
		}, true},
		{"an unlisted output field", func(v any) {
			At(v, "get_stats", "output_schema", "properties")["cursor_v2"] = map[string]any{"type": "string"}
		}, false},
		{"an output field made optional", func(v any) {
			At(v, "wait_for_request", "output_schema", "properties", "request", "properties", "queries", "items")["required"] = []any{}
		}, false},
		{"a new schema keyword", func(v any) { At(v, "get_stats", "output_schema")["additionalProperties"] = true }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := decode(t, doc)
			got := Clone(want)
			c.edit(got)
			diffs := Diff(ToolsSurface, want, got)
			if c.ok && len(diffs) > 0 {
				t.Errorf("want accepted, got %v", diffs)
			}
			if !c.ok && len(diffs) == 0 {
				t.Error("want a difference, got none")
			}
		})
	}
}

func TestAllowedAdditionsAreWellFormed(t *testing.T) {
	entry := regexp.MustCompile(`^(cli/(flags|[a-z-]+)|mcp/[a-z_]+(/input)?):[A-Za-z0-9_-]+(\[\])?(\.[A-Za-z0-9_-]+(\[\])?)*$`)
	tools := map[string]bool{"get_stats": true, "get_load_stats": true, "list_requests": true, "get_request": true,
		"wait_for_request": true, "diagnose": true, "get_last_error": true, "clear": true}
	seen := map[string]bool{}
	for _, a := range AllowedAdditions {
		if !entry.MatchString(a) {
			t.Errorf("malformed allowance %q", a)
		}
		if seen[a] {
			t.Errorf("duplicate allowance %q", a)
		}
		seen[a] = true
		if surface, _, _ := strings.Cut(a, ":"); strings.HasPrefix(surface, "mcp/") {
			if tool := strings.TrimSuffix(strings.TrimPrefix(surface, "mcp/"), "/input"); !tools[tool] {
				t.Errorf("allowance %q names no MCP tool", a)
			}
		}
	}
}

func TestNormalizePinsTheFormatOfRandomIDs(t *testing.T) {
	got := Normalize(decode(t, `{"logs":[{"id":"log_0123456789abcdef0123456789abcdef"},{"id":"log_1"}],
		"request":{"exceptions":[{"id":"exc_fedcba9876543210fedcba9876543210"}]},
		"spans":[{"id":"log_0123456789abcdef0123456789abcdef"}]}`))
	want := decode(t, `{"logs":[{"id":"log_<random 128-bit hex>"},{"id":"log_1"}],
		"request":{"exceptions":[{"id":"exc_<random 128-bit hex>"}]},
		"spans":[{"id":"log_0123456789abcdef0123456789abcdef"}]}`)
	if d := Diff("", want, got); len(d) > 0 {
		t.Errorf("normalised ids: %v", d)
	}
}

func TestGoldenRegeneratesOnlyWithUpdate(t *testing.T) {
	t.Setenv("CI", "")
	dir := t.TempDir()
	doc := decode(t, `{"status_code":200}`)

	if _, err := (Golden{Dir: dir}).check("cli/show", "x", doc); err == nil || !strings.Contains(err.Error(), "-update") {
		t.Fatalf("a missing golden must fail and point at -update, got %v", err)
	}
	if _, err := (Golden{Dir: dir, Update: true}).check("cli/show", "x", doc); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "x.json"))
	if err != nil || string(b) != "{\n  \"status_code\": 200\n}\n" {
		t.Fatalf("golden written as %q (%v), want two-space indented JSON", b, err)
	}

	changed := decode(t, `{"status_code":201}`)
	if diffs, err := (Golden{Dir: dir}).check("cli/show", "x", changed); err != nil || len(diffs) != 1 {
		t.Fatalf("a mismatch without -update must fail: %v %v", diffs, err)
	}
	if b2, _ := os.ReadFile(filepath.Join(dir, "x.json")); string(b2) != string(b) {
		t.Fatal("a comparison without -update rewrote the golden")
	}

	t.Setenv("CI", "true")
	if _, err := (Golden{Dir: dir, Update: true}).check("cli/show", "x", changed); err == nil || !strings.Contains(err.Error(), "CI") {
		t.Fatalf("-update must be refused in CI, got %v", err)
	}
	if b2, _ := os.ReadFile(filepath.Join(dir, "x.json")); string(b2) != string(b) {
		t.Fatal("-update in CI rewrote the golden")
	}
}

func TestSeedIsFixed(t *testing.T) {
	snapshot := func() []any {
		st, _ := Seed(t)
		reqs, err := st.ListRequests(store.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(reqs) != len(Seeded) {
			t.Fatalf("seeded %d requests, want %d", len(reqs), len(Seeded))
		}
		var out []any
		for i, r := range reqs {
			// Newest first, so Seeded in reverse; every timestamp hangs off the fixed base.
			if want := Seeded[len(Seeded)-1-i].ID; r.ID != want {
				t.Errorf("request %d is %s, want %s", i, r.ID, want)
			}
			if r.StartedAt < Base || r.EndedAt > Base+sec(60) {
				t.Errorf("%s: timestamps %d..%d are outside the fixed clock", r.ID, r.StartedAt, r.EndedAt)
			}
			full, err := st.GetRequest(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(full)
			out = append(out, Normalize(decode(t, string(b))))
		}
		return out
	}
	if d := Diff("", snapshot(), snapshot()); len(d) > 0 {
		t.Errorf("two seeds differ: %v", d)
	}
}
