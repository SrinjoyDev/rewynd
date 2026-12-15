package ui

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The load scope's parameters and the bounds of Technical Design §6.1 (NFR-009).
const (
	serviceParam      = "service"
	lastParam         = "last"
	maxScopeServices  = 50
	maxServiceNameLen = 256 // characters
)

// loadAPI serves the load view: the stats and the baselines, which share one stats cache.
type loadAPI struct {
	s       *server
	cache   *statsCache
	compute func(loadScope) (*statsResult, error) // computeStats; tests count its calls
}

func (s *server) newLoadAPI() *loadAPI {
	a := &loadAPI{s: s, cache: newStatsCache(statsCacheSize)}
	a.compute = a.computeStats
	return a
}

// loadRoutes registers the load view's endpoints (Technical Design §6.2).
func (s *server) loadRoutes(mux *http.ServeMux) { s.newLoadAPI().register(mux) }

func (a *loadAPI) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/stats", a.stats)
	mux.HandleFunc("GET /api/v1/baselines", a.baselines)
	mux.HandleFunc("GET /api/v1/baselines/{name}/compare", a.compare)
	mux.HandleFunc("POST /api/v1/baselines", a.save)
	mux.HandleFunc("DELETE /api/v1/baselines/{name}", a.remove)
}

// loadScope is a validated load scope: the entry services, sorted and de-duplicated (nil for all
// of them), and the last N flows (0 for the whole buffer).
type loadScope struct {
	services []string
	last     int
}

// recorded is the scope as `rewynd stats` reports it and a baseline records it.
func (sc loadScope) recorded() *stats.Scope { return stats.ScopeOf(sc.services, sc.last) }

// value is the scope as a response carries it: {} for the whole buffer and every service.
func (sc loadScope) value() stats.Scope {
	if r := sc.recorded(); r != nil {
		return *r
	}
	return stats.Scope{}
}

// scopeError is a refused input of the load endpoints, answered 400 invalid-parameter naming the
// parameter. Its reason never repeats the value.
type scopeError struct{ param, reason string }

func (e *scopeError) Error() string { return e.reason }

// lastValue is a whole number with no sign.
var lastValue = regexp.MustCompile(`^[0-9]{1,19}$`)

// scopeOf validates a load scope against §6.1: at most 50 services of 1 to 256 characters of
// text, and a last N from 1 to the buffer capacity. servicesParam names the services where the
// request gave them. Whether each service is recorded is checked when the figures are computed.
func (a *loadAPI) scopeOf(services []string, servicesParam string, last *int) (loadScope, error) {
	var sc loadScope
	if len(services) > maxScopeServices {
		return sc, &scopeError{servicesParam, fmt.Sprintf("%s may name at most %d services", servicesParam, maxScopeServices)}
	}
	for _, name := range services {
		if n := utf8.RuneCountInString(name); n == 0 || n > maxServiceNameLen || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
			return sc, &scopeError{servicesParam, fmt.Sprintf("a service name must be 1 to %d characters of text", maxServiceNameLen)}
		}
	}
	if len(services) > 0 {
		sc.services = slices.Compact(slices.Sorted(slices.Values(services)))
	}
	if last != nil {
		if *last < 1 || *last > a.s.o.Capacity {
			return sc, &scopeError{lastParam, a.lastReason()}
		}
		sc.last = *last
	}
	return sc, nil
}

func (a *loadAPI) lastReason() string {
	return fmt.Sprintf("last must be a whole number from 1 to %d, the buffer capacity", a.s.o.Capacity)
}

// queryScope reads a load scope from the query string, which takes service (repeatable) and last
// (once) and nothing else.
func (a *loadAPI) queryScope(r *http.Request) (loadScope, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return loadScope{}, &scopeError{"query", "the query string is malformed"}
	}
	for name := range q {
		if name != serviceParam && name != lastParam {
			return loadScope{}, &scopeError{"query", "unknown query parameter; this endpoint takes last, service"}
		}
	}
	var last *int
	switch v := q[lastParam]; {
	case len(v) > 1:
		return loadScope{}, &scopeError{lastParam, "last may be given only once"}
	case len(v) == 1:
		n, err := strconv.Atoi(v[0])
		if !lastValue.MatchString(v[0]) || err != nil {
			return loadScope{}, &scopeError{lastParam, a.lastReason()}
		}
		last = &n
	}
	return a.scopeOf(q[serviceParam], serviceParam, last)
}

// statsResult is one computation's figures, both unsplit and split by entry service, from one
// listing: the stats view splits when more than one entry service is in scope, and a comparison
// computes the current side as its baseline was saved, so the endpoints pair up.
type statsResult struct {
	unsplit, split figures
	services       int     // the distinct entry services of the flows in scope
	computeMs      float64 // the server time the listing and both computations took
}

type figures struct {
	stats  stats.Stats
	maxIDs []maxRequestID
	hist   latencyHistogram
}

// figures is the result split by service or not.
func (r *statsResult) figures(split bool) figures {
	if split {
		return r.split
	}
	return r.unsplit
}

// maxRequestID names the slowest request of one endpoint, the one whose duration is its max_ms
// (REQ-035 "open slowest"). It travels beside stats.Endpoint, whose JSON stays as the CLI prints it.
type maxRequestID struct {
	Service string `json:"service,omitempty"`
	Method  string `json:"method"`
	Route   string `json:"route"`
	ID      string `json:"id"`
}

// storeError is a failed store read, answered 503 store-unavailable.
type storeError struct{ err error }

func (e *storeError) Error() string { return e.err.Error() }

// computeStats lists the scope's flows as `rewynd stats` does (its last N, or the whole buffer
// up to the capacity, by entry service) and computes their figures with stats.ComputeOpts.
func (a *loadAPI) computeStats(sc loadScope) (*statsResult, error) {
	start := time.Now()
	limit := sc.last
	if limit == 0 {
		limit = a.s.o.Capacity
	}
	reqs, err := a.s.o.Store.ListForStats(store.ListOptions{Limit: limit, EntryServices: sc.services})
	if err != nil {
		return nil, &storeError{err}
	}
	entries := map[string]bool{}
	for i := range reqs {
		entries[reqs[i].Service] = true
	}
	if err := a.checkServices(sc.services, entries); err != nil {
		return nil, err
	}
	res := &statsResult{services: len(entries)}
	var split sync.WaitGroup // both read the same rows, so they run side by side
	split.Go(func() { res.split = figuresOf(reqs, true) })
	res.unsplit = figuresOf(reqs, false)
	split.Wait()
	res.computeMs = float64(time.Since(start).Microseconds()) / 1000
	return res, nil
}

// errUnknownService refuses a scope naming a service the buffer has not recorded (§6.1).
var errUnknownService = errors.New("a service must name a service in the buffer, as GET /api/v1/services lists them")

// checkServices refuses a scope naming a service the buffer has not recorded. A service
// that served one of the flows in scope is recorded, so the services list is read only for the
// others.
func (a *loadAPI) checkServices(services []string, served map[string]bool) error {
	missing := slices.DeleteFunc(slices.Clone(services), func(name string) bool { return served[name] })
	if len(missing) == 0 {
		return nil
	}
	recorded, err := a.s.o.Store.Services()
	if err != nil {
		return &storeError{err}
	}
	for _, name := range missing {
		if !slices.ContainsFunc(recorded, func(c store.ServiceCount) bool { return c.Name == name }) {
			return errUnknownService
		}
	}
	return nil
}

func figuresOf(reqs []model.Request, split bool) figures {
	s := stats.ComputeOpts(reqs, stats.Opts{SplitByService: split})
	return figures{stats: s, maxIDs: slowestRequests(reqs, s.Endpoints, split), hist: latencyHistogramOf(reqs, s.Latency)}
}

// histogramBuckets is the number of buckets of the load view's latency spread.
const histogramBuckets = 28

// latencyHistogram is the scope's durations on a log scale for the load view's latency spread
// tile: how many flows fall in each of the 28 buckets, and the bucket p95 falls in. It travels
// beside stats.Stats, whose JSON stays as `rewynd stats --json` prints it.
type latencyHistogram struct {
	Buckets   [histogramBuckets]int `json:"buckets"`
	P95Bucket int                   `json:"p95_bucket"`
}

// latencyHistogramOf counts the flows' durations into the buckets scaled to the scope's max:
// bucket(d) = min(27, floor(log10(d+1) / log10(max+1) × 28)), so the slowest flow is in the last
// bucket and, with a max of 0, every flow is in the first. It depends only on the flows, so the
// split and unsplit figures share it.
func latencyHistogramOf(reqs []model.Request, l stats.Percentiles) latencyHistogram {
	scale := math.Log10(l.Max + 1)
	bucket := func(d float64) int {
		if !(scale > 0 && d > 0) {
			return 0
		}
		if b := math.Log10(d+1) / scale * histogramBuckets; b < histogramBuckets-1 {
			return int(b) // b >= 0, so this is its floor
		}
		return histogramBuckets - 1
	}
	var h latencyHistogram
	for i := range reqs {
		h.Buckets[bucket(reqs[i].DurationMs)]++
	}
	h.P95Bucket = bucket(l.P95)
	return h
}

// slowestRequests finds each endpoint's slowest request: the newest of them when several share
// the longest duration, as stats.ComputeOpts takes the first maximum of a newest-first list.
func slowestRequests(reqs []model.Request, endpoints []stats.Endpoint, split bool) []maxRequestID {
	type endpoint struct{ service, method, route string }
	slowest := map[endpoint]*model.Request{}
	for i := range reqs {
		r := &reqs[i]
		k := endpoint{method: r.Method, route: r.Route}
		if k.route == "" { // stats groups a request without a route under its path
			k.route = r.Path
		}
		if split {
			k.service = r.Service
		}
		if cur := slowest[k]; cur == nil || r.DurationMs > cur.DurationMs {
			slowest[k] = r
		}
	}
	ids := make([]maxRequestID, 0, len(endpoints))
	for _, e := range endpoints {
		if r := slowest[endpoint{e.Service, e.Method, e.Route}]; r != nil {
			ids = append(ids, maxRequestID{Service: e.Service, Method: e.Method, Route: e.Route, ID: r.ID})
		}
	}
	return ids
}

// current returns the figures of a scope at the buffer's current state, from the cache when it
// holds them; servicesParam names where the request gave the scope's services. On failure it has
// answered the request.
func (a *loadAPI) current(w http.ResponseWriter, sc loadScope, servicesParam string) (*statsResult, bool) {
	h, err := a.s.o.Store.Head()
	if err != nil {
		a.s.storeUnavailable(w, err)
		return nil, false
	}
	key := statsKey{
		services: strings.Join(sc.services, "\x00"),
		last:     sc.last,
		version:  dataVersion{seq: h.IngestSeq, epoch: h.ClearEpoch, count: h.Count},
	}
	res, err := a.cache.get(key, func() (*statsResult, error) { return a.compute(sc) })
	if errors.Is(err, errUnknownService) {
		err = &scopeError{servicesParam, err.Error()}
	}
	if err != nil {
		a.fail(w, err)
		return nil, false
	}
	return res, true
}

// fail answers a load request that failed with err.
func (a *loadAPI) fail(w http.ResponseWriter, err error) {
	var pe *scopeError
	var se *storeError
	switch {
	case errors.As(err, &pe):
		writeProblem(w, slugInvalidParameter, pe.reason, map[string]any{"param": pe.param})
	case errors.As(err, &se):
		a.s.storeUnavailable(w, se.err)
	default:
		writeProblem(w, slugInternal, err.Error(), nil)
	}
}

// statsResponse is GET /api/v1/stats (Technical Design §6.3).
type statsResponse struct {
	APIVersion       int              `json:"api_version"`
	Scope            stats.Scope      `json:"scope"`
	SplitByService   bool             `json:"split_by_service"`
	ComputeMs        float64          `json:"compute_ms"`
	Stats            stats.Stats      `json:"stats"`
	LatencyHistogram latencyHistogram `json:"latency_histogram"`
	MaxRequestIDs    []maxRequestID   `json:"max_request_ids"`
}

// stats is the load view's figures over a scope (REQ-033, REQ-034): the same stats.Stats as
// `rewynd stats --json`, split by entry service when more than one is in scope, with the
// latency spread beside it.
func (a *loadAPI) stats(w http.ResponseWriter, r *http.Request) {
	sc, err := a.queryScope(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	res, ok := a.current(w, sc, serviceParam)
	if !ok {
		return
	}
	split := res.services > 1
	f := res.figures(split)
	writeJSON(w, statsResponse{
		APIVersion:       apiVersion,
		Scope:            sc.value(),
		SplitByService:   split,
		ComputeMs:        res.computeMs,
		Stats:            f.stats,
		LatencyHistogram: f.hist,
		MaxRequestIDs:    f.maxIDs,
	})
}
