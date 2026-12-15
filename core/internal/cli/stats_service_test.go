package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/baseline"
	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// `rewynd stats --service` (agent-loop REQ-112; REWYND-038): load figures scoped to the entry
// service, the scope recorded by --save and compared by --baseline, and unscoped output exactly as
// before. The fixture is service_test.go's distributed shape plus billing's own GET /health, so
// gateway and billing both serve GET /health.

var billingHealthTrace = []byte("bhealth-svcscope") // billing only, GET /health, 200, 50 ms, the newest

var billingHealth = reqID(billingHealthTrace)

// recordBillingHealth records billing's GET /health. It takes 50 ms against gateway's 20 ms, so
// the figures show which service's GET /health a summary counted.
func recordBillingHealth(r *contracttest.Recorder) {
	sp := server(billingHealthTrace, "bhealth1", "", "GET", "/health", 200, at(4))
	sp.EndTimeUnixNano = uint64(at(4) + 50_000_000)
	r.Traces("billing", sp)
}

// healthFixture is gateway's GET /health and GET /gw-fail, billing's GET /health and POST
// /charge, and gateway's POST /checkout, whose call ran in billing.
func healthFixture(t *testing.T) fixture {
	f, _ := serviceFixture(t, recordHealth, recordCharge, recordCheckout, recordGatewayFail, recordBillingHealth)
	return f
}

// endpointsOf is a summary's endpoints, worst first, as "METHOD route xcount p95 N".
func endpointsOf(t *testing.T, v any) []string {
	t.Helper()
	list, _ := contracttest.At(v)["endpoints"].([]any)
	out := []string{}
	for _, e := range list {
		m := e.(map[string]any)
		out = append(out, fmt.Sprintf("%v %v x%v p95 %v", m["method"], m["route"], m["count"], m["p95_ms"]))
	}
	return out
}

// scopeJSON is the scope a summary or snapshot carries, as compact JSON, or "" when it has none.
func scopeJSON(t *testing.T, v any) string {
	t.Helper()
	s, ok := contracttest.At(v)["scope"]
	if !ok {
		return ""
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The figures of each scope of healthFixture.
var (
	allEndpoints     = []string{"GET /gw-fail x1 p95 20", "POST /checkout x1 p95 20", "POST /charge x1 p95 20", "GET /health x2 p95 50"}
	billingEndpoints = []string{"POST /charge x1 p95 20", "GET /health x1 p95 50"}
	gatewayEndpoints = []string{"GET /gw-fail x1 p95 20", "POST /checkout x1 p95 20", "GET /health x1 p95 20"}
)

// TestStatsService is AC-1: with gateway and billing both serving GET /health, `stats --service
// billing --json` counts only billing's GET /health, and the gateway -> billing trace counts toward
// gateway only. The scoped output carries the scope (AC-2); names are exact and case-sensitive.
func TestStatsService(t *testing.T) {
	f := healthFixture(t)
	cases := []struct {
		args      []string
		total     string
		endpoints []string
		scope     string
	}{
		{[]string{"stats", "--json"}, "5", allEndpoints, ""},
		{[]string{"stats", "--service", "billing", "--json"}, "2", billingEndpoints, `{"services":["billing"]}`},
		{[]string{"stats", "--service", "gateway", "--json"}, "3", gatewayEndpoints, `{"services":["gateway"]}`},
		{[]string{"stats", "--service", "gateway,billing", "--json"}, "5", allEndpoints, `{"services":["gateway","billing"]}`},
		{[]string{"stats", "--service", " billing , gateway ", "--json"}, "5", allEndpoints, `{"services":["billing","gateway"]}`},
		// --last is the last N of the scope's flows, and the scope records it.
		{[]string{"stats", "--service", "billing", "--last", "1", "--json"}, "1", []string{"GET /health x1 p95 50"}, `{"last":1,"services":["billing"]}`},
		{[]string{"stats", "--service", "gateway", "--last", "2", "--json"}, "2", []string{"GET /gw-fail x1 p95 20", "POST /checkout x1 p95 20"}, `{"last":2,"services":["gateway"]}`},
		// --last alone is today's unscoped output: no scope field.
		{[]string{"stats", "--last", "1", "--json"}, "1", []string{"GET /health x1 p95 50"}, ""},
		// billing's span in the checkout trace is not an entry, so nothing of it counts here.
		{[]string{"stats", "--service", "billing", "--json"}, "2", billingEndpoints, `{"services":["billing"]}`},
		{[]string{"stats", "--service", "Billing", "--json"}, "0", []string{}, `{"services":["Billing"]}`},
		{[]string{"stats", "--service", "bill", "--json"}, "0", []string{}, `{"services":["bill"]}`},
		{[]string{"stats", "--service", "billing' OR '1'='1", "--json"}, "0", []string{}, `{"services":["billing' OR '1'='1"]}`},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args[1:], " "), func(t *testing.T) {
			v := f.json(t, c.args...)
			if got := fmt.Sprint(contracttest.At(v)["total"]); got != c.total {
				t.Errorf("total = %s, want %s", got, c.total)
			}
			if got := endpointsOf(t, v); !slices.Equal(got, c.endpoints) {
				t.Errorf("endpoints = %v, want %v", got, c.endpoints)
			}
			if got := scopeJSON(t, v); got != c.scope {
				t.Errorf("scope = %s, want %s", got, c.scope)
			}
		})
	}

	t.Run("every flow counts toward its entry service once", func(t *testing.T) {
		total := func(args ...string) int {
			var n int
			fmt.Sscan(fmt.Sprint(contracttest.At(f.json(t, args...))["total"]), &n)
			return n
		}
		gw, bl, all := total("stats", "--service", "gateway", "--json"), total("stats", "--service", "billing", "--json"), total("stats", "--json")
		if gw+bl != all {
			t.Errorf("gateway %d + billing %d = %d flows; want every flow once, %d", gw, bl, gw+bl, all)
		}
	})
	t.Run("text", func(t *testing.T) {
		r := f.run(t, "stats", "--service", "billing")
		out := string(r.stdout)
		if r.exit != 0 || len(r.stderr) > 0 || !strings.HasPrefix(out, "2 flows") ||
			!strings.Contains(out, "GET /health") || !strings.Contains(out, "POST /charge") || strings.Contains(out, "/checkout") {
			t.Errorf("exit %d, stderr %q, stdout:\n%s", r.exit, r.stderr, out)
		}
	})
	t.Run("text, no flows", func(t *testing.T) {
		r := f.run(t, "stats", "--service", "orders")
		if r.exit != 0 || len(r.stdout) > 0 || string(r.stderr) != "no flows recorded\n" {
			t.Errorf("exit %d, stdout %q, stderr %q; want the usual empty line on stderr", r.exit, r.stdout, r.stderr)
		}
	})
}

// readSnapshot decodes the baseline file `stats --save <name>` wrote in the fixture's data
// directory.
func readSnapshot(t *testing.T, f fixture, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.home, "snapshots", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := contracttest.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return contracttest.At(v)
}

// TestStatsSaveRecordsScope is AC-2: --save under a scope records it in the snapshot, with the
// figures of that scope; an unscoped --save, with or without --last, records what it did before.
func TestStatsSaveRecordsScope(t *testing.T) {
	f := healthFixture(t)
	for _, c := range []struct {
		name  string
		args  []string
		total string
		scope string
	}{
		{"billing", []string{"--service", "billing"}, "2", `{"services":["billing"]}`},
		{"gateway-and-billing-last-3", []string{"--service", "gateway,billing", "--last", "3"}, "3", `{"last":3,"services":["gateway","billing"]}`},
		{"all", nil, "5", ""},
		{"last-2", []string{"--last", "2"}, "2", `{"last":2}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := f.run(t, append([]string{"stats", "--save", c.name}, c.args...)...)
			if r.exit != 0 || string(r.stderr) != fmt.Sprintf("saved snapshot %q\n", c.name) {
				t.Fatalf("stats --save: exit %d, stderr %q", r.exit, r.stderr)
			}
			snap := readSnapshot(t, f, c.name)
			if got := fmt.Sprint(snap["total"]); got != c.total {
				t.Errorf("snapshot total = %s, want %s", got, c.total)
			}
			if got := scopeJSON(t, snap); got != c.scope {
				t.Errorf("snapshot scope = %s, want %s", got, c.scope)
			}
			if snap["saved_at"] == nil {
				t.Error("snapshot has no saved_at")
			}
		})
	}

	t.Run("--json prints what it saves", func(t *testing.T) {
		r := f.run(t, "stats", "--service", "billing", "--last", "1", "--json", "--save", "json")
		if r.exit != 0 || string(r.stderr) != "saved snapshot \"json\"\n" {
			t.Fatalf("exit %d, stderr %q", r.exit, r.stderr)
		}
		printed, err := contracttest.Decode(r.stdout)
		if err != nil {
			t.Fatal(err)
		}
		snap := readSnapshot(t, f, "json")
		delete(snap, "saved_at")
		if d := contracttest.Diff("", printed, snap); len(d) > 0 {
			t.Errorf("the snapshot differs from the printed summary: %v", d)
		}
		if got := scopeJSON(t, printed); got != `{"last":1,"services":["billing"]}` {
			t.Errorf("printed scope = %s", got)
		}
	})
}

// TestStatsBaselineScopeWarning is AC-2: --baseline against a baseline of a different scope
// (different services, in any order, or a different last N; dashboard REQ-037 criterion 4) prints
// exactly one warning line on stderr naming both scopes, and nothing when they match. A baseline
// without a scope, as older releases saved them, covers the whole buffer and all services. The
// comparison itself is printed as before, over the current scope.
func TestStatsBaselineScopeWarning(t *testing.T) {
	f := healthFixture(t)
	for _, save := range [][]string{
		{"all"},
		{"bill", "--service", "billing"},
		{"gb", "--service", "gateway,billing"},
		{"l2", "--last", "2"},
		{"bill-l1", "--service", "billing", "--last", "1"},
	} {
		if r := f.run(t, append([]string{"stats", "--save"}, save...)...); r.exit != 0 {
			t.Fatalf("stats --save %v: exit %d, stderr %q", save, r.exit, r.stderr)
		}
	}
	// A baseline saved before snapshots recorded a scope: a bare summary.
	if err := os.WriteFile(filepath.Join(f.home, "snapshots", "legacy.json"), []byte(`{"total":5,"endpoints":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	const (
		all     = "all services over the whole buffer"
		billing = `entry service "billing" over the whole buffer`
	)
	warn := func(name, base, cur string) string {
		return fmt.Sprintf("warning: baseline %q covers %s, but this run covers %s\n", name, base, cur)
	}
	for _, c := range []struct {
		args []string // after stats
		want string   // stderr
	}{
		{[]string{"--baseline", "all"}, ""},
		{[]string{"--baseline", "all", "--service", "billing"}, warn("all", all, billing)},
		{[]string{"--baseline", "bill", "--service", "billing"}, ""},
		{[]string{"--baseline", "bill"}, warn("bill", billing, all)},
		{[]string{"--baseline", "bill", "--service", "gateway"}, warn("bill", billing, `entry service "gateway" over the whole buffer`)},
		{[]string{"--baseline", "gb", "--service", "billing,gateway"}, ""},
		{[]string{"--baseline", "gb", "--service", "billing,gateway,billing"}, ""},
		{[]string{"--baseline", "gb", "--service", "billing"}, warn("gb", `entry services "gateway", "billing" over the whole buffer`, billing)},
		{[]string{"--baseline", "l2", "--last", "2"}, ""},
		{[]string{"--baseline", "l2"}, warn("l2", "all services over the last 2 flows", all)},
		{[]string{"--baseline", "l2", "--last", "3"}, warn("l2", "all services over the last 2 flows", "all services over the last 3 flows")},
		{[]string{"--baseline", "bill-l1", "--service", "billing", "--last", "1"}, ""},
		{[]string{"--baseline", "bill-l1", "--service", "billing"}, warn("bill-l1", `entry service "billing" over the last 1 flows`, billing)},
		{[]string{"--baseline", "legacy"}, ""},
		{[]string{"--baseline", "legacy", "--service", "billing"}, warn("legacy", all, billing)},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			r := f.run(t, append([]string{"stats", "--json"}, c.args...)...)
			if r.exit != 0 || string(r.stderr) != c.want {
				t.Errorf("--json: exit %d, stderr %q; want %q", r.exit, r.stderr, c.want)
			}
			diff, err := contracttest.Decode(r.stdout)
			if err != nil {
				t.Fatalf("--json printed no single JSON value: %v\n%s", err, r.stdout)
			}
			if _, ok := contracttest.At(diff)["scope"]; ok {
				t.Error("the comparison gained a scope field; the warning is the only addition")
			}
			r = f.run(t, append([]string{"stats"}, c.args...)...)
			if r.exit != 0 || string(r.stderr) != c.want || !strings.HasPrefix(string(r.stdout), fmt.Sprintf("baseline %q", c.args[1])) {
				t.Errorf("text: exit %d, stderr %q, stdout:\n%s", r.exit, r.stderr, r.stdout)
			}
		})
	}

	t.Run("the current figures are the scope's", func(t *testing.T) {
		r := f.run(t, "stats", "--service", "billing", "--baseline", "all", "--json")
		v, err := contracttest.Decode(r.stdout)
		if err != nil {
			t.Fatal(err)
		}
		base, cur := contracttest.At(v, "base"), contracttest.At(v, "cur")
		if fmt.Sprint(base["total"]) != "5" || fmt.Sprint(cur["total"]) != "2" || !slices.Equal(endpointsOf(t, cur), billingEndpoints) {
			t.Errorf("base total %v, cur total %v, cur endpoints %v; want 5 against billing's 2", base["total"], cur["total"], endpointsOf(t, cur))
		}
	})
}

// encodeJSON is v as printJSON prints it.
func encodeJSON(t *testing.T, v any) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// captureStdout is what fn writes to standard output.
func captureStdout(t *testing.T, fn func()) []byte {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	done := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	fn()
	os.Stdout = stdout
	w.Close()
	return <-done
}

// TestStatsUnscopedUnchanged is AC-4: without --service, every `stats` output is byte for byte
// what the command printed and saved before it took one, for the same buffer. The expected bytes
// come from the code path stats had before, run in this process on the same recording: the
// summary of the newest MaxRequests (or --last N) flows, printed with printJSON or printStats; the
// comparison with stats.Compare; the snapshot as baseline.Save writes a bare summary.
func TestStatsUnscopedUnchanged(t *testing.T) {
	for name, f := range map[string]fixture{"contract seed": newFixture(t), "gateway and billing": healthFixture(t)} {
		t.Run(name, func(t *testing.T) {
			summary := func(limit int) stats.Stats {
				reqs, err := f.st.ListRequests(store.ListOptions{Limit: limit})
				if err != nil {
					t.Fatal(err)
				}
				return stats.Compute(reqs)
			}
			// The child runs with no REWYND_ variables, so with the default buffer size.
			whole, last2 := summary(config.DefaultMaxRequests), summary(2)
			if whole.Total < 5 {
				t.Fatalf("the fixture holds %d flows", whole.Total)
			}
			check := func(want []byte, args ...string) {
				t.Helper()
				r := f.run(t, args...)
				if r.exit != 0 || len(r.stderr) > 0 || !bytes.Equal(r.stdout, want) {
					t.Errorf("rewynd %s: exit %d, stderr %q, stdout differs from before:\n%s\nwant:\n%s",
						strings.Join(args, " "), r.exit, r.stderr, r.stdout, want)
				}
			}
			check(encodeJSON(t, whole), "stats", "--json")
			check(encodeJSON(t, last2), "stats", "--last", "2", "--json")
			check(captureStdout(t, func() { printStats(whole) }), "stats")
			check(captureStdout(t, func() { printStats(last2) }), "stats", "--last", "2")

			// --save writes the summary as it did; only its saved time is the run's own.
			if r := f.run(t, "stats", "--save", "before"); r.exit != 0 || string(r.stderr) != "saved snapshot \"before\"\n" {
				t.Fatalf("stats --save: exit %d, stderr %q", r.exit, r.stderr)
			}
			file, err := os.ReadFile(filepath.Join(f.home, "snapshots", "before.json"))
			if err != nil {
				t.Fatal(err)
			}
			var saved struct {
				SavedAt string `json:"saved_at"`
			}
			if err := json.Unmarshal(file, &saved); err != nil || saved.SavedAt == "" {
				t.Fatalf("snapshot saved_at %q: %v", saved.SavedAt, err)
			}
			want, err := json.MarshalIndent(stats.Snapshot{Stats: whole, SavedAt: saved.SavedAt}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(file, want) {
				t.Errorf("stats --save wrote:\n%s\nwant:\n%s", file, want)
			}

			t.Setenv("REWYND_HOME", f.home)
			base, err := baseline.Load("before")
			if err != nil {
				t.Fatal(err)
			}
			check(encodeJSON(t, stats.Compare(base.Stats, whole)), "stats", "--baseline", "before", "--json")
			check(captureStdout(t, func() { printStatsDiff("before", stats.Compare(base.Stats, whole)) }), "stats", "--baseline", "before")
			// A different --last is a different scope (dashboard REQ-037 criterion 4): the comparison
			// is printed as before, and the one warning line goes to stderr.
			r := f.run(t, "stats", "--baseline", "before", "--last", "2", "--json")
			wantWarn := "warning: baseline \"before\" covers all services over the whole buffer, but this run covers all services over the last 2 flows\n"
			if want := encodeJSON(t, stats.Compare(base.Stats, last2)); r.exit != 0 || !bytes.Equal(r.stdout, want) || string(r.stderr) != wantWarn {
				t.Errorf("stats --baseline before --last 2 --json: exit %d, stderr %q, stdout:\n%s\nwant stderr %q, stdout:\n%s", r.exit, r.stderr, r.stdout, wantWarn, want)
			}
		})
	}
}
