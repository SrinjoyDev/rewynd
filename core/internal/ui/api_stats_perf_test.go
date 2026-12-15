//go:build perf

package ui

// The load view's figures in TestPerf (perf_test.go): Technical Design §10.1's server share, a
// whole-buffer computation within 100 ms at 1,000 requests and 1.5 s at 50,000 (TD-15), and
// REWYND-014 AC-6's cached repeat within 5 ms.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// perfStats measures the stats API at size on f's seeded store: a whole-buffer computation with an
// empty cache (each sample a new handler), a cached repeat, scoped computations, and the listing
// and the computation it is made of. The figures at size equal the real `rewynd stats --json`.
func perfStats(t *testing.T, f *fixture, size int, info map[string]any) {
	get := func(h http.Handler, target string) (map[string]any, error) {
		rec := send(h, "GET", target, nil, "")
		if rec.Code != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d %s", target, rec.Code, rec.Body)
		}
		var m map[string]any
		return m, json.Unmarshal(rec.Body.Bytes(), &m)
	}
	var whole map[string]any
	uncached := func(target string) func() (time.Duration, error) {
		return func() (time.Duration, error) {
			h := New(f.opts)
			start := time.Now()
			m, err := get(h, target)
			if target == "/api/v1/stats" {
				whole = m
			}
			return time.Since(start), err
		}
	}
	cachedH := New(f.opts)
	var reqs []model.Request
	compute, samples := 100*time.Millisecond, 20
	if size > 1000 {
		compute, samples = 1500*time.Millisecond, 15
	}
	metric := func(key string, budget time.Duration, n int, run func() (time.Duration, error)) perftest.Metric {
		return perftest.Metric{Key: "stats/" + key, Budget: budget, Samples: n, Run: run}
	}
	perfGuard.Measure(t, perftest.Run{Test: "stats", Size: size, Info: info, Metrics: []perftest.Metric{
		metric("GET /api/v1/stats whole buffer, empty cache", compute, samples, uncached("/api/v1/stats")),
		metric("GET /api/v1/stats whole buffer, cached repeat", 5*time.Millisecond, 100, perftest.Timed(func() error {
			_, err := get(cachedH, "/api/v1/stats")
			return err
		})),
		metric("GET /api/v1/stats?service=billing, empty cache", 0, 10, uncached("/api/v1/stats?service=billing")),
		metric("GET /api/v1/stats?last=100, empty cache", 0, 10, uncached("/api/v1/stats?last=100")),
		metric("ListForStats whole buffer", 0, 10, perftest.Timed(func() (err error) {
			reqs, err = f.st.ListForStats(store.ListOptions{Limit: f.opts.Capacity})
			return err
		})),
		metric("stats.ComputeOpts unsplit and split", 0, 10, perftest.Timed(func() error {
			figuresOf(reqs, false)
			figuresOf(reqs, true)
			return nil
		})),
	}})

	// Every flow of the seeded buffer is counted, every D-14 request is N+1-flagged, and three
	// entry services split the endpoints.
	s := whole["stats"].(map[string]any)
	if s["total"] != float64(f.opts.Capacity) || s["n_plus_one"] != float64(f.opts.Capacity) || whole["split_by_service"] != true {
		t.Fatalf("the whole-buffer figures cover %v requests, %v N+1, split %v; want %d, %d, true", s["total"], s["n_plus_one"], whole["split_by_service"], f.opts.Capacity, f.opts.Capacity)
	}
	info["stats_compute_ms_reported"] = whole["compute_ms"]

	// The figures equal the real `rewynd stats --json` over the same buffer.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := contracttest.Command(ctx, t, cliHelperVar, f.opts.DataDir, f.opts.DBPath, "stats", "--json")
	cmd.Env = append(cmd.Env, fmt.Sprintf("REWYND_MAX_REQUESTS=%d", f.opts.Capacity))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	var cli map[string]any
	if err := json.Unmarshal(out.Bytes(), &cli); err != nil {
		t.Fatal(err)
	}
	equalJSON(t, fmt.Sprintf("whole-buffer figures at %d", size), without(s, "endpoints"), without(cli, "endpoints"))
	equalJSON(t, fmt.Sprintf("split endpoints summed at %d", size), summed(t, s["endpoints"]), summed(t, cli["endpoints"]))
	var unsplit any
	_ = json.Unmarshal([]byte(mustJSON(t, stats.Compute(reqs))), &unsplit)
	equalJSON(t, "unsplit figures over the ListForStats rows", unsplit, cli)
}
