//go:build perf

package cli

// NFR-102 for the CLI (REWYND-036 AC-6): service-scoped ls and waits answer within 50 ms p95 at
// 1,000 buffered requests and 300 ms at 50,000. `stats --service` (REWYND-038) is never slower than
// the unscoped `stats` over the same buffer: its cost is its share of the buffer. No budget states
// what a whole-buffer summary may cost; it grows linearly (Technical Design §10.2), so its figures
// are recorded. Run before a release:
//
//	go test -tags perf -run TestPerfServiceScope -v ./internal/cli
//
// Each figure is the whole command run in this process, as `rewynd` runs it: opening the store,
// the scoped query, the full trace a wait or last-error reads, and the JSON written (to the null
// device). REWYND_PERF_OUT, when set, receives the figures as JSON.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// seedScopePerf writes n requests of D-14's average shape (20 spans: the server span, 10
// identical queries, 4 outbound calls and 5 internal spans; 5 logs). Entry services rotate over
// gateway, billing and orders; every sixth request is a gateway trace whose last five queries
// ran in billing; every 50th request answered 500, spread over all three services.
func seedScopePerf(t *testing.T, st *store.Store, n int) {
	t.Helper()
	norm := "SELECT * FROM posts WHERE user_id=?"
	start := time.Now()
	for first := 0; first < n; first += 500 {
		var b store.Batch
		for i := first; i < min(first+500, n); i++ {
			id := fmt.Sprintf("%032x", uint64(i)*0x9e3779b97f4a7c15) // spread over the key space
			entry := []string{"gateway", "billing", "orders"}[i%3]
			status := 200
			if i%50 == 0 {
				status = 500
			}
			startedAt := int64(1_000_000_000 + i*1000)
			b.Requests = append(b.Requests, model.Request{ID: id, TraceID: id, Service: entry, Kind: model.KindHTTP,
				Method: "GET", Path: fmt.Sprintf("/api/items/%d", i), Route: fmt.Sprintf("/api/items/%d", i%40),
				StatusCode: status, Error: status >= 500, StartedAt: startedAt, EndedAt: startedAt + 1000, DurationMs: 1})
			span := func(k int, typ model.SpanType, svc string, attrs map[string]any) {
				attrs["service.name"] = svc
				b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("%s-%02d", id, k), RequestID: id, TraceID: id,
					Type: typ, StartedAt: startedAt + int64(k), DurationMs: 1, Attributes: attrs})
			}
			span(0, model.SpanHTTPServer, entry, map[string]any{})
			for q := 1; q <= 10; q++ {
				svc := entry
				if i%6 == 0 && q > 5 {
					svc = "billing"
				}
				span(q, model.SpanDBQuery, svc, map[string]any{"db.statement": norm, "db.statement.norm": norm})
			}
			for o := 11; o <= 14; o++ {
				span(o, model.SpanHTTPClient, entry, map[string]any{"http.method": "GET", "http.url": "http://upstream/x", "http.status_code": 200})
			}
			for k := 15; k < 20; k++ {
				span(k, model.SpanInternal, entry, map[string]any{})
			}
			for l := 0; l < 5; l++ {
				b.Logs = append(b.Logs, model.Log{ID: fmt.Sprintf("l%d-%s", l, id), RequestID: id, TraceID: id, Level: "info", Message: "handled"})
			}
		}
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("seeded %d requests, %d spans and %d logs in %v", n, n*20, n*5, time.Since(start).Round(time.Millisecond))
}

type scopePerfResult struct {
	Command  string  `json:"command"`
	BudgetMs float64 `json:"budget_ms,omitempty"`
	Runs     int     `json:"runs"`
	P50Ms    float64 `json:"p50_ms"`
	P95Ms    float64 `json:"p95_ms"`
	MaxMs    float64 `json:"max_ms"`
}

func msOf(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// loadAverage is the 1, 5 and 15 minute load average where the system reports one.
func loadAverage() string {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "unknown"
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return "unknown"
	}
	return strings.Join(f[:3], " ")
}

// runCommand runs `rewynd <args>` in this process with stdout on the null device.
func runCommand(args []string) error {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	stdout := os.Stdout
	os.Stdout = null
	defer func() { os.Stdout = stdout }()
	root := newRoot("0.0.0-perf")
	root.SetArgs(args)
	return root.Execute()
}

// perfCase is one command and its p95 budget; a zero budget only records the figure.
type perfCase struct {
	budget time.Duration
	args   []string
}

// measureCommands runs every command 3 times to warm the page cache, then runs them all in turn,
// runs rounds over, so a burst of other work on a shared machine lands on every command alike
// instead of on whichever one it measures at the time. It reports each command's nearest-rank
// p50 and p95.
func measureCommands(t *testing.T, runs int, cases []perfCase) []scopePerfResult {
	t.Helper()
	exec := func(c perfCase) time.Duration {
		start := time.Now()
		if err := runCommand(c.args); err != nil {
			t.Fatalf("rewynd %s: %v", strings.Join(c.args, " "), err)
		}
		return time.Since(start)
	}
	for _, c := range cases {
		for i := 0; i < 3; i++ {
			exec(c)
		}
	}
	samples := make([][]time.Duration, len(cases))
	for round := 0; round < runs; round++ {
		for i, c := range cases {
			samples[i] = append(samples[i], exec(c))
		}
	}
	results := make([]scopePerfResult, len(cases))
	for i, c := range cases {
		s := samples[i]
		slices.Sort(s)
		rank := func(p float64) time.Duration { return s[int(p*float64(runs)+0.999999)-1] }
		r := scopePerfResult{Command: "rewynd " + strings.Join(c.args, " "), BudgetMs: msOf(c.budget), Runs: runs,
			P50Ms: msOf(rank(0.5)), P95Ms: msOf(rank(0.95)), MaxMs: msOf(s[runs-1])}
		verdict := "within budget"
		if c.budget == 0 {
			verdict = "no budget, recorded"
		} else if rank(0.95) > c.budget {
			verdict = "OVER BUDGET"
			t.Errorf("%s: p95 %.2f ms is over its %.0f ms budget", r.Command, r.P95Ms, r.BudgetMs)
		}
		t.Logf("%-66s p50 %7.2f ms  p95 %7.2f ms  max %7.2f ms  budget %4.0f ms  %s", r.Command, r.P50Ms, r.P95Ms, r.MaxMs, r.BudgetMs, verdict)
		results[i] = r
	}
	return results
}

func TestPerfServiceScope(t *testing.T) {
	out := map[string][]scopePerfResult{}
	for _, size := range []struct {
		requests, runs int
		budget         time.Duration
	}{
		{1_000, 100, 50 * time.Millisecond},
		{50_000, 40, 300 * time.Millisecond},
	} {
		t.Run(fmt.Sprint(size.requests), func(t *testing.T) {
			home := t.TempDir()
			db := filepath.Join(home, "rewynd.sqlite")
			t.Setenv("REWYND_HOME", home)
			t.Setenv("REWYND_DB", db)
			// The buffer holds what a core of this capacity keeps, and stats summarizes all of it.
			t.Setenv("REWYND_MAX_REQUESTS", fmt.Sprint(size.requests))
			st, err := store.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			seedScopePerf(t, st, size.requests)
			st.Close()

			// Other work on a shared machine moves these figures; the load is logged with them.
			t.Logf("load average before: %s", loadAverage())
			defer func() { t.Logf("load average after: %s", loadAverage()) }()
			b := size.budget
			// The waits find a request seeded before the rounds began, which by then is older than
			// the 30 s a wait looks back by default (REWYND-034), so they look back 10 minutes.
			results := measureCommands(t, size.runs, []perfCase{
				// Today's unscoped answers, for comparison.
				{0, []string{"ls", "--json"}},
				{0, []string{"ls", "--status", "2xx", "--json"}},
				{0, []string{"watch", "--status", "5xx", "--json", "--timeout", "5s", "--lookback", "10m"}},
				{0, []string{"watch", "--status", "2xx", "--json", "--timeout", "5s", "--lookback", "10m"}},
				{0, []string{"last-error", "--json"}},
				{0, []string{"stats", "--json"}},
				// The scoped reads and their budget.
				{b, []string{"ls", "--service", "billing", "--json"}},
				{b, []string{"ls", "--service", "gateway,billing", "--json"}},
				{b, []string{"ls", "--service", "nosuch", "--json"}},
				{b, []string{"ls", "--service", "billing", "--status", "5xx", "--json"}},
				{b, []string{"ls", "--service", "billing", "--status", "2xx", "--json"}},
				{b, []string{"watch", "--service", "billing", "--json", "--timeout", "5s", "--lookback", "10m"}},
				{b, []string{"watch", "--service", "billing", "--status", "5xx", "--json", "--timeout", "5s", "--lookback", "10m"}},
				{b, []string{"watch", "--service", "billing", "--status", "2xx", "--json", "--timeout", "5s", "--lookback", "10m"}},
				{b, []string{"last-error", "--service", "billing", "--json"}},
				// Load figures by entry service: a third of the buffer, and two thirds.
				{0, []string{"stats", "--service", "billing", "--json"}},
				{0, []string{"stats", "--service", "gateway,billing", "--json"}},
			})
			out[fmt.Sprint(size.requests)] = results
			p95 := map[string]float64{}
			for _, r := range results {
				p95[r.Command] = r.P95Ms
			}
			whole := p95["rewynd stats --json"]
			for _, scoped := range []string{"rewynd stats --service billing --json", "rewynd stats --service gateway,billing --json"} {
				if p95[scoped] > whole {
					t.Errorf("%s: p95 %.2f ms is over the unscoped summary's %.2f ms", scoped, p95[scoped], whole)
				}
			}
		})
	}
	if path := os.Getenv("REWYND_PERF_OUT"); path != "" {
		b, _ := json.MarshalIndent(out, "", "  ")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
