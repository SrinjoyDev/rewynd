//go:build !windows

package daemon

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestStartBackfillsTheServiceIndex is AC-6: on start the daemon, and no read client, fills
// request_services for requests an older core recorded without it.
func TestStartBackfillsTheServiceIndex(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rewynd")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(home, "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(store.Batch{
		Requests: []model.Request{
			{ID: "a1", TraceID: "a1", Service: "gateway", Method: "GET", Path: "/a", StartedAt: 1},
			{ID: "b2", TraceID: "b2", Service: "billing", Method: "GET", Path: "/b", StartedAt: 2},
		},
		Spans: []model.Span{{SpanID: "a1-call", RequestID: "a1", TraceID: "a1", Type: model.SpanHTTPServer,
			Attributes: map[string]any{"service.name": "billing"}}},
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	// What an older core leaves: the requests and spans, with no service index rows.
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("DELETE FROM request_services"); err != nil {
		t.Fatal(err)
	}

	reader, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got, _ := reader.Services(); len(got) != 0 {
		t.Fatalf("services before the daemon started = %+v, want none", got)
	}
	want := []store.ServiceCount{{Name: "billing", Requests: 2}, {Name: "gateway", Requests: 1}}
	startCore(t, home, func() {
		var got []store.ServiceCount
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if got, err = reader.Services(); err == nil && slices.Equal(got, want) {
				return
			}
		}
		t.Errorf("services while the daemon runs = %+v (%v), want %+v", got, err, want)
	})
}
