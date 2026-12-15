package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// exceptionRow is an exception as ingest makes it from a span event or a log record.
func exceptionRow(id, request, typ, message string) model.Exception {
	return model.Exception{ID: id, RequestID: request, SpanID: "span-" + id, Type: typ, Message: message, Stack: "at total", At: 1}
}

func storedExceptionIDs(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SELECT id FROM exceptions ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// TestOneExceptionPerRequestTypeAndMessage is D-114's rule in WriteBatch (REQ-152 criterion 2,
// with Theo's conditions of 28 Oct 2026): a request keeps the first exception of each type and
// message, whether the repeat comes in the same batch or a later one, and whatever its source.
// A different message, type or request is a different exception, and rows that belong to no
// request are all stored.
func TestOneExceptionPerRequestTypeAndMessage(t *testing.T) {
	a := exceptionRow("a", "r1", "ValueError", "bad total")
	for _, tc := range []struct {
		name    string
		batches [][]model.Exception
		want    []string
	}{
		{"the same exception twice in one batch", [][]model.Exception{{a, exceptionRow("b", "r1", "ValueError", "bad total")}}, []string{"a"}},
		{"the same exception in a later batch", [][]model.Exception{{a}, {exceptionRow("b", "r1", "ValueError", "bad total")}}, []string{"a"}},
		{"the same exception, the other copy first", [][]model.Exception{{exceptionRow("b", "r1", "ValueError", "bad total")}, {a}}, []string{"b"}},
		{"same type, another message", [][]model.Exception{{a, exceptionRow("b", "r1", "ValueError", "bad tax")}}, []string{"a", "b"}},
		{"another type, same message", [][]model.Exception{{a}, {exceptionRow("b", "r1", "KeyError", "bad total")}}, []string{"a", "b"}},
		{"the same exception in another request", [][]model.Exception{{a}, {exceptionRow("b", "r2", "ValueError", "bad total")}}, []string{"a", "b"}},
		{"no request id, twice", [][]model.Exception{{exceptionRow("a", "", "ValueError", "bad total"), exceptionRow("b", "", "ValueError", "bad total")}}, []string{"a", "b"}},
		{"no request id, then in a request", [][]model.Exception{{exceptionRow("a", "", "ValueError", "bad total")}, {exceptionRow("b", "r1", "ValueError", "bad total")}}, []string{"a", "b"}},
		{"an empty type and message", [][]model.Exception{{exceptionRow("a", "r1", "", ""), exceptionRow("b", "r1", "", "")}}, []string{"a"}},
		{"the same id again", [][]model.Exception{{a}, {exceptionRow("a", "r1", "KeyError", "other")}}, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newTestStore(t)
			for _, excs := range tc.batches {
				write(t, st, Batch{Exceptions: excs})
			}
			if got := storedExceptionIDs(t, st.db); !slices.Equal(got, tc.want) {
				t.Errorf("stored exceptions %q, want %q", got, tc.want)
			}
		})
	}
}

// TestExceptionLookupUsesItsIndex pins the plan of the statement WriteBatch runs: it searches
// migration 2's partial index, which covers the lookup, so it never reads the exceptions the
// request already has. Without its term saying the request id is not empty, SQLite cannot use
// that index.
func TestExceptionLookupUsesItsIndex(t *testing.T) {
	st := newTestStore(t)
	rows, err := st.db.Query("EXPLAIN QUERY PLAN "+insertExceptionOnce, "id", "r1", "s1", "ValueError", "bad total", "at total", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	const want = "SEARCH exceptions USING COVERING INDEX idx_exceptions_once (request_id=? AND type=? AND message=?)"
	if !slices.Contains(plan, want) {
		t.Fatalf("plan = %q, want it to hold %q", plan, want)
	}
	for _, step := range plan {
		if strings.HasPrefix(step, "SCAN exceptions") {
			t.Errorf("plan scans the exceptions table: %q", plan)
		}
	}
}

// openV1 writes a v0.2.1 database of n requests and brings it to schema version 1 the way a
// version-1 core did, so migration 2 has a database to upgrade.
func openV1(t testing.TB, path string, n int) *sql.DB {
	t.Helper()
	writeV021DB(t, path, n)
	db := rawDB(t, path)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := migrate1(tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestMigration2IndexesExistingExceptions upgrades a version-1 database whose exceptions include
// repeats a version-1 core stored and one with no request: the open applies migration 2 only, the
// index covers every row that has a request, nothing is lost, and the next open applies nothing.
func TestMigration2IndexesExistingExceptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	db := openV1(t, path, 30)
	if _, err := db.Exec(`INSERT INTO exceptions (id,request_id,type,message,at) VALUES
		('repeat-1', ?1, 'Error', 'boom', 5), ('repeat-2', ?1, 'Error', 'boom', 6), ('no-request', '', 'Error', 'boom', 7)`, fmt.Sprintf("%032x", 1)); err != nil {
		t.Fatal(err)
	}
	var indexes int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name = 'idx_exceptions_once'").Scan(&indexes); err != nil || indexes != 0 {
		t.Fatalf("the version-1 database has %d idx_exceptions_once (%v), want none", indexes, err)
	}

	var applied []int
	afterMigration = func(v int) { applied = append(applied, v) }
	t.Cleanup(func() { afterMigration = nil })
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(applied, []int{2}) {
		t.Fatalf("opening a version-1 database applied migrations %v, want [2]", applied)
	}
	var version int
	var ddl string
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("user_version = %d (%v), want 2", version, err)
	}
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_exceptions_once'").Scan(&ddl); err != nil ||
		!strings.HasSuffix(ddl, "exceptions(request_id, type, message) WHERE request_id <> ''") {
		t.Fatalf("idx_exceptions_once is %q (%v), want ON exceptions(request_id, type, message) WHERE request_id <> ''", ddl, err)
	}
	var rows, indexed int
	if err := db.QueryRow("SELECT COUNT(*) FROM exceptions").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM exceptions INDEXED BY idx_exceptions_once WHERE request_id <> ''").Scan(&indexed); err != nil {
		t.Fatal(err)
	}
	if rows != 33 || indexed != 32 {
		t.Fatalf("%d exception rows, %d of them in the index; want the 33 the version-1 core stored, the 32 with a request indexed", rows, indexed)
	}
	var kept int
	if err := db.QueryRow("SELECT COUNT(*) FROM exceptions WHERE request_id = ?", fmt.Sprintf("%032x", 1)).Scan(&kept); err != nil || kept != 3 {
		t.Errorf("the request has %d exceptions after the upgrade (%v), want its 3 stored rows", kept, err)
	}
	st.Close()

	applied = nil
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if len(applied) != 0 {
		t.Fatalf("opening again applied migrations %v, want none", applied)
	}
}

// BenchmarkMigration2 measures how long migration 2 holds the write lock (NFR-104 allows
// 250 ms) when it upgrades a version-1 database, from scale_test.go's 40,000-request buffer to
// the most exceptions retention keeps at a raised 50,000-request buffer: one per request plus
// 10 × 50,000 that belong to no request. Each run drops the index and reapplies the migration.
//
//	go test -run '^$' -bench BenchmarkMigration2 -benchtime 5x ./internal/store
func BenchmarkMigration2(b *testing.B) {
	for _, tc := range []struct {
		name                  string
		attributed, noRequest int
	}{
		{"scale_test buffer, 4,000 exceptions", 4_000, 0},
		{"50,000 requests, one exception each", 50_000, 0},
		{"50,000 requests and the 500,000 retention allows with no request", 50_000, 500_000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			st, err := Open(filepath.Join(b.TempDir(), "rewynd.sqlite"))
			if err != nil {
				b.Fatal(err)
			}
			defer st.Close()
			seedExceptions(b, st, tc.attributed, tc.noRequest)
			var held time.Duration
			for b.Loop() {
				b.StopTimer()
				if _, err := st.db.Exec("DROP INDEX idx_exceptions_once; PRAGMA user_version = 1"); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				start := time.Now()
				if err := migrate(st.db); err != nil {
					b.Fatal(err)
				}
				held = max(held, time.Since(start))
			}
			b.ReportMetric(float64(held.Microseconds())/1000, "max-lock-ms")
		})
	}
}

// seedExceptions writes attributed exceptions, one per request, and noRequest ones with no
// request id, each with a realistic message and stack, 5,000 rows per batch.
func seedExceptions(b *testing.B, st *Store, attributed, noRequest int) {
	b.Helper()
	stack := strings.Repeat("  File \"/srv/shop/orders.py\", line 42, in total\n", 8)
	for start := 0; start < attributed+noRequest; start += 5000 {
		var batch Batch
		for i := start; i < min(start+5000, attributed+noRequest); i++ {
			request := ""
			if i < attributed {
				request = fmt.Sprintf("%032x", i)
			}
			batch.Exceptions = append(batch.Exceptions, model.Exception{ID: fmt.Sprintf("exc_%032x", i), RequestID: request,
				Type: "ValueError", Message: fmt.Sprintf("order %d: total 49.00 does not match the ledger entry", i), Stack: stack, At: int64(i)})
		}
		if err := st.WriteBatch(batch); err != nil {
			b.Fatal(err)
		}
	}
}

// The benchmark below uses only identifiers the base commit 9713d31 has, so the same code
// measures WriteBatch before and after the one-exception rule:
//
//	go test -run '^$' -bench BenchmarkWriteBatchExceptions -benchmem -count 6 ./internal/store

// BenchmarkWriteBatchExceptions measures WriteBatch on exceptions. "trace then logs" writes one
// failed request as ingest stores it, into a buffer of 1,000 such requests: its trace (the
// request, 10 spans and 3 span-event exceptions), then its logs (5 lines, 3 of them carrying the
// same exceptions). "one request, N exceptions" is a long job recording N distinct exceptions in
// batches of 100; last-batch-ms is how long its last batch held the write lock.
func BenchmarkWriteBatchExceptions(b *testing.B) {
	b.Run("trace then logs", func(b *testing.B) {
		st, err := Open(filepath.Join(b.TempDir(), "rewynd.sqlite"))
		if err != nil {
			b.Fatal(err)
		}
		defer st.Close()
		n := 0
		next := func() (Batch, Batch) {
			n++
			return failedRequest(fmt.Sprintf("%032x", n))
		}
		for range 1000 {
			trace, logs := next()
			if err := errors.Join(st.WriteBatch(trace), st.WriteBatch(logs)); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportAllocs()
		for b.Loop() {
			b.StopTimer()
			trace, logs := next()
			b.StartTimer()
			if err := errors.Join(st.WriteBatch(trace), st.WriteBatch(logs)); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, n := range []int{1_000, 5_000, 20_000} {
		b.Run(fmt.Sprintf("one request, %d exceptions", n), func(b *testing.B) {
			st, err := Open(filepath.Join(b.TempDir(), "rewynd.sqlite"))
			if err != nil {
				b.Fatal(err)
			}
			defer st.Close()
			run := 0
			var last time.Duration
			for b.Loop() {
				run++
				job := fmt.Sprintf("job-%d", run)
				for first := 0; first < n; first += 100 {
					var batch Batch
					for i := first; i < first+100; i++ {
						batch.Exceptions = append(batch.Exceptions, model.Exception{ID: fmt.Sprintf("%s-%d", job, i), RequestID: job,
							Type: "ValueError", Message: fmt.Sprintf("item %d: total 49.00 does not match the ledger entry", i), Stack: "at reconcile", At: int64(i)})
					}
					start := time.Now()
					if err := st.WriteBatch(batch); err != nil {
						b.Fatal(err)
					}
					last = time.Since(start)
				}
			}
			b.ReportMetric(float64(last.Microseconds())/1000, "last-batch-ms")
		})
	}
}

// failedRequest is one failed request's two exports as ingest decodes them.
func failedRequest(id string) (trace, logs Batch) {
	trace.Requests = []model.Request{{ID: id, TraceID: id, Service: "shop", Kind: model.KindHTTP, Method: "POST",
		Path: "/api/orders", StatusCode: 500, StartedAt: 1, EndedAt: 2, DurationMs: 1, Error: true}}
	for s := range 10 {
		trace.Spans = append(trace.Spans, model.Span{SpanID: fmt.Sprintf("%s-%d", id, s), RequestID: id, TraceID: id,
			Type: model.SpanInternal, Name: "step", Attributes: map[string]any{"service.name": "shop"}})
	}
	for e := range 3 {
		msg := fmt.Sprintf("step %d: total 49.00 does not match the ledger entry", e)
		trace.Exceptions = append(trace.Exceptions, model.Exception{ID: fmt.Sprintf("%s-se%d", id, e), RequestID: id,
			SpanID: fmt.Sprintf("%s-%d", id, e), Type: "ValueError", Message: msg, Stack: "at total", At: 1})
		logs.Exceptions = append(logs.Exceptions, model.Exception{ID: fmt.Sprintf("%s-le%d", id, e), RequestID: id,
			SpanID: fmt.Sprintf("%s-%d", id, e), Type: "ValueError", Message: msg, Stack: "at total", At: 1})
	}
	for l := range 5 {
		logs.Logs = append(logs.Logs, model.Log{ID: fmt.Sprintf("%s-l%d", id, l), RequestID: id, TraceID: id, Level: "error", Message: "order failed"})
	}
	return trace, logs
}
