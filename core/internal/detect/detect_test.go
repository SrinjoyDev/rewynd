package detect

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

func q(norm string) model.Query {
	return model.Query{StatementNormalized: norm, DurationMs: 1}
}

func repeat(norm string, n int) []model.Query {
	out := make([]model.Query, n)
	for i := range out {
		out[i] = q(norm)
	}
	return out
}

func TestNPlusOneFires(t *testing.T) {
	qs := append([]model.Query{q("SELECT id FROM users")}, repeat("SELECT * FROM posts WHERE u=?", 5)...)
	ds := NPlusOne("r1", qs, 5)
	if len(ds) != 1 {
		t.Fatalf("want 1 detection, got %d", len(ds))
	}
	if ds[0].Type != model.DetectNPlusOne {
		t.Fatalf("want n_plus_one, got %s", ds[0].Type)
	}
	if c, _ := ds[0].Evidence["count"].(int); c != 5 {
		t.Fatalf("want count 5, got %d", c)
	}
}

func TestNPlusOneBelowThreshold(t *testing.T) {
	if ds := NPlusOne("r", repeat("SELECT x", 4), 5); len(ds) != 0 {
		t.Fatalf("must not fire below threshold, got %d", len(ds))
	}
}

func TestNPlusOneSkipsEmpty(t *testing.T) {
	if ds := NPlusOne("r", repeat("", 8), 5); len(ds) != 0 {
		t.Fatalf("empty statements must never be N+1, got %d", len(ds))
	}
}

func TestSlowQueries(t *testing.T) {
	qs := []model.Query{
		{Statement: "SELECT 1", DurationMs: 5},
		{Statement: "SELECT slow", DurationMs: 250},
	}
	ds := SlowQueries("r", qs, 0)
	if len(ds) != 1 || ds[0].Type != model.DetectSlowQuery {
		t.Fatalf("want one slow_query, got %+v", ds)
	}
}

func TestSlowRequest(t *testing.T) {
	if ds := SlowRequest("r", 1500, 0); len(ds) != 1 || ds[0].Type != model.DetectSlowRequest {
		t.Fatalf("want slow_request, got %+v", ds)
	}
	if ds := SlowRequest("r", 200, 0); ds != nil {
		t.Fatalf("fast request must not flag, got %+v", ds)
	}
}

func TestNPlusOneRanksByCount(t *testing.T) {
	qs := append(repeat("A", 6), repeat("B", 9)...)
	ds := NPlusOne("r", qs, 5)
	if len(ds) != 2 {
		t.Fatalf("want 2 detections, got %d", len(ds))
	}
	if ds[0].Evidence["count"].(int) < ds[1].Evidence["count"].(int) {
		t.Fatal("detections should be ordered by count desc")
	}
}

// call is one outbound call of the duplicate_outbound tests, started at ms milliseconds.
func call(service, method, url string, status int, ms int64) model.Outbound {
	return model.Outbound{Service: service, Method: method, URL: url, StatusCode: status,
		DurationMs: 10, StartedAt: ms * 1_000_000}
}

const charge = "https://payments.example/v1/charge"

func TestDuplicateOutboundDoublePOST(t *testing.T) {
	r := &model.Request{ID: "r1", Outbound: []model.Outbound{
		call("api", "POST", charge, 201, 1),
		call("api", "POST", charge, 201, 2),
	}}
	ds := DuplicateOutbound(r)
	if len(ds) != 1 {
		t.Fatalf("want 1 detection, got %+v", ds)
	}
	d := ds[0]
	if d.Type != "duplicate_outbound" || d.Severity != "high" || d.RequestID != "r1" {
		t.Errorf("type %q severity %q request %q, want duplicate_outbound, high, r1", d.Type, d.Severity, d.RequestID)
	}
	if want := "Duplicate outbound call — POST https://payments.example/v1/charge ×2"; d.Title != want {
		t.Errorf("title %q, want %q", d.Title, want)
	}
	want := map[string]any{"method": "POST", "url": charge, "count": 2, "statuses": []int{201, 201}, "total_ms": 20.0}
	if !reflect.DeepEqual(d.Evidence, want) {
		t.Errorf("evidence %#v, want %#v", d.Evidence, want)
	}
}

// TestDuplicateOutboundThresholds: POST and PATCH fire at 2 (high), any other method at 3 (warn),
// and calls group only when service, method (missing = GET) and the full URL are all the same.
func TestDuplicateOutboundThresholds(t *testing.T) {
	items := "https://inventory.example/v1/items"
	times := func(n int, method, url string) []model.Outbound {
		out := make([]model.Outbound, n)
		for i := range out {
			out[i] = call("api", method, url, 200, int64(i))
		}
		return out
	}
	for _, tc := range []struct {
		name     string
		calls    []model.Outbound
		severity string // "" means no detection
		title    string
	}{
		{"one POST", times(1, "POST", charge), "", ""},
		{"two GETs", times(2, "GET", items), "", ""},
		{"three GETs", times(3, "GET", items), "warn", "Duplicate outbound call — GET " + items + " ×3"},
		{"two PATCHes", times(2, "PATCH", items), "high", "Duplicate outbound call — PATCH " + items + " ×2"},
		{"two PUTs", times(2, "PUT", items), "", ""},
		{"three PUTs", times(3, "PUT", items), "warn", "Duplicate outbound call — PUT " + items + " ×3"},
		{"three DELETEs", times(3, "DELETE", items), "warn", "Duplicate outbound call — DELETE " + items + " ×3"},
		{"four GETs", times(4, "GET", items), "warn", "Duplicate outbound call — GET " + items + " ×4"},
		{"missing method counts as GET", append(times(2, "", items), call("api", "GET", items, 200, 9)),
			"warn", "Duplicate outbound call — GET " + items + " ×3"},
		{"two missing methods are two GETs", times(2, "", items), "", ""},
		{"query strings differ", []model.Outbound{
			call("api", "GET", items+"?page=1", 200, 1), call("api", "GET", items+"?page=2", 200, 2),
			call("api", "GET", items+"?page=3", 200, 3)}, "", ""},
		{"POSTs differ only in query string", []model.Outbound{
			call("api", "POST", charge+"?order=1", 201, 1), call("api", "POST", charge+"?order=2", 201, 2)}, "", ""},
		{"same query string groups", []model.Outbound{
			call("api", "POST", charge+"?order=1", 201, 1), call("api", "POST", charge+"?order=1", 201, 2)},
			"high", "Duplicate outbound call — POST " + charge + "?order=1 ×2"},
		{"services differ", []model.Outbound{
			call("gateway", "POST", charge, 201, 1), call("billing", "POST", charge, 201, 2)}, "", ""},
		{"methods differ", []model.Outbound{
			call("api", "GET", items, 200, 1), call("api", "POST", items, 201, 2), call("api", "PUT", items, 200, 3)}, "", ""},
		{"no URL is never grouped", times(3, "POST", ""), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := DuplicateOutbound(&model.Request{ID: "r", Outbound: tc.calls})
			if tc.severity == "" {
				if len(ds) != 0 {
					t.Fatalf("want no detection, got %+v", ds)
				}
				return
			}
			if len(ds) != 1 {
				t.Fatalf("want 1 detection, got %+v", ds)
			}
			if ds[0].Severity != tc.severity || ds[0].Title != tc.title {
				t.Errorf("got %s %q, want %s %q", ds[0].Severity, ds[0].Title, tc.severity, tc.title)
			}
			if ds[0].Evidence["count"] != len(tc.calls) {
				t.Errorf("evidence count %v, want %d", ds[0].Evidence["count"], len(tc.calls))
			}
		})
	}
}

// TestDuplicateOutboundRetries: failed attempts (status 400 or above, or error) that come before a
// success are counted as likely retries; a failure after the last success is not.
func TestDuplicateOutboundRetries(t *testing.T) {
	failed := func(ms int64) model.Outbound {
		o := call("api", "POST", charge, 0, ms)
		o.Error = true
		return o
	}
	for _, tc := range []struct {
		name     string
		calls    []model.Outbound
		statuses []int
		summary  string
	}{
		{"two failures then a success", []model.Outbound{
			call("api", "POST", charge, 502, 1), call("api", "POST", charge, 503, 2), call("api", "POST", charge, 201, 3)},
			[]int{502, 503, 201},
			"3 identical calls to POST " + charge + " totalling 30.0ms in one request, including 2 failed attempts — likely retries."},
		{"an error with no status, then a success", []model.Outbound{failed(1), call("api", "POST", charge, 200, 2)},
			[]int{0, 200},
			"2 identical calls to POST " + charge + " totalling 20.0ms in one request, including 1 failed attempts — likely retries."},
		{"a 4xx counts as failed", []model.Outbound{call("api", "POST", charge, 409, 1), call("api", "POST", charge, 201, 2)},
			[]int{409, 201},
			"2 identical calls to POST " + charge + " totalling 20.0ms in one request, including 1 failed attempts — likely retries."},
		{"no failure", []model.Outbound{call("api", "POST", charge, 201, 1), call("api", "POST", charge, 201, 2)},
			[]int{201, 201},
			"2 identical calls to POST " + charge + " totalling 20.0ms in one request."},
		{"failures with no success", []model.Outbound{call("api", "POST", charge, 500, 1), call("api", "POST", charge, 500, 2)},
			[]int{500, 500},
			"2 identical calls to POST " + charge + " totalling 20.0ms in one request."},
		{"a failure after the success is not a retry", []model.Outbound{
			call("api", "POST", charge, 201, 1), call("api", "POST", charge, 500, 2)},
			[]int{201, 500},
			"2 identical calls to POST " + charge + " totalling 20.0ms in one request."},
		{"only failures before the last success", []model.Outbound{
			call("api", "POST", charge, 500, 1), call("api", "POST", charge, 201, 2), call("api", "POST", charge, 500, 3)},
			[]int{500, 201, 500},
			"3 identical calls to POST " + charge + " totalling 30.0ms in one request, including 1 failed attempts — likely retries."},
		{"start time orders the attempts", []model.Outbound{
			call("api", "POST", charge, 201, 2), call("api", "POST", charge, 502, 1)},
			[]int{502, 201},
			"2 identical calls to POST " + charge + " totalling 20.0ms in one request, including 1 failed attempts — likely retries."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := DuplicateOutbound(&model.Request{ID: "r", Outbound: tc.calls})
			if len(ds) != 1 {
				t.Fatalf("want 1 detection, got %+v", ds)
			}
			d := ds[0]
			if d.Summary != tc.summary {
				t.Errorf("summary\n got %q\nwant %q", d.Summary, tc.summary)
			}
			if !reflect.DeepEqual(d.Evidence["statuses"], tc.statuses) {
				t.Errorf("statuses %v, want %v", d.Evidence["statuses"], tc.statuses)
			}
			want := fmt.Sprintf("The same call ran %d times in one request. If that is not intended, remove the repeat or cache the result; for writes, check for double submission and send an idempotency key.", len(tc.calls))
			if d.Suggestion != want {
				t.Errorf("suggestion\n got %q\nwant %q", d.Suggestion, want)
			}
		})
	}
}

func TestDuplicateOutboundWritesFirst(t *testing.T) {
	items := "https://inventory.example/v1/items"
	r := &model.Request{ID: "r", Outbound: []model.Outbound{
		call("api", "GET", items, 200, 1), call("api", "GET", items, 200, 2), call("api", "GET", items, 200, 3),
		call("api", "POST", charge, 201, 4), call("api", "POST", charge, 201, 5),
	}}
	ds := DuplicateOutbound(r)
	if len(ds) != 2 || ds[0].Severity != "high" || ds[1].Severity != "warn" {
		t.Fatalf("want the high POST detection before the warn GET one, got %+v", ds)
	}
	if ds := DuplicateOutbound(&model.Request{ID: "r"}); ds != nil {
		t.Errorf("a request with no outbound calls gave %+v", ds)
	}
}

// BenchmarkDuplicateOutbound is the detector alone on 200 outbound calls: one repeated GET (one
// group of 200) and 200 distinct URLs (200 groups of one); and on 9,999 calls in 3,333 groups of
// three, every one of which fires, to show the cost stays linear in the calls.
//
//	go test -run '^$' -bench DuplicateOutbound -benchmem ./internal/detect
func BenchmarkDuplicateOutbound(b *testing.B) {
	for _, tc := range []struct {
		name  string
		calls int
		url   func(i int) string
	}{
		{"identical", 200, func(int) string { return "http://upstream.example/v1/items" }},
		{"distinct", 200, func(i int) string { return fmt.Sprintf("http://upstream.example/v1/items/%d", i) }},
		{"groups-of-3", 9_999, func(i int) string { return fmt.Sprintf("http://upstream.example/v1/items/%d", i/3) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			r := &model.Request{ID: "r"}
			for i := range tc.calls {
				r.Outbound = append(r.Outbound, call("api", "GET", tc.url(i), 200, int64(i)))
			}
			for b.Loop() {
				DuplicateOutbound(r)
			}
		})
	}
}
