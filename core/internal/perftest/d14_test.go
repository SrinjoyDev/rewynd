package perftest_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/ingest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

func open(t *testing.T, name string) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestModelAndExportStoreTheSameRequests is D-14 defined once: the 1,000-request set written to a
// store as Model renders it, and the same set sent as Export and decoded by ingest, as a core
// receives it, store the same requests, as the CLI, the MCP server and the dashboard read them.
// Only the logs' ids differ, because ingest draws them at random.
func TestModelAndExportStoreTheSameRequests(t *testing.T) {
	const n = 1000
	direct, otlp := open(t, "direct.sqlite"), open(t, "otlp.sqlite")
	if err := perftest.Seed(n, func(b perftest.Batch) error {
		return direct.WriteBatch(store.Batch{Requests: b.Requests, Spans: b.Spans, Logs: b.Logs})
	}); err != nil {
		t.Fatal(err)
	}
	for from := 0; from < n; from += perftest.BatchSize {
		traces, logs := perftest.Export(from, min(from+perftest.BatchSize, n))
		if err := otlp.WriteBatch(ingest.DecodeTraces(traces)); err != nil {
			t.Fatal(err)
		}
		if err := otlp.WriteBatch(ingest.DecodeLogs(logs)); err != nil {
			t.Fatal(err)
		}
	}

	asJSON := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	list := func(st *store.Store) string {
		reqs, err := st.ListRequests(store.ListOptions{Limit: n})
		if err != nil {
			t.Fatal(err)
		}
		if len(reqs) != n {
			t.Fatalf("listed %d requests, want %d", len(reqs), n)
		}
		svcs, err := st.Services()
		if err != nil {
			t.Fatal(err)
		}
		return asJSON(reqs) + asJSON(svcs)
	}
	if a, b := list(direct), list(otlp); a != b {
		t.Fatalf("the lists differ:\nModel:  %.600s\nExport: %.600s", a, b)
	}
	detail := func(st *store.Store, id string) (string, *model.Request) {
		r, err := st.GetRequest(id)
		if err != nil {
			t.Fatalf("GetRequest %s: %v", id, err)
		}
		for k := range r.Logs {
			r.Logs[k].ID = ""
		}
		return asJSON(r), r
	}
	for i := 0; i < n; i++ {
		id := perftest.TraceID(i)
		a, r := detail(direct, id)
		if b, _ := detail(otlp, id); a != b {
			t.Fatalf("request %d (%s) differs:\nModel:  %.800s\nExport: %.800s", i, id, a, b)
		}
		// D-14's shape, on every request.
		if len(r.Spans) != perftest.Spans || r.Counts.Queries != perftest.Queries || r.Counts.Outbound != perftest.Outbound || r.Counts.Logs != perftest.Logs {
			t.Fatalf("request %d has %d spans, %d queries, %d outbound calls and %d logs", i, len(r.Spans), r.Counts.Queries, r.Counts.Outbound, r.Counts.Logs)
		}
		if r.StartedAt != perftest.Start(i) {
			t.Fatalf("request %d starts at %d, want %d", i, r.StartedAt, perftest.Start(i))
		}
		nplus1 := false
		for _, d := range r.Detections {
			nplus1 = nplus1 || d.Type == model.DetectNPlusOne
		}
		if !nplus1 {
			t.Fatalf("request %d is not N+1-flagged: %v", i, r.Detections)
		}
	}
}

// TestIDsAreUniqueAndFixed: every trace and span id of the 50,000-request set is distinct, and the
// 1,000-request set is its first 1,000 requests, the same on every call.
func TestIDsAreUniqueAndFixed(t *testing.T) {
	traces, spans := map[string]bool{}, map[string]bool{}
	if err := perftest.Seed(50_000, func(b perftest.Batch) error {
		for _, r := range b.Requests {
			if traces[r.ID] {
				t.Fatalf("trace id %s twice", r.ID)
			}
			traces[r.ID] = true
		}
		for _, s := range b.Spans {
			if spans[s.SpanID] {
				t.Fatalf("span id %s twice", s.SpanID)
			}
			spans[s.SpanID] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(traces) != 50_000 || len(spans) != 50_000*perftest.Spans {
		t.Fatalf("%d traces and %d spans", len(traces), len(spans))
	}
	small, large := perftest.Model(0, 1000), perftest.Model(0, 1500)
	large.Requests, large.Spans, large.Logs = large.Requests[:1000], large.Spans[:1000*perftest.Spans], large.Logs[:1000*perftest.Logs]
	a, _ := json.Marshal(small)
	b, _ := json.Marshal(large)
	if string(a) != string(b) {
		t.Fatal("the 1,000-request set is not the first 1,000 requests of a larger set")
	}
}
