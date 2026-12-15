package store

// Retention of the rows that belong to no request (agent-loop requirements REQ-120 to REQ-122,
// D-108). These tests use only identifiers the store had at bd77d11, so this file also runs
// there and shows the defect: rows with no request id and orphan traces are never pruned.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// noRequestLogs is n logs that belong to no request (an empty request id), the first at first
// and each next one 1 ns later.
func noRequestLogs(n int, first int64) Batch {
	var b Batch
	for i := 0; i < n; i++ {
		b.Logs = append(b.Logs, model.Log{ID: fmt.Sprintf("u%d-%d", first, i), At: first + int64(i), Level: "info", Message: "tick"})
	}
	return b
}

// orphanTrace is a trace with spans, a log and an exception and no request row: what a
// timer-driven job without a consumer span records. Its spans run from at to at+spans.
func orphanTrace(id string, at int64, spans int) Batch {
	var b Batch
	for i := 0; i < spans; i++ {
		b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("%s-s%d", id, i), RequestID: id, TraceID: id,
			Type: model.SpanDBQuery, StartedAt: at + int64(i), EndedAt: at + int64(i) + 1,
			Attributes: map[string]any{"service.name": "worker"}})
	}
	b.Logs = append(b.Logs, model.Log{ID: id + "-l", RequestID: id, TraceID: id, At: at, Message: "job ran"})
	b.Exceptions = append(b.Exceptions, model.Exception{ID: id + "-e", RequestID: id, Type: "Error", At: at})
	return b
}

// requestsFrom is n requests whose starts are first, first+step, …
func requestsFrom(prefix string, n int, first, step int64) Batch {
	var b Batch
	for i := 0; i < n; i++ {
		b.Requests = append(b.Requests, request(fmt.Sprintf("%s%03d", prefix, i), "api", first+int64(i)*step))
	}
	return b
}

func write(t *testing.T, st *Store, batches ...Batch) {
	t.Helper()
	for _, b := range batches {
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
}

func prune(t *testing.T, st *Store, max int) {
	t.Helper()
	if err := st.Prune(max); err != nil {
		t.Fatalf("prune: %v", err)
	}
}

// int64s runs a one-column query.
func int64s(t *testing.T, st *Store, query string, args ...any) []int64 {
	t.Helper()
	rows, err := st.db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func noRequestLogTimes(t *testing.T, st *Store) []int64 {
	return int64s(t, st, "SELECT at FROM logs WHERE request_id = '' ORDER BY at")
}

func between(from, to int64) []int64 {
	out := []int64{}
	for v := from; v <= to; v++ {
		out = append(out, v)
	}
	return out
}

// rowsOfTrace counts the spans, logs and exceptions that carry a trace id.
func rowsOfTrace(t *testing.T, st *Store, id string) (spans, logs, exceptions int) {
	t.Helper()
	for table, n := range map[string]*int{"spans": &spans, "logs": &logs, "exceptions": &exceptions} {
		if err := st.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE request_id = ?", id).Scan(n); err != nil {
			t.Fatal(err)
		}
	}
	return spans, logs, exceptions
}

// orphanSpanTraces lists, sorted, the trace ids that have spans but no request row.
func orphanSpanTraces(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.db.Query("SELECT DISTINCT request_id FROM spans WHERE request_id NOT IN (SELECT id FROM requests) ORDER BY request_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func countWhere(t *testing.T, st *Store, table, where string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE " + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPruneCapsLogsThatBelongToNoRequest is AC-1's regression: with MaxRequests 10, 500 logs
// with an empty request id are pruned to the newest 100 by log time. At bd77d11 all 500 remain.
func TestPruneCapsLogsThatBelongToNoRequest(t *testing.T) {
	st := newTestStore(t)
	write(t, st, noRequestLogs(500, 1))
	prune(t, st, 10)
	if got := noRequestLogTimes(t, st); !slices.Equal(got, between(401, 500)) {
		t.Fatalf("%d logs with no request id remain (log times %d…), want the newest 100 (401…500)", len(got), got[:min(3, len(got))])
	}
}

// TestPruneCapKeepsExactlyTheNewest: logs that share a log time still leave exactly the cap,
// the ones written last among them.
func TestPruneCapKeepsExactlyTheNewest(t *testing.T) {
	st := newTestStore(t)
	b := noRequestLogs(150, 7)
	for i := range b.Logs {
		b.Logs[i].At = 7
		b.Logs[i].Message = fmt.Sprintf("tick %03d", i)
	}
	write(t, st, b)
	prune(t, st, 10)
	rows, err := st.db.Query("SELECT message FROM logs WHERE request_id = '' ORDER BY message")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, m)
	}
	if len(kept) != 100 || kept[0] != "tick 050" || kept[99] != "tick 149" {
		t.Fatalf("kept %d logs (%v … %v), want the 100 written last, tick 050 to tick 149", len(kept), kept[:min(1, len(kept))], kept[max(0, len(kept)-1):])
	}
}

// TestPruneKeepsLogsWithNoRequestInsideTheBufferWindow is AC-2: with the buffer at capacity,
// logs with no request id that are older than the oldest retained request's start go, newer
// ones stay within the cap; below capacity only the cap applies; and the logs of a retained
// request are never deleted by these rules, however old or many.
func TestPruneKeepsLogsWithNoRequestInsideTheBufferWindow(t *testing.T) {
	retainedLogs := func(id string, n int) Batch {
		var b Batch
		for i := 0; i < n; i++ {
			b.Logs = append(b.Logs, model.Log{ID: fmt.Sprintf("%s-l%d", id, i), RequestID: id, TraceID: id, At: int64(i + 1), Message: "handled"})
		}
		return b
	}
	t.Run("at capacity, the window", func(t *testing.T) {
		st := newTestStore(t)
		// Ten requests started at 1000…1009 fill MaxRequests 10; logs run from 990 to 1009.
		write(t, st, requestsFrom("r", 10, 1000, 1), noRequestLogs(20, 990), retainedLogs("r000", 200))
		prune(t, st, 10)
		if got := noRequestLogTimes(t, st); !slices.Equal(got, between(1000, 1009)) {
			t.Fatalf("logs with no request id at %v remain, want those at or after the oldest start 1000: %v", got, between(1000, 1009))
		}
		if _, logs, _ := rowsOfTrace(t, st, "r000"); logs != 200 {
			t.Fatalf("the retained request keeps %d of its 200 logs", logs)
		}
	})
	t.Run("at capacity, the window and the cap", func(t *testing.T) {
		st := newTestStore(t)
		write(t, st, requestsFrom("r", 10, 1000, 1), noRequestLogs(30, 970), noRequestLogs(150, 1000))
		prune(t, st, 10)
		if got := noRequestLogTimes(t, st); !slices.Equal(got, between(1050, 1149)) {
			t.Fatalf("%d logs with no request id remain, want the newest 100 inside the window (1050…1149)", len(got))
		}
	})
	t.Run("below capacity, only the cap", func(t *testing.T) {
		st := newTestStore(t)
		write(t, st, requestsFrom("r", 9, 1000, 1), noRequestLogs(20, 990), retainedLogs("r000", 200))
		prune(t, st, 10)
		if got := noRequestLogTimes(t, st); !slices.Equal(got, between(990, 1009)) {
			t.Fatalf("below capacity logs with no request id at %v remain, want all 20 (the window does not apply)", got)
		}
		write(t, st, noRequestLogs(100, 2000))
		prune(t, st, 10)
		if got := noRequestLogTimes(t, st); !slices.Equal(got, between(2000, 2099)) {
			t.Fatalf("%d logs with no request id remain, want the newest 100 (2000…2099)", len(got))
		}
		if _, logs, _ := rowsOfTrace(t, st, "r000"); logs != 200 {
			t.Fatalf("the retained request keeps %d of its 200 logs", logs)
		}
	})
}

// TestPruneCapsRowsWithNoRequestInEveryTable: an export that carried no trace id leaves spans
// and exceptions with an empty request id too (and an exception recorded from such a log will,
// REQ-152 criterion 3); they are capped like logs.
func TestPruneCapsRowsWithNoRequestInEveryTable(t *testing.T) {
	st := newTestStore(t)
	var b Batch
	for i := 0; i < 300; i++ {
		b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("s%03d", i), Type: model.SpanInternal, StartedAt: int64(i + 1)})
		b.Exceptions = append(b.Exceptions, model.Exception{ID: fmt.Sprintf("e%03d", i), Type: "Error", At: int64(i + 1)})
	}
	write(t, st, b)
	prune(t, st, 10)
	if got := int64s(t, st, "SELECT started_at FROM spans WHERE request_id = '' ORDER BY started_at"); !slices.Equal(got, between(201, 300)) {
		t.Fatalf("%d spans with no request id remain, want the newest 100 (201…300)", len(got))
	}
	if got := int64s(t, st, "SELECT at FROM exceptions WHERE request_id = '' ORDER BY at"); !slices.Equal(got, between(201, 300)) {
		t.Fatalf("%d exceptions with no request id remain, want the newest 100 (201…300)", len(got))
	}
}

// TestClearRemovesRowsThatBelongToNoRequest is AC-2: clear still removes everything.
func TestClearRemovesRowsThatBelongToNoRequest(t *testing.T) {
	st := newTestStore(t)
	write(t, st, requestsFrom("r", 3, 1, 1), noRequestLogs(50, 1), orphanTrace("orphan", 1, 3))
	if err := st.Clear(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"requests", "spans", "logs", "exceptions", "request_services"} {
		if n := countWhere(t, st, table, "1"); n != 0 {
			t.Fatalf("%s has %d rows after clear", table, n)
		}
	}
}

// TestPruneStopsWhenTheBufferIsCleared: a clear that lands between two of a prune's transactions
// ends the tick, so nothing recorded after the clear is judged by what was read before it. A
// trigger stands in for the clear, moving clear_epoch as the eviction commits.
func TestPruneStopsWhenTheBufferIsCleared(t *testing.T) {
	st := newTestStore(t)
	write(t, st, requestsFrom("r", 20, 1, 1), noRequestLogs(500, 1))
	if _, err := st.db.Exec("CREATE TRIGGER cleared AFTER DELETE ON requests BEGIN UPDATE meta SET value = value + 1 WHERE key = 'clear_epoch'; END"); err != nil {
		t.Fatal(err)
	}
	prune(t, st, 10)
	if n, _ := st.Count(); n != 10 {
		t.Fatalf("%d requests after the prune, want the newest 10: the eviction ran before the clear", n)
	}
	if n := countWhere(t, st, "logs", "request_id = ''"); n != 500 {
		t.Fatalf("%d of 500 logs with no request id remain, want all: the tick ends at the clear", n)
	}
}

// TestPruneCapsOrphanTraces is AC-3's regression: with MaxRequests 10, 200 orphan traces of one
// span each are pruned to at most 100 orphan span rows, the survivors being the newest traces,
// each still whole. At bd77d11 all 200 remain.
func TestPruneCapsOrphanTraces(t *testing.T) {
	st := newTestStore(t)
	var want []string
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("orphan%03d", i)
		write(t, st, orphanTrace(id, int64(i+1)*10, 1))
		if i >= 100 {
			want = append(want, id)
		}
	}
	prune(t, st, 10)
	if n := countWhere(t, st, "spans", "request_id NOT IN (SELECT id FROM requests)"); n > 100 {
		t.Fatalf("%d orphan span rows remain, want at most 100", n)
	}
	if got := orphanSpanTraces(t, st); !slices.Equal(got, want) {
		t.Fatalf("%d orphan traces remain (%v…), want the newest 100 (orphan100…orphan199)", len(got), got[:min(2, len(got))])
	}
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("orphan%03d", i)
		spans, logs, exceptions := rowsOfTrace(t, st, id)
		if kept := slices.Contains(want, id); kept && (spans != 1 || logs != 1 || exceptions != 1) || !kept && spans+logs+exceptions != 0 {
			t.Fatalf("%s left %d spans, %d logs and %d exceptions: a trace is kept or deleted whole", id, spans, logs, exceptions)
		}
	}
}

// TestPruneDeletesOrphanTracesWhole is AC-3: whole traces go, oldest first by their newest row,
// until the orphan spans fit; a trace whose spans are old but whose newest row is recent counts
// as recent.
func TestPruneDeletesOrphanTracesWhole(t *testing.T) {
	st := newTestStore(t)
	for i := 0; i < 30; i++ { // 210 orphan spans, 7 a trace, trace i at i*100
		write(t, st, orphanTrace(fmt.Sprintf("job%02d", i), int64(i)*100, 7))
	}
	// Old spans, but a log written after every other row.
	revived := orphanTrace("revived", 1, 7)
	revived.Logs[0].At = 1_000_000
	write(t, st, revived)
	prune(t, st, 10)

	// 100 spans fit: revived (the newest) and the 13 newest jobs, 98 spans.
	want := []string{"revived"}
	for i := 17; i < 30; i++ {
		want = append(want, fmt.Sprintf("job%02d", i))
	}
	slices.Sort(want)
	if got := orphanSpanTraces(t, st); !slices.Equal(got, want) {
		t.Fatalf("orphan traces left: %v, want %v", got, want)
	}
	for _, id := range append([]string{"revived"}, func() (ids []string) {
		for i := 0; i < 30; i++ {
			ids = append(ids, fmt.Sprintf("job%02d", i))
		}
		return
	}()...) {
		spans, logs, exceptions := rowsOfTrace(t, st, id)
		if kept := slices.Contains(want, id); kept && (spans != 7 || logs != 1 || exceptions != 1) || !kept && spans+logs+exceptions != 0 {
			t.Fatalf("%s left %d spans, %d logs and %d exceptions: a trace is kept or deleted whole", id, spans, logs, exceptions)
		}
	}
}

// TestPruneCapsOrphanTracesWithoutSpans: an orphan trace may have logs and no spans (its span
// never ended, so it was never exported); such logs are capped the same way, whole traces first.
func TestPruneCapsOrphanTracesWithoutSpans(t *testing.T) {
	st := newTestStore(t)
	var b Batch
	for i := 0; i < 150; i++ {
		id := fmt.Sprintf("open%03d", i)
		b.Logs = append(b.Logs, model.Log{ID: id + "-l", RequestID: id, TraceID: id, At: int64(i + 1)})
	}
	write(t, st, b)
	prune(t, st, 10)
	if got := int64s(t, st, "SELECT at FROM logs WHERE request_id <> '' ORDER BY at"); !slices.Equal(got, between(51, 150)) {
		t.Fatalf("%d orphan logs remain, want the newest 100 traces' logs (51…150)", len(got))
	}
}

// TestPruneNeverLeavesAPartialTrace: when deleting one orphan trace fails, its spans, logs and
// exceptions all stay, and every other trace is either whole or gone.
func TestPruneNeverLeavesAPartialTrace(t *testing.T) {
	st := newTestStore(t)
	for i := 0; i < 40; i++ {
		write(t, st, orphanTrace(fmt.Sprintf("job%02d", i), int64(i+1)*100, 5))
	}
	if _, err := st.db.Exec("CREATE TRIGGER fail_one BEFORE DELETE ON exceptions WHEN OLD.request_id = 'job15' BEGIN SELECT RAISE(ABORT, 'injected failure'); END"); err != nil {
		t.Fatal(err)
	}
	if err := st.Prune(10); err != nil && !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("prune = %v, want nil or the injected failure", err)
	}
	if spans, logs, exceptions := rowsOfTrace(t, st, "job15"); spans != 5 || logs != 1 || exceptions != 1 {
		t.Fatalf("job15, whose delete failed, has %d spans, %d logs and %d exceptions, want all of 5, 1 and 1", spans, logs, exceptions)
	}
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("job%02d", i)
		if spans, logs, exceptions := rowsOfTrace(t, st, id); !(spans == 5 && logs == 1 && exceptions == 1) && spans+logs+exceptions != 0 {
			t.Fatalf("%s is partial: %d spans, %d logs, %d exceptions", id, spans, logs, exceptions)
		}
	}
}

// lateTraceChildren is AC-4's trace before its root: a job whose two query spans, log and
// exception reach the core at t0, before its server span, which started a moment before them.
func lateTraceChildren(t0 time.Time) Batch {
	at := t0.Add(-time.Second).UnixNano()
	return Batch{
		Spans: []model.Span{
			{SpanID: "late-q1", RequestID: "late", TraceID: "late", ParentSpanID: "late-root", Type: model.SpanDBQuery, StartedAt: at - 1000, EndedAt: at},
			{SpanID: "late-q2", RequestID: "late", TraceID: "late", ParentSpanID: "late-root", Type: model.SpanDBQuery, StartedAt: at - 500, EndedAt: at},
		},
		Logs:       []model.Log{{ID: "late-l", RequestID: "late", TraceID: "late", At: at, Message: "charging"}},
		Exceptions: []model.Exception{{ID: "late-e", RequestID: "late", Type: "TimeoutError", At: at}},
	}
}

func lateTraceRoot(t0, now time.Time) Batch {
	start := t0.Add(-3 * time.Second).UnixNano()
	return Batch{
		Requests: []model.Request{{ID: "late", TraceID: "late", Service: "api", Kind: model.KindHTTP, Method: "POST",
			Path: "/api/charge", StatusCode: 504, StartedAt: start, EndedAt: now.UnixNano(), DurationMs: float64(now.UnixNano()-start) / 1e6}},
		Spans: []model.Span{{SpanID: "late-root", RequestID: "late", TraceID: "late", Type: model.SpanHTTPServer, StartedAt: start, EndedAt: now.UnixNano()}},
	}
}

// runLateRoot records the late trace's children, keeps the buffer at capacity with requests
// newer than them, prunes once a minute, and records the root rootAfter after the children.
func runLateRoot(t *testing.T, rootAfter time.Duration) *model.Request {
	st := newTestStore(t)
	t0 := time.Unix(1_800_000_000, 0)
	now := t0
	fixClock(st, &now)
	write(t, st, lateTraceChildren(t0))
	for m := time.Duration(1); m*time.Minute <= rootAfter; m++ {
		now = t0.Add(m * time.Minute)
		// MaxRequests 10, all started after the children: the buffer is full and its window
		// starts after them, so only the grace keeps them.
		write(t, st, requestsFrom(fmt.Sprintf("m%02d-", m), 10, now.Add(-10*time.Second).UnixNano(), int64(time.Second)))
		prune(t, st, 10)
	}
	write(t, st, lateTraceRoot(t0, now))
	r, err := st.GetRequest("late")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestPruneGraceLetsALateRootAdoptItsChildren is AC-4: with the buffer at capacity, a trace whose
// child spans arrive first and whose server span arrives 8 minutes later is shown complete by
// rewynd show (GetRequest is what it prints).
func TestPruneGraceLetsALateRootAdoptItsChildren(t *testing.T) {
	r := runLateRoot(t, 8*time.Minute)
	if len(r.Spans) != 3 || len(r.Queries) != 2 || len(r.Logs) != 1 || len(r.Exceptions) != 1 {
		t.Fatalf("the late root shows %d spans, %d queries, %d logs and %d exceptions, want 3, 2, 1 and 1",
			len(r.Spans), len(r.Queries), len(r.Logs), len(r.Exceptions))
	}
}

// TestPruneGraceEndsAfterTenMinutes is the control for AC-4: children whose root comes 11
// minutes later, with the buffer full and its window past them, were pruned before it came.
func TestPruneGraceEndsAfterTenMinutes(t *testing.T) {
	r := runLateRoot(t, 11*time.Minute)
	if len(r.Spans) != 1 || len(r.Logs) != 0 || len(r.Exceptions) != 0 {
		t.Fatalf("a root 11 minutes late shows %d spans, %d logs and %d exceptions, want only its own span", len(r.Spans), len(r.Logs), len(r.Exceptions))
	}
}

// TestPruneDeletesExpiredOrphansOnlyWhenAllThreeHold: an orphan trace is deleted for its age
// only when the buffer is full, its newest row is over 10 minutes old, and it is older than the
// oldest retained request's start.
func TestPruneDeletesExpiredOrphansOnlyWhenAllThreeHold(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name     string
		requests int           // MaxRequests is 10
		age      time.Duration // of the orphan's newest row
		newer    bool          // the buffer's requests started after the orphan
		deleted  bool
	}{
		{"all three", 10, 11 * time.Minute, true, true},
		{"below capacity", 9, 11 * time.Minute, true, false},
		{"within the grace", 10, 9 * time.Minute, true, false},
		{"inside the buffer window", 10, 11 * time.Minute, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := newTestStore(t)
			clock := now
			fixClock(st, &clock)
			at := now.Add(-c.age).UnixNano()
			first := at + int64(time.Second)
			if !c.newer {
				first = at - int64(time.Hour)
			}
			write(t, st, orphanTrace("job", at, 3), requestsFrom("r", c.requests, first, 1))
			prune(t, st, 10)
			spans, logs, exceptions := rowsOfTrace(t, st, "job")
			if gone := spans+logs+exceptions == 0; gone != c.deleted || !gone && (spans != 3 || logs != 1 || exceptions != 1) {
				t.Fatalf("the orphan has %d spans, %d logs and %d exceptions; want deleted=%v, whole", spans, logs, exceptions, c.deleted)
			}
		})
	}
}

// TestPruneDeletesARequestsRowsOnlyWithIt is AC-4: rows of a trace that has a request row are
// pruned only with that request, however old or many, and then all of them.
func TestPruneDeletesARequestsRowsOnlyWithIt(t *testing.T) {
	st := newTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	fixClock(st, &now)
	old := orphanTrace("kept", 1, 300) // 300 old spans, a log and an exception …
	old.Requests = []model.Request{request("kept", "api", now.UnixNano())}
	for i := 0; i < 299; i++ {
		old.Logs = append(old.Logs, model.Log{ID: fmt.Sprintf("kept-l%d", i), RequestID: "kept", TraceID: "kept", At: 1})
	}
	write(t, st, old, requestsFrom("r", 9, now.UnixNano()+1, 1)) // … in a full buffer
	now = now.Add(time.Hour)
	prune(t, st, 10)
	if spans, logs, exceptions := rowsOfTrace(t, st, "kept"); spans != 300 || logs != 300 || exceptions != 1 {
		t.Fatalf("a retained request keeps %d spans, %d logs and %d exceptions, want 300, 300 and 1", spans, logs, exceptions)
	}
	write(t, st, requestsFrom("n", 10, now.UnixNano(), 1))
	prune(t, st, 10)
	if spans, logs, exceptions := rowsOfTrace(t, st, "kept"); spans+logs+exceptions != 0 {
		t.Fatalf("an evicted request left %d spans, %d logs and %d exceptions", spans, logs, exceptions)
	}
}

// TestREADMEStatesTheRetentionRule is REQ-122: the README states the rule in one sentence next to
// the ring-buffer description, with the multiplier the tests above prove (100 = 10 × 10).
func TestREADMEStatesTheRetentionRule(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	const rule = "keeps the newest `REWYND_MAX_REQUESTS` flows (1000 by default) with everything they caused, plus at most ten times that many logs and spans that belong to no request, and `rewynd clear` removes all of it."
	if text := strings.Join(strings.Fields(string(b)), " "); !strings.Contains(text, rule) {
		t.Fatalf("README.md does not state the retention rule: %q", rule)
	}
}
