package store_test

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/ingest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

const (
	sessionDBEnv         = "REWYND_TEST_SESSION_DB"
	sessionTraceEnv      = "REWYND_TEST_SESSION_TRACE"
	logsPerSession       = 3
	exceptionsPerSession = 2
)

// TestMain lets runSession re-run this test binary as one core session, so a core restart in
// these tests is a real new process with all in-process state reset.
func TestMain(m *testing.M) {
	if db := os.Getenv(sessionDBEnv); db != "" {
		if err := recordSession(db, os.Getenv(sessionTraceEnv)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestRestartKeepsLogsAndExceptions records one request with logs and span-event exceptions,
// restarts the core against the same DB file, records another, and expects every row of both.
func TestRestartKeepsLogsAndExceptions(t *testing.T) {
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	runSession(t, db, "session1-restart")
	runSession(t, db, "session2-restart")

	st := openStore(t, db)
	assertSessionStored(t, st, "session1-restart")
	assertSessionStored(t, st, "session2-restart")
}

// TestRestartOverLegacyIDs starts a core on a DB an older core wrote with counter ids
// (log_N, exc_N): the new rows must all be stored and the old ones left as they were.
func TestRestartOverLegacyIDs(t *testing.T) {
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	const legacyTrace, legacyRows = "legacy-trace", 20
	old := store.Batch{Requests: []model.Request{{
		ID: legacyTrace, TraceID: legacyTrace, Method: "GET", Path: "/old", StatusCode: 200, StartedAt: 1,
	}}}
	for n := 1; n <= legacyRows; n++ {
		old.Logs = append(old.Logs, model.Log{
			ID: fmt.Sprintf("log_%d", n), RequestID: legacyTrace, TraceID: legacyTrace, At: int64(n), Message: "old log",
		})
		old.Exceptions = append(old.Exceptions, model.Exception{
			ID: fmt.Sprintf("exc_%d", n), RequestID: legacyTrace, At: int64(n), Message: fmt.Sprintf("old exception %d", n),
		})
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(st.WriteBatch(old), st.Close()); err != nil {
		t.Fatal(err)
	}

	runSession(t, db, "session3-upgrade")

	st = openStore(t, db)
	assertSessionStored(t, st, "session3-upgrade")
	r, err := st.GetRequest(legacyTrace)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Logs) != legacyRows || len(r.Exceptions) != legacyRows {
		t.Fatalf("legacy rows = %d logs, %d exceptions, want %d of each", len(r.Logs), len(r.Exceptions), legacyRows)
	}
	if r.Logs[0].ID != "log_1" || r.Exceptions[0].ID != "exc_1" {
		t.Errorf("legacy ids changed: %q, %q", r.Logs[0].ID, r.Exceptions[0].ID)
	}
}

// TestPruneAfterRestartKeepsTheNewestRowsWithNoRequest prunes rows that belong to no request
// (REWYND-040) when they carry ingest's random log and exception ids (REWYND-001) and were
// recorded by two core sessions on one database: with MaxRequests 10 the newest 100 logs with no
// trace id and the newest 100 orphan traces stay, whichever session wrote them, every row of
// the second session is there, and each kept orphan keeps its exception.
func TestPruneAfterRestartKeepsTheNewestRowsWithNoRequest(t *testing.T) {
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	for n, session := range []string{"s1", "s2"} {
		st, err := store.Open(db) // each session is a core starting on the same file
		if err != nil {
			t.Fatal(err)
		}
		logs, traces := noRequestSession(session, int64(n+1)*1_000_000, 80, 60)
		if err := errors.Join(st.WriteBatch(ingest.DecodeLogs(logs)), st.WriteBatch(ingest.DecodeTraces(traces)), st.Close()); err != nil {
			t.Fatal(err)
		}
	}
	if err := openStore(t, db).Prune(10); err != nil {
		t.Fatal(err)
	}

	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	column := func(query string) []string {
		rows, err := raw.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	var wantLogs, wantTraces []string
	for n := 60; n < 80; n++ {
		wantLogs = append(wantLogs, fmt.Sprintf("s1 log %02d", n))
	}
	for n := 0; n < 80; n++ {
		wantLogs = append(wantLogs, fmt.Sprintf("s2 log %02d", n))
	}
	for n := 20; n < 60; n++ {
		wantTraces = append(wantTraces, hex.EncodeToString(orphanTraceID("s1", n)))
	}
	for n := 0; n < 60; n++ {
		wantTraces = append(wantTraces, hex.EncodeToString(orphanTraceID("s2", n)))
	}
	slices.Sort(wantTraces)
	if got := column("SELECT message FROM logs WHERE request_id = '' ORDER BY at"); !slices.Equal(got, wantLogs) {
		t.Fatalf("%d logs with no trace id remain, want the newest 100: s1 log 60 to s2 log 79", len(got))
	}
	if got := column("SELECT DISTINCT request_id FROM spans ORDER BY request_id"); !slices.Equal(got, wantTraces) {
		t.Fatalf("%d orphan traces remain, want the newest 100: s1 20 to 59 and every s2 trace", len(got))
	}
	if got := column("SELECT request_id FROM exceptions ORDER BY request_id"); !slices.Equal(got, wantTraces) {
		t.Fatalf("%d exceptions remain, want one for each kept orphan trace", len(got))
	}
	randomID := regexp.MustCompile(`^(log|exc)_[0-9a-f]{32}$`)
	for _, id := range append(column("SELECT id FROM logs"), column("SELECT id FROM exceptions")...) {
		if !randomID.MatchString(id) {
			t.Fatalf("id %q is not one of REWYND-001's random ids", id)
		}
	}
}

// noRequestSession is one session's rows that belong to no request, as the receiver hands them to
// ingest: logs with no trace id, and orphan traces of one internal span carrying an exception
// event (a timer job with no server or consumer span). Times start at from.
func noRequestSession(session string, from int64, logs, traces int) (*collogspb.ExportLogsServiceRequest, *coltracepb.ExportTraceServiceRequest) {
	var records []*logspb.LogRecord
	for n := 0; n < logs; n++ {
		records = append(records, &logspb.LogRecord{TimeUnixNano: uint64(from + int64(n)), SeverityText: "INFO",
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: fmt.Sprintf("%s log %02d", session, n)}}})
	}
	var spans []*tracepb.Span
	for n := 0; n < traces; n++ {
		at := uint64(from + int64(n))
		spans = append(spans, &tracepb.Span{
			TraceId: orphanTraceID(session, n), SpanId: []byte(fmt.Sprintf("%s%06d", session, n)), Name: "reconcile",
			Kind: tracepb.Span_SPAN_KIND_INTERNAL, StartTimeUnixNano: at, EndTimeUnixNano: at + 1,
			Events: []*tracepb.Span_Event{{Name: "exception", TimeUnixNano: at,
				Attributes: kv(s("exception.type", "Error"), s("exception.message", "reconcile failed"))}},
		})
	}
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &resourcepb.Resource{Attributes: kv(s("service.name", "worker"))},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: records}},
	}}}, exportFor("worker", spans...)
}

func orphanTraceID(session string, n int) []byte {
	return []byte(fmt.Sprintf("orphan%s%08d", session, n))
}

// runSession starts a core session in a fresh process of this test binary (see TestMain).
func runSession(t *testing.T, db, trace string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^$")
	cmd.Env = append(os.Environ(), sessionDBEnv+"="+db, sessionTraceEnv+"="+trace)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("core session %s: %v\n%s", trace, err, out)
	}
}

// recordSession is one core session: open the DB file, ingest a server span carrying exception
// events and the request's logs, then close the store.
func recordSession(db, trace string) error {
	st, err := store.Open(db)
	if err != nil {
		return err
	}
	err = st.WriteBatch(ingest.DecodeTraces(sessionSpans(trace)))
	if err == nil {
		err = st.WriteBatch(ingest.DecodeLogs(sessionLogs(trace)))
	}
	return errors.Join(err, st.Close())
}

func sessionSpans(trace string) *coltracepb.ExportTraceServiceRequest {
	root := &tracepb.Span{
		TraceId: []byte(trace), SpanId: spanID(trace), Name: "GET /orders",
		Kind: tracepb.Span_SPAN_KIND_SERVER, StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
		Attributes: kv(s("http.request.method", "GET"), s("url.path", "/orders"), i("http.response.status_code", 500)),
	}
	for n := range exceptionsPerSession {
		root.Events = append(root.Events, &tracepb.Span_Event{
			Name: "exception", TimeUnixNano: uint64(2000 + n),
			Attributes: kv(s("exception.type", "Error"), s("exception.message", exceptionMessage(trace, n))),
		})
	}
	return exportFor("api", root)
}

func sessionLogs(trace string) *collogspb.ExportLogsServiceRequest {
	var records []*logspb.LogRecord
	for n := range logsPerSession {
		records = append(records, &logspb.LogRecord{
			TimeUnixNano: uint64(3000 + n), TraceId: []byte(trace), SpanId: spanID(trace), SeverityText: "INFO",
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: logMessage(trace, n)}},
		})
	}
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &resourcepb.Resource{Attributes: kv(s("service.name", "api"))},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: records}},
	}}}
}

// assertSessionStored checks GetRequest returns every log and exception the session recorded.
func assertSessionStored(t *testing.T, st *store.Store, trace string) {
	t.Helper()
	r, err := st.GetRequest(hex.EncodeToString([]byte(trace)))
	if err != nil {
		t.Fatalf("session %s: %v", trace, err)
	}
	var logs, wantLogs, excs, wantExcs []string
	for _, l := range r.Logs {
		logs = append(logs, l.Message)
	}
	for n := range logsPerSession {
		wantLogs = append(wantLogs, logMessage(trace, n))
	}
	for _, e := range r.Exceptions {
		excs = append(excs, e.Message)
	}
	for n := range exceptionsPerSession {
		wantExcs = append(wantExcs, exceptionMessage(trace, n))
	}
	if !slices.Equal(logs, wantLogs) {
		t.Errorf("session %s logs = %q, want %q", trace, logs, wantLogs)
	}
	if !slices.Equal(excs, wantExcs) {
		t.Errorf("session %s exceptions = %q, want %q", trace, excs, wantExcs)
	}
}

func openStore(t *testing.T, db string) *store.Store {
	t.Helper()
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// spanID gives each session's server span its own id, as a real tracer would.
func spanID(trace string) []byte { return []byte(trace[:8]) }

func logMessage(trace string, n int) string       { return fmt.Sprintf("%s log %d", trace, n) }
func exceptionMessage(trace string, n int) string { return fmt.Sprintf("%s exception %d", trace, n) }
