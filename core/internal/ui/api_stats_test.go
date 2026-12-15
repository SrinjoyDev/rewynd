package ui

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// cliHelperVar makes the re-run test binary act as rewynd (cli_helper_test.go).
const cliHelperVar = "REWYND_UI_TEST_CLI"

// newLoadFixture is a dashboard over a buffer of n requests served by these entry services in
// turn, whose baselines live in the fixture's own data directory, as REWYND_HOME names it for
// the baseline package and for the CLI the tests run.
func newLoadFixture(t *testing.T, n int, services ...string) *fixture {
	t.Helper()
	f := newFixture(t)
	t.Setenv("REWYND_HOME", f.opts.DataDir)
	seedLoad(t, f.st, 0, n, services)
	return f
}

// seedLoad records requests from..from+n-1, one second apart, served by services in turn. They
// cover what stats counts: routes shared by every service, requests without a route (grouped by
// path), 2xx, 4xx and 5xx, failed and successful jobs, N+1 (every sixth request) and slow ones.
func seedLoad(t *testing.T, st *store.Store, from, n int, services []string) {
	t.Helper()
	var b store.Batch
	for i := from; i < from+n; i++ {
		id := fmt.Sprintf("%032x", uint64(i+1)*0x9e3779b97f4a7c15)
		r := model.Request{ID: id, TraceID: id, Service: services[i%len(services)], Kind: model.KindHTTP,
			Method: "GET", Route: []string{"/health", "/api/users/:id", "/api/orders", ""}[i%4],
			StatusCode: []int{200, 200, 201, 404, 500, 200, 503}[i%7], StartedAt: int64(1_761_600_000e9) + int64(i)*1e9,
			DurationMs: float64((i*53)%1400) + 0.25}
		r.Path = map[string]string{"/health": "/health", "/api/users/:id": fmt.Sprintf("/api/users/%d", i), "/api/orders": "/api/orders", "": fmt.Sprintf("/static/%d.js", i%3)}[r.Route]
		if r.Route == "/api/orders" {
			r.Method = "POST"
		}
		if i%11 == 10 {
			r.Kind, r.Method, r.Route, r.Path, r.StatusCode = model.KindJob, "process", "", "orders.created", 0
		}
		r.Error = r.StatusCode >= 500 || (r.Kind == model.KindJob && i%2 == 0)
		r.EndedAt = r.StartedAt + int64(r.DurationMs*1e6)
		b.Requests = append(b.Requests, r)
		if i%6 == 0 {
			for q := range 6 {
				b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("%s-%d", id, q), RequestID: id, TraceID: id,
					Type: model.SpanDBQuery, StartedAt: r.StartedAt + int64(q), DurationMs: 1,
					Attributes: map[string]any{"db.statement": "SELECT * FROM users WHERE id=$1", "db.statement.norm": "SELECT * FROM users WHERE id=?", "service.name": r.Service}})
			}
		}
	}
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
}

// rewynd runs the real `rewynd <args>` in its own process on the fixture's database and data
// directory, with none of the developer's REWYND_ or OTEL_ settings.
func (f *fixture) rewynd(t *testing.T, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := contracttest.Command(ctx, t, cliHelperVar, f.opts.DataDir, f.opts.DBPath, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState == nil {
			t.Fatalf("rewynd %s: %v", strings.Join(args, " "), err)
		}
		exit = cmd.ProcessState.ExitCode()
	}
	return out.String(), errb.String(), exit
}

// rewyndJSON runs `rewynd <args>`, which must succeed, and decodes its JSON output.
func (f *fixture) rewyndJSON(t *testing.T, args ...string) map[string]any {
	t.Helper()
	out, errOut, exit := f.rewynd(t, args...)
	if exit != 0 {
		t.Fatalf("rewynd %s: exit %d: %s", strings.Join(args, " "), exit, errOut)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("rewynd %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return m
}

// getJSON serves a GET that must answer 200 JSON, and decodes it.
func getJSON(t *testing.T, h http.Handler, target string) map[string]any {
	t.Helper()
	rec := send(h, "GET", target, nil, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET %s: status %d, Content-Type %q, Cache-Control %q: %s", target, rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"), rec.Body)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// without is m without the keys named.
func without(m map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

// equalJSON fails unless got and want encode to the same JSON value.
func equalJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	if g, w := mustJSON(t, got), mustJSON(t, want); g != w {
		t.Errorf("%s differs:\n got %s\nwant %s", what, g, w)
	}
}

// computedOver is stats.ComputeOpts over the rows `rewynd stats` reads for a scope, as JSON.
func computedOver(t *testing.T, st *store.Store, o store.ListOptions, split bool) any {
	t.Helper()
	reqs, err := st.ListRequests(o)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	_ = json.Unmarshal([]byte(mustJSON(t, stats.ComputeOpts(reqs, stats.Opts{SplitByService: split}))), &v)
	return v
}

// TestStatsEqualsRewyndStats is AC-1 with the split reading on the card: every top-level figure
// of GET /api/v1/stats equals the real `rewynd stats --json` (whole buffer, --last 100,
// --service) over the same rows. Unsplit, the endpoints are equal too. Split, because more than
// one entry service is in scope, the endpoints equal stats.ComputeOpts with SplitByService over
// the same rows, and summed by method and route they are the CLI's endpoints.
func TestStatsEqualsRewyndStats(t *testing.T) {
	f := newLoadFixture(t, 260, "gateway", "billing", "orders")
	h := New(f.opts)
	cases := []struct {
		name, query string
		cli         []string
		split       bool
		list        store.ListOptions
		scope       string
	}{
		{"whole buffer", "", []string{"stats", "--json"}, true, store.ListOptions{Limit: 1000}, `{}`},
		{"last 100", "?last=100", []string{"stats", "--last", "100", "--json"}, true, store.ListOptions{Limit: 100}, `{"last":100}`},
		{"one service", "?service=billing", []string{"stats", "--service", "billing", "--json"}, false,
			store.ListOptions{Limit: 1000, EntryServices: []string{"billing"}}, `{"services":["billing"]}`},
		{"two services, last 50", "?service=orders&service=gateway&last=50", []string{"stats", "--service", "orders,gateway", "--last", "50", "--json"}, true,
			store.ListOptions{Limit: 50, EntryServices: []string{"orders", "gateway"}}, `{"services":["gateway","orders"],"last":50}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			api := getJSON(t, h, "/api/v1/stats"+c.query)
			cli := f.rewyndJSON(t, c.cli...)
			if api["split_by_service"] != c.split || api["api_version"] != float64(1) || mustJSON(t, api["scope"]) != mustJSON(t, json.RawMessage(c.scope)) {
				t.Fatalf("split_by_service %v, api_version %v, scope %s; want split %v, scope %s", api["split_by_service"], api["api_version"], mustJSON(t, api["scope"]), c.split, c.scope)
			}
			if ms, ok := api["compute_ms"].(float64); !ok || ms < 0 {
				t.Errorf("compute_ms = %v, want a number of milliseconds", api["compute_ms"])
			}
			got := api["stats"].(map[string]any)
			if got["total"] == float64(0) {
				t.Fatal("the scope is empty; the comparison would prove nothing")
			}
			// --service output carries the scope beside the figures; the API carries it in its
			// envelope, as the same stats.Scope.
			if sc, ok := cli["scope"]; ok {
				var a, b stats.Scope
				_ = json.Unmarshal([]byte(mustJSON(t, sc)), &a)
				_ = json.Unmarshal([]byte(mustJSON(t, api["scope"])), &b)
				if !stats.SameScope(&a, &b) {
					t.Errorf("CLI scope %s, API scope %s", mustJSON(t, sc), mustJSON(t, api["scope"]))
				}
			}
			cliStats := without(cli, "scope")
			equalJSON(t, "top-level figures", without(got, "endpoints"), without(cliStats, "endpoints"))
			if !c.split {
				equalJSON(t, "endpoints", got["endpoints"], cliStats["endpoints"])
				return
			}
			equalJSON(t, "split endpoints", got["endpoints"], computedOver(t, f.st, c.list, true).(map[string]any)["endpoints"])
			equalJSON(t, "split endpoints summed by method and route", summed(t, got["endpoints"]), summed(t, cliStats["endpoints"]))
			services := map[string]bool{}
			for _, e := range got["endpoints"].([]any) {
				services[e.(map[string]any)["service"].(string)] = true
			}
			if len(services) < 2 {
				t.Errorf("split endpoints carry services %v, want more than one", services)
			}
		})
	}
}

// TestStatsUnsplitForOneServiceEqualsRewyndStats is AC-1 when one entry service is recorded:
// the response is not split, and all of it, endpoints included, equals `rewynd stats --json`
// and `rewynd stats --last 100 --json`.
func TestStatsUnsplitForOneServiceEqualsRewyndStats(t *testing.T) {
	f := newLoadFixture(t, 230, "api")
	h := New(f.opts)
	for query, args := range map[string][]string{"": {"stats", "--json"}, "?last=100": {"stats", "--last", "100", "--json"}} {
		api := getJSON(t, h, "/api/v1/stats"+query)
		if api["split_by_service"] != false {
			t.Fatalf("%q: split_by_service = %v with one entry service", query, api["split_by_service"])
		}
		equalJSON(t, "stats"+query, api["stats"], f.rewyndJSON(t, args...))
		for _, e := range api["stats"].(map[string]any)["endpoints"].([]any) {
			if _, ok := e.(map[string]any)["service"]; ok {
				t.Fatalf("%q: an unsplit endpoint carries a service: %v", query, e)
			}
		}
	}
}

// TestStatsOfAnEmptyBuffer: with nothing recorded the figures are `rewynd stats --json`'s zeros,
// with no endpoints, no slowest requests and a latency spread of 28 empty buckets, so the page
// can show its empty state.
func TestStatsOfAnEmptyBuffer(t *testing.T) {
	f := newFixture(t)
	t.Setenv("REWYND_HOME", f.opts.DataDir)
	api := getJSON(t, New(f.opts), "/api/v1/stats")
	equalJSON(t, "empty figures", api["stats"], f.rewyndJSON(t, "stats", "--json"))
	if api["split_by_service"] != false || mustJSON(t, api["max_request_ids"]) != "[]" || api["stats"].(map[string]any)["total"] != float64(0) {
		t.Errorf("empty buffer: %s", mustJSON(t, api))
	}
	equalJSON(t, "empty latency_histogram", api["latency_histogram"], latencyHistogram{})
	if got := mustJSON(t, api["latency_histogram"]); got != `{"buckets":[`+strings.TrimSuffix(strings.Repeat("0,", histogramBuckets), ",")+`],"p95_bucket":0}` {
		t.Errorf("empty latency_histogram = %s", got)
	}
}

// TestStatsNeverWaitForAWriter is NFR-011 for the load figures: while a WriteBatch holds the
// store's write mutex, blocked behind another process's write lock, both ways of listing them
// (one pass over the query spans for the whole buffer, the rows' own ids for the last 5) still
// answer at once, because they only read through the pool.
func TestStatsNeverWaitForAWriter(t *testing.T) {
	f := newLoadFixture(t, 40, "gateway", "billing")
	raw, err := sql.Open("sqlite", f.opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn, err := raw.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	writing := make(chan error, 1)
	go func() {
		id := "ffff0000000000000000000000000009"
		writing <- f.st.WriteBatch(store.Batch{Requests: []model.Request{{ID: id, TraceID: id, Service: "gateway", StartedAt: 9e18}}})
	}()
	select {
	case err := <-writing:
		t.Fatalf("WriteBatch finished while another process held the write lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	h := New(f.opts)
	for _, target := range []string{"/api/v1/stats", "/api/v1/stats?last=5", "/api/v1/stats?service=billing"} {
		start := time.Now()
		if rec := send(h, "GET", target, nil, ""); rec.Code != http.StatusOK || time.Since(start) > time.Second {
			t.Errorf("%s during a blocked write: status %d after %v; want 200 at once", target, rec.Code, time.Since(start))
		}
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := <-writing; err != nil {
		t.Fatalf("the write after the lock was released: %v", err)
	}
}

// summed adds split endpoints up by method and route: count, errors, the largest max_ms and
// whether any is N+1.
func summed(t *testing.T, endpoints any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, raw := range endpoints.([]any) {
		e := raw.(map[string]any)
		k := e["method"].(string) + " " + e["route"].(string)
		s := out[k]
		if s == nil {
			s = map[string]any{"count": 0.0, "errors": 0.0, "max_ms": 0.0, "n_plus_one": false}
			out[k] = s
		}
		s["count"] = s["count"].(float64) + e["count"].(float64)
		s["errors"] = s["errors"].(float64) + e["errors"].(float64)
		s["max_ms"] = max(s["max_ms"].(float64), e["max_ms"].(float64))
		s["n_plus_one"] = s["n_plus_one"].(bool) || e["n_plus_one"] == true
	}
	return out
}

// TestStatsMaxRequestIDs is AC-1's max_request_ids: one entry per endpoint, in the endpoints'
// order, naming a request of that endpoint whose duration is its max_ms; the newest one when
// several tie. Split, each entry names its service.
func TestStatsMaxRequestIDs(t *testing.T) {
	f := newLoadFixture(t, 260, "gateway", "billing", "orders")
	// Two more /health requests of gateway tie at a duration above every other: the newer wins.
	tie := []model.Request{
		{ID: "eeee0000000000000000000000000001", TraceID: "eeee0000000000000000000000000001", Service: "gateway", Kind: model.KindHTTP, Method: "GET", Path: "/health", Route: "/health", StatusCode: 200, StartedAt: 1_761_700_000e9, DurationMs: 5000},
		{ID: "eeee0000000000000000000000000002", TraceID: "eeee0000000000000000000000000002", Service: "gateway", Kind: model.KindHTTP, Method: "GET", Path: "/health", Route: "/health", StatusCode: 200, StartedAt: 1_761_700_001e9, DurationMs: 5000},
	}
	if err := f.st.WriteBatch(store.Batch{Requests: tie}); err != nil {
		t.Fatal(err)
	}
	reqs, err := f.st.ListRequests(store.ListOptions{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]model.Request{}
	for _, r := range reqs {
		byID[r.ID] = r
	}
	h := New(f.opts)
	for query, split := range map[string]bool{"": true, "?service=gateway": false} {
		api := getJSON(t, h, "/api/v1/stats"+query)
		endpoints, ids := api["stats"].(map[string]any)["endpoints"].([]any), api["max_request_ids"].([]any)
		if len(ids) != len(endpoints) || len(ids) == 0 {
			t.Fatalf("%q: %d max_request_ids for %d endpoints", query, len(ids), len(endpoints))
		}
		for i, raw := range ids {
			m, e := raw.(map[string]any), endpoints[i].(map[string]any)
			r, ok := byID[m["id"].(string)]
			route := r.Route
			if route == "" {
				route = r.Path
			}
			if !ok || m["method"] != e["method"] || m["route"] != e["route"] || m["service"] != e["service"] ||
				r.Method != e["method"] || route != e["route"] || r.DurationMs != e["max_ms"] {
				t.Errorf("%q: max_request_ids[%d] = %v (request %+v) for endpoint %v", query, i, m, r, e)
			}
			if split && (r.Service != m["service"] || m["service"] == nil) {
				t.Errorf("%q: max_request_ids[%d] = %v, want its endpoint's service %v", query, i, m, e["service"])
			}
			if !split && m["service"] != nil {
				t.Errorf("%q: an unsplit max_request_ids entry names a service: %v", query, m)
			}
			if e["route"] == "/health" && (m["service"] == "gateway" || !split) && m["id"] != tie[1].ID {
				t.Errorf("%q: gateway's GET /health names %v, want the newer of the tied requests, %s", query, m["id"], tie[1].ID)
			}
		}
	}
}

// TestStatsParameters is NFR-009 for the load scope (Technical Design §6.1): service is
// repeatable, at most 50 values of 1 to 256 characters of text, each recorded; last is a whole
// number from 1 to the capacity, given once; nothing else is taken. Every refusal is a one-line
// 400 naming the parameter, and never repeats the value.
func TestStatsParameters(t *testing.T) {
	f := newLoadFixture(t, 30, "api", strings.Repeat("s", 256))
	// A service that only ran inside a trace is recorded, though it served no flow.
	if err := f.st.WriteBatch(store.Batch{Spans: []model.Span{{SpanID: "s-db", RequestID: f.firstID(t), TraceID: f.firstID(t), Type: model.SpanInternal, StartedAt: 1, Attributes: map[string]any{"service.name": "postgres"}}}}); err != nil {
		t.Fatal(err)
	}
	h := New(f.opts)
	many := url.Values{}
	for i := range 51 {
		many.Add("service", fmt.Sprintf("s%d", i))
	}
	for _, c := range []struct {
		query, param string // param "" means 200
	}{
		{"last=1", ""},
		{"last=1000", ""},
		{"last=007", ""},
		{"service=api", ""},
		{"service=api&service=api", ""},
		{"service=" + strings.Repeat("s", 256), ""},
		{"service=postgres", ""},
		{"unknown=1", "query"},
		{"last=5&limit=2", "query"},
		{"last=%zz", "query"},
		{"last=0", "last"},
		{"last=-1", "last"},
		{"last=1001", "last"},
		{"last=99999999999999999999", "last"},
		{"last=abc", "last"},
		{"last=1.5", "last"},
		{"last=+5", "last"},
		{"last=", "last"},
		{"last=5&last=6", "last"},
		{"service=", "service"},
		{"service=" + strings.Repeat("s", 257), "service"},
		{"service=%ff", "service"},
		{"service=a%00b", "service"},
		{"service=a%0Ab", "service"},
		{"service=nosuch", "service"},
		{"service=api&service=nosuch", "service"},
		{many.Encode(), "service"},
	} {
		rec := send(h, "GET", "/api/v1/stats?"+c.query, nil, "")
		if c.param == "" {
			if rec.Code != http.StatusOK {
				t.Errorf("%.60s: status %d, want 200: %s", c.query, rec.Code, rec.Body)
			}
			continue
		}
		p := decodeProblem(t, rec, http.StatusBadRequest, "invalid-parameter")
		if p["param"] != c.param {
			t.Errorf("%.60s: param %v, want %s", c.query, p["param"], c.param)
		}
		if d := p["detail"].(string); strings.Contains(d, "nosuch") || strings.Contains(d, "sss") {
			t.Errorf("%.60s: the detail %q repeats the value", c.query, d)
		}
	}
	// A recorded service that served no flow has empty figures, not an error.
	if s := getJSON(t, h, "/api/v1/stats?service=postgres")["stats"].(map[string]any); s["total"] != float64(0) {
		t.Errorf("service=postgres: total %v, want 0", s["total"])
	}
}

func (f *fixture) firstID(t *testing.T) string {
	t.Helper()
	reqs, err := f.st.ListRequests(store.ListOptions{Limit: 1})
	if err != nil || len(reqs) == 0 {
		t.Fatalf("no request: %v", err)
	}
	return reqs[0].ID
}

// TestStatsRefusals: the load endpoints sit behind the dashboard's guards (threats T1, T2) and
// answer a store that cannot be read with 503 store-unavailable, never empty figures (REQ-073).
func TestStatsRefusals(t *testing.T) {
	f := newLoadFixture(t, 10, "api")
	h := New(f.opts)
	for _, target := range []string{"/api/v1/stats", "/api/v1/baselines", "/api/v1/baselines/x/compare"} {
		decodeProblem(t, send(h, "GET", target, http.Header{"Host": {"attacker.example:4319"}}, ""), http.StatusForbidden, "forbidden")
		decodeProblem(t, send(h, "GET", target, http.Header{"Origin": {"https://attacker.example"}}, ""), http.StatusForbidden, "forbidden")
		decodeProblem(t, send(h, "GET", target, http.Header{"Sec-Fetch-Site": {"same-site"}}, ""), http.StatusForbidden, "forbidden")
		if rec := send(h, "OPTIONS", target, nil, ""); rec.Code != http.StatusForbidden || rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("OPTIONS %s: status %d, CORS %q", target, rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
		}
	}
	if rec := send(h, "POST", "/api/v1/stats", http.Header{"Origin": {"http://" + testUIAddr}}, ""); rec.Code != http.StatusForbidden && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/v1/stats: status %d, want a refusal", rec.Code)
	}
	if rec := send(h, "PUT", "/api/v1/stats", nil, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT /api/v1/stats: status %d, want 405", rec.Code)
	}

	f.st.Close()
	p := decodeProblem(t, send(h, "GET", "/api/v1/stats", nil, ""), http.StatusServiceUnavailable, "store-unavailable")
	if p["db_path"] != f.opts.DBPath {
		t.Errorf("db_path = %v, want %s", p["db_path"], f.opts.DBPath)
	}
}

// TestLatencyHistogram is the latency spread's bucketing: bucket(d) = min(27, floor(log10(d+1) /
// log10(max_ms+1) × 28)) over the scope's flows, with p95_bucket the bucket of p95_ms.
func TestLatencyHistogram(t *testing.T) {
	flows := func(durations ...float64) []model.Request {
		reqs := make([]model.Request, len(durations))
		for i, d := range durations {
			reqs[i] = model.Request{ID: fmt.Sprintf("%032x", i+1), DurationMs: d}
		}
		return reqs
	}
	repeat := func(d float64, n int) []float64 {
		out := make([]float64, n)
		for i := range out {
			out[i] = d
		}
		return out
	}
	at := func(counts map[int]int) (b [histogramBuckets]int) {
		for i, n := range counts {
			b[i] = n
		}
		return b
	}
	for _, c := range []struct {
		name      string
		durations []float64
		want      [histogramBuckets]int
		p95       int
	}{
		{"nothing recorded: 28 zeros and p95 in the first", nil, [histogramBuckets]int{}, 0},
		{"a max of 0: every flow in the first", repeat(0, 5), at(map[int]int{0: 5}), 0},
		{"all equal: every flow is the max, in the last", repeat(40, 3), at(map[int]int{27: 3}), 27},
		// Over a max of 999 ms, log10(d+1)/3: 9 ms is 1/3 of the way (bucket 9), 99 ms 2/3 (18),
		// and 0 ms the first. Of 21 flows, stats' p95 is the one at index int(0.95 × 21) = 19 in
		// duration order: the 99 ms flow.
		{"the max in the last, p95's bucket highlighted", append(append(repeat(9, 18), 0, 99), 999), at(map[int]int{0: 1, 9: 18, 18: 1, 27: 1}), 18},
		{"sub-millisecond flows", []float64{0.25, 0.5, 1}, at(map[int]int{9: 1, 16: 1, 27: 1}), 27},
	} {
		t.Run(c.name, func(t *testing.T) {
			reqs := flows(c.durations...)
			s := stats.Compute(reqs)
			h := latencyHistogramOf(reqs, s.Latency)
			if h.Buckets != c.want || h.P95Bucket != c.p95 {
				t.Errorf("max %v, p95 %v: buckets %v, p95_bucket %d; want %v, %d", s.Latency.Max, s.Latency.P95, h.Buckets, h.P95Bucket, c.want, c.p95)
			}
			total := 0
			for _, n := range h.Buckets {
				total += n
			}
			if total != s.Total {
				t.Errorf("the buckets hold %d flows, the scope %d", total, s.Total)
			}
		})
	}
}

// TestStatsLatencyHistogram: GET /api/v1/stats carries the scope's latency spread beside stats,
// the same whether the figures are split or not, holding every flow in scope.
func TestStatsLatencyHistogram(t *testing.T) {
	f := newLoadFixture(t, 260, "gateway", "billing", "orders")
	h := New(f.opts)
	for query, split := range map[string]bool{"": true, "?service=billing": false, "?service=gateway&last=100": false, "?last=100": true} {
		api := getJSON(t, h, "/api/v1/stats"+query)
		if api["split_by_service"] != split {
			t.Fatalf("%q: split_by_service %v, want %v", query, api["split_by_service"], split)
		}
		reqs, err := f.st.ListRequests(store.ListOptions{Limit: map[string]int{"": 1000, "?service=billing": 1000, "?service=gateway&last=100": 100, "?last=100": 100}[query],
			EntryServices: map[string][]string{"?service=billing": {"billing"}, "?service=gateway&last=100": {"gateway"}}[query]})
		if err != nil {
			t.Fatal(err)
		}
		equalJSON(t, query+" latency_histogram", api["latency_histogram"], latencyHistogramOf(reqs, stats.Compute(reqs).Latency))
	}
	// One computation holds both readings, and they share the spread.
	res, err := newServer(f.opts).newLoadAPI().computeStats(loadScope{})
	if err != nil {
		t.Fatal(err)
	}
	if res.split.hist != res.unsplit.hist {
		t.Errorf("split %v and unsplit %v spreads differ", res.split.hist, res.unsplit.hist)
	}
}

// TestStatsGoldens pins the JSON the frontend's contract test decodes (Technical Design §6.3).
// compute_ms differs per run, so the golden holds a fixed value in its place.
func TestStatsGoldens(t *testing.T) {
	f := newLoadFixture(t, 12, "gateway", "billing")
	h := New(f.opts)
	golden(t, "stats.json", scrubbed(send(h, "GET", "/api/v1/stats", nil, "")), f, "")
	golden(t, "stats-scoped.json", scrubbed(send(h, "GET", "/api/v1/stats?service=billing&last=5", nil, "")), f, "")
	golden(t, "stats-invalid-parameter.json", scrubbed(send(h, "GET", "/api/v1/stats?last=0", nil, "")), f, "")
}

var (
	computeMs = regexp.MustCompile(`"compute_ms":[0-9.eE+-]+`)
	savedAt   = regexp.MustCompile(`"saved_at":"[^"]*"`)
)

// scrubbed is a response with its per-run values replaced: compute_ms by 1.5, and the saved
// time of a baseline the API just wrote by a fixed time.
func scrubbed(rec *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	body := computeMs.ReplaceAll(rec.Body.Bytes(), []byte(`"compute_ms":1.5`))
	body = savedAt.ReplaceAll(body, []byte(`"saved_at":"2026-10-28T12:00:00Z"`))
	out := httptest.NewRecorder()
	for k, v := range rec.Header() {
		out.Header()[k] = v
	}
	out.WriteHeader(rec.Code)
	_, _ = out.Write(body)
	return out
}
