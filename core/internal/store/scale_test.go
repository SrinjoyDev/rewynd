package store

// Regression tests for the store defects measured at d72bf91 (memory store-scale-limits-d72bf91).
// They use only identifiers that exist at that commit, so this file also runs there and fails.

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// largeBuffer is above SQLite's 32,766 bound variables, so one IN (…) list of every id fails.
const largeBuffer = 40_000

// seedRequests writes n requests, 2,000 per batch. Request i starts at i+1 ns; every tenth
// carries a query, a log and an exception, so enrichment and pruning have children to handle.
func seedRequests(t testing.TB, st *Store, n int) {
	t.Helper()
	for start := 0; start < n; start += 2000 {
		var b Batch
		for i := start; i < min(start+2000, n); i++ {
			id := fmt.Sprintf("%032x", i)
			b.Requests = append(b.Requests, model.Request{
				ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP, Method: "GET",
				Path: fmt.Sprintf("/items/%d", i), StatusCode: 200,
				StartedAt: int64(i + 1), EndedAt: int64(i + 2), DurationMs: 1,
			})
			if i%10 == 0 {
				b.Spans = append(b.Spans, model.Span{
					SpanID: "q" + id, RequestID: id, TraceID: id, Type: model.SpanDBQuery, Name: "SELECT",
					Attributes: map[string]any{"db.statement": "SELECT 1", "db.statement.norm": "SELECT ?"},
				})
				b.Logs = append(b.Logs, model.Log{ID: "l" + id, RequestID: id, TraceID: id, Level: "info", Message: "hi"})
				b.Exceptions = append(b.Exceptions, model.Exception{ID: "e" + id, RequestID: id, Type: "Error"})
			}
		}
		if err := st.WriteBatch(b); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func countRows(t testing.TB, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// TestListAndPruneLargeBuffer is AC-1: at d72bf91 both calls fail with "too many SQL variables".
func TestListAndPruneLargeBuffer(t *testing.T) {
	st := newTestStore(t)
	seedRequests(t, st, largeBuffer)

	reqs, err := st.ListRequests(ListOptions{Limit: largeBuffer})
	if err != nil {
		t.Fatalf("list %d requests: %v", largeBuffer, err)
	}
	if len(reqs) != largeBuffer {
		t.Fatalf("listed %d requests, want %d", len(reqs), largeBuffer)
	}
	var queries, logs, exceptions int
	for _, r := range reqs {
		queries += r.Counts.Queries
		logs += r.Counts.Logs
		exceptions += r.Counts.Exceptions
	}
	if want := largeBuffer / 10; queries != want || logs != want || exceptions != want {
		t.Fatalf("enriched counts queries=%d logs=%d exceptions=%d, want %d each", queries, logs, exceptions, want)
	}

	const keep = 1000
	if err := st.Prune(keep); err != nil {
		t.Fatalf("prune a %d-request buffer to %d: %v", largeBuffer, keep, err)
	}
	if n, _ := st.Count(); n != keep {
		t.Fatalf("count after prune = %d, want %d", n, keep)
	}
	// The newest keep requests survive, with exactly their own children.
	left, err := st.ListRequests(ListOptions{Limit: largeBuffer})
	if err != nil {
		t.Fatal(err)
	}
	if left[len(left)-1].StartedAt != largeBuffer-keep+1 {
		t.Fatalf("oldest kept request started at %d, want %d", left[len(left)-1].StartedAt, largeBuffer-keep+1)
	}
	for _, table := range []string{"spans", "logs", "exceptions"} {
		if n := countRows(t, st.db, table); n != keep/10 {
			t.Fatalf("%s left after prune = %d, want %d", table, n, keep/10)
		}
	}
}

// TestPragmasOnEveryPooledConnection is AC-2: at d72bf91 busy_timeout reads 5000, 0, 0.
func TestPragmasOnEveryPooledConnection(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	var conns []*sql.Conn
	for i := 0; i < 3; i++ { // held together, so the pool hands out three distinct connections
		c, err := st.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
	}
	for i, c := range conns {
		var busy, sync, fk int
		var journal string
		for q, dst := range map[string]any{
			"PRAGMA busy_timeout": &busy, "PRAGMA synchronous": &sync,
			"PRAGMA foreign_keys": &fk, "PRAGMA journal_mode": &journal,
		} {
			if err := c.QueryRowContext(ctx, q).Scan(dst); err != nil {
				t.Fatalf("connection %d %s: %v", i, q, err)
			}
		}
		if busy != 5000 || sync != 1 || fk != 0 || journal != "wal" {
			t.Errorf("connection %d: busy_timeout=%d synchronous=%d foreign_keys=%d journal_mode=%s, want 5000 1 (NORMAL) 0 wal",
				i, busy, sync, fk, journal)
		}
	}
}

// TestWriteTransactionsBeginImmediate is AC-2: a transaction from the store's pool holds the
// write lock from its BEGIN, so a writer elsewhere cannot take it in between. At d72bf91 the
// BEGIN is deferred and takes no lock until the first write.
func TestWriteTransactionsBeginImmediate(t *testing.T) {
	st := newTestStore(t)
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	other, err := Open(st.path(t))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	c, err := other.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(context.Background(), "PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := c.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err == nil {
		c.ExecContext(context.Background(), "ROLLBACK")
		t.Fatal("another writer took the write lock while a store transaction was open: the store's BEGIN is not IMMEDIATE")
	}
	if time.Since(start) > time.Second {
		t.Fatal("probe waited although busy_timeout was 0")
	}
}

// path is the store's database file, read from SQLite so the test needs no extra field.
func (s *Store) path(t testing.TB) string {
	t.Helper()
	var seq int
	var name, file string
	if err := s.db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	return file
}
