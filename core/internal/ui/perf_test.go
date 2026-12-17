//go:build perf

package ui

// The dashboard server's performance check (NFR-010, Technical Design §10.1 and §11), run nightly
// by .github/workflows/perf.yml and before each release (RELEASING.md, "Performance"):
//
//	go test -tags perf -p 1 -count=1 -run TestPerf -v ./internal/ui ./internal/store
//
// At each of NFR-010's buffers, 1,000 and 50,000 of D-14's requests (perftest), TestPerf seeds one
// store and measures on it the API's figures (api/..., below), the load view's (stats/...,
// api_stats_perf_test.go) and the store reads they rest on (store/..., below). An API figure is the
// handler's whole time for one request, through the dashboard's middleware, from the request to the
// last byte of the encoded answer. The store's reads are measured here, on the same seeded store,
// and not in package store: seeding 50,000 requests takes about 100 s, and `go test` kills a test
// binary 11 minutes after it starts, waiting for the machine lock included. perftest's guard
// judges every p95 against its §10.1 budget and against the committed baseline,
// testdata/perf-baseline.json (perfbase_test.go). REWYND_PERF_OUT names a directory that receives
// each run's JSON; REWYND_PERF_UPDATE=1 with REWYND_PERF_MACHINE rewrites the baseline.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// This binary measures alone on the machine (perftest.HoldMachine).
func init() { perftest.HoldMachine() }

var perfGuard = perftest.FromEnv(perfBaseline)

const (
	perfPoll  = 25 // the requests one 500 ms head poll sees at 50 requests per second
	perfBigID = "f00d0000000000000000000000000001"
	perfMidID = "f00d0000000000000000000000000002"
)

// TestPerf is the check at both buffer sizes.
func TestPerf(t *testing.T) {
	for _, size := range perftest.Sizes {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			f := newFixture(t)
			t.Setenv("REWYND_HOME", f.opts.DataDir)
			started := time.Now()
			beforePoll := seedPerfAPI(t, f.st, size)
			n, err := f.st.Count()
			if err != nil {
				t.Fatal(err)
			}
			f.opts.Capacity = n
			seeded := map[string]any{"requests": n, "d14_requests": size + perfPoll, "seed_s": time.Since(started).Seconds()}
			t.Logf("seeded %d of D-14's requests, a 5,000-span and a 500-span trace and %d more requests in %v", size, perfPoll, time.Since(started).Round(time.Millisecond))
			t.Run("api", func(t *testing.T) { perfAPI(t, f, size, beforePoll, seeded) })
			t.Run("stats", func(t *testing.T) { perfStats(t, f, size, seeded) })
			t.Run("store", func(t *testing.T) { perfStoreReads(t, f.st, size, seeded) })
		})
	}
}

// seedPerfAPI writes size of D-14's requests, then a 5,000-span trace (REQ-021 criterion 7's
// largest) and a 500-span one, then one poll's worth of new requests, and returns the ingest_seq
// before the poll.
func seedPerfAPI(t *testing.T, st *store.Store, size int) (beforePoll int64) {
	t.Helper()
	write := func(b perftest.Batch) error {
		return st.WriteBatch(store.Batch{Requests: b.Requests, Spans: b.Spans, Logs: b.Logs})
	}
	if err := perftest.Seed(size, write); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(bigTrace(perfBigID, "big", 5000, perftest.Start(size))); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(bigTrace(perfMidID, "mid", 500, perftest.Start(size)+perftest.Spacing/2)); err != nil {
		t.Fatal(err)
	}
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	if err := write(perftest.Model(size+1, size+1+perfPoll)); err != nil {
		t.Fatal(err)
	}
	return h.IngestSeq
}

// bigTrace is one request of n spans: its server span, queries in N+1 runs with their parameters
// (half the spans), outbound calls (a fifth) and nested internal spans, n/25 logs and 5 exceptions.
func bigTrace(id, prefix string, n int, start int64) store.Batch {
	var b store.Batch
	b.Requests = []model.Request{{ID: id, TraceID: id, Service: "gateway", Kind: model.KindHTTP, Method: "POST",
		Path: "/api/import", Route: "/api/import", StatusCode: 500, Error: true, StartedAt: start, EndedAt: start + 4_000_000_000, DurationMs: 4000}}
	spanID := func(k int) string { return fmt.Sprintf("%s-%05d", prefix, k) }
	for k := 0; k < n; k++ {
		sp := model.Span{SpanID: spanID(k), RequestID: id, TraceID: id, Name: fmt.Sprintf("step %d", k),
			StartedAt: start + int64(k)*700_000, EndedAt: start + int64(k)*700_000 + 500_000, DurationMs: 0.5, Status: "ok",
			Attributes: map[string]any{"service.name": []string{"gateway", "billing"}[k%2]}}
		switch {
		case k == 0:
			sp.Type, sp.ParentSpanID = model.SpanHTTPServer, ""
		case k < n/2:
			sp.Type, sp.ParentSpanID = model.SpanDBQuery, spanID(0)
			table := []string{"orders", "items", "users", "prices"}[(k/25)%4]
			sp.Attributes["db.system"] = "postgresql"
			sp.Attributes["db.statement"] = "SELECT * FROM " + table + " WHERE id = $1"
			sp.Attributes["db.statement.norm"] = "SELECT * FROM " + table + " WHERE id = ?"
			sp.Attributes["rewynd.db.params"] = []any{map[string]any{"key": "0", "value": fmt.Sprint(k)}}
		case k < n*7/10:
			sp.Type, sp.ParentSpanID = model.SpanHTTPClient, spanID(0)
			sp.Attributes["http.method"] = "GET"
			sp.Attributes["http.url"] = fmt.Sprintf("http://catalog.internal/items/%d", k)
			sp.Attributes["http.status_code"] = 200
		default:
			sp.Type, sp.ParentSpanID = model.SpanInternal, spanID(k-n/5)
		}
		b.Spans = append(b.Spans, sp)
	}
	for l := 0; l < n/25; l++ {
		b.Logs = append(b.Logs, model.Log{ID: fmt.Sprintf("%s-log-%03d", prefix, l), RequestID: id, TraceID: id,
			At: start + int64(l)*20_000_000, Level: "info", Message: fmt.Sprintf("imported batch %d of %d", l, n/25), Source: "pino"})
	}
	for e := 0; e < 5; e++ {
		b.Exceptions = append(b.Exceptions, model.Exception{ID: fmt.Sprintf("%s-exc-%d", prefix, e), RequestID: id,
			Type: "ImportError", Message: fmt.Sprintf("row %d rejected", e), Stack: "ImportError: rejected\n    at importRow (import.js:40:9)", At: start + int64(e)*1_000_000})
	}
	return b
}

// getAPI is a metric's sample: one GET of target through h, which must answer want.
func getAPI(h http.Handler, target string, header http.Header, want int) func() (time.Duration, error) {
	return perftest.Timed(func() error {
		req := httptest.NewRequest("GET", target, nil)
		req.Host = testUIAddr
		for k, v := range header {
			req.Header[k] = v
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			return fmt.Errorf("GET %s answered %d, want %d: %.300s", target, rec.Code, want, rec.Body)
		}
		return nil
	})
}

// perfAPI measures the request API at size: §10.1's server shares, at 1,000 / 50,000 requests,
// head 2 ms, meta and head 5 ms, a delta 20 ms, the first 200-row page 30 ms, a filter, a search
// or a previous_of 50 / 400 ms (a selective one scans the whole buffer), a detail of up to 500 spans
// 30 ms and one of 5,000 spans 250 ms. The other figures are guarded by the baseline only.
//
// The first page's share at 1,000 requests was 15 ms in §10.1 and is 30 ms, as at 50,000 (Theo,
// REWYND-031 call, 29 Oct): the keyset first page costs the same at both sizes, its 200 rows'
// enrichment, and the 15 ms came from §2.2's Xeon and 10-span requests without logs. It measured
// p95 16-19 ms at 1,000 on the builder's i7-10610U. The page holds the 5,000-span and 500-span
// traces, the worst case, as REWYND-013 measured it. NFR-010's own budget for opening the
// dashboard (LCP ≤ 1.5 s) is unchanged and measured in the browser (lcp-perf.spec.ts).
func perfAPI(t *testing.T, f *fixture, size int, beforePoll int64, info map[string]any) {
	h := New(f.opts)
	page := decodeJSON[requestPage](t, send(h, "GET", "/api/v1/requests", nil, ""), http.StatusOK)
	delta := fmt.Sprintf("/api/v1/requests?changed_since=%d", beforePoll)
	if d := decodeJSON[requestPage](t, send(h, "GET", delta, nil, ""), http.StatusOK); len(d.Items) != perfPoll {
		t.Fatalf("the delta holds %d rows, want the %d of the last poll", len(d.Items), perfPoll)
	}
	detail := "/api/v1/requests/" + perfBigID
	etag := send(h, "GET", detail, nil, "").Header().Get("ETag")
	search := perftest.Model(size/2, size/2+1).Requests[0].Path
	// D-14's 40 endpoints in 3 services repeat every 120 requests, so the newest request's previous
	// run is 120 back; the 5,000-span trace is its endpoint's first, so its lookup reads the whole
	// buffer (REWYND-003, threat T4).
	previous := "/api/v1/requests?limit=1&previous_of=" + page.Items[0].Request.ID
	if p := decodeJSON[requestPage](t, send(h, "GET", previous, nil, ""), http.StatusOK); len(p.Items) != 1 ||
		p.Items[0].Request.ID != perftest.TraceID(size+perfPoll-120) {
		t.Fatalf("previous_of the newest request lists %v, want request %d", pageIDs(p), size+perfPoll-120)
	}
	previousNone := "/api/v1/requests?limit=1&previous_of=" + perfBigID
	if p := decodeJSON[requestPage](t, send(h, "GET", previousNone, nil, ""), http.StatusOK); len(p.Items) != 0 {
		t.Fatalf("previous_of the 5,000-span trace lists %v, want none", pageIDs(p))
	}
	firstPage, filter := 30*time.Millisecond, 50*time.Millisecond
	if size > 1000 {
		filter = 400 * time.Millisecond
	}
	metric := func(key string, budget time.Duration, samples int, run func() (time.Duration, error)) perftest.Metric {
		return perftest.Metric{Key: "api/" + key, Budget: budget, Samples: samples, Run: run}
	}
	get := func(target string) func() (time.Duration, error) { return getAPI(h, target, nil, 200) }
	metaHead := func() (time.Duration, error) {
		a, err := get("/api/v1/meta")()
		if err != nil {
			return 0, err
		}
		b, err := get("/api/v1/head")()
		return a + b, err
	}
	perfGuard.Measure(t, perftest.Run{Test: "api", Size: size, Info: info, Metrics: []perftest.Metric{
		metric("head", 2*time.Millisecond, 200, get("/api/v1/head")),
		metric("meta and head (opening the dashboard)", 5*time.Millisecond, 200, metaHead),
		metric("delta of one poll (25 rows)", 20*time.Millisecond, 100, get(delta)),
		metric("first page (200 rows)", firstPage, 100, get("/api/v1/requests")),
		metric("page, service=billing (any span)", filter, 60, get("/api/v1/requests?service=billing")),
		metric("page, status=5xx", filter, 60, get("/api/v1/requests?status=5xx")),
		metric("page, kind=job (none match)", filter, 60, get("/api/v1/requests?kind=job")),
		metric("page, search for one path", filter, 60, get("/api/v1/requests?q="+search)),
		metric("page, previous_of, newest match", filter, 60, get(previous)),
		metric("page, previous_of, no match (whole buffer)", filter, 60, get(previousNone)),
		metric("detail, 500 spans", 30*time.Millisecond, 100, get("/api/v1/requests/"+perfMidID)),
		metric("detail, 5,000 spans", 250*time.Millisecond, 40, get(detail)),
		// Guarded by the baseline only.
		metric("detail, 20 spans", 0, 100, get("/api/v1/requests/"+page.Items[len(page.Items)-1].Request.ID)),
		metric("detail, 5,000 spans, 304", 0, 100, getAPI(h, detail, http.Header{"If-None-Match": {etag}}, 304)),
		metric("detail, 5,000 spans, format=cli", 0, 40, get(detail+"?format=cli")),
		metric("export, 5,000 spans", 0, 40, get(detail+"/export")),
		metric("delta, status=2xx and service=billing", 0, 60, get(delta+"&status=2xx&service=billing")),
		metric("second page (200 rows)", 0, 60, get("/api/v1/requests?before="+*page.NextBefore)),
		metric("page of 500 rows", 0, 40, get("/api/v1/requests?limit=500")),
		metric("services", 0, 40, get("/api/v1/services")),
	}})
}

// perfStoreReads measures the store's reads at size (REWYND-005 AC-10, until REWYND-031 in package
// store's TestPerfReads): the any-span service filter within 300 ms p95, the first 200-row ListPage
// within 30 ms and Head within 5 ms; the rest are guarded by the baseline only.
func perfStoreReads(t *testing.T, st *store.Store, size int, info map[string]any) {
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	read := func(key string, budget time.Duration, samples int, fn func() (int, error)) perftest.Metric {
		return perftest.Metric{Key: "store/" + key, Budget: budget, Samples: samples, Run: perftest.Timed(func() error {
			_, err := fn()
			return err
		})}
	}
	page := func(o store.ListOptions) func() (int, error) {
		return func() (int, error) {
			o.Limit = 200
			items, _, err := st.ListPage(store.PageOptions{ListOptions: o})
			return len(items), err
		}
	}
	list := func(o store.ListOptions) func() (int, error) {
		return func() (int, error) {
			reqs, err := st.ListRequests(o)
			return len(reqs), err
		}
	}
	whole := h.Count
	perfGuard.Measure(t, perftest.Run{Test: "store", Size: size, Info: info, Metrics: []perftest.Metric{
		read("Head", 5*time.Millisecond, 200, func() (int, error) { h, err := st.Head(); return h.Count, err }),
		read("ListPage first 200 rows", 30*time.Millisecond, 100, page(store.ListOptions{})),
		read("ListPage any-span service billing, 200", 300*time.Millisecond, 60, page(store.ListOptions{InvolvesServices: []string{"billing"}})),
		read("ListPage any-span service, no match", 300*time.Millisecond, 60, page(store.ListOptions{InvolvesServices: []string{"nosuch"}})),
		read("ListRequests any-span service billing, 200", 300*time.Millisecond, 60, list(store.ListOptions{InvolvesServices: []string{"billing"}})),
		// Guarded by the baseline only.
		read("Count", 0, 200, st.Count),
		read("ListRequests first 200 rows", 0, 60, list(store.ListOptions{Limit: 200})),
		read("Services", 0, 20, func() (int, error) { s, err := st.Services(); return len(s), err }),
		// get_stats' services list and its scoped breakdown (agent-loop REQ-114, REQ-111).
		read("ServicesNewestFirst", 0, 20, func() (int, error) { s, err := st.ServicesNewestFirst(); return len(s), err }),
		read("ListRequests whole buffer, any-span service billing (scoped stats input)", 0, 5, list(store.ListOptions{Limit: whole, InvolvesServices: []string{"billing"}})),
		read("ListPage delta of the newest batch", 0, 60, page(store.ListOptions{ChangedSince: h.IngestSeq - 1})),
		read("ListRequests whole buffer (stats input)", 0, 5, list(store.ListOptions{Limit: whole})),
	}})
}
