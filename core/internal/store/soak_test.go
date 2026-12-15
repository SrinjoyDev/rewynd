//go:build perf

package store

// The pre-release checks of retention (REWYND-040), run with the other performance checks:
//
//	go test -tags perf -run 'TestPerfPrune|TestSoak' -v ./internal/store
//
// REWYND_PRUNE_PERF_OUT and REWYND_SOAK_OUT, when set, receive each check's figures as JSON.

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// idGen hands out hex ids of real lengths (32 for traces and log ids, 16 for spans), so rows are
// as large as recorded ones.
type idGen struct{ n uint64 }

func (g *idGen) trace() string { g.n++; return fmt.Sprintf("%032x", g.n) }
func (g *idGen) span() string  { g.n++; return fmt.Sprintf("%016x", g.n) }
func (g *idGen) log() string   { g.n++; return fmt.Sprintf("log_%032x", g.n) }

// addRequest appends a request in D-14's average shape, as seedPerf writes it: a server span, 10
// identical queries, 4 outbound calls, 5 internal spans and 5 logs.
func addRequest(b *Batch, g *idGen, start int64) {
	id := g.trace()
	norm := "SELECT * FROM posts WHERE user_id=?"
	b.Requests = append(b.Requests, model.Request{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP, Method: "GET",
		Path: "/api/items/7", Route: "/api/items/:id", StatusCode: 200, StartedAt: start, EndedAt: start + 1_000_000, DurationMs: 1})
	for n := 0; n < 20; n++ {
		typ, attrs := model.SpanInternal, map[string]any{"service.name": "api"}
		switch {
		case n == 0:
			typ = model.SpanHTTPServer
		case n <= 10:
			typ, attrs["db.statement"], attrs["db.statement.norm"] = model.SpanDBQuery, norm, norm
		case n <= 14:
			typ, attrs["http.method"], attrs["http.url"], attrs["http.status_code"] = model.SpanHTTPClient, "GET", "http://upstream/x", 200
		}
		b.Spans = append(b.Spans, model.Span{SpanID: g.span(), RequestID: id, TraceID: id, Type: typ,
			StartedAt: start + int64(n), EndedAt: start + int64(n) + 1000, DurationMs: 1, Attributes: attrs})
	}
	for l := 0; l < 5; l++ {
		b.Logs = append(b.Logs, model.Log{ID: g.log(), RequestID: id, TraceID: id, At: start + int64(l), Level: "info",
			Message: "handled", Source: "pino", Attributes: map[string]any{"service.name": "api"}})
	}
}

// addOrphan appends a trace with no request row: a timer job's query spans and one log.
func addOrphan(b *Batch, g *idGen, at int64, spans int) {
	id := g.trace()
	for n := 0; n < spans; n++ {
		b.Spans = append(b.Spans, model.Span{SpanID: g.span(), RequestID: id, TraceID: id, Type: model.SpanDBQuery,
			StartedAt: at + int64(n), EndedAt: at + int64(n) + 1000, DurationMs: 1, Attributes: map[string]any{
				"service.name": "worker", "db.statement": "UPDATE jobs SET seen = now()", "db.statement.norm": "UPDATE jobs SET seen = now()"}})
	}
	b.Logs = append(b.Logs, model.Log{ID: g.log(), RequestID: id, TraceID: id, At: at, Level: "info", Message: "job ran",
		Source: "pino", Attributes: map[string]any{"service.name": "worker"}})
}

// addNoRequestLog appends a log emitted outside any span.
func addNoRequestLog(b *Batch, g *idGen, at int64) {
	b.Logs = append(b.Logs, model.Log{ID: g.log(), At: at, Level: "info", Message: "heartbeat ok",
		Source: "pino", Attributes: map[string]any{"service.name": "api"}})
}

// nearest-rank percentile of sorted samples
func rank(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(p*float64(len(sorted))+0.999999)-1]
}

func writeJSON(t *testing.T, env string, v any) {
	t.Helper()
	if out := os.Getenv(env); out != "" {
		b, _ := json.MarshalIndent(v, "", "  ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPerfPruneLockHold is AC-5 (NFR-104): at the 50,000-request ceiling, with 1,000 requests to
// evict and 100,000 rows that belong to no request to delete (10,000 orphan traces of 5 spans and
// a log, and 40,000 logs with no trace id, all older than the buffer and the grace), each prune
// transaction holds the store's write lock for at most 250 ms, and ingest at 50 requests a
// second keeps going during the prune; its p95 is recorded beside its p95 without a prune.
func TestPerfPruneLockHold(t *testing.T) {
	const capacity, evict, budget = perfRequests, 1000, 250 * time.Millisecond
	st := newTestStore(t)
	seedPerf(t, st) // 50,000 of D-14's requests (perftest), from 2026-10-27, so the 1,000 below are the oldest
	g := &idGen{n: 1 << 40}
	for first := 0; first < evict; first += 500 {
		var b Batch
		for i := first; i < first+500; i++ {
			addRequest(&b, g, int64(1_000_000_000+(perfRequests+i)*1000))
		}
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
	for first := 0; first < 10_000; first += 1000 { // all before the oldest request
		var b Batch
		for i := first; i < first+1000; i++ {
			addOrphan(&b, g, int64(i)*1000, 5)
			for l := 0; l < 4; l++ {
				addNoRequestLog(&b, g, int64(i)*1000+int64(l))
			}
		}
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
	noRequestRows := func() int {
		return countWhere(t, st, "logs", "request_id = ''") + countWhere(t, st, "logs", "request_id <> '' AND request_id NOT IN (SELECT id FROM requests)") +
			countWhere(t, st, "spans", "request_id NOT IN (SELECT id FROM requests)")
	}
	if n := noRequestRows(); n != 100_000 {
		t.Fatalf("seeded %d rows that belong to no request, want 100,000", n)
	}

	// ingest writes one request every 20 ms until stop, recording each WriteBatch's latency.
	ingest := func(stop <-chan struct{}) []time.Duration {
		var lat []time.Duration
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for at := int64(2_000_000_000); ; at += 1000 {
			select {
			case <-stop:
				slices.Sort(lat)
				return lat
			case <-tick.C:
			}
			var b Batch
			addRequest(&b, g, at)
			start := time.Now()
			if err := st.WriteBatch(b); err != nil {
				t.Error(err)
			}
			lat = append(lat, time.Since(start))
		}
	}
	var mu sync.Mutex
	var holds []time.Duration
	afterPruneBatch = func(held time.Duration) { mu.Lock(); holds = append(holds, held); mu.Unlock() }
	defer func() { afterPruneBatch = nil }()

	stop := make(chan struct{})
	got := make(chan []time.Duration)
	go func() { got <- ingest(stop) }()
	start := time.Now()
	err := st.Prune(capacity)
	tick := time.Since(start)
	close(stop)
	pruneIngest := <-got
	if err != nil {
		t.Fatal(err)
	}
	if n := noRequestRows(); n != 0 {
		t.Fatalf("%d rows that belong to no request survived the prune, want 0", n)
	}
	if n := countWhere(t, st, "requests", fmt.Sprintf("started_at < %d", 1_000_000_000+evict*1000)); n != 0 {
		t.Fatalf("%d of the %d oldest requests survived the prune", n, evict)
	}
	mu.Lock()
	tickHolds := slices.Sorted(slices.Values(holds))
	holds = nil
	mu.Unlock()

	// The next tick evicts the requests ingested during this one; the one after has nothing to do.
	if err := st.Prune(capacity); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	holds = nil
	mu.Unlock()
	idleStart := time.Now()
	if err := st.Prune(capacity); err != nil {
		t.Fatal(err)
	}
	idleTick := time.Since(idleStart)
	idleHolds := slices.Sorted(slices.Values(holds))

	quiet := make(chan struct{})
	time.AfterFunc(3*time.Second, func() { close(quiet) })
	idleIngest := ingest(quiet)

	maxHold := tickHolds[len(tickHolds)-1]
	report := map[string]any{
		"requests": capacity, "evicted": evict, "no_request_rows_deleted": 100_000,
		"prune_wall_ms": ms(tick), "transactions": len(tickHolds),
		"hold_p50_ms": ms(rank(tickHolds, 0.5)), "hold_p95_ms": ms(rank(tickHolds, 0.95)), "hold_max_ms": ms(maxHold), "hold_budget_ms": ms(budget),
		"ingest_during_prune":  map[string]any{"writes": len(pruneIngest), "p50_ms": ms(rank(pruneIngest, 0.5)), "p95_ms": ms(rank(pruneIngest, 0.95)), "max_ms": ms(rank(pruneIngest, 1))},
		"ingest_without_prune": map[string]any{"writes": len(idleIngest), "p50_ms": ms(rank(idleIngest, 0.5)), "p95_ms": ms(rank(idleIngest, 0.95)), "max_ms": ms(rank(idleIngest, 1))},
		"idle_prune_wall_ms":   ms(idleTick), "idle_prune_hold_max_ms": ms(rank(idleHolds, 1)),
	}
	t.Logf("prune at %d requests: evicted %d and deleted 100,000 rows with no request in %.0f ms over %d transactions", capacity, evict, ms(tick), len(tickHolds))
	t.Logf("write-lock hold per transaction: p50 %.2f ms, p95 %.2f ms, max %.2f ms (budget %.0f ms)", ms(rank(tickHolds, 0.5)), ms(rank(tickHolds, 0.95)), ms(maxHold), ms(budget))
	t.Logf("ingest at 50 requests/s: during the prune p50 %.2f ms, p95 %.2f ms, max %.2f ms over %d writes; without a prune p50 %.2f ms, p95 %.2f ms over %d writes",
		ms(rank(pruneIngest, 0.5)), ms(rank(pruneIngest, 0.95)), ms(rank(pruneIngest, 1)), len(pruneIngest), ms(rank(idleIngest, 0.5)), ms(rank(idleIngest, 0.95)), len(idleIngest))
	t.Logf("an idle prune (nothing to delete) took %.0f ms, holding the lock at most %.2f ms", ms(idleTick), ms(rank(idleHolds, 1)))
	writeJSON(t, "REWYND_PRUNE_PERF_OUT", report)
	if maxHold > budget {
		t.Errorf("a prune transaction held the write lock %.2f ms, over the %.0f ms budget", ms(maxHold), ms(budget))
	}
}

// soakMinute is one minute of the soak: the row counts at their peak, just before the prune at
// the end of the minute, and the database's size on disk.
type soakMinute struct {
	Minute         int     `json:"minute"`
	Requests       int     `json:"requests"`
	NoRequestLogs  int     `json:"no_request_logs_peak"`
	OrphanSpans    int     `json:"orphan_spans_peak"`
	OrphanLogs     int     `json:"orphan_logs_peak"`
	DBBytes        int64   `json:"db_bytes"`
	WALBytes       int64   `json:"wal_bytes"`
	PruneMaxHoldMs float64 `json:"prune_hold_max_ms"`
}

// TestSoakRetention is AC-6 (NFR-103): with the default buffer, an app that logs 100 times a
// second outside any request, serves 10 requests a second (D-14's shape) and runs 20 timer jobs a
// second (5 query spans and a log each, no root) for 60 minutes keeps logs with no request and
// orphan spans at or under 10,000 plus one prune interval's arrivals (11,500) each, and its
// database at 60 minutes at most 1.2 times its size at 10 minutes. Time is the store's injected
// clock, advanced a second per batch with a prune every 15 seconds as the daemon does: what the
// bounds depend on (rows per interval, the prune cadence, SQLite reusing freed pages) is the same
// as on a wall clock, and the hour runs in a few minutes.
func TestSoakRetention(t *testing.T) {
	const minutes, ceiling = 60, 11_500
	capacity := config.DefaultMaxRequests
	st := newTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	fixClock(st, &now)
	path := st.path(t)
	size := func(p string) int64 {
		fi, err := os.Stat(p)
		if err != nil {
			return 0
		}
		return fi.Size()
	}
	var mu sync.Mutex
	var maxHold time.Duration
	afterPruneBatch = func(held time.Duration) { mu.Lock(); maxHold = max(maxHold, held); mu.Unlock() }
	defer func() { afterPruneBatch = nil }()

	g := &idGen{}
	var report []soakMinute
	var peak soakMinute
	started := time.Now()
	for second := 1; second <= minutes*60; second++ {
		at := now.UnixNano()
		var traces, logs Batch
		for r := 0; r < 10; r++ {
			addRequest(&traces, g, at+int64(r)*int64(100*time.Millisecond))
		}
		for j := 0; j < 20; j++ {
			addOrphan(&traces, g, at+int64(j)*int64(50*time.Millisecond), 5)
		}
		for l := 0; l < 100; l++ {
			addNoRequestLog(&logs, g, at+int64(l)*int64(10*time.Millisecond))
		}
		logs.Logs = append(logs.Logs, traces.Logs...)
		traces.Logs = nil
		if err := st.WriteBatch(traces); err != nil {
			t.Fatal(err)
		}
		if err := st.WriteBatch(logs); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
		if second%15 != 0 {
			continue
		}
		// Just before the prune the rows are at their peak: the bound plus one interval.
		peak.NoRequestLogs = max(peak.NoRequestLogs, countWhere(t, st, "logs", "request_id = ''"))
		peak.OrphanSpans = max(peak.OrphanSpans, countWhere(t, st, "spans", "request_id NOT IN (SELECT id FROM requests)"))
		peak.OrphanLogs = max(peak.OrphanLogs, countWhere(t, st, "logs", "request_id <> '' AND request_id NOT IN (SELECT id FROM requests)"))
		if err := st.Prune(capacity); err != nil {
			t.Fatal(err)
		}
		if second%60 != 0 {
			continue
		}
		mu.Lock()
		peak.PruneMaxHoldMs = ms(maxHold)
		maxHold = 0
		mu.Unlock()
		peak.Minute = second / 60
		peak.Requests, _ = st.Count()
		peak.DBBytes, peak.WALBytes = size(path), size(path+"-wal")
		report = append(report, peak)
		t.Logf("minute %2d: %4d requests, peaks %5d logs with no request, %5d orphan spans, %4d orphan logs; db %7.2f MB + wal %5.2f MB; prune hold max %6.2f ms",
			peak.Minute, peak.Requests, peak.NoRequestLogs, peak.OrphanSpans, peak.OrphanLogs, float64(peak.DBBytes)/1e6, float64(peak.WALBytes)/1e6, peak.PruneMaxHoldMs)
		if peak.NoRequestLogs > ceiling || peak.OrphanSpans > ceiling {
			t.Errorf("minute %d: %d logs with no request and %d orphan spans at the peak, want each at most %d", peak.Minute, peak.NoRequestLogs, peak.OrphanSpans, ceiling)
		}
		peak = soakMinute{}
	}
	at10, at60 := report[9], report[minutes-1]
	ratio := float64(at60.DBBytes+at60.WALBytes) / float64(at10.DBBytes+at10.WALBytes)
	t.Logf("60 simulated minutes in %v; database with its WAL: %.2f MB at 10 minutes, %.2f MB at 60 minutes (%.3f×, at most 1.2×)",
		time.Since(started).Round(time.Second), float64(at10.DBBytes+at10.WALBytes)/1e6, float64(at60.DBBytes+at60.WALBytes)/1e6, ratio)
	writeJSON(t, "REWYND_SOAK_OUT", map[string]any{"max_requests": capacity, "per_second": map[string]int{
		"requests": 10, "no_request_logs": 100, "orphan_traces": 20, "orphan_spans": 100}, "ceiling": ceiling,
		"size_ratio_60_to_10": ratio, "minutes": report})
	if ratio > 1.2 {
		t.Errorf("the database grew %.3f× from minute 10 to minute 60, want at most 1.2×", ratio)
	}
}
