package store

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// TestHead is AC-7: Head returns the shape of Technical Design §5.3 on an empty and a filled
// buffer, its cursor names this database, and its capacity is the configured buffer size.
func TestHead(t *testing.T) {
	t.Setenv("REWYND_MAX_REQUESTS", "1234")
	st := newTestStore(t)
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(h.DBID) {
		t.Fatalf("db_id = %q, want 16 hex characters", h.DBID)
	}
	if want := (Head{DBID: h.DBID, Capacity: 1234, Cursor: "rc1." + h.DBID + ".0"}); h != want {
		t.Fatalf("empty head = %+v, want %+v", h, want)
	}
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("a", "api", 300), request("b", "api", 100)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("c", "api", 200)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("d", "api", 700), request("e", "api", 500)}}); err != nil {
		t.Fatal(err)
	}
	h, err = st.Head()
	if err != nil {
		t.Fatal(err)
	}
	if h.IngestSeq != 3 || h.ClearEpoch != 1 || h.Count != 2 || h.OldestStartedAt == nil || *h.OldestStartedAt != 500 ||
		*h.NewestStartedAt != 700 || h.Cursor != FormatCursor(h.DBID, 3) {
		t.Fatalf("head = %+v (oldest %v newest %v), want seq 3, epoch 1, count 2, oldest 500, newest 700", h, h.OldestStartedAt, h.NewestStartedAt)
	}
	if seq, err := ParseCursor(h.Cursor, h.DBID); err != nil || seq != 3 {
		t.Fatalf("ParseCursor(head.Cursor) = %d, %v", seq, err)
	}
}

// TestListPageKeyset is AC-7: chained pages return every row exactly once in (started_at DESC,
// id DESC) order, ties included, each with its updated_seq and enriched counts.
func TestListPageKeyset(t *testing.T) {
	st := newTestStore(t)
	var b Batch
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("%032x", i)
		b.Requests = append(b.Requests, request(id, "api", int64(i/3))) // three requests per start time
		b.Logs = append(b.Logs, model.Log{ID: "l" + id, RequestID: id})
	}
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	all, err := st.ListRequests(ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(all); i++ {
		a, z := all[i-1], all[i]
		if a.StartedAt < z.StartedAt || (a.StartedAt == z.StartedAt && a.ID < z.ID) {
			t.Fatalf("list order breaks at %d: %s@%d before %s@%d", i, a.ID, a.StartedAt, z.ID, z.StartedAt)
		}
	}
	var paged []string
	opts := PageOptions{ListOptions{Limit: 7}}
	for pages := 0; ; pages++ {
		items, next, err := st.ListPage(opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.UpdatedSeq != 1 || it.Request.Counts.Logs != 1 || len(it.ShortID) < shortIDMin || !strings.HasPrefix(it.Request.ID, it.ShortID) {
				t.Fatalf("item %+v: want updated_seq 1, one log and a short id prefix of 8 or more", it)
			}
			paged = append(paged, it.Request.ID)
		}
		if next == (Cursor{}) {
			if pages != 3 {
				t.Fatalf("25 rows in pages of 7 took %d pages, want 4", pages+1)
			}
			break
		}
		if last := items[len(items)-1].Request; next != (Cursor{StartedAt: last.StartedAt, ID: last.ID}) {
			t.Fatalf("next cursor %+v is not the page's last row %s@%d", next, last.ID, last.StartedAt)
		}
		opts.Before = &next
	}
	if want := ids(all); !slices.Equal(paged, want) {
		t.Fatalf("pages returned\n%v\nwant\n%v", paged, want)
	}
}

// TestListPageChangedSince is AC-7: a delta returns exactly the rows a later batch touched.
func TestListPageChangedSince(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("a", "api", 1), request("b", "api", 2)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("c", "api", 3)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Logs: []model.Log{{ID: "late", RequestID: "a"}}}); err != nil {
		t.Fatal(err)
	}
	for since, want := range map[int64][]string{1: {"c", "a"}, 2: {"a"}, 3: {}} {
		items, _, err := st.ListPage(PageOptions{ListOptions{ChangedSince: since}})
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, it := range items {
			got = append(got, it.Request.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("changed since %d = %v, want %v", since, got, want)
		}
	}
}

// TestShortID is AC-7: the shortest prefix of at least 8 characters no other id shares.
func TestShortID(t *testing.T) {
	st := newTestStore(t)
	idsIn := []string{
		"6928a80f1c2b4e0d9a7f3b5c8e1d2a4f", // unique at 8
		"abcdef0123aa0000000000000000000a", // shares 10 characters with the next
		"abcdef0123bb0000000000000000000b",
		"abcdef01",                         // a whole id that is a prefix of the two above
		"short",                            // shorter than 8
		"f00000000000000000000000000000ff", // shares 30 characters with the next
		"f00000000000000000000000000000fe",
	}
	var b Batch
	for i, id := range idsIn {
		b.Requests = append(b.Requests, request(id, "api", int64(i)))
	}
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	items, _, err := st.ListPage(PageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range items {
		got[it.Request.ID] = it.ShortID
	}
	want := map[string]string{
		"6928a80f1c2b4e0d9a7f3b5c8e1d2a4f": "6928a80f",
		"abcdef0123aa0000000000000000000a": "abcdef0123a",
		"abcdef0123bb0000000000000000000b": "abcdef0123b",
		"abcdef01":                         "abcdef01",
		"short":                            "short",
		"f00000000000000000000000000000ff": "f00000000000000000000000000000ff",
		"f00000000000000000000000000000fe": "f00000000000000000000000000000fe",
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("ShortID(%s) = %q, want %q", id, got[id], w)
		}
		// The dashboard links of the CLI and MCP name one request the way its list row does.
		if short, err := st.ShortID(id); err != nil || short != w {
			t.Errorf("st.ShortID(%s) = %q, %v; want %q", id, short, err, w)
		}
	}
}

// TestServices is AC-6 and AC-7: every named service with the number of requests whose entry
// service or any span ran in it, sorted by name; an empty buffer gives an empty list.
func TestServices(t *testing.T) {
	st := newTestStore(t)
	if got := mustServices(t, st); got == nil || len(got) != 0 {
		t.Fatalf("services of an empty buffer = %#v, want an empty, non-nil list", got)
	}
	b := threeTraces()
	b.Requests = append(b.Requests, request("anon", "", 400))
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	if got, want := mustServices(t, st), []ServiceCount{{"billing", 2}, {"gateway", 2}}; !slices.Equal(got, want) {
		t.Fatalf("Services() = %+v, want %+v", got, want)
	}
}

// TestResolve is AC-7: the requests an id prefix names, newest first, at most max.
func TestResolve(t *testing.T) {
	st := newTestStore(t)
	var b Batch
	for i, id := range []string{"abc1", "abc2", "abc3", "abd1", "ab"} {
		b.Requests = append(b.Requests, request(id, "api", int64(i)))
	}
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		prefix string
		max    int
		want   []string
	}{
		{"abc", 10, []string{"abc3", "abc2", "abc1"}},
		{"abc", 2, []string{"abc3", "abc2"}},
		{"ab", 0, []string{"ab", "abd1", "abc3", "abc2", "abc1"}},
		{"abd1", 10, []string{"abd1"}},
		{"zzz", 10, []string{}},
	} {
		got, err := st.Resolve(c.prefix, c.max)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(got), c.want) {
			t.Errorf("Resolve(%q, %d) = %v, want %v", c.prefix, c.max, ids(got), c.want)
		}
	}
	if _, err := st.Resolve("", 10); err == nil {
		t.Fatal("Resolve with an empty prefix succeeded, want an error")
	}
}

// TestUpdatedSeq is AC-7: the detail's change stamp, 0 for a row an older core recorded, and
// ErrNotFound for an id that is not recorded.
func TestUpdatedSeq(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("a", "api", 1)}}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Logs: []model.Log{{ID: "l", RequestID: "a"}}}); err != nil {
		t.Fatal(err)
	}
	if seq, err := st.UpdatedSeq("a"); err != nil || seq != 2 {
		t.Fatalf("UpdatedSeq(a) = %d, %v; want 2", seq, err)
	}
	if _, err := st.db.Exec(`INSERT INTO requests (id, trace_id, started_at) VALUES ('old', 'old', 5)`); err != nil {
		t.Fatal(err)
	}
	if seq, err := st.UpdatedSeq("old"); err != nil || seq != 0 {
		t.Fatalf("UpdatedSeq(old) = %d, %v; want 0", seq, err)
	}
	if _, err := st.UpdatedSeq("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdatedSeq(missing) error = %v, want ErrNotFound", err)
	}
}

// TestListPageRecordingPosition (REWYND-034): a listed row carries the batch and core time that
// first recorded it, which a later batch does not move, beside the batch that last touched it;
// all three are 0 for a row an older core recorded. A wait names a missed request's age and
// returns its position from these.
func TestListPageRecordingPosition(t *testing.T) {
	st := newTestStore(t)
	first := time.Unix(1_800_000_000, 5)
	now := first
	fixClock(st, &now)
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("a", "api", 10)}}); err != nil {
		t.Fatal(err)
	}
	now = first.Add(time.Minute)
	if err := st.WriteBatch(Batch{Logs: []model.Log{{ID: "l", RequestID: "a"}}}); err != nil {
		t.Fatal(err)
	}
	// A row as an older core wrote it: no recording position.
	if _, err := st.db.Exec(`INSERT INTO requests (id, trace_id, method, path, status_code, started_at, ended_at, duration_ms, error)
		VALUES ('old', 'old', 'GET', '/old', 200, 5, 6, 1, 0)`); err != nil {
		t.Fatal(err)
	}
	items, _, err := st.ListPage(PageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	type pos struct{ updated, recorded, at int64 }
	got := map[string]pos{}
	for _, it := range items {
		got[it.Request.ID] = pos{it.UpdatedSeq, it.RecordedSeq, it.RecordedAt}
	}
	want := map[string]pos{"a": {2, 1, first.UnixNano()}, "old": {}}
	if !maps.Equal(got, want) {
		t.Fatalf("positions = %+v, want %+v", got, want)
	}
}

// TestLastClearAt is AC-7: nil until a clear, then the core's time of the newest clear.
func TestLastClearAt(t *testing.T) {
	st := newTestStore(t)
	if at, err := st.LastClearAt(); err != nil || at != nil {
		t.Fatalf("LastClearAt before any clear = %v, %v; want nil", at, err)
	}
	now := time.Unix(1_800_000_000, 77)
	fixClock(st, &now)
	if err := st.Clear(); err != nil {
		t.Fatal(err)
	}
	if at, err := st.LastClearAt(); err != nil || at == nil || *at != now.UnixNano() {
		t.Fatalf("LastClearAt = %v, %v; want %d", at, err, now.UnixNano())
	}
}

// TestParseCursor is AC-7: a round trip, and refusals of a malformed cursor and of a cursor
// another database issued.
func TestParseCursor(t *testing.T) {
	const db = "0123456789abcdef"
	for _, seq := range []int64{0, 1, 4182, 1<<63 - 1} {
		if got, err := ParseCursor(FormatCursor(db, seq), db); err != nil || got != seq {
			t.Fatalf("round trip of %d = %d, %v", seq, got, err)
		}
	}
	for _, c := range []string{
		"", "rc1", "rc1.", "rc1." + db, "rc1." + db + ".", "rc2." + db + ".1", "RC1." + db + ".1",
		"rc1.0123456789ABCDEF.1", "rc1.0123456789abcde.1", "rc1.0123456789abcdef0.1",
		"rc1." + db + ".-1", "rc1." + db + ".+1", "rc1." + db + ".01", "rc1." + db + ".1.2",
		"rc1." + db + ".1 ", " rc1." + db + ".1", "rc1." + db + ".9223372036854775808",
		"rc1." + db + ".1e3", "rc1." + db + ".%31", "rc1." + db + ".1\n",
	} {
		if _, err := ParseCursor(c, db); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("ParseCursor(%q) = %v, want ErrInvalidCursor", c, err)
		}
	}
	if _, err := ParseCursor(FormatCursor("fedcba9876543210", 5), db); !errors.Is(err, ErrForeignCursor) {
		t.Fatalf("a cursor of another database = %v, want ErrForeignCursor", err)
	}
	if ErrInvalidCursor.Error() != "invalid cursor" || ErrForeignCursor.Error() != "cursor belongs to a different recording database" {
		t.Fatalf("error texts changed: %q, %q", ErrInvalidCursor, ErrForeignCursor)
	}
}

// TestRecordedAfterFiltersBeforeTheLimit is AC-7 (agent-loop REQ-101 criteria 6 and 8): the
// recording-order filters run inside the query, so a candidate is never hidden behind newer
// non-candidates, and late data never makes an old request a candidate.
func TestRecordedAfterFiltersBeforeTheLimit(t *testing.T) {
	st := newTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	fixClock(st, &now)
	var old Batch
	for i := 0; i < 60; i++ { // recorded first, but started later than the candidate
		old.Requests = append(old.Requests, request(fmt.Sprintf("old%02d", i), "api", int64(1000+i)))
	}
	if err := st.WriteBatch(old); err != nil {
		t.Fatal(err)
	}
	baseline := ingestSeq(t, st)
	recordedBefore := now.UnixNano()
	now = now.Add(time.Second)
	if err := st.WriteBatch(Batch{Requests: []model.Request{request("candidate", "api", 10)}}); err != nil {
		t.Fatal(err)
	}
	// A late span for an old request raises its updated_seq, not its recording order.
	if err := st.WriteBatch(Batch{Spans: []model.Span{{SpanID: "late", RequestID: "old05", TraceID: "old05", Type: model.SpanDBQuery}}}); err != nil {
		t.Fatal(err)
	}
	for name, opts := range map[string]ListOptions{
		"RecordedAfterSeq": {RecordedAfterSeq: baseline, Limit: 50},
		"RecordedAfter":    {RecordedAfter: recordedBefore, Limit: 50},
	} {
		got, err := st.ListRequests(opts)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(got), []string{"candidate"}) {
			t.Errorf("%s: candidates = %v, want [candidate]", name, ids(got))
		}
	}
	if all, _ := st.ListRequests(ListOptions{Limit: 50}); slices.Contains(ids(all), "candidate") {
		t.Fatal("fixture is wrong: the candidate should be hidden behind 50 newer requests without the filter")
	}
}
