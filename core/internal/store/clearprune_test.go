package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// childTables are the tables whose rows belong to a request.
var childTables = []string{"spans", "logs", "exceptions", "request_services"}

// familyBatch writes n requests, each with a span in its own service and in "shared", a log
// and an exception; request i starts at i+1.
func familyBatch(n int) Batch {
	var b Batch
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("req%02d", i)
		b.Requests = append(b.Requests, request(id, fmt.Sprintf("svc%02d", i), int64(i+1)))
		for _, svc := range []string{fmt.Sprintf("svc%02d", i), "shared"} {
			b.Spans = append(b.Spans, model.Span{SpanID: id + svc, RequestID: id, TraceID: id, Type: model.SpanInternal,
				Attributes: map[string]any{"service.name": svc}})
		}
		b.Logs = append(b.Logs, model.Log{ID: "l" + id, RequestID: id, TraceID: id})
		b.Exceptions = append(b.Exceptions, model.Exception{ID: "e" + id, RequestID: id})
	}
	return b
}

func metaValue(t *testing.T, st *Store, key string) any {
	t.Helper()
	var v any
	if err := st.db.QueryRow("SELECT value FROM meta WHERE key=?", key).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// failDeletesOf makes every DELETE on table abort, so a test can fail an operation at its
// last step and see whether the earlier steps were rolled back.
func failDeletesOf(t *testing.T, st *Store, table string) {
	t.Helper()
	if _, err := st.db.Exec("CREATE TRIGGER fail_delete BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(ABORT, 'injected failure'); END"); err != nil {
		t.Fatal(err)
	}
}

// TestClearRecordsTheClear is AC-3: a clear empties every table, increments clear_epoch, sets
// last_clear_at from the core's clock and never resets ingest_seq.
func TestClearRecordsTheClear(t *testing.T) {
	st := newTestStore(t)
	now := time.Unix(1_800_000_000, 5)
	fixClock(st, &now)
	if err := st.WriteBatch(familyBatch(4)); err != nil {
		t.Fatal(err)
	}
	for epoch := int64(1); epoch <= 2; epoch++ {
		now = now.Add(time.Second)
		if err := st.Clear(); err != nil {
			t.Fatal(err)
		}
		for _, table := range append([]string{"requests"}, childTables...) {
			if n := countRows(t, st.db, table); n != 0 {
				t.Fatalf("%s has %d rows after clear", table, n)
			}
		}
		if got := metaValue(t, st, "clear_epoch"); got != epoch {
			t.Fatalf("clear_epoch = %v, want %d", got, epoch)
		}
		if got := metaValue(t, st, "last_clear_at"); got != now.UnixNano() {
			t.Fatalf("last_clear_at = %v, want %d", got, now.UnixNano())
		}
		if got := metaValue(t, st, "ingest_seq"); got != int64(1) {
			t.Fatalf("ingest_seq = %v after clear, want 1 (never reset)", got)
		}
	}
}

// TestClearIsOneTransaction is AC-3: when the clear's last delete fails, nothing was deleted
// and the clear is not recorded. Four separate statements would leave requests deleted.
func TestClearIsOneTransaction(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(familyBatch(4)); err != nil {
		t.Fatal(err)
	}
	failDeletesOf(t, st, "request_services")
	if err := st.Clear(); err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("clear = %v, want the injected failure", err)
	}
	for table, want := range map[string]int{"requests": 4, "spans": 8, "logs": 4, "exceptions": 4, "request_services": 8} {
		if n := countRows(t, st.db, table); n != want {
			t.Fatalf("a failed clear left %d rows in %s, want all %d", n, table, want)
		}
	}
	if got := metaValue(t, st, "clear_epoch"); got != int64(0) {
		t.Fatalf("a failed clear moved clear_epoch to %v", got)
	}
}

// TestPruneRemovesEvictedRequestsEverywhere is AC-3.
func TestPruneRemovesEvictedRequestsEverywhere(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(familyBatch(10)); err != nil {
		t.Fatal(err)
	}
	if err := st.Prune(4); err != nil {
		t.Fatal(err)
	}
	kept := []string{"req09", "req08", "req07", "req06"}
	reqs, err := st.ListRequests(ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(reqs); !slices.Equal(got, kept) {
		t.Fatalf("kept %v, want the newest four %v", got, kept)
	}
	for _, table := range childTables {
		var orphans int
		if err := st.db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE request_id NOT IN ('req06','req07','req08','req09')").Scan(&orphans); err != nil {
			t.Fatal(err)
		}
		if orphans != 0 {
			t.Fatalf("%s keeps %d rows of evicted requests", table, orphans)
		}
	}
	if n := countRows(t, st.db, "request_services"); n != 8 {
		t.Fatalf("request_services has %d rows, want the kept requests' 8", n)
	}
}

// TestPruneIsOneTransaction is AC-3: a failure at the last table rolls the whole prune back.
func TestPruneIsOneTransaction(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(familyBatch(10)); err != nil {
		t.Fatal(err)
	}
	failDeletesOf(t, st, "request_services")
	if err := st.Prune(4); err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("prune = %v, want the injected failure", err)
	}
	for table, want := range map[string]int{"requests": 10, "spans": 20, "logs": 10, "exceptions": 10} {
		if n := countRows(t, st.db, table); n != want {
			t.Fatalf("a failed prune left %d rows in %s, want all %d", n, table, want)
		}
	}
}

// TestPruneRemovesServicesOfVanishedRequests is AC-3: request_services rows whose request no
// longer exists (as a v0.2.1 client's Clear leaves them) are removed, while a trace whose
// spans wait for their root keeps its rows.
func TestPruneRemovesServicesOfVanishedRequests(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(familyBatch(3)); err != nil {
		t.Fatal(err)
	}
	// v0.2.1's Clear: the four tables it knows, and nothing else.
	for _, table := range []string{"requests", "spans", "logs", "exceptions"} {
		if _, err := st.db.Exec("DELETE FROM " + table); err != nil {
			t.Fatal(err)
		}
	}
	pending := Batch{Spans: []model.Span{{SpanID: "child", RequestID: "pending", TraceID: "pending",
		Type: model.SpanDBQuery, Attributes: map[string]any{"service.name": "orders"}}}}
	if err := st.WriteBatch(pending); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("live", "api", 99)}}); err != nil {
		t.Fatal(err)
	}
	if svcs, err := st.Services(); err != nil || len(svcs) != 1 || svcs[0].Name != "api" {
		t.Fatalf("services before prune = %+v (%v), want only api: leftovers match no request", svcs, err)
	}
	if err := st.Prune(1000); err != nil {
		t.Fatal(err)
	}
	if got, want := serviceRows(t, st.db), []string{"live api", "pending orders"}; !slices.Equal(got, want) {
		t.Fatalf("request_services after prune = %q, want %q", got, want)
	}
}

// TestPruneSweepsOrphanServicesInBoundedSteps: each prune checks at most sweepBatch
// request_services rows for orphans, and successive prunes remove every one of them.
func TestPruneSweepsOrphanServicesInBoundedSteps(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("zz-live", "api", 1)}}); err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var orphans []serviceRow
	for i := 0; i < 2*sweepBatch+2000; i++ {
		orphans = append(orphans, serviceRow{fmt.Sprintf("orphan%05d", i), "gone"})
	}
	if err := insertServices(tx, orphans, false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, left := range []int{sweepBatch + 2000, 2000, 0, 0} {
		if err := st.Prune(1000); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := st.db.QueryRow("SELECT COUNT(*) FROM request_services WHERE service = 'gone'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != left {
			t.Fatalf("after a prune %d orphan rows are left, want %d", n, left)
		}
	}
	if got := serviceRows(t, st.db); !slices.Equal(got, []string{"zz-live api"}) {
		t.Fatalf("request_services = %q, want only the live request's row", got)
	}
}
