package waitfor_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/store"
	"github.com/SrinjoyDev/rewynd/core/internal/waitfor"
)

// The cursor as a wait's baseline (agent-loop REQ-102, REWYND-035): a cursor string taken from the
// head is parsed by waitfor.Since, as `rewynd watch --since` and wait_for_request's since do,
// and the wait runs on the real store.

// cursorNow is the cursor of the recording's position now, as get_stats or status --json give it.
func cursorNow(t *testing.T, st *store.Store) string {
	t.Helper()
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	return h.Cursor
}

// fromCursor is a wait option whose baseline is cursor c, parsed against st's head.
func fromCursor(t *testing.T, st *store.Store, c string) func(*waitfor.Options) {
	t.Helper()
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	seq, err := waitfor.Since(h, c)
	if err != nil {
		t.Fatalf("Since(%q): %v", c, err)
	}
	return since(seq)
}

// TestSinceSkipsARequestRecordedBeforeTheCursor is AC-3: with cursor c taken after B was
// recorded, one second before c, and A recorded after c, a wait from c returns A, although B is
// the newer by start time and the default window alone returns B.
func TestSinceSkipsARequestRecordedBeforeTheCursor(t *testing.T) {
	st, path := newStore(t)
	recordReqs(t, st, httpReq(2, "api", "POST", "/api/b", 500, 2_000))
	backdate(t, path, time.Second, id(2))
	c := cursorNow(t, st)
	recordReqs(t, st, httpReq(1, "api", "POST", "/api/a", 500, 1_000))

	got, res, err := wait(t, st, newClock(0), fiveXX, time.Second, fromCursor(t, st, c))
	wantRequest(t, got, err, id(1))
	h, _ := st.Head()
	if res.CursorSeq != h.IngestSeq {
		t.Errorf("CursorSeq = %d, want %d, the position that recorded A", res.CursorSeq, h.IngestSeq)
	}
	got, _, err = wait(t, st, newClock(0), fiveXX, time.Second)
	wantRequest(t, got, err, id(2))

	// A request recorded while the wait runs is returned the same way.
	c = cursorNow(t, st)
	clock := newClock(0)
	clock.at(time.Second, func() { recordReqs(t, st, httpReq(3, "api", "POST", "/api/c", 500, 500)) })
	got, _, err = wait(t, st, clock, fiveXX, 5*time.Second, fromCursor(t, st, c))
	wantRequest(t, got, err, id(3))
}

// TestCursorSurvivesARestartAndAClear is AC-4: a cursor taken before the core restarts (the store
// is closed and opened again) or before a clear still parses, and a wait from it returns the
// first request recorded after it.
func TestCursorSurvivesARestartAndAClear(t *testing.T) {
	t.Run("restart", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "rewynd.sqlite")
		st, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/before", 500, 2_000))
		c := cursorNow(t, st)
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		st, err = store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		recordReqs(t, st, httpReq(2, "api", "GET", "/api/after", 500, 1_000))
		got, _, err := wait(t, st, newClock(0), fiveXX, time.Second, fromCursor(t, st, c))
		wantRequest(t, got, err, id(2))
	})
	t.Run("clear", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/old", 500, 3_000))
		c := cursorNow(t, st)
		recordReqs(t, st, httpReq(2, "api", "GET", "/api/cleared", 500, 2_000)) // after c, but cleared
		clearBuffer(t, st)
		clock := newClock(0)
		clock.at(time.Second, func() { recordReqs(t, st, httpReq(3, "api", "GET", "/api/after", 500, 1_000)) })
		got, _, err := wait(t, st, clock, fiveXX, 5*time.Second, fromCursor(t, st, c))
		wantRequest(t, got, err, id(3))
	})
}

// TestSinceRefusesABadCursor is AC-5: a cursor that does not parse, or names a position this
// recording never reached, is refused with "invalid cursor: <value>", the value kept on one line
// and cut at 100 characters; a cursor of another recording database with its own message.
func TestSinceRefusesABadCursor(t *testing.T) {
	st, _ := newStore(t)
	recordReqs(t, st, httpReq(1, "api", "GET", "/api/x", 200, 1_000))
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	other, _ := newStore(t)
	foreign := cursorNow(t, other)

	for _, ok := range []string{h.Cursor, store.FormatCursor(h.DBID, 0)} {
		if _, err := waitfor.Since(h, ok); err != nil {
			t.Errorf("Since(%q): %v", ok, err)
		}
	}
	long := "rc1." + strings.Repeat("a", 200)
	for value, shown := range map[string]string{
		"":                                      "",
		"nope":                                  "nope",
		"rc1":                                   "rc1",
		"rc2." + h.DBID + ".1":                  "rc2." + h.DBID + ".1",
		"rc1." + h.DBID + ".01":                 "rc1." + h.DBID + ".01",
		"rc1." + h.DBID + ".-1":                 "rc1." + h.DBID + ".-1",
		"rc1." + strings.ToUpper(h.DBID) + ".1": "rc1." + strings.ToUpper(h.DBID) + ".1",
		"rc1." + h.DBID + ".99999999999999999999": "rc1." + h.DBID + ".99999999999999999999",
		// A position past the recording's own was never issued by it.
		store.FormatCursor(h.DBID, h.IngestSeq+1): store.FormatCursor(h.DBID, h.IngestSeq+1),
		h.Cursor + " ":           h.Cursor + " ",
		h.Cursor + "\nnext line": h.Cursor + `\nnext line`,
		long:                     long[:100] + "...",
	} {
		_, err := waitfor.Since(h, value)
		if want := "invalid cursor: " + shown; err == nil || err.Error() != want || !errors.Is(err, store.ErrInvalidCursor) {
			t.Errorf("Since(%q) = %v; want %q", value, err, want)
		}
	}
	if _, err := waitfor.Since(h, foreign); err == nil || err.Error() != "cursor belongs to a different recording database" ||
		!errors.Is(err, store.ErrForeignCursor) {
		t.Errorf("Since(a cursor of another recording) = %v", err)
	}
}
