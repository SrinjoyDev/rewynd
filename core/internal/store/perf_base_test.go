//go:build perf

package store

// The store's performance checks (NFR-010, NFR-102, D-14), run nightly by
// .github/workflows/perf.yml and before each release (RELEASING.md, "Performance"):
//
//	go test -tags perf -p 1 -count=1 -v ./internal/ui ./internal/store
//
// The store's reads are measured at 1,000 and 50,000 requests in core/internal/ui's TestPerf, on
// the store it seeds for the dashboard's figures, so the 50,000-request buffer is seeded once (until
// REWYND-031 they were TestPerfReads, here). This package keeps the write throughput, the prune
// and soak checks of soak_test.go, and seedPerf, which they seed with.

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
)

const perfRequests = 50_000

// seedPerf writes perfRequests of D-14's requests (perftest): 20 spans (the server span, 10
// identical queries, so every request is N+1-flagged, the worst case, 4 outbound calls and 5
// internal spans) and 5 logs each. Entry services rotate over gateway, billing and orders, and every
// sixth request is a gateway trace that also ran in billing.
func seedPerf(t *testing.T, st *Store) {
	t.Helper()
	start := time.Now()
	if err := perftest.Seed(perfRequests, func(b perftest.Batch) error {
		return st.WriteBatch(Batch{Requests: b.Requests, Spans: b.Spans, Logs: b.Logs})
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded %d requests, %d spans and %d logs in %v", perfRequests, perfRequests*perftest.Spans, perfRequests*perftest.Logs, time.Since(start).Round(time.Millisecond))
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// TestPerfIngestThroughput is WriteBatch in the shape Technical Design §2.2 measured (about
// 3,100 requests per second): 500 requests per batch, 10 query spans each.
func TestPerfIngestThroughput(t *testing.T) {
	const batches, perBatch, spans = 20, 500, 10
	var rates []float64
	for run := 0; run < 3; run++ {
		st := newTestStore(t)
		start := time.Now()
		for n := 0; n < batches; n++ {
			var b Batch
			for i := 0; i < perBatch; i++ {
				id := fmt.Sprintf("%08x%024x", run, n*perBatch+i)
				b.Requests = append(b.Requests, model.Request{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP,
					Method: "GET", Path: "/api/users", StatusCode: 200, StartedAt: int64(n*perBatch + i), DurationMs: 1})
				for q := 0; q < spans; q++ {
					b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("%s-%d", id, q), RequestID: id, TraceID: id,
						Type: model.SpanDBQuery, DurationMs: 1, Attributes: map[string]any{
							"service.name": "api", "db.statement": "SELECT 1", "db.statement.norm": "SELECT ?"}})
				}
			}
			if err := st.WriteBatch(b); err != nil {
				t.Fatal(err)
			}
		}
		rates = append(rates, float64(batches*perBatch)/time.Since(start).Seconds())
	}
	slices.Sort(rates)
	t.Logf("WriteBatch ingest: median %.0f requests/s over 3 runs (%.0f), %d requests of %d query spans per run",
		rates[1], rates, batches*perBatch, spans)
}
