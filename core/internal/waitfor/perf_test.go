//go:build perf && unix

package waitfor

// NFR-101 (REWYND-034 AC-2): a request matching a running wait is found within 300 ms p95 of the
// core committing it, and returned within that plus the 500 ms it settles, at 1,000 and 50,000
// buffered requests; an idle wait's polling costs at most 2 % of one CPU. Run before a release:
//
//	go test -tags perf -run TestPerfWait -v ./internal/waitfor
//
// Each size measures this package's wait beside the wait of e5bf64d (baseWait), one sample of
// each per round, so load from other work on a shared machine lands on both alike.
// REWYND_PERF_OUT, when set, receives the figures as JSON.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// perfRequest is request n in D-14's average shape: the server span, 10 identical queries, 4
// outbound calls and 5 internal spans, and 5 logs, all in one export.
func perfRequest(n int, path string, status int, startedAt int64) store.Batch {
	id := fmt.Sprintf("%032x", uint64(n)*0x9e3779b97f4a7c15) // spread over the key space
	var b store.Batch
	b.Requests = []model.Request{{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP, Method: "GET", Path: path,
		Route: path, StatusCode: status, Error: status >= 500, StartedAt: startedAt, EndedAt: startedAt + 1_000_000, DurationMs: 1}}
	span := func(k int, typ model.SpanType, attrs map[string]any) {
		attrs["service.name"] = "api"
		b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("%s-%02d", id, k), RequestID: id, TraceID: id,
			Type: typ, StartedAt: startedAt + int64(k), DurationMs: 1, Attributes: attrs})
	}
	span(0, model.SpanHTTPServer, map[string]any{})
	norm := "SELECT * FROM posts WHERE user_id=?"
	for q := 1; q <= 10; q++ {
		span(q, model.SpanDBQuery, map[string]any{"db.statement": norm, "db.statement.norm": norm})
	}
	for o := 11; o <= 14; o++ {
		span(o, model.SpanHTTPClient, map[string]any{"http.method": "GET", "http.url": "http://upstream/x", "http.status_code": 200})
	}
	for k := 15; k < 20; k++ {
		span(k, model.SpanInternal, map[string]any{})
	}
	for l := 0; l < 5; l++ {
		b.Logs = append(b.Logs, model.Log{ID: fmt.Sprintf("l%d-%s", l, id), RequestID: id, TraceID: id, Level: "info", Message: "handled"})
	}
	return b
}

// seedPerf records n requests, 500 per export; every 50th answered 500.
func seedPerf(t *testing.T, st *store.Store, n int) {
	t.Helper()
	start := time.Now()
	for first := 0; first < n; first += 500 {
		var b store.Batch
		for i := first; i < min(first+500, n); i++ {
			status := 200
			if i%50 == 0 {
				status = 500
			}
			r := perfRequest(i, fmt.Sprintf("/api/items/%d", i), status, int64(1_000_000_000+i*1000))
			b.Requests, b.Spans, b.Logs = append(b.Requests, r.Requests...), append(b.Spans, r.Spans...), append(b.Logs, r.Logs...)
		}
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("seeded %d requests, %d spans and %d logs in %v", n, n*20, n*5, time.Since(start).Round(time.Millisecond))
}

// baseWait is the wait `rewynd watch` and wait_for_request ran at e5bf64d (cli.go:317-338): every
// 150 ms, the newest of the first 50 matches, however old, returned in full at once. It also
// returns when it found the match.
func baseWait(st *store.Store, opts store.ListOptions, timeout time.Duration) (*model.Request, time.Time, error) {
	opts.Limit = 50
	deadline := time.Now().Add(timeout)
	for {
		reqs, err := st.ListRequests(opts)
		if err != nil {
			return nil, time.Time{}, err
		}
		if len(reqs) > 0 {
			found := time.Now()
			full, err := st.GetRequest(reqs[0].ID)
			return full, found, err
		}
		if !time.Now().Before(deadline) {
			return nil, time.Time{}, fmt.Errorf("timed out after %s with no matching request", timeout)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

type sample struct{ found, returned time.Duration }

// headWait runs this package's wait from 0 s before it starts, the strictest baseline.
func headWait(st *store.Store, filter store.ListOptions, timeout time.Duration) (*model.Request, time.Time, error) {
	var found time.Time
	testHookFound = func() { found = time.Now() }
	defer func() { testHookFound = nil }()
	zero := time.Duration(0)
	r, _, err := Wait(context.Background(), st, Options{Filter: filter, Lookback: &zero, Timeout: timeout})
	return r, found, err
}

type waitFunc func(*store.Store, store.ListOptions, time.Duration) (*model.Request, time.Time, error)

// arrival starts wait, records a matching request after delay, and returns when, after the
// commit, the wait found it and returned it.
func arrival(t *testing.T, st *store.Store, wait waitFunc, n int, delay time.Duration) sample {
	t.Helper()
	path := fmt.Sprintf("/api/wait/%04d/", n)
	type result struct {
		req      *model.Request
		found    time.Time
		returned time.Time
		err      error
	}
	done := make(chan result, 1)
	go func() {
		r, found, err := wait(st, store.ListOptions{StatusClass: "5xx", PathLike: path}, 10*time.Second)
		done <- result{r, found, time.Now(), err}
	}()
	time.Sleep(delay) // the wait is polling; the delay varies where the commit falls between its reads
	if err := st.WriteBatch(perfRequest(1_000_000+n, path, 500, time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	committed := time.Now()
	r := <-done
	if r.err != nil || r.req == nil || r.req.Path != path {
		t.Fatalf("wait for %s: %v, %v", path, r.req, r.err)
	}
	return sample{found: max(r.found.Sub(committed), 0), returned: r.returned.Sub(committed)}
}

// cpuTime is the user and system CPU this process has used.
func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// idleCPU is the CPU a wait for a path nothing has uses over d. A path filter is the worst case:
// no index serves a substring, so each full read of the buffer reads every row.
func idleCPU(t *testing.T, st *store.Store, wait waitFunc, d time.Duration) time.Duration {
	t.Helper()
	before := cpuTime(t)
	if r, _, err := wait(st, store.ListOptions{PathLike: "/no-such-path"}, d); r != nil || err == nil {
		t.Fatalf("idle wait returned %v, %v", r, err)
	}
	return cpuTime(t) - before
}

// idle is what an idle wait costs: the share of one CPU it uses while it polls, from the
// difference between a 5 s and a 15 s wait, and the CPU of what every wait does once (its first
// read of the candidates and, on a timeout, the read that names what it missed).
func idle(t *testing.T, st *store.Store, wait waitFunc) (pollingPct float64, once time.Duration) {
	t.Helper()
	short := idleCPU(t, st, wait, 5*time.Second)
	long := idleCPU(t, st, wait, 15*time.Second)
	perSecond := float64(long-short) / 10
	return perSecond / float64(time.Second) * 100, max(short-time.Duration(5*perSecond), 0)
}

type figure struct {
	Metric string  `json:"metric"`
	Unit   string  `json:"unit"`
	Budget float64 `json:"budget"`
	Before float64 `json:"before"` // e5bf64d's wait
	After  float64 `json:"after"`  // this package's wait
	Runs   int     `json:"runs,omitempty"`
	P50    float64 `json:"after_p50,omitempty"`
	Max    float64 `json:"after_max,omitempty"`
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// rank is the nearest-rank percentile p of sorted s.
func rank(s []time.Duration, p float64) time.Duration { return s[int(p*float64(len(s))+0.999999)-1] }

func loadAverage() string {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "unknown"
	}
	return strings.Join(strings.Fields(string(b))[:3], " ")
}

func TestPerfWait(t *testing.T) {
	const runs = 100
	out := map[string][]figure{}
	for _, size := range []int{1_000, 50_000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "rewynd.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			seedPerf(t, st, size)
			// A watch process never holds the garbage of seeding a buffer; drop it, so the
			// collector does not charge its work to the waits measured here.
			runtime.GC()
			debug.FreeOSMemory()
			t.Logf("load average before: %s", loadAverage())
			defer func() { t.Logf("load average after: %s", loadAverage()) }()

			var base, head []sample
			for i := 0; i < runs; i++ {
				delay := 200*time.Millisecond + time.Duration(i*37%300)*time.Millisecond
				base = append(base, arrival(t, st, baseWait, 2*i, delay))
				head = append(head, arrival(t, st, headWait, 2*i+1, delay))
			}
			pick := func(s []sample, f func(sample) time.Duration) []time.Duration {
				d := make([]time.Duration, len(s))
				for i := range s {
					d[i] = f(s[i])
				}
				slices.Sort(d)
				return d
			}
			found := func(s sample) time.Duration { return s.found }
			returned := func(s sample) time.Duration { return s.returned }
			bf, hf, br, hr := pick(base, found), pick(head, found), pick(base, returned), pick(head, returned)

			basePolling, baseOnce := idle(t, st, baseWait)
			headPolling, headOnce := idle(t, st, headWait)
			t.Logf("CPU every idle wait spends once: before %.1f ms, after %.1f ms", ms(baseOnce), ms(headOnce))

			figs := []figure{
				{Metric: fmt.Sprintf("commit to found, p95, %d requests", size), Unit: "ms", Budget: 300,
					Before: ms(rank(bf, 0.95)), After: ms(rank(hf, 0.95)), Runs: runs, P50: ms(rank(hf, 0.5)), Max: ms(hf[runs-1])},
				{Metric: fmt.Sprintf("commit to return, p95, %d requests", size), Unit: "ms", Budget: 300 + 500,
					Before: ms(rank(br, 0.95)), After: ms(rank(hr, 0.95)), Runs: runs, P50: ms(rank(hr, 0.5)), Max: ms(hr[runs-1])},
				{Metric: fmt.Sprintf("idle polling CPU, %d requests", size), Unit: "% of one CPU", Budget: 2,
					Before: basePolling, After: headPolling},
			}
			for _, f := range figs {
				verdict := "within budget"
				if f.After > f.Budget {
					verdict = "OVER BUDGET"
					t.Errorf("%s: %.2f %s is over its %.0f budget", f.Metric, f.After, f.Unit, f.Budget)
				}
				t.Logf("%-44s before %8.2f  after %8.2f %s (p50 %.2f, max %.2f)  budget %.0f  %s",
					f.Metric, f.Before, f.After, f.Unit, f.P50, f.Max, f.Budget, verdict)
			}
			out[fmt.Sprint(size)] = append(figs, figure{Metric: fmt.Sprintf("CPU every idle wait spends once, %d requests", size),
				Unit: "ms", Before: ms(baseOnce), After: ms(headOnce)})
		})
	}
	if path := os.Getenv("REWYND_PERF_OUT"); path != "" {
		b, _ := json.MarshalIndent(out, "", "  ")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
