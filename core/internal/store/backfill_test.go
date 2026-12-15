package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// wantV021Services is Services() for writeV021DB(n) once backfilled: gateway took part in every
// third request, billing in those and the next ones; requests without a service are not listed.
func wantV021Services(n int) []ServiceCount {
	var gateway, billing int
	for i := 0; i < n; i++ {
		_, spans := v021Services(i)
		for _, s := range spans {
			switch s {
			case "gateway":
				gateway++
			case "billing":
				billing++
			}
		}
	}
	return []ServiceCount{{"billing", billing}, {"gateway", gateway}}
}

func requestsWithoutServices(t *testing.T, st *Store) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM requests WHERE id NOT IN (SELECT request_id FROM request_services)").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestOpenNeverBackfills is AC-6: opening a database, as the CLI, TUI and MCP do, never fills
// request_services; only the daemon's Backfill does.
func TestOpenNeverBackfills(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	writeV021DB(t, path, 50)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.ListRequests(ListOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, st.db, "request_services"); n != 0 {
		t.Fatalf("opening and reading filled %d request_services rows, want 0", n)
	}
}

// TestBackfillInBatchesWithPauses is AC-6: 5,000 pre-existing requests are filled 2,000 per
// transaction with at least 50 ms between batches, and Services() then counts every request
// any span of which ran in a service, without the empty name.
func TestBackfillInBatchesWithPauses(t *testing.T) {
	const n = 5000
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	writeV021DB(t, path, n)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var sizes []int
	var at []time.Time
	afterBackfillBatch = func(size int) { sizes = append(sizes, size); at = append(at, time.Now()) }
	t.Cleanup(func() { afterBackfillBatch = nil })
	if err := st.Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sizes, []int{2000, 2000, 1000}) {
		t.Fatalf("batches = %v, want [2000 2000 1000]", sizes)
	}
	for i := 1; i < len(at); i++ {
		if gap := at[i].Sub(at[i-1]); gap < backfillPause {
			t.Fatalf("batch %d committed %v after the previous one, want a pause of at least %v", i+1, gap, backfillPause)
		}
	}
	if left := requestsWithoutServices(t, st); left != 0 {
		t.Fatalf("%d requests still have no request_services row", left)
	}
	got, err := st.Services()
	if err != nil {
		t.Fatal(err)
	}
	if want := wantV021Services(n); !slices.Equal(got, want) {
		t.Fatalf("Services() = %+v, want %+v", got, want)
	}
	// A second run finds nothing to do.
	sizes = nil
	if err := st.Backfill(context.Background()); err != nil || len(sizes) != 0 {
		t.Fatalf("second backfill ran batches %v (%v), want none", sizes, err)
	}
}

// TestBackfillResumesAfterRestart is AC-6: a backfill stopped after its first batch leaves
// exactly that batch done, and the next start finishes the rest.
func TestBackfillResumesAfterRestart(t *testing.T) {
	const n = 5000
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	writeV021DB(t, path, n)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	afterBackfillBatch = func(int) { cancel() } // the core stops right after one batch
	t.Cleanup(func() { afterBackfillBatch = nil })
	if err := st.Backfill(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped backfill = %v, want context.Canceled", err)
	}
	if left := requestsWithoutServices(t, st); left != n-backfillBatch {
		t.Fatalf("after one batch %d requests have no row, want %d", left, n-backfillBatch)
	}
	st.Close()

	afterBackfillBatch = nil
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := requestsWithoutServices(t, st); left != 0 {
		t.Fatalf("after the restart's backfill %d requests have no row", left)
	}
	if got, want := mustServices(t, st), wantV021Services(n); !slices.Equal(got, want) {
		t.Fatalf("Services() = %+v, want %+v", got, want)
	}
}

// TestBackfillSkipsVanishedRequests: the backfill's inserts run after its reads, outside one
// lock, so they only add rows for requests that are still stored.
func TestBackfillSkipsVanishedRequests(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("kept", "api", 1)}}); err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := insertServices(tx, []serviceRow{{"kept", "billing"}, {"gone", "billing"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, want := serviceRows(t, st.db), []string{"kept api", "kept billing"}; !slices.Equal(got, want) {
		t.Fatalf("request_services = %q, want %q", got, want)
	}
}

func mustServices(t *testing.T, st *Store) []ServiceCount {
	t.Helper()
	got, err := st.Services()
	if err != nil {
		t.Fatal(err)
	}
	return got
}
