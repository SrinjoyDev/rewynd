package contracttest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Golden compares JSON outputs with the files in Dir. Files are pretty-printed with two-space
// indent and sorted keys. They are written only when Update is set (the tests' -update flag),
// and never in CI.
type Golden struct {
	Dir    string // e.g. "testdata/golden"
	Update bool
}

// Check compares got, a decoded JSON value (see Decode), with <Dir>/<name>.json. surface names
// the contract for the allowance list, e.g. "cli/show" for show.checkout-500.json. With Update
// set it rewrites the file instead.
func (g Golden) Check(t testing.TB, surface, name string, got any) {
	t.Helper()
	diffs, err := g.check(surface, name, got)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) > 0 {
		t.Errorf("%s differs from %s:\n  %s\n%s", surface, g.path(name), strings.Join(diffs, "\n  "), fixHint)
	}
}

const fixHint = "A field was removed, renamed or retyped, a value changed, or a field was added outside " +
	"contracttest.AllowedAdditions. An intended addition goes in AllowedAdditions, naming the requirement " +
	"that permits it; regenerate goldens only with `go test ./internal/cli ./internal/mcp -update`."

// Diff compares got with the committed golden <Dir>/<name>.json without ever writing it.
func (g Golden) Diff(surface, name string, got any) ([]string, error) {
	want, err := g.load(name)
	if err != nil {
		return nil, err
	}
	return Diff(surface, want, Normalize(got)), nil
}

func (g Golden) check(surface, name string, got any) ([]string, error) {
	got = Normalize(got)
	if g.Update {
		if os.Getenv("CI") != "" {
			return nil, errors.New("contracttest: refusing -update in CI; goldens are regenerated only on a developer machine and committed")
		}
		return nil, g.write(name, got)
	}
	want, err := g.load(name)
	if err != nil {
		return nil, err
	}
	return Diff(surface, want, got), nil
}

func (g Golden) path(name string) string { return filepath.Join(g.Dir, name+".json") }

func (g Golden) load(name string) (any, error) {
	b, err := os.ReadFile(g.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("contracttest: no golden %s; record it with -update and commit it", g.path(name))
	}
	if err != nil {
		return nil, err
	}
	return Decode(b)
}

func (g Golden) write(name string, v any) error {
	b, err := Encode(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(g.Dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(g.path(name), b, 0o644)
}

// Clone returns a deep copy of a decoded JSON value.
func Clone(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = Clone(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = Clone(e)
		}
		return out
	}
	return v
}

// At returns the object at path (object keys and array indexes) inside a decoded JSON value, for
// tests that change an output and prove the comparison catches it. It panics on a bad path.
func At(v any, path ...any) map[string]any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			v = v.(map[string]any)[k]
		case int:
			v = v.([]any)[k]
		}
	}
	return v.(map[string]any)
}

// Decode parses exactly one JSON value, keeping numbers exact (json.Number).
func Decode(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("contracttest: decode JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("contracttest: more than one JSON value")
	}
	return v, nil
}

// Encode renders v as a golden file: two-space indent, sorted keys, no HTML escaping.
func Encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Volatile values: ingest gives every log and exception a random id (REWYND-001), so the
// comparison pins their format, not their value. A value of the right format is replaced by a
// placeholder; anything else is left as it is and fails against the golden.
var volatile = []struct {
	suffix      string // path suffix, "[]" form
	format      *regexp.Regexp
	placeholder string
}{
	{"logs[].id", regexp.MustCompile(`^log_[0-9a-f]{32}$`), "log_<random 128-bit hex>"},
	{"exceptions[].id", regexp.MustCompile(`^exc_[0-9a-f]{32}$`), "exc_<random 128-bit hex>"},
}

// Normalize returns a copy of v with volatile values replaced by their placeholders.
func Normalize(v any) any { return normalize("", v) }

func normalize(path string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			p := join(path, k)
			out[k] = normalize(p, e)
			if s, ok := e.(string); ok {
				for _, vol := range volatile {
					if hasSuffix(p, vol.suffix) && vol.format.MatchString(s) {
						out[k] = vol.placeholder
					}
				}
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(path+"[]", e)
		}
		return out
	}
	return v
}

func hasSuffix(path, suffix string) bool {
	return path == suffix || strings.HasSuffix(path, "."+suffix)
}

// Diff compares a decoded golden (want) with a decoded output (got) of surface and returns one
// line per difference: a removed key, a new key outside AllowedAdditions, a changed type, or a
// changed value (array length and order included). Keys at allowed paths are ignored on both
// sides, so an allowed optional field may be present or absent.
func Diff(surface string, want, got any) []string {
	d := differ{surface: surface}
	d.walk("", "", canonical(surface, want), canonical(surface, got))
	return d.out
}

type differ struct {
	surface string
	out     []string
}

// walk compares at one node. path is the allowance form ("queries[].params"); shown is the
// same path with array indexes, for the message.
func (d *differ) walk(path, shown string, want, got any) {
	if kind(want) != kind(got) {
		d.out = append(d.out, fmt.Sprintf("type changed at %s: %s -> %s", at(shown), kind(want), kind(got)))
		return
	}
	switch w := want.(type) {
	case map[string]any:
		g := got.(map[string]any)
		for _, k := range sortedKeys(w) {
			p := join(path, k)
			if Allowed(d.surface, p) {
				continue
			}
			if _, ok := g[k]; !ok {
				d.out = append(d.out, "removed: "+join(shown, k))
				continue
			}
			d.walk(p, join(shown, k), w[k], g[k])
		}
		for _, k := range sortedKeys(g) {
			if _, ok := w[k]; ok {
				continue
			}
			if !d.allowedSubtree(join(path, k), g[k]) {
				d.out = append(d.out, "added (not in contracttest.AllowedAdditions): "+join(shown, k))
			}
		}
	case []any:
		g := got.([]any)
		if len(w) != len(g) {
			d.out = append(d.out, fmt.Sprintf("length changed at %s: %d -> %d", at(shown), len(w), len(g)))
		}
		for i := 0; i < len(w) && i < len(g); i++ {
			d.walk(path+"[]", shown+"["+strconv.Itoa(i)+"]", w[i], g[i])
		}
	default:
		if !equalScalar(want, got) {
			d.out = append(d.out, fmt.Sprintf("value changed at %s: %s -> %s", at(shown), scalar(want), scalar(got)))
		}
	}
}

// allowedSubtree reports whether a new key is allowed: its own path is listed, or it is a
// non-empty object every key of which is allowed (a schema that gains its first "properties").
func (d *differ) allowedSubtree(path string, v any) bool {
	if Allowed(d.surface, path) {
		return true
	}
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return false
	}
	for k, e := range m {
		if !d.allowedSubtree(join(path, k), e) {
			return false
		}
	}
	return true
}

// canonical turns the unordered lists of the tools document — a schema's "required" and a
// tool's "stated_inputs" — into sets, so an allowed new entry is an added key, not a reordering.
func canonical(surface string, v any) any {
	if surface != ToolsSurface {
		return v
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(x))
			for k, e := range x {
				if arr, ok := e.([]any); ok && (k == "required" || k == "stated_inputs") && allStrings(arr) {
					set := make(map[string]any, len(arr))
					for _, s := range arr {
						set[s.(string)] = true
					}
					out[k] = set
					continue
				}
				out[k] = walk(e)
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, e := range x {
				out[i] = walk(e)
			}
			return out
		}
		return v
	}
	return walk(v)
}

func allStrings(a []any) bool {
	for _, e := range a {
		if _, ok := e.(string); !ok {
			return false
		}
	}
	return true
}

var plainKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// join appends key k to path; keys that are not plain words (span attributes such as
// "db.statement") are quoted, so they can never match an allowance entry by accident.
func join(path, k string) string {
	if !plainKey.MatchString(k) {
		return path + "[" + strconv.Quote(k) + "]"
	}
	if path == "" {
		return k
	}
	return path + "." + k
}

func at(shown string) string {
	if shown == "" {
		return "the top level"
	}
	return shown
}

func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case json.Number, float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

// equalScalar compares two values of the same kind; numbers compare by value, exactly for
// integers such as nanosecond timestamps.
func equalScalar(a, b any) bool {
	if kind(a) != "number" {
		return a == b
	}
	an, bn := number(a), number(b)
	if an == bn {
		return true
	}
	if ai, err := an.Int64(); err == nil {
		if bi, err := bn.Int64(); err == nil {
			return ai == bi
		}
	}
	af, aerr := an.Float64()
	bf, berr := bn.Float64()
	return aerr == nil && berr == nil && af == bf
}

func number(v any) json.Number {
	if f, ok := v.(float64); ok {
		return json.Number(strconv.FormatFloat(f, 'f', -1, 64))
	}
	return v.(json.Number)
}

func scalar(v any) string {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	return fmt.Sprint(v)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
