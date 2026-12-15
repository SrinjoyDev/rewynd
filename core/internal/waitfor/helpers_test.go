package waitfor_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// fakeClock is a wait's injected clock. It starts at the real time plus an offset, so a request
// the store records just before (stamped with the core's real clock) is that offset old when
// the wait starts. It moves only when the wait sleeps: After(d) advances it by d at once, first
// running each scheduled event that falls due, so a wait under it takes no wall time.
type fakeClock struct {
	mu     sync.Mutex
	start  time.Time
	now    time.Time
	events []event
}

type event struct {
	at time.Duration // after the clock's start
	do func()
}

func newClock(offset time.Duration) *fakeClock {
	now := time.Now().Add(offset)
	return &fakeClock{start: now, now: now}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var due []event
	for len(c.events) > 0 && c.events[0].at <= now.Sub(c.start) {
		due, c.events = append(due, c.events[0]), c.events[1:]
	}
	c.mu.Unlock()
	for _, e := range due {
		e.do()
	}
	ch := make(chan time.Time, 1)
	ch <- now
	return ch
}

// at schedules do once the clock has moved d past its start. Events are added in time order.
func (c *fakeClock) at(d time.Duration, do func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event{d, do})
}

// elapsed is how far the clock has moved since its start: the time the wait slept.
func (c *fakeClock) elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.Sub(c.start)
}

// newStore opens an empty recording in the test's temp directory.
func newStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, path
}

// id is a request id whose first 8 characters, its short id, are n in hex.
func id(n int) string { return fmt.Sprintf("%08x", n) + strings.Repeat("0", 24) }

// httpReq is an HTTP request of service that started at startedAt (the application's clock).
func httpReq(n int, service, method, path string, status int, startedAt int64) model.Request {
	return model.Request{ID: id(n), TraceID: id(n), Service: service, Kind: model.KindHTTP, Method: method, Path: path,
		StatusCode: status, Error: status >= 500, StartedAt: startedAt, EndedAt: startedAt + 1_000_000, DurationMs: 1}
}

// record stores one batch, as the core does for one export.
func record(t *testing.T, st *store.Store, b store.Batch) {
	t.Helper()
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
}

func recordReqs(t *testing.T, st *store.Store, reqs ...model.Request) {
	t.Helper()
	record(t, st, store.Batch{Requests: reqs})
}

func clearBuffer(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Clear(); err != nil {
		t.Fatal(err)
	}
}

// exec runs SQL on the recording through a connection of its own, to set what the store's own
// API never sets: when the core recorded a row, or cleared.
func exec(t *testing.T, path, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// backdate makes it as if the core had first recorded the requests d earlier.
func backdate(t *testing.T, path string, d time.Duration, ids ...string) {
	t.Helper()
	for _, id := range ids {
		exec(t, path, "UPDATE requests SET recorded_at = recorded_at - ? WHERE id = ?", d.Nanoseconds(), id)
	}
}

// backdateClear makes it as if the last clear had happened d earlier.
func backdateClear(t *testing.T, path string, d time.Duration) {
	t.Helper()
	exec(t, path, "UPDATE meta SET value = value - ? WHERE key = 'last_clear_at'", d.Nanoseconds())
}

func ptr[T any](v T) *T { return &v }

// missedMessage is REQ-104's message for a match recorded before the baseline.
func missedMessage(timeout, age, short, method, path, status string) string {
	return "timed out after " + timeout + " with no matching request; the newest match was recorded " + age +
		" before you started waiting: " + short + " " + method + " " + path + " " + status +
		". If that is the one you meant, read it with get_request " + short + " (CLI: rewynd show " + short +
		"), or trigger the endpoint again."
}
