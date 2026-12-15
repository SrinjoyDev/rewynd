package cli

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The regression of agent-loop REQ-101 criterion 1 (REWYND-034 AC-1) through the real `rewynd
// watch`. It uses only what the package had before the wait baseline, so the same file runs on
// the base commit and fails there: watch returned the old request at once.

// oldMatchFixture is a buffer, never cleared, holding one 5xx for /api/old that the core recorded
// age before now: a request that is not the one an agent just triggered.
func oldMatchFixture(t *testing.T, age time.Duration) (fixture, string) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	const id = "01d5c0de000000000000000000000001"
	if err := st.WriteBatch(store.Batch{Requests: []model.Request{{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP,
		Method: "POST", Path: "/api/old", StatusCode: 500, Error: true, StartedAt: 1_000, EndedAt: 2_000, DurationMs: 1}}}); err != nil {
		t.Fatal(err)
	}
	// The core stamps recorded_at with its own clock; move it back as if it had recorded the
	// request age ago.
	conn, err := sql.Open("sqlite", db+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec("UPDATE requests SET recorded_at = recorded_at - ?", age.Nanoseconds()); err != nil {
		t.Fatal(err)
	}
	return fixture{st: st, db: db, home: t.TempDir()}, id[:8]
}

// TestWatchIgnoresAnOldMatch is AC-1: two minutes after a 5xx for /api/old was recorded, with no
// clear, `watch --status 5xx --timeout 1s` times out, and its error names /api/old as a match
// outside the window and says how to read it.
func TestWatchIgnoresAnOldMatch(t *testing.T) {
	f, short := oldMatchFixture(t, 2*time.Minute)
	start := time.Now()
	r := f.run(t, "watch", "--status", "5xx", "--json", "--timeout", "1s")
	if r.exit == 0 || len(r.stdout) > 0 {
		t.Fatalf("watch returned a request recorded 2 minutes before it started (exit %d):\n%s", r.exit, r.stdout)
	}
	want := regexp.MustCompile(`^error: timed out after 1s with no matching request; the newest match was recorded 2m[0-9]s before you started waiting: ` +
		short + ` POST /api/old 500\. If that is the one you meant, read it with get_request ` + short +
		` \(CLI: rewynd show ` + short + `\), or trigger the endpoint again\.\n$`)
	if !want.Match(r.stderr) {
		t.Errorf("stderr %q; want it to match %s", r.stderr, want)
	}
	if took := time.Since(start); took < time.Second {
		t.Errorf("watch gave up after %v of its 1s", took)
	}
}
