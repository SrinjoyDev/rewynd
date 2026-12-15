package store

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// fixClock makes the store's clock return the value at *now, so a test sets the core's time.
func fixClock(st *Store, now *time.Time) { st.now = func() time.Time { return *now } }

type stamps struct{ recordedSeq, recordedAt, updatedSeq int64 }

func stampsOf(t *testing.T, st *Store, id string) stamps {
	t.Helper()
	var s stamps
	if err := st.db.QueryRow("SELECT recorded_seq, recorded_at, updated_seq FROM requests WHERE id=?", id).
		Scan(&s.recordedSeq, &s.recordedAt, &s.updatedSeq); err != nil {
		t.Fatalf("stamps of %s: %v", id, err)
	}
	return s
}

func ingestSeq(t *testing.T, st *Store) int64 {
	t.Helper()
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	return h.IngestSeq
}

func request(id, service string, startedAt int64) model.Request {
	return model.Request{ID: id, TraceID: id, Service: service, Kind: model.KindHTTP, Method: "GET",
		Path: "/" + id, StatusCode: 200, StartedAt: startedAt, EndedAt: startedAt + 10, DurationMs: 1}
}

// TestEachBatchIncrementsIngestSeqOnce is AC-5.
func TestEachBatchIncrementsIngestSeqOnce(t *testing.T) {
	st := newTestStore(t)
	if got := ingestSeq(t, st); got != 0 {
		t.Fatalf("ingest_seq of a new database = %d, want 0", got)
	}
	big := Batch{}
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("r%d", i)
		big.Requests = append(big.Requests, request(id, "api", int64(i+1)))
		big.Spans = append(big.Spans, model.Span{SpanID: "s" + id, RequestID: id, TraceID: id, Type: model.SpanDBQuery})
		big.Logs = append(big.Logs, model.Log{ID: "l" + id, RequestID: id})
	}
	for i, b := range []Batch{
		big,
		{Logs: []model.Log{{ID: "unattributed", Message: "startup"}}}, // belongs to no request
		{Exceptions: []model.Exception{{ID: "e1", RequestID: "r1", Type: "Error"}}},
	} {
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
		if got := ingestSeq(t, st); got != int64(i+1) {
			t.Fatalf("after batch %d ingest_seq = %d, want %d", i+1, got, i+1)
		}
	}
	if err := st.WriteBatch(Batch{}); err != nil {
		t.Fatal(err)
	}
	if got := ingestSeq(t, st); got != 3 {
		t.Fatalf("an empty batch moved ingest_seq to %d, want it to stay 3", got)
	}
}

// TestNewRequestIsStampedOnFirstInsert is AC-5: recorded_seq and updated_seq are the batch's
// ingest_seq and recorded_at is the core's clock, not the application's started_at.
func TestNewRequestIsStampedOnFirstInsert(t *testing.T) {
	st := newTestStore(t)
	now := time.Unix(1_800_000_000, 123)
	fixClock(st, &now)
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("first", "api", 42)}}); err != nil {
		t.Fatal(err)
	}
	if got, want := stampsOf(t, st, "first"), (stamps{1, now.UnixNano(), 1}); got != want {
		t.Fatalf("stamps = %+v, want %+v", got, want)
	}
}

// TestLateDataRaisesUpdatedSeqOnly is AC-5: a later batch that only adds spans, logs or
// exceptions, or replaces the root with an earlier-starting entry span, raises updated_seq and
// never changes recorded_seq or recorded_at.
func TestLateDataRaisesUpdatedSeqOnly(t *testing.T) {
	const id = "trace1"
	for name, late := range map[string]Batch{
		"spans only":      {Spans: []model.Span{{SpanID: "late", RequestID: id, TraceID: id, Type: model.SpanDBQuery}}},
		"logs only":       {Logs: []model.Log{{ID: "late", RequestID: id, Message: "late"}}},
		"exceptions only": {Exceptions: []model.Exception{{ID: "late", RequestID: id, Type: "Error"}}},
		"earlier root":    {Requests: []model.Request{request(id, "gateway", 500)}},
		"later root":      {Requests: []model.Request{request(id, "worker", 2000)}},
	} {
		t.Run(name, func(t *testing.T) {
			st := newTestStore(t)
			now := time.Unix(1_800_000_000, 0)
			fixClock(st, &now)
			if err := st.WriteBatch(Batch{Requests: []model.Request{request(id, "billing", 1000)}}); err != nil {
				t.Fatal(err)
			}
			first := stampsOf(t, st, id)
			if err := st.WriteBatch(Batch{Requests: []model.Request{request("other", "api", 1)}}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			if err := st.WriteBatch(late); err != nil {
				t.Fatal(err)
			}
			got := stampsOf(t, st, id)
			if got.recordedSeq != first.recordedSeq || got.recordedAt != first.recordedAt {
				t.Fatalf("late data moved recorded_seq/recorded_at from %+v to %+v", first, got)
			}
			if got.updatedSeq != 3 {
				t.Fatalf("updated_seq = %d, want 3 (the late batch)", got.updatedSeq)
			}
			if other := stampsOf(t, st, "other"); other.updatedSeq != 2 {
				t.Fatalf("a request the late batch did not touch has updated_seq %d, want 2", other.updatedSeq)
			}
			r, err := st.GetRequest(id)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"earlier root": "gateway"}[name]
			if want == "" {
				want = "billing"
			}
			if r.Service != want {
				t.Fatalf("root service = %q, want %q", r.Service, want)
			}
		})
	}
}

// TestStampingCrossesChunks: a batch touching more requests than one statement carries stamps
// every one of them.
func TestStampingCrossesChunks(t *testing.T) {
	st := newTestStore(t)
	n := 2*idsPerStatement + 1
	var b, late Batch
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%032x", i)
		b.Requests = append(b.Requests, request(id, "api", int64(i+1)))
		late.Spans = append(late.Spans, model.Span{SpanID: "s" + id, RequestID: id, TraceID: id, Type: model.SpanInternal})
	}
	for _, batch := range []Batch{b, late} {
		if err := st.WriteBatch(batch); err != nil {
			t.Fatal(err)
		}
	}
	var stale int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM requests WHERE updated_seq != 2 OR recorded_seq != 1").Scan(&stale); err != nil || stale != 0 {
		t.Fatalf("%d of %d requests not stamped by the spans-only batch (%v)", stale, n, err)
	}
}

// TestWriteBatchIndexesServices is AC-6 at ingest: request_services holds each request's entry
// service and every service its spans ran in, once each, including spans that arrive before
// their root.
func TestWriteBatchIndexesServices(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(threeTraces()); err != nil {
		t.Fatal(err)
	}
	// Child spans of a trace whose root has not arrived yet, then its root without a service.
	early := Batch{Spans: []model.Span{
		{SpanID: "d-db", RequestID: "dddd", TraceID: "dddd", Type: model.SpanDBQuery, Attributes: map[string]any{"service.name": "orders"}},
		{SpanID: "d-db2", RequestID: "dddd", TraceID: "dddd", Type: model.SpanDBQuery, Attributes: map[string]any{"service.name": "orders"}},
		{SpanID: "d-anon", RequestID: "dddd", TraceID: "dddd", Type: model.SpanInternal},
	}}
	if err := st.WriteBatch(early); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("dddd", "", 400)}}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"aaaa0000000000000000000000000001 gateway",
		"bbbb0000000000000000000000000002 billing",
		"cccc0000000000000000000000000003 billing",
		"cccc0000000000000000000000000003 gateway",
		"dddd ",
		"dddd orders",
	}
	if got := serviceRows(t, st.db); !slices.Equal(got, want) {
		t.Fatalf("request_services =\n%q\nwant\n%q", got, want)
	}
}
