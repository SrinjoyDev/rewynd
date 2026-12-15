package stats

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

func TestComputeAggregates(t *testing.T) {
	reqs := []model.Request{
		{Method: "POST", Route: "/orders", StatusCode: 500, Error: true, DurationMs: 1200, StartedAt: 0, EndedAt: 1_200_000_000,
			Detections: []model.Detection{{Type: model.DetectNPlusOne}}},
		{Method: "POST", Route: "/orders", StatusCode: 201, DurationMs: 200, StartedAt: 1_000_000_000, EndedAt: 1_200_000_000},
		{Method: "GET", Route: "/users", StatusCode: 200, DurationMs: 20, StartedAt: 2_000_000_000, EndedAt: 2_020_000_000},
		{Method: "GET", Route: "/users", StatusCode: 200, DurationMs: 40, StartedAt: 3_000_000_000, EndedAt: 3_040_000_000},
	}
	s := Compute(reqs)

	if s.Total != 4 {
		t.Fatalf("total = %d, want 4", s.Total)
	}
	if s.Errors != 1 || s.ServerErrors != 1 {
		t.Errorf("errors = %d (5xx %d), want 1/1", s.Errors, s.ServerErrors)
	}
	if s.ErrorRate < 0.24 || s.ErrorRate > 0.26 {
		t.Errorf("error rate = %.3f, want ~0.25", s.ErrorRate)
	}
	if s.NPlusOne != 1 {
		t.Errorf("n+1 = %d, want 1", s.NPlusOne)
	}
	if s.Slow != 1 { // the 1200ms request
		t.Errorf("slow = %d, want 1", s.Slow)
	}
	if s.Latency.Max != 1200 {
		t.Errorf("max latency = %.0f, want 1200", s.Latency.Max)
	}
	// The worst endpoint (highest error rate) must sort first.
	if len(s.Endpoints) != 2 || s.Endpoints[0].Route != "/orders" {
		t.Fatalf("endpoints not ranked worst-first: %+v", s.Endpoints)
	}
	if !s.Endpoints[0].NPlusOne || s.Endpoints[0].ErrorRate != 0.5 {
		t.Errorf("/orders endpoint = %+v, want N+1 + 0.5 error rate", s.Endpoints[0])
	}
	if s.ReqPerSec <= 0 {
		t.Errorf("req/sec = %.3f, want > 0", s.ReqPerSec)
	}
}

func TestComputeEmpty(t *testing.T) {
	s := Compute(nil)
	if s.Total != 0 || len(s.Endpoints) != 0 || s.ReqPerSec != 0 {
		t.Errorf("empty stats not zero: %+v", s)
	}
}

func TestPercentilesNearestRank(t *testing.T) {
	p := percentiles([]float64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100})
	if p.P50 != 60 || p.Max != 100 {
		t.Errorf("p50=%.0f max=%.0f, want 60/100", p.P50, p.Max)
	}
}

func TestCompare(t *testing.T) {
	base := Stats{Total: 10, ErrorRate: 0.5, Latency: Percentiles{P95: 340},
		Endpoints: []Endpoint{
			{Method: "POST", Route: "/orders", P95Ms: 340, ErrorRate: 0.5},
			{Method: "GET", Route: "/old", P95Ms: 10, ErrorRate: 0},
		}}
	cur := Stats{Total: 12, ErrorRate: 0.0, Latency: Percentiles{P95: 120},
		Endpoints: []Endpoint{
			{Method: "POST", Route: "/orders", P95Ms: 120, ErrorRate: 0},
			{Method: "GET", Route: "/new", P95Ms: 5, ErrorRate: 0},
		}}
	d := Compare(base, cur)

	byKey := map[string]EndpointDelta{}
	for _, e := range d.Endpoints {
		byKey[e.Method+" "+e.Route] = e
	}
	if o := byKey["POST /orders"]; o.BaseP95 != 340 || o.CurP95 != 120 || o.BaseErrRate != 0.5 || o.CurErrRate != 0 {
		t.Errorf("/orders delta wrong: %+v", o)
	}
	if !byKey["GET /new"].New {
		t.Errorf("/new should be flagged New")
	}
	if !byKey["GET /old"].Gone {
		t.Errorf("/old should be flagged Gone")
	}
}

// Two services serving GET /health: split, they stay two endpoints, each carrying its service
// and its own figures; unsplit, they merge into one endpoint with no service, as Compute does.
func TestComputeOptsSplitByService(t *testing.T) {
	reqs := []model.Request{
		{Service: "gateway", Method: "GET", Route: "/health", StatusCode: 200, DurationMs: 2, StartedAt: 3_000_000_000, EndedAt: 3_002_000_000},
		{Service: "billing", Method: "GET", Route: "/health", StatusCode: 500, Error: true, DurationMs: 30, StartedAt: 2_000_000_000, EndedAt: 2_030_000_000},
		{Service: "gateway", Method: "GET", Route: "/health", StatusCode: 200, DurationMs: 4, StartedAt: 1_000_000_000, EndedAt: 1_004_000_000},
		{Service: "billing", Method: "POST", Path: "/charge", StatusCode: 201, DurationMs: 80, StartedAt: 0, EndedAt: 80_000_000},
	}

	split := ComputeOpts(reqs, Opts{SplitByService: true})
	got := map[string]Endpoint{}
	for _, e := range split.Endpoints {
		got[e.Service+" "+e.Method+" "+e.Route] = e
	}
	if len(split.Endpoints) != 3 || len(got) != 3 {
		t.Fatalf("split endpoints = %+v, want gateway GET /health, billing GET /health, billing POST /charge", split.Endpoints)
	}
	if g := got["gateway GET /health"]; g.Count != 2 || g.Errors != 0 || g.MaxMs != 4 {
		t.Errorf("gateway GET /health = %+v, want 2 requests, no errors, max 4ms", g)
	}
	if b := got["billing GET /health"]; b.Count != 1 || b.Errors != 1 || b.ErrorRate != 1 || b.MaxMs != 30 {
		t.Errorf("billing GET /health = %+v, want 1 request, 1 error, max 30ms", b)
	}
	if c := got["billing POST /charge"]; c.Count != 1 { // the path stands in for a missing route
		t.Errorf("billing POST /charge = %+v", c)
	}
	if split.Total != 4 || split.Errors != 1 || split.Latency.Max != 80 {
		t.Errorf("split totals = %+v, want the same totals as unsplit", split)
	}
	b, err := json.Marshal(split.Endpoints[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"service":"billing"`) {
		t.Errorf("a split endpoint must carry its service: %s", b)
	}

	unsplit := ComputeOpts(reqs, Opts{})
	if !reflect.DeepEqual(unsplit, Compute(reqs)) {
		t.Errorf("Compute must equal ComputeOpts with no options:\n%+v\n%+v", Compute(reqs), unsplit)
	}
	if len(unsplit.Endpoints) != 2 || unsplit.Endpoints[0].Route != "/health" || unsplit.Endpoints[0].Count != 3 {
		t.Fatalf("unsplit endpoints = %+v, want GET /health (3) merged across services, then POST /charge", unsplit.Endpoints)
	}
	if split.Total != unsplit.Total || split.Latency != unsplit.Latency || split.ReqPerSec != unsplit.ReqPerSec {
		t.Errorf("splitting changed the totals: split %+v, unsplit %+v", split, unsplit)
	}
	b, err = json.Marshal(unsplit)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"service"`) {
		t.Errorf("an unsplit summary must not carry a service field: %s", b)
	}
}

// Compare on endpoints without a service must print exactly what it printed before endpoints
// carried one. The expected bytes were produced by Compare at 8071337, the base of REWYND-011.
func TestCompareUnsplitIsByteIdentical(t *testing.T) {
	base := Stats{Total: 9, WindowMs: 4000, ReqPerSec: 2.25, Errors: 3, ErrorRate: 1.0 / 3, ServerErrors: 2, ClientErrors: 1, FailedJobs: 1, NPlusOne: 1, Slow: 1,
		Latency: Percentiles{P50: 40, P95: 340, P99: 1200, Max: 1200},
		Endpoints: []Endpoint{
			{Method: "POST", Route: "/api/orders", Count: 4, Errors: 2, ErrorRate: 0.5, P95Ms: 340, MaxMs: 1200, NPlusOne: true},
			{Method: "GET", Route: "/health", Count: 3, P95Ms: 2, MaxMs: 3},
			{Method: "GET", Route: "/api/old", Count: 1, P95Ms: 10, MaxMs: 10},
			{Method: "process", Route: "email.send", Count: 1, Errors: 1, ErrorRate: 1, P95Ms: 40, MaxMs: 40},
		}}
	cur := Stats{Total: 12, WindowMs: 3000, ReqPerSec: 4, Errors: 1, ErrorRate: 1.0 / 12, ServerErrors: 1,
		Latency: Percentiles{P50: 20, P95: 120, P99: 130, Max: 130},
		Endpoints: []Endpoint{
			{Method: "GET", Route: "/health", Count: 5, P95Ms: 1, MaxMs: 2},
			{Method: "POST", Route: "/api/orders", Count: 6, Errors: 1, ErrorRate: 1.0 / 6, P95Ms: 120, MaxMs: 130},
			{Method: "PUT", Route: "/api/orders", Count: 1, P95Ms: 50, MaxMs: 50},
		}}
	cases := []struct {
		name      string
		base, cur Stats
		want      string
	}{
		{"changed, new and gone", base, cur,
			`{"base":{"total":9,"window_ms":4000,"req_per_sec":2.25,"errors":3,"error_rate":0.3333333333333333,"server_errors_5xx":2,"client_errors_4xx":1,"failed_jobs":1,"n_plus_one":1,"slow":1,"latency":{"p50_ms":40,"p95_ms":340,"p99_ms":1200,"max_ms":1200},"endpoints":[{"method":"POST","route":"/api/orders","count":4,"errors":2,"error_rate":0.5,"p95_ms":340,"max_ms":1200,"n_plus_one":true},{"method":"GET","route":"/health","count":3,"errors":0,"error_rate":0,"p95_ms":2,"max_ms":3},{"method":"GET","route":"/api/old","count":1,"errors":0,"error_rate":0,"p95_ms":10,"max_ms":10},{"method":"process","route":"email.send","count":1,"errors":1,"error_rate":1,"p95_ms":40,"max_ms":40}]},"cur":{"total":12,"window_ms":3000,"req_per_sec":4,"errors":1,"error_rate":0.08333333333333333,"server_errors_5xx":1,"client_errors_4xx":0,"failed_jobs":0,"n_plus_one":0,"slow":0,"latency":{"p50_ms":20,"p95_ms":120,"p99_ms":130,"max_ms":130},"endpoints":[{"method":"GET","route":"/health","count":5,"errors":0,"error_rate":0,"p95_ms":1,"max_ms":2},{"method":"POST","route":"/api/orders","count":6,"errors":1,"error_rate":0.16666666666666666,"p95_ms":120,"max_ms":130},{"method":"PUT","route":"/api/orders","count":1,"errors":0,"error_rate":0,"p95_ms":50,"max_ms":50}]},"endpoints":[{"method":"GET","route":"/health","base_p95_ms":2,"cur_p95_ms":1,"base_error_rate":0,"cur_error_rate":0},{"method":"POST","route":"/api/orders","base_p95_ms":340,"cur_p95_ms":120,"base_error_rate":0.5,"cur_error_rate":0.16666666666666666},{"method":"PUT","route":"/api/orders","base_p95_ms":0,"cur_p95_ms":50,"base_error_rate":0,"cur_error_rate":0,"new":true},{"method":"GET","route":"/api/old","base_p95_ms":10,"cur_p95_ms":0,"base_error_rate":0,"cur_error_rate":0,"gone":true},{"method":"process","route":"email.send","base_p95_ms":40,"cur_p95_ms":0,"base_error_rate":1,"cur_error_rate":0,"gone":true}]}`},
		{"all gone", base, Stats{},
			`{"base":{"total":9,"window_ms":4000,"req_per_sec":2.25,"errors":3,"error_rate":0.3333333333333333,"server_errors_5xx":2,"client_errors_4xx":1,"failed_jobs":1,"n_plus_one":1,"slow":1,"latency":{"p50_ms":40,"p95_ms":340,"p99_ms":1200,"max_ms":1200},"endpoints":[{"method":"POST","route":"/api/orders","count":4,"errors":2,"error_rate":0.5,"p95_ms":340,"max_ms":1200,"n_plus_one":true},{"method":"GET","route":"/health","count":3,"errors":0,"error_rate":0,"p95_ms":2,"max_ms":3},{"method":"GET","route":"/api/old","count":1,"errors":0,"error_rate":0,"p95_ms":10,"max_ms":10},{"method":"process","route":"email.send","count":1,"errors":1,"error_rate":1,"p95_ms":40,"max_ms":40}]},"cur":{"total":0,"window_ms":0,"req_per_sec":0,"errors":0,"error_rate":0,"server_errors_5xx":0,"client_errors_4xx":0,"failed_jobs":0,"n_plus_one":0,"slow":0,"latency":{"p50_ms":0,"p95_ms":0,"p99_ms":0,"max_ms":0},"endpoints":null},"endpoints":[{"method":"POST","route":"/api/orders","base_p95_ms":340,"cur_p95_ms":0,"base_error_rate":0.5,"cur_error_rate":0,"gone":true},{"method":"GET","route":"/health","base_p95_ms":2,"cur_p95_ms":0,"base_error_rate":0,"cur_error_rate":0,"gone":true},{"method":"GET","route":"/api/old","base_p95_ms":10,"cur_p95_ms":0,"base_error_rate":0,"cur_error_rate":0,"gone":true},{"method":"process","route":"email.send","base_p95_ms":40,"cur_p95_ms":0,"base_error_rate":1,"cur_error_rate":0,"gone":true}]}`},
		{"all new", Stats{}, cur,
			`{"base":{"total":0,"window_ms":0,"req_per_sec":0,"errors":0,"error_rate":0,"server_errors_5xx":0,"client_errors_4xx":0,"failed_jobs":0,"n_plus_one":0,"slow":0,"latency":{"p50_ms":0,"p95_ms":0,"p99_ms":0,"max_ms":0},"endpoints":null},"cur":{"total":12,"window_ms":3000,"req_per_sec":4,"errors":1,"error_rate":0.08333333333333333,"server_errors_5xx":1,"client_errors_4xx":0,"failed_jobs":0,"n_plus_one":0,"slow":0,"latency":{"p50_ms":20,"p95_ms":120,"p99_ms":130,"max_ms":130},"endpoints":[{"method":"GET","route":"/health","count":5,"errors":0,"error_rate":0,"p95_ms":1,"max_ms":2},{"method":"POST","route":"/api/orders","count":6,"errors":1,"error_rate":0.16666666666666666,"p95_ms":120,"max_ms":130},{"method":"PUT","route":"/api/orders","count":1,"errors":0,"error_rate":0,"p95_ms":50,"max_ms":50}]},"endpoints":[{"method":"GET","route":"/health","base_p95_ms":0,"cur_p95_ms":1,"base_error_rate":0,"cur_error_rate":0,"new":true},{"method":"POST","route":"/api/orders","base_p95_ms":0,"cur_p95_ms":120,"base_error_rate":0,"cur_error_rate":0.16666666666666666,"new":true},{"method":"PUT","route":"/api/orders","base_p95_ms":0,"cur_p95_ms":50,"base_error_rate":0,"cur_error_rate":0,"new":true}]}`},
		{"both empty", Stats{}, Stats{},
			`{"base":{"total":0,"window_ms":0,"req_per_sec":0,"errors":0,"error_rate":0,"server_errors_5xx":0,"client_errors_4xx":0,"failed_jobs":0,"n_plus_one":0,"slow":0,"latency":{"p50_ms":0,"p95_ms":0,"p99_ms":0,"max_ms":0},"endpoints":null},"cur":{"total":0,"window_ms":0,"req_per_sec":0,"errors":0,"error_rate":0,"server_errors_5xx":0,"client_errors_4xx":0,"failed_jobs":0,"n_plus_one":0,"slow":0,"latency":{"p50_ms":0,"p95_ms":0,"p99_ms":0,"max_ms":0},"endpoints":null},"endpoints":null}`},
	}
	for _, c := range cases {
		got, err := json.Marshal(Compare(c.base, c.cur))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("%s: Compare output changed:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// Split endpoints pair only with the same service: billing's GET /health is compared with
// billing's, and gateway's, absent now, is gone rather than matched to billing's.
func TestComparePairsByService(t *testing.T) {
	base := Stats{Endpoints: []Endpoint{
		{Service: "gateway", Method: "GET", Route: "/health", P95Ms: 2},
		{Service: "billing", Method: "GET", Route: "/health", P95Ms: 30, ErrorRate: 1},
	}}
	cur := Stats{Endpoints: []Endpoint{
		{Service: "billing", Method: "GET", Route: "/health", P95Ms: 12},
		{Service: "orders", Method: "GET", Route: "/health", P95Ms: 5},
	}}
	d := Compare(base, cur)
	want := []EndpointDelta{
		{Service: "billing", Method: "GET", Route: "/health", BaseP95: 30, CurP95: 12, BaseErrRate: 1},
		{Service: "orders", Method: "GET", Route: "/health", CurP95: 5, New: true},
		{Service: "gateway", Method: "GET", Route: "/health", BaseP95: 2, Gone: true},
	}
	if !reflect.DeepEqual(d.Endpoints, want) {
		t.Errorf("endpoint deltas = %+v, want %+v", d.Endpoints, want)
	}
}

// A snapshot keeps the summary's fields at the top level, beside its scope and saved time, so
// the release before snapshots carried a scope reads it as a plain Stats; a file it wrote, with
// no scope, reads back as a snapshot of the whole buffer and all services.
func TestSnapshotIsASupersetOfStats(t *testing.T) {
	st := Stats{Total: 7, ErrorRate: 0.25, Latency: Percentiles{P95: 340},
		Endpoints: []Endpoint{{Method: "GET", Route: "/api/users", Count: 7, P95Ms: 340}}}
	snap := Snapshot{Stats: st, Scope: &Scope{Services: []string{"billing"}, Last: 100}, SavedAt: "2026-10-28T09:30:00Z"}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"total", "latency", "endpoints", "scope", "saved_at"} {
		if _, ok := top[k]; !ok {
			t.Errorf("snapshot JSON has no top-level %q: %s", k, b)
		}
	}
	if string(top["scope"]) != `{"services":["billing"],"last":100}` {
		t.Errorf("scope = %s", top["scope"])
	}

	var old Stats
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatalf("a snapshot must read as a plain Stats: %v", err)
	}
	if !reflect.DeepEqual(old, st) {
		t.Errorf("read as Stats = %+v, want %+v", old, st)
	}

	legacy, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back Snapshot
	if err := json.Unmarshal(legacy, &back); err != nil {
		t.Fatal(err)
	}
	if back.Scope != nil || back.SavedAt != "" || !reflect.DeepEqual(back.Stats, st) {
		t.Errorf("a file without scope = %+v, want the same Stats with no scope", back)
	}
	if b, _ := json.Marshal(Snapshot{Stats: st}); string(b) != string(legacy) {
		t.Errorf("a snapshot with no scope or time must write exactly a Stats:\n got %s\nwant %s", b, legacy)
	}
}
