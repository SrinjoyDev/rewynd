package ui

// The committed performance baseline and its regression check (NFR-010, Technical Design §11).
// TestPerf (perf_test.go, -tags perf) judges every p95 of the API, the load view and the store's
// reads against testdata/perf-baseline.json through perftest's guard. These tests run in every `go test` and
// prove, on the committed figures themselves, that the check fails a regression and passes noise.

import (
	"encoding/json"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
)

const perfBaseline = "testdata/perf-baseline.json"

// The committed baseline was measured on the builder's machine (Theo's decision on REWYND-031).
const perfBaselineMachine = "builder: i7-10610U under WSL2 — not the reference laptop, not CI"

type committedBaseline struct {
	machine string
	probeMs float64
	sizes   map[int]map[string]float64
}

func readCommittedBaseline(t *testing.T) committedBaseline {
	t.Helper()
	data, err := os.ReadFile(perfBaseline)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	b := committedBaseline{sizes: map[int]map[string]float64{}}
	for k, v := range raw {
		var err error
		switch k {
		case "machine":
			err = json.Unmarshal(v, &b.machine)
		case "probe_ms":
			err = json.Unmarshal(v, &b.probeMs)
		default:
			size, aerr := strconv.Atoi(k)
			if aerr != nil {
				t.Fatalf("%s: unknown key %q", perfBaseline, k)
			}
			m := map[string]float64{}
			err = json.Unmarshal(v, &m)
			b.sizes[size] = m
		}
		if err != nil {
			t.Fatalf("%s: %s: %v", perfBaseline, k, err)
		}
	}
	return b
}

// TestPerfBaselineFile: the committed baseline names the machine it was measured on, has its CPU
// probe time, and holds a p95 for the API, the load view and the store at both of NFR-010's sizes.
func TestPerfBaselineFile(t *testing.T) {
	b := readCommittedBaseline(t)
	if b.machine != perfBaselineMachine {
		t.Errorf("machine %q, want %q", b.machine, perfBaselineMachine)
	}
	if b.probeMs <= 0 {
		t.Errorf("probe_ms %v, want the CPU probe's time when the baseline was taken", b.probeMs)
	}
	for _, size := range perftest.Sizes {
		m := b.sizes[size]
		for _, test := range []string{"api/", "stats/", "store/"} {
			n := 0
			for k, v := range m {
				if strings.HasPrefix(k, test) {
					n++
					if !(v > 0) {
						t.Errorf("%d %s: %v ms, want a positive p95", size, k, v)
					}
				}
			}
			if n == 0 {
				t.Errorf("no %s figure at %d requests", test, size)
			}
		}
	}
	if len(b.sizes) != len(perftest.Sizes) {
		t.Errorf("sizes %v, want exactly %v", slices.Sorted(maps.Keys(b.sizes)), perftest.Sizes)
	}
}

// replayCommitted replays every committed figure at every size through the guard, each sample of
// attempt k taking attempt(baseline)[k], with the CPU probe reading as it did at baseline (s = 1),
// and returns each size's results and the errors the runs reported.
func replayCommitted(t *testing.T, attempt func(base time.Duration) []time.Duration) (map[int][]perftest.Result, []string) {
	t.Helper()
	b := readCommittedBaseline(t)
	probe := time.Duration(b.probeMs * float64(time.Millisecond))
	g := perftest.Guard{Baseline: perfBaseline, Probe: func() time.Duration { return probe }}
	results := map[int][]perftest.Result{}
	var errs []string
	for _, size := range perftest.Sizes {
		var metrics []perftest.Metric
		for _, key := range slices.Sorted(maps.Keys(b.sizes[size])) {
			base := time.Duration(b.sizes[size][key] * float64(time.Millisecond))
			metrics = append(metrics, perftest.Replay(key, 0, 5, attempt(base)...))
		}
		e, fatal := perftest.Capture(t, func(tb testing.TB) {
			results[size] = g.Measure(tb, perftest.Run{Test: "replay", Size: size, Metrics: metrics})
		})
		if fatal {
			t.Fatalf("the replay at %d stopped: %v", size, e)
		}
		errs = append(errs, e...)
	}
	return results, errs
}

// inflated is base made worse by more than the check allows: over 20 % and beyond the 0.5 ms floor.
func inflated(base time.Duration) time.Duration {
	return time.Duration(math.Max(1.25*float64(base), float64(base+perftest.Floor+100*time.Microsecond)))
}

// TestPerfRegressionCheckFails is AC-2's deliberately inflated measurement: every committed figure,
// made worse than its limit in every attempt, fails after the two re-measures.
func TestPerfRegressionCheckFails(t *testing.T) {
	results, errs := replayCommitted(t, func(base time.Duration) []time.Duration { return []time.Duration{inflated(base)} })
	n := 0
	for size, rs := range results {
		for _, r := range rs {
			n++
			if r.Verdict != "regressed" || len(r.AttemptsMs) != perftest.Attempts {
				t.Errorf("%d %s: %q after %v, want regressed after %d attempts", size, r.Key, r.Verdict, r.AttemptsMs, perftest.Attempts)
			}
		}
	}
	if len(errs) != n || n == 0 {
		t.Errorf("%d errors for %d inflated figures: %q", len(errs), n, errs)
	}
}

// TestPerfOneNoisyAttemptPasses: every committed figure measured once far over its limit, then
// twice at its baseline, passes: a burst of load on the machine is not a regression.
func TestPerfOneNoisyAttemptPasses(t *testing.T) {
	results, errs := replayCommitted(t, func(base time.Duration) []time.Duration {
		return []time.Duration{3*base + time.Millisecond, base, base}
	})
	for size, rs := range results {
		for _, r := range rs {
			if r.Verdict != "pass" || len(r.AttemptsMs) != 2 || r.AttemptsMs[0] <= r.LimitMs {
				t.Errorf("%d %s: %q after %v (limit %v ms), want a pass on the second attempt", size, r.Key, r.Verdict, r.AttemptsMs, r.LimitMs)
			}
		}
	}
	if len(errs) != 0 {
		t.Errorf("errors %q, want none", errs)
	}
}
