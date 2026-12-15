package store

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
)

// statsRequests is the size of statsBuffer: enough for a chunked list of more than
// idsPerStatement ids that is still less than half the buffer.
const statsRequests = 1300

// statsBuffer records statsRequests requests whose queries cover every side of the N+1 rule: no queries,
// one statement 4, 5 and 6 times (the threshold is 5), two statements 5 times each, 5 statements
// differing only after normalization, 5 queries with an empty or a missing normalized statement,
// and 5 spans that are not queries but carry a normalized statement. Entry services rotate over
// gateway, billing, orders and none; one route is served by every service, and every fifth
// request has no route, so stats groups it by path; every seventh is a failed job.
func statsBuffer(t *testing.T) *Store {
	t.Helper()
	st := newTestStore(t)
	var b Batch
	for i := 0; i < statsRequests; i++ {
		id := fmt.Sprintf("%032x", uint64(i+1)*0x9e3779b97f4a7c15)
		r := model.Request{ID: id, TraceID: id, Service: []string{"gateway", "billing", "orders", ""}[i%4],
			Kind: model.KindHTTP, Method: "GET", Path: fmt.Sprintf("/items/%d", i), Route: []string{"/health", "/items/:id", "/orders"}[i%3],
			StatusCode: []int{200, 200, 404, 500, 201}[i%5], StartedAt: int64(1e12 + i*1e9), DurationMs: float64((i * 37) % 1300)}
		r.EndedAt, r.Error = r.StartedAt+int64(r.DurationMs*1e6), r.StatusCode >= 500
		if i%5 == 4 {
			r.Route = ""
		}
		if i%7 == 6 {
			r.Kind, r.Method, r.StatusCode, r.Error = model.KindJob, "process", 0, true
		}
		b.Requests = append(b.Requests, r)
		n := 0
		span := func(typ model.SpanType, attrs map[string]any) {
			n++
			b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("%s-%03d", id, n), RequestID: id, TraceID: id,
				Type: typ, StartedAt: r.StartedAt + int64(n), DurationMs: 1, Attributes: attrs})
		}
		query := func(times int, norm any) {
			for range times {
				attrs := map[string]any{"db.statement": "SELECT 1"}
				if norm != nil {
					attrs["db.statement.norm"] = norm
				}
				span(model.SpanDBQuery, attrs)
			}
		}
		switch i % 10 {
		case 1:
			query(4, "SELECT * FROM a WHERE id=?")
		case 2:
			query(5, "SELECT * FROM a WHERE id=?")
		case 3:
			query(6, "SELECT * FROM a WHERE id=?")
		case 4:
			query(5, "SELECT * FROM a WHERE id=?")
			query(5, "SELECT * FROM b WHERE id=?")
		case 5:
			for q := range 5 {
				query(1, fmt.Sprintf("SELECT * FROM t%d WHERE id=?", q))
			}
		case 6:
			query(5, "")
		case 7:
			query(5, nil)
		case 8:
			for range 5 {
				span(model.SpanHTTPClient, map[string]any{"db.statement.norm": "SELECT * FROM a WHERE id=?"})
			}
		}
	}
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestListForStatsEqualsListRequests is REWYND-014's stats listing (Theo's terms on the AC-6
// call): for every scope the load figures use, ListForStats returns the rows ListRequests does,
// in its order, each flagged N+1 exactly when ListRequests flags it, so stats.Compute and its
// split by service give the same figures over both. The scopes take both of its paths: a pass
// over every query span when the list may hold half the buffer or more, and the rows' own ids,
// chunked, otherwise.
func TestListForStatsEqualsListRequests(t *testing.T) {
	st := statsBuffer(t)
	scopes := map[string]ListOptions{
		"whole buffer (one pass)":               {Limit: 5000},
		"last 650, half the buffer (one pass)":  {Limit: statsRequests / 2},
		"last 649 (two chunks of ids)":          {Limit: statsRequests/2 - 1},
		"last 40 (ids)":                         {Limit: 40},
		"one entry service (one pass)":          {Limit: 5000, EntryServices: []string{"billing"}},
		"two of four entry services (one pass)": {Limit: 5000, EntryServices: []string{"gateway", "orders"}},
		"last 7 of one service (ids)":           {Limit: 7, EntryServices: []string{"gateway"}},
		"no such service (one pass)":            {Limit: 5000, EntryServices: []string{"nosuch"}},
		"the default limit of 200 (ids)":        {},
	}
	for name, o := range scopes {
		full, err := st.ListRequests(o)
		if err != nil {
			t.Fatal(err)
		}
		lean, err := st.ListForStats(o)
		if err != nil {
			t.Fatal(err)
		}
		if len(lean) != len(full) {
			t.Fatalf("%s: %d rows, ListRequests %d", name, len(lean), len(full))
		}
		flagged := 0
		for i := range full {
			f, l := full[i], lean[i]
			if l.ID != f.ID || nPlusOne(l) != nPlusOne(f) {
				t.Errorf("%s: row %d is %s N+1=%v, ListRequests %s N+1=%v", name, i, l.ID, nPlusOne(l), f.ID, nPlusOne(f))
			}
			if nPlusOne(f) {
				flagged++
			}
			// Everything stats.Compute reads besides the flag is the row ListRequests scans.
			f.Counts, f.Detections, l.Detections = model.Counts{}, nil, nil
			if mustJSON(t, l) != mustJSON(t, f) {
				t.Errorf("%s: row %d\n %s\nwant %s", name, i, mustJSON(t, l), mustJSON(t, f))
			}
		}
		for _, split := range []bool{false, true} {
			o := stats.Opts{SplitByService: split}
			if got, want := mustJSON(t, stats.ComputeOpts(lean, o)), mustJSON(t, stats.ComputeOpts(full, o)); got != want {
				t.Errorf("%s, split %v: stats differ\n %s\nwant %s", name, split, got, want)
			}
		}
		t.Logf("%s: %d rows, %d N+1", name, len(full), flagged)
	}

	// The rule's edges, request by request: the threshold is 5 identical normalized queries.
	want := map[int]bool{0: false, 1: false, 2: true, 3: true, 4: true, 5: false, 6: false, 7: false, 8: false, 9: false}
	for _, limit := range []int{5000, 100} { // one pass, and the rows' ids
		full, _ := st.ListRequests(ListOptions{Limit: limit})
		lean, _ := st.ListForStats(ListOptions{Limit: limit})
		for i, r := range lean {
			j := statsRequests - 1 - i // the list is newest first; request j was the j-th recorded
			if nPlusOne(r) != want[j%10] || nPlusOne(full[i]) != want[j%10] {
				t.Errorf("limit %d, request %d (case %d): ListForStats N+1=%v, ListRequests %v, want %v", limit, j, j%10, nPlusOne(r), nPlusOne(full[i]), want[j%10])
			}
		}
	}
}

func nPlusOne(r model.Request) bool {
	for _, d := range r.Detections {
		if d.Type == model.DetectNPlusOne {
			return true
		}
	}
	return false
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
