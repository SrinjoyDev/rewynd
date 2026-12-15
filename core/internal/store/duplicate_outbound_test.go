package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// Agent-loop REQ-163: repeated identical outbound calls in one request are detected as
// duplicate_outbound on the detail read, and list summaries stay as they are. This file uses only
// what the store already had, so it runs on the base commit too and fails there by assertion.

const doubleChargeID = "dupcharge0000000000000000000001"

// doubleChargeBatch is POST /api/checkout calling POST https://payments.example/v1/charge twice.
func doubleChargeBatch() Batch {
	id := doubleChargeID
	charge := func(spanID string, start int64, ms float64) model.Span {
		return model.Span{SpanID: spanID, RequestID: id, TraceID: id, ParentSpanID: "root", Name: "POST",
			Type: model.SpanHTTPClient, StartedAt: start, EndedAt: start + int64(ms*1e6), DurationMs: ms,
			Attributes: map[string]any{"service.name": "api", "http.method": "POST",
				"http.url": "https://payments.example/v1/charge", "http.status_code": 201}}
	}
	return Batch{
		Requests: []model.Request{{ID: id, TraceID: id, Service: "api", Method: "POST", Path: "/api/checkout",
			StatusCode: 200, StartedAt: 1_000_000, EndedAt: 400_000_000, DurationMs: 399}},
		Spans: []model.Span{
			{SpanID: "root", RequestID: id, TraceID: id, Name: "POST /api/checkout", Type: model.SpanHTTPServer,
				StartedAt: 1_000_000, EndedAt: 400_000_000, DurationMs: 399, Attributes: map[string]any{"service.name": "api"}},
			charge("charge01", 10_000_000, 120),
			charge("charge02", 200_000_000, 80),
		},
	}
}

func TestGetRequestDetectsDuplicateOutbound(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(doubleChargeBatch()); err != nil {
		t.Fatal(err)
	}
	r, err := st.GetRequest(doubleChargeID)
	if err != nil {
		t.Fatal(err)
	}
	var found []model.Detection
	for _, d := range r.Detections {
		if d.Type == "duplicate_outbound" {
			found = append(found, d)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one duplicate_outbound detection, got %d in %+v", len(found), r.Detections)
	}
	d := found[0]
	if d.Severity != "high" || d.RequestID != doubleChargeID {
		t.Errorf("severity %q request %q, want high, %s", d.Severity, d.RequestID, doubleChargeID)
	}
	if want := "Duplicate outbound call — POST https://payments.example/v1/charge ×2"; d.Title != want {
		t.Errorf("title %q, want %q", d.Title, want)
	}
	want := map[string]any{"method": "POST", "url": "https://payments.example/v1/charge", "count": 2,
		"statuses": []int{201, 201}, "total_ms": 200.0}
	if !reflect.DeepEqual(d.Evidence, want) {
		t.Errorf("evidence %#v, want %#v", d.Evidence, want)
	}
}

// TestListRequestsLeavesDuplicateOutboundOut is REQ-163 criterion 6: list summaries carry only
// the N+1 flag, so the detector never runs on a list read.
func TestListRequestsLeavesDuplicateOutboundOut(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(doubleChargeBatch()); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListRequests(ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != doubleChargeID {
		t.Fatalf("list = %+v, want the one request", list)
	}
	if list[0].Detections != nil || list[0].Counts.Outbound != 2 {
		t.Errorf("summary detections %+v, outbound count %d; want none and 2", list[0].Detections, list[0].Counts.Outbound)
	}
}

// BenchmarkGetRequest200Outbound measures the detail read the detector runs in, on a request with
// 200 outbound calls: all one repeated GET (one group of 200, the detector's sort at its largest)
// and 200 distinct URLs (200 groups of one). Run on the base and the head to compare:
//
//	go test -run '^$' -bench GetRequest200Outbound -benchmem -count 10 ./internal/store
func BenchmarkGetRequest200Outbound(b *testing.B) {
	for _, tc := range []struct {
		name string
		url  func(i int) string
	}{
		{"identical", func(int) string { return "http://upstream.example/v1/items" }},
		{"distinct", func(i int) string { return fmt.Sprintf("http://upstream.example/v1/items/%d", i) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			st, err := Open(filepath.Join(b.TempDir(), "bench.sqlite"))
			if err != nil {
				b.Fatal(err)
			}
			defer st.Close()
			id := "bench200outbound00000000000000001"
			batch := Batch{
				Requests: []model.Request{{ID: id, TraceID: id, Service: "api", Method: "GET", Path: "/api/items",
					StatusCode: 200, StartedAt: 1, EndedAt: 1_000_000_000, DurationMs: 1000}},
				Spans: []model.Span{{SpanID: "root", RequestID: id, TraceID: id, Type: model.SpanHTTPServer,
					StartedAt: 1, EndedAt: 1_000_000_000, DurationMs: 1000, Attributes: map[string]any{"service.name": "api"}}},
			}
			for i := range 200 {
				start := int64(2 + i*1_000_000)
				batch.Spans = append(batch.Spans, model.Span{SpanID: fmt.Sprintf("out%03d", i), RequestID: id, TraceID: id,
					ParentSpanID: "root", Name: "GET", Type: model.SpanHTTPClient, StartedAt: start, EndedAt: start + 500_000,
					DurationMs: 0.5, Attributes: map[string]any{"service.name": "api", "http.method": "GET",
						"http.url": tc.url(i), "http.status_code": 200}})
			}
			if err := st.WriteBatch(batch); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				r, err := st.GetRequest(id)
				if err != nil || len(r.Outbound) != 200 {
					b.Fatalf("GetRequest: %v, %d outbound calls", err, len(r.Outbound))
				}
			}
		})
	}
}
