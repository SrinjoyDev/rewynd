package perftest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
)

const label = "test machine"

// guard is a Guard over a baseline file in a temp dir holding test/x at 1,000 requests, with a
// CPU probe that takes speed times the baseline's probe.
func guard(t *testing.T, baselineMs float64, speed float64) perftest.Guard {
	t.Helper()
	path := filepath.Join(t.TempDir(), "perf-baseline.json")
	data, _ := json.Marshal(map[string]any{"machine": label, "probe_ms": 2.0, "1000": map[string]float64{"test/x": baselineMs}})
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	probe := time.Duration(speed * 2 * float64(time.Millisecond))
	return perftest.Guard{Baseline: path, Probe: func() time.Duration { return probe }}
}

func ms(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }

// measure runs one metric through g and returns its result and the errors the run reported.
func measure(t *testing.T, g perftest.Guard, m perftest.Metric) (perftest.Result, []string) {
	t.Helper()
	var res []perftest.Result
	errs, fatal := perftest.Capture(t, func(tb testing.TB) {
		res = g.Measure(tb, perftest.Run{Test: "test", Size: 1000, Metrics: []perftest.Metric{m}})
	})
	if fatal {
		t.Fatalf("the run stopped: %v", errs)
	}
	return res[0], errs
}

func TestGuardJudgesEachRule(t *testing.T) {
	for _, c := range []struct {
		name       string
		baseline   float64 // ms
		speed      float64 // the probe against the baseline's
		budget     float64 // ms
		attempts   []float64
		verdict    string
		limit      float64
		nAttempts  int
		errorMatch string
	}{
		{name: "within 20 %", baseline: 10, speed: 1, attempts: []float64{11.9}, verdict: "pass", limit: 12, nAttempts: 1},
		{name: "a regression in every attempt fails after the re-measures", baseline: 10, speed: 1, attempts: []float64{12.5, 12.5, 12.5},
			verdict: "regressed", limit: 12, nAttempts: 3, errorMatch: "over its regression limit 12.00 ms"},
		{name: "one noisy attempt, then clean ones, passes", baseline: 10, speed: 1, attempts: []float64{30, 10, 10}, verdict: "pass", limit: 12, nAttempts: 2},
		{name: "the floor keeps sub-millisecond noise from failing", baseline: 0.2, speed: 1, attempts: []float64{0.65}, verdict: "pass", limit: 0.7, nAttempts: 1},
		{name: "beyond the floor is a regression", baseline: 0.2, speed: 1, attempts: []float64{0.75}, verdict: "regressed", limit: 0.7, nAttempts: 3, errorMatch: "regression limit"},
		{name: "a slower machine relaxes the limit", baseline: 10, speed: 1.4, attempts: []float64{16.5}, verdict: "pass", limit: 16.8, nAttempts: 1},
		{name: "a faster machine never tightens it", baseline: 10, speed: 0.5, attempts: []float64{11.9}, verdict: "pass", limit: 12, nAttempts: 1},
		{name: "the budget is never relaxed", baseline: 10, speed: 1.4, budget: 15, attempts: []float64{15.5}, verdict: "over budget", limit: 16.8, nAttempts: 3,
			errorMatch: "over its 15.0 ms budget"},
		{name: "a machine more than 1.5 times slower fails the run", baseline: 10, speed: 1.6, attempts: []float64{10}, verdict: "pass", limit: 18, nAttempts: 1,
			errorMatch: "1.60 times slower"},
		{name: "a metric without a baseline fails", baseline: 0, speed: 1, attempts: []float64{1}, verdict: "no baseline", nAttempts: 1, errorMatch: "has no baseline value"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var per []time.Duration
			for _, a := range c.attempts {
				per = append(per, ms(a))
			}
			r, errs := measure(t, guard(t, c.baseline, c.speed), perftest.Replay("test/x", ms(c.budget), 20, per...))
			if r.Verdict != c.verdict || r.LimitMs != c.limit || len(r.AttemptsMs) != c.nAttempts {
				t.Errorf("verdict %q, limit %v ms, attempts %v; want %q, %v ms, %d attempts", r.Verdict, r.LimitMs, r.AttemptsMs, c.verdict, c.limit, c.nAttempts)
			}
			if c.errorMatch == "" && len(errs) > 0 || c.errorMatch != "" && (len(errs) != 1 || !strings.Contains(errs[0], c.errorMatch)) {
				t.Errorf("errors %q, want %q", errs, c.errorMatch)
			}
		})
	}
}

func TestGuardUpdate(t *testing.T) {
	read := func(path string) map[string]any {
		t.Helper()
		var m map[string]any
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	t.Run("it needs a machine label", func(t *testing.T) {
		g := guard(t, 10, 1)
		g.Update = true
		errs, fatal := perftest.Capture(t, func(tb testing.TB) {
			g.Measure(tb, perftest.Run{Test: "test", Size: 1000, Metrics: []perftest.Metric{perftest.Replay("test/x", 0, 5, ms(3))}})
		})
		if !fatal || !strings.Contains(errs[0], "needs REWYND_PERF_MACHINE") {
			t.Errorf("errors %q, want a refusal without REWYND_PERF_MACHINE", errs)
		}
	})

	t.Run("it rewrites its own figures and keeps the others", func(t *testing.T) {
		g := guard(t, 10, 1)
		g.Update, g.Machine = true, label
		r := g.Measure(t, perftest.Run{Test: "other", Size: 1000, Metrics: []perftest.Metric{perftest.Replay("other/y", 0, 5, ms(3), ms(9), ms(4))}})
		m := read(g.Baseline)
		// other/y is the median of its three attempts; test/x, another test's, is kept.
		if got := m["1000"].(map[string]any); got["test/x"] != 10.0 || got["other/y"] != 4.0 || m["machine"] != label || m["probe_ms"] != 2.0 {
			t.Errorf("baseline %v", m)
		}
		if len(r[0].AttemptsMs) != 3 {
			t.Errorf("attempts %v, want all three in an update", r[0].AttemptsMs)
		}
	})

	t.Run("it refuses when a budget fails", func(t *testing.T) {
		g := guard(t, 10, 1)
		g.Update, g.Machine = true, label
		errs, _ := perftest.Capture(t, func(tb testing.TB) {
			g.Measure(tb, perftest.Run{Test: "test", Size: 1000, Metrics: []perftest.Metric{perftest.Replay("test/x", ms(5), 5, ms(6))}})
		})
		if len(errs) != 2 || !strings.Contains(errs[1], "not rewritten") {
			t.Errorf("errors %q", errs)
		}
		if got := read(g.Baseline)["1000"].(map[string]any)["test/x"]; got != 10.0 {
			t.Errorf("test/x is %v after a refused update, want 10", got)
		}
	})

	t.Run("another machine starts the baseline afresh", func(t *testing.T) {
		g := guard(t, 10, 1)
		g.Update, g.Machine = true, "another machine"
		g.Measure(t, perftest.Run{Test: "other", Size: 1000, Metrics: []perftest.Metric{perftest.Replay("other/y", 0, 5, ms(3))}})
		m := read(g.Baseline)
		if got := m["1000"].(map[string]any); len(got) != 1 || got["other/y"] != 3.0 || m["machine"] != "another machine" {
			t.Errorf("baseline %v, want only other/y from another machine", m)
		}
	})
}

// TestGuardReport: every attempt, the probe and s reach the run's JSON.
func TestGuardReport(t *testing.T) {
	g := guard(t, 10, 1.2)
	g.Out = t.TempDir()
	measure(t, g, perftest.Replay("test/x", 0, 10, ms(30), ms(11)))
	data, err := os.ReadFile(filepath.Join(g.Out, "test-1000.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Machine string             `json:"machine"`
		Probe   map[string]float64 `json:"probe"`
		Results []perftest.Result  `json:"results"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	r := doc.Results[0]
	if doc.Probe["s"] != 1.2 || doc.Probe["s_applied"] != 1.2 || doc.Probe["baseline_ms"] != 2 || len(r.AttemptsMs) != 2 || r.AttemptsMs[0] != 30 || r.P95Ms != 11 || r.Verdict != "pass" {
		t.Errorf("report %s", data)
	}
}
