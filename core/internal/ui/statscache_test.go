package ui

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// countingLoad is the dashboard's handler with the load routes' computation counted. When gate
// is set, each computation first waits for it to be closed.
type countingLoad struct {
	h        http.Handler
	computed atomic.Int32
	gate     chan struct{}
}

func newCountingLoad(o Options) *countingLoad {
	c := &countingLoad{}
	s := newServer(o)
	a := s.newLoadAPI()
	inner := a.compute
	a.compute = func(sc loadScope) (*statsResult, error) {
		c.computed.Add(1)
		if c.gate != nil {
			<-c.gate
		}
		return inner(sc)
	}
	mux := http.NewServeMux()
	a.register(mux)
	c.h = s.handler(mux)
	return c
}

// TestStatsSingleFlight is AC-2: 100 parallel identical requests trigger exactly one
// computation and get the same figures; an unchanged buffer is answered from memory; and a new
// batch (ingest_seq), a clear (clear_epoch) and a prune (count alone) each recompute.
func TestStatsSingleFlight(t *testing.T) {
	f := newLoadFixture(t, 300, "gateway", "billing")
	c := newCountingLoad(f.opts)
	c.gate = make(chan struct{})

	const parallel = 100
	var started sync.WaitGroup
	started.Add(parallel)
	bodies := make([]string, parallel)
	var done sync.WaitGroup
	for i := range parallel {
		done.Add(1)
		go func() {
			defer done.Done()
			started.Done()
			rec := send(c.h, "GET", "/api/v1/stats", nil, "")
			if rec.Code != http.StatusOK {
				t.Errorf("request %d: status %d: %s", i, rec.Code, rec.Body)
			}
			bodies[i] = rec.Body.String()
		}()
	}
	started.Wait()
	time.Sleep(200 * time.Millisecond) // every request reaches the cache while the first computes
	close(c.gate)
	done.Wait()
	if n := c.computed.Load(); n != 1 {
		t.Fatalf("%d parallel requests ran %d computations, want 1", parallel, n)
	}
	for i := range bodies {
		if bodies[i] != bodies[0] {
			t.Fatalf("response %d differs from the first:\n%s\n%s", i, bodies[i], bodies[0])
		}
	}

	// An unchanged buffer is answered from memory, compute_ms included.
	again := getJSON(t, c.h, "/api/v1/stats")
	if n := c.computed.Load(); n != 1 || mustJSON(t, again) != mustJSON(t, decodeBody(t, bodies[0])) {
		t.Fatalf("a repeat on an unchanged buffer: %d computations, response %s", n, mustJSON(t, again))
	}

	// Each change of the head's version recomputes, once.
	head := func() store.Head {
		h, err := f.st.Head()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	changes := []struct {
		name   string
		change func()
		moved  func(before, after store.Head) bool
	}{
		{"a new batch", func() { seedLoad(t, f.st, 300, 5, []string{"gateway"}) },
			func(b, a store.Head) bool { return a.IngestSeq > b.IngestSeq && a.ClearEpoch == b.ClearEpoch }},
		{"a prune", func() {
			if err := f.st.Prune(250); err != nil {
				t.Fatal(err)
			}
		}, func(b, a store.Head) bool {
			return a.IngestSeq == b.IngestSeq && a.ClearEpoch == b.ClearEpoch && a.Count < b.Count
		}},
		{"a clear", func() {
			if err := f.st.Clear(); err != nil {
				t.Fatal(err)
			}
		}, func(b, a store.Head) bool { return a.ClearEpoch > b.ClearEpoch }},
	}
	for i, ch := range changes {
		before := head()
		prev := getJSON(t, c.h, "/api/v1/stats")
		ch.change()
		if !ch.moved(before, head()) {
			t.Fatalf("%s: the head moved from %+v to %+v, not as this case needs", ch.name, before, head())
		}
		got := getJSON(t, c.h, "/api/v1/stats")
		_ = getJSON(t, c.h, "/api/v1/stats") // and the next repeat is from memory again
		if n := c.computed.Load(); n != int32(2+i) {
			t.Errorf("after %s: %d computations, want %d", ch.name, n, 2+i)
		}
		if mustJSON(t, got["stats"]) == mustJSON(t, prev["stats"]) {
			t.Errorf("after %s the figures did not change: %s", ch.name, mustJSON(t, got["stats"]))
		}
	}
}

// TestStatsCacheKeys: the scope is part of the key, the order and repetition of its services are
// not, and the stats view, a comparison and a save of one scope share one computation.
func TestStatsCacheKeys(t *testing.T) {
	f := newLoadFixture(t, 60, "gateway", "billing")
	c := newCountingLoad(f.opts)
	for _, q := range []string{"", "?service=gateway&service=billing", "?service=billing&service=gateway&service=billing", "?last=10", "?service=billing", "?last=10"} {
		getJSON(t, c.h, "/api/v1/stats"+q)
	}
	if n := c.computed.Load(); n != 4 {
		t.Errorf("4 distinct scopes ran %d computations, want 4", n)
	}
	if err := saveFile("before", nil); err != nil {
		t.Fatal(err)
	}
	getJSON(t, c.h, "/api/v1/baselines/before/compare?service=billing")
	if n := c.computed.Load(); n != 4 {
		t.Errorf("a comparison of a computed scope ran a computation: %d, want 4", n)
	}
}

func decodeBody(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func key(services string, seq int64) statsKey {
	return statsKey{services: services, version: dataVersion{seq: seq, count: 1}}
}

// TestStatsCacheBounds is the scale checklist: the cache keeps at most 8 results, evicting the
// least recently used; a finished result drops older buffer states, which nothing can ask for
// again; a failure is not kept; and a computation that panics releases its waiters.
func TestStatsCacheBounds(t *testing.T) {
	c := newStatsCache(statsCacheSize)
	runs := 0
	compute := func() (*statsResult, error) { runs++; return &statsResult{}, nil }
	for i := range 9 {
		c.get(key(string(rune('a'+i)), 1), compute)
		if i == 7 {
			c.get(key("a", 1), compute) // "a" becomes the most recently used
		}
	}
	if len(c.entries) != statsCacheSize || len(c.lru) != statsCacheSize || runs != 9 {
		t.Fatalf("%d entries, %d in the LRU list, %d runs; want %d, %d, 9", len(c.entries), len(c.lru), runs, statsCacheSize, statsCacheSize)
	}
	// "b" was the least recently used when "i" arrived, not "a".
	if _, ok := c.entries[key("b", 1)]; ok {
		t.Errorf("the least recently used entry was kept: %v", c.lru)
	}
	if _, ok := c.entries[key("a", 1)]; !ok {
		t.Errorf("the most recently used entry was evicted: %v", c.lru)
	}

	// A newer buffer state drops every finished entry of an older one.
	c.get(key("a", 2), compute)
	if len(c.entries) != 1 || len(c.lru) != 1 {
		t.Errorf("after a newer state finished: %d entries %v, want only it", len(c.entries), c.lru)
	}

	// A failure is not kept: the next request computes again.
	fails := 0
	failing := func() (*statsResult, error) { fails++; return nil, errors.New("disk on fire") }
	if _, err := c.get(key("f", 2), failing); err == nil {
		t.Fatal("a failed computation answered without an error")
	}
	c.get(key("f", 2), failing)
	if fails != 2 {
		t.Errorf("a failed computation was kept: %d runs, want 2", fails)
	}

	// A computation that panics releases the requests waiting for it with an error.
	release := make(chan struct{})
	waited := make(chan error)
	go func() {
		defer func() { _ = recover() }()
		c.get(key("p", 2), func() (*statsResult, error) { <-release; panic("boom") })
	}()
	time.Sleep(20 * time.Millisecond)
	go func() {
		_, err := c.get(key("p", 2), compute)
		waited <- err
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)
	select {
	case err := <-waited:
		if !errors.Is(err, errStatsAbandoned) {
			t.Errorf("a waiter on a panicked computation got %v, want errStatsAbandoned", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a waiter on a panicked computation never returned")
	}
	if _, err := c.get(key("p", 2), compute); err != nil {
		t.Errorf("after a panic the next request failed: %v", err)
	}
}

// TestDataVersionOrder: writes and clears move the version forward, and so does a prune, which
// changes only the count.
func TestDataVersionOrder(t *testing.T) {
	v := dataVersion{seq: 5, epoch: 1, count: 100}
	for _, newer := range []dataVersion{{seq: 6, epoch: 1, count: 100}, {seq: 6, epoch: 1, count: 10}, {seq: 2, epoch: 2, count: 0}, {seq: 5, epoch: 1, count: 99}} {
		if !v.before(newer) || newer.before(v) {
			t.Errorf("%+v should be before %+v", v, newer)
		}
	}
	if v.before(v) {
		t.Error("a version is before itself")
	}
}

// TestStatsComputationFailures: a store that fails while the figures are computed answers 503,
// and the failure is not cached.
func TestStatsComputationFailures(t *testing.T) {
	f := newLoadFixture(t, 10, "api")
	var computed atomic.Int32
	broken := true
	s := newServer(f.opts)
	a := s.newLoadAPI()
	a.compute = func(sc loadScope) (*statsResult, error) {
		computed.Add(1)
		if broken {
			return nil, &storeError{errors.New("database disk image is malformed")}
		}
		return a.computeStats(sc)
	}
	mux := http.NewServeMux()
	a.register(mux)
	h := s.handler(mux)
	p := decodeProblem(t, send(h, "GET", "/api/v1/stats", nil, ""), http.StatusServiceUnavailable, "store-unavailable")
	if p["db_path"] != f.opts.DBPath {
		t.Errorf("problem %v", p)
	}
	broken = false
	getJSON(t, h, "/api/v1/stats")
	if n := computed.Load(); n != 2 {
		t.Errorf("%d computations, want 2: the failure must not be kept", n)
	}
}
