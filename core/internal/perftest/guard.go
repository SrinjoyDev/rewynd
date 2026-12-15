// Package perftest is what the server performance checks share (NFR-010, Technical Design §10.1,
// §11): D-14's request (d14.go), the measuring loop and the regression guard (this file), and
// the machine lock (lock_unix.go). The guarded check is core/internal/ui's TestPerf (-tags perf),
// run with core/internal/store's perf tests nightly by .github/workflows/perf.yml and before each
// release (RELEASING.md, "Performance").
//
// A run measures its metrics round-robin: each round takes one sample of every metric due in it,
// and one sample of a fixed CPU probe, so a burst of other load on the machine touches every
// metric a little instead of one metric's whole sample. Every sample starts from a collected heap
// (runtime.GC, untimed): round-robin, one figure's garbage would otherwise be collected inside
// whichever sample came next, which made the heavy figures bimodal (REWYND-031 measured p50 464 ms
// and p95 800-1,000 ms for one load-view computation at 50,000 requests, and p95 438 ms with the
// collection). A sample still pays for collecting its own garbage. Each metric's p95 (nearest rank) then
// fails when it is over its §10.1 budget, never relaxed, or over its regression limit:
//
//	limit = max(1.2 × baseline × s, baseline × s + 0.5 ms)
//
// where baseline is the metric's p95 in the committed perf-baseline.json, and s = max(1, probe
// now / probe when the baseline was taken), at most 1.5: s only ever relaxes the limit, on a
// machine measurably slower than the baseline's, and a machine more than 1.5 times slower fails
// the run and says so. The 0.5 ms floor keeps sub-millisecond figures from failing on timer noise.
// A metric that fails is measured again, up to twice, and judged by its lowest p95: a real
// regression moves every attempt, a burst of load moves one. s is taken from the first attempt,
// which samples every metric, and holds for the re-measures. Every attempt, the probe and s go to
// the log and to the run's JSON. This is Theo's decision on REWYND-031 (team memory
// perf-regression-guard-rule).
package perftest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The guard's constants (see the package comment).
const (
	Regression = 1.2                    // a p95 more than 20 % over its baseline regressed
	Floor      = 500 * time.Microsecond // differences up to this never count as a regression
	MaxSpeed   = 1.5                    // the most s may relax the limit
	Attempts   = 3                      // the first measurement and up to two more
	Warmup     = 3                      // unmeasured samples of each metric before the first round
)

// Metric is one figure a check measures.
type Metric struct {
	Key     string        // its name in the baseline and the JSON, such as "api/head"
	Budget  time.Duration // its §10.1 server share at this size; 0: judged against the baseline only
	Samples int           // samples per attempt
	// Run takes one sample and returns its time: Timed(fn) for a sample's wall-clock time.
	Run func() (time.Duration, error)
}

// Timed is a Metric.Run that times fn.
func Timed(fn func() error) func() (time.Duration, error) {
	return func() (time.Duration, error) {
		start := time.Now()
		err := fn()
		return time.Since(start), err
	}
}

// Run is one check at one buffer size.
type Run struct {
	Test    string // the metrics' key prefix and the JSON's name: api, stats or store
	Size    int    // the buffer size, 1000 or 50000
	Info    map[string]any
	Metrics []Metric
}

// Result is one metric's outcome.
type Result struct {
	Key        string    `json:"key"`
	BudgetMs   float64   `json:"budget_ms,omitempty"`
	BaselineMs float64   `json:"baseline_ms,omitempty"`
	LimitMs    float64   `json:"limit_ms,omitempty"` // the regression limit, with s applied
	Samples    int       `json:"samples"`
	P50Ms      float64   `json:"p50_ms"` // of the judged attempt, the one with the lowest p95
	P95Ms      float64   `json:"p95_ms"`
	MaxMs      float64   `json:"max_ms"`
	AttemptsMs []float64 `json:"attempts_p95_ms"` // every attempt's p95, in order
	Verdict    string    `json:"verdict"`         // pass, over budget, regressed, no baseline
}

// Guard measures runs and judges them against the committed baseline.
type Guard struct {
	Baseline string // the committed perf-baseline.json
	Out      string // a directory for each run's JSON (REWYND_PERF_OUT); "" writes none
	// Update rewrites the run's figures into the baseline instead of judging them against it
	// (REWYND_PERF_UPDATE=1): every metric is measured in all three attempts, and its baseline is
	// the median of their p95s, so one noisy attempt does not set it. It needs Machine and refuses
	// when a budget fails.
	Update  bool
	Machine string               // this machine's label (REWYND_PERF_MACHINE)
	Probe   func() time.Duration // nil: the CPU probe
}

// FromEnv is a Guard over baseline that reads REWYND_PERF_OUT, REWYND_PERF_UPDATE and
// REWYND_PERF_MACHINE.
func FromEnv(baseline string) Guard {
	return Guard{Baseline: baseline, Out: os.Getenv("REWYND_PERF_OUT"), Update: os.Getenv("REWYND_PERF_UPDATE") == "1",
		Machine: os.Getenv("REWYND_PERF_MACHINE")}
}

// baseline is perf-baseline.json: the machine it was measured on, its probe time and each size's
// p95 per metric, in milliseconds.
type baseline struct {
	Machine string
	ProbeMs float64
	Sizes   map[string]map[string]float64
}

func readBaseline(path string) (baseline, error) {
	b := baseline{Sizes: map[string]map[string]float64{}}
	data, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return b, fmt.Errorf("%s: %w", path, err)
	}
	for k, v := range raw {
		var err error
		switch k {
		case "machine":
			err = json.Unmarshal(v, &b.Machine)
		case "probe_ms":
			err = json.Unmarshal(v, &b.ProbeMs)
		default:
			if _, nerr := strconv.Atoi(k); nerr != nil {
				return b, fmt.Errorf("%s: unknown key %q", path, k)
			}
			m := map[string]float64{}
			err = json.Unmarshal(v, &m)
			b.Sizes[k] = m
		}
		if err != nil {
			return b, fmt.Errorf("%s: %s: %w", path, k, err)
		}
	}
	return b, nil
}

func (b baseline) write(path string) error {
	out := map[string]any{"machine": b.Machine, "probe_ms": round(b.ProbeMs)}
	for size, m := range b.Sizes {
		r := map[string]float64{}
		for k, v := range m {
			r[k] = round(v)
		}
		out[size] = r
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// Measure measures run's metrics, judges each, and reports every figure to t's log and to the
// run's JSON. A metric over its budget or its limit, or without a baseline, fails t.
func (g Guard) Measure(t testing.TB, run Run) []Result {
	t.Helper()
	base, err := readBaseline(g.Baseline)
	if err != nil && !(g.Update && errors.Is(err, fs.ErrNotExist)) {
		t.Fatalf("the performance baseline: %v", err)
	}
	if g.Update && strings.TrimSpace(g.Machine) == "" {
		t.Fatal("REWYND_PERF_UPDATE=1 needs REWYND_PERF_MACHINE: the label of the machine the baseline is measured on")
	}
	probe := g.Probe
	if probe == nil {
		probe = cpuProbe
	}
	size := strconv.Itoa(run.Size)
	loadStart := loadavg()

	for _, m := range run.Metrics {
		if m.Samples < 1 {
			t.Fatalf("%s: a metric takes at least one sample", m.Key)
		}
		for range Warmup {
			if _, err := m.Run(); err != nil {
				t.Fatalf("%s: %v", m.Key, err)
			}
		}
	}
	for range Warmup {
		probe()
	}

	results := make([]Result, len(run.Metrics))
	best := make([][]time.Duration, len(run.Metrics)) // the judged attempt's samples
	for k, m := range run.Metrics {
		results[k] = Result{Key: m.Key, BudgetMs: ms(m.Budget), Samples: m.Samples, BaselineMs: base.Sizes[size][m.Key]}
	}
	// s comes from the first attempt, which samples every metric, and holds for the re-measures.
	var probes []time.Duration
	var speed, applied float64
	pending := make([]int, len(run.Metrics))
	for k := range pending {
		pending[k] = k
	}
	for attempt := 1; attempt <= Attempts && len(pending) > 0; attempt++ {
		samples, ps := rounds(t, run.Metrics, pending, probe)
		if attempt == 1 {
			probes = ps
			speed, applied = g.speed(base, probes)
		}
		var again []int
		for _, k := range pending {
			r := &results[k]
			p95 := rank(samples[k], 0.95)
			r.AttemptsMs = append(r.AttemptsMs, ms(p95))
			if best[k] == nil || p95 < rank(best[k], 0.95) {
				best[k] = samples[k]
			}
			if v := g.judge(r, best[k], applied); v == "over budget" || v == "regressed" || g.Update {
				again = append(again, k)
			}
		}
		pending = again
	}

	medProbe := rank(probes, 0.5)
	t.Logf("%s at %d requests on %q (baseline %q): probe %.3f ms against %.3f ms at baseline, s %.2f (applied %.2f), load %s",
		run.Test, run.Size, g.machine(), base.Machine, ms(medProbe), base.ProbeMs, speed, applied, loadStart)
	failed := false
	for _, r := range results {
		t.Logf("  %-46s p50 %8.2f  p95 %8.2f  max %8.2f ms  n %3d  budget %7.1f  baseline %8.2f  limit %8.2f  attempts %v  %s",
			r.Key, r.P50Ms, r.P95Ms, r.MaxMs, r.Samples, r.BudgetMs, r.BaselineMs, r.LimitMs, r.AttemptsMs, r.Verdict)
		switch r.Verdict {
		case "over budget":
			failed = true
			t.Errorf("%s: p95 %.2f ms is over its %.1f ms budget at %d requests, in every attempt (%v)", r.Key, r.P95Ms, r.BudgetMs, run.Size, r.AttemptsMs)
		case "regressed":
			t.Errorf("%s: p95 %.2f ms is over its regression limit %.2f ms (baseline %.2f ms, s %.2f) at %d requests, in every attempt (%v)",
				r.Key, r.P95Ms, r.LimitMs, r.BaselineMs, applied, run.Size, r.AttemptsMs)
		case "no baseline":
			if !g.Update {
				t.Errorf("%s: %s has no baseline value at %d requests; add it deliberately with REWYND_PERF_UPDATE=1 in a reviewed change", r.Key, g.Baseline, run.Size)
			}
		}
	}
	if !g.Update && speed > MaxSpeed {
		t.Errorf("this machine is %.2f times slower than when the baseline was taken (CPU probe %.3f ms against %.3f ms), more than %.1f: "+
			"the run cannot be judged against the baseline; run it on a quiet machine", speed, ms(medProbe), base.ProbeMs, MaxSpeed)
	}

	g.report(t, run, results, map[string]any{"baseline_ms": base.ProbeMs, "median_ms": ms(medProbe), "samples": len(probes), "s": round(speed), "s_applied": round(applied)},
		base.Machine, loadStart)
	if g.Update {
		if failed {
			t.Errorf("the baseline is not rewritten: a budget failed")
		} else if err := g.rewrite(run, results, ms(medProbe)); err != nil {
			t.Errorf("rewriting the baseline: %v", err)
		} else {
			t.Logf("rewrote %s at %d requests for %q", g.Baseline, run.Size, g.Machine)
		}
	}
	return results
}

// judge sets r's figures from samples and its verdict, with s applied to the regression limit.
func (g Guard) judge(r *Result, samples []time.Duration, s float64) string {
	p95 := rank(samples, 0.95)
	r.P50Ms, r.P95Ms, r.MaxMs = ms(rank(samples, 0.5)), ms(p95), ms(rank(samples, 1))
	if r.BaselineMs > 0 && !g.Update {
		r.LimitMs = round(math.Max(Regression*r.BaselineMs*s, r.BaselineMs*s+ms(Floor)))
	}
	switch {
	case r.BudgetMs > 0 && r.P95Ms > r.BudgetMs:
		r.Verdict = "over budget"
	case g.Update:
		r.Verdict = "pass"
	case r.BaselineMs <= 0:
		r.Verdict = "no baseline"
	case r.P95Ms > r.LimitMs:
		r.Verdict = "regressed"
	default:
		r.Verdict = "pass"
	}
	return r.Verdict
}

// speed is the probe's median now against the baseline's (s), and s as the limit applies it.
func (g Guard) speed(base baseline, probes []time.Duration) (s, applied float64) {
	if base.ProbeMs <= 0 || len(probes) == 0 {
		return 1, 1
	}
	s = ms(rank(probes, 0.5)) / base.ProbeMs
	return s, min(max(1, s), MaxSpeed)
}

// rounds takes the samples of the pending metrics round-robin, with one probe sample a round.
func rounds(t testing.TB, metrics []Metric, pending []int, probe func() time.Duration) (map[int][]time.Duration, []time.Duration) {
	t.Helper()
	n := 0
	for _, k := range pending {
		n = max(n, metrics[k].Samples)
	}
	samples := map[int][]time.Duration{}
	var probes []time.Duration
	for r := 0; r < n; r++ {
		runtime.GC()
		probes = append(probes, probe())
		for _, k := range pending {
			m := metrics[k]
			if (r+1)*m.Samples/n == r*m.Samples/n {
				continue // not due in this round: its samples are spread evenly over the rounds
			}
			runtime.GC() // untimed: the sample before this one leaves its garbage to no one
			d, err := m.Run()
			if err != nil {
				t.Fatalf("%s: %v", m.Key, err)
			}
			samples[k] = append(samples[k], d)
		}
	}
	return samples, probes
}

// rewrite puts run's figures, each the median of its attempts' p95s, into the baseline, replacing
// every figure of its test at its size. A
// baseline measured on another machine is started afresh, so no file mixes two machines.
func (g Guard) rewrite(run Run, results []Result, probeMs float64) error {
	base, err := readBaseline(g.Baseline)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if base.Machine != g.Machine {
		base = baseline{Machine: g.Machine, Sizes: map[string]map[string]float64{}}
	}
	base.ProbeMs = probeMs
	size := strconv.Itoa(run.Size)
	m := base.Sizes[size]
	if m == nil {
		m = map[string]float64{}
	}
	for k := range m {
		if strings.HasPrefix(k, run.Test+"/") {
			delete(m, k)
		}
	}
	for _, r := range results {
		m[r.Key] = median(r.AttemptsMs)
	}
	base.Sizes[size] = m
	return base.write(g.Baseline)
}

func (g Guard) machine() string {
	if g.Machine != "" {
		return g.Machine
	}
	return "unlabelled: " + cpuModel()
}

// report writes the run's JSON to Out/<test>-<size>.json.
func (g Guard) report(t testing.TB, run Run, results []Result, probe map[string]any, baselineMachine, loadStart string) {
	t.Helper()
	if g.Out == "" {
		return
	}
	doc := map[string]any{
		"test": run.Test, "size": run.Size, "machine": g.machine(), "baseline_machine": baselineMachine, "update": g.Update,
		"cpu": cpuModel(), "cpus": runtime.NumCPU(), "go": runtime.Version(), "os": runtime.GOOS + "/" + runtime.GOARCH,
		"measured_at": time.Now().UTC().Format(time.RFC3339), "load_start": loadStart, "load_end": loadavg(),
		"probe": probe, "info": run.Info, "results": results,
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err == nil {
		err = os.MkdirAll(g.Out, 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(g.Out, fmt.Sprintf("%s-%d.json", run.Test, run.Size)), append(data, '\n'), 0o644)
	}
	if err != nil {
		t.Errorf("writing the run's JSON: %v", err)
	}
}

// probeBatch is what the CPU probe encodes and decodes: ten of D-14's requests.
var probeBatch = Model(0, 10)

// cpuProbe is a fixed CPU workload: ten D-14 requests through JSON and back, twice. Its time moves
// with the machine's speed (its clock, its other load), not with the code under test.
func cpuProbe() time.Duration {
	start := time.Now()
	for range 2 {
		data, err := json.Marshal(probeBatch)
		if err != nil {
			panic(err)
		}
		var back Batch
		if err := json.Unmarshal(data, &back); err != nil {
			panic(err)
		}
	}
	return time.Since(start)
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[(len(s)-1)/2]
}

// rank is the nearest-rank percentile p of samples.
func rank(samples []time.Duration, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	s := slices.Clone(samples)
	slices.Sort(s)
	return s[max(0, int(math.Ceil(p*float64(len(s))))-1)]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func round(v float64) float64 { return math.Round(v*1000) / 1000 }

func cpuModel() string {
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				return strings.TrimSpace(v)
			}
		}
	}
	return runtime.GOARCH
}

func loadavg() string {
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}
