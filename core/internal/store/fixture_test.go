package store

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// v021Schema is core/internal/store/schema.go at tag v0.2.1, frozen here so these tests keep
// describing the databases that release wrote whatever schema.go becomes.
const v021Schema = `
CREATE TABLE IF NOT EXISTS requests (
  id           TEXT PRIMARY KEY,
  trace_id     TEXT NOT NULL,
  service      TEXT,
  kind         TEXT,
  method       TEXT,
  path         TEXT,
  route        TEXT,
  status_code  INTEGER,
  started_at   INTEGER,
  ended_at     INTEGER,
  duration_ms  REAL,
  error        INTEGER,
  req_json     TEXT,
  resp_json    TEXT
);
CREATE INDEX IF NOT EXISTS idx_requests_started ON requests(started_at DESC);
CREATE INDEX IF NOT EXISTS idx_requests_status  ON requests(status_code);

CREATE TABLE IF NOT EXISTS spans (
  span_id            TEXT PRIMARY KEY,
  request_id         TEXT NOT NULL,
  trace_id           TEXT NOT NULL,
  parent_span_id     TEXT,
  name               TEXT,
  type               TEXT,
  started_at         INTEGER,
  ended_at           INTEGER,
  duration_ms        REAL,
  status             TEXT,
  attrs_json         TEXT,
  db_system          TEXT,
  db_statement       TEXT,
  db_statement_norm  TEXT,
  http_method        TEXT,
  http_url           TEXT,
  http_status_code   INTEGER
);
CREATE INDEX IF NOT EXISTS idx_spans_request ON spans(request_id);
CREATE INDEX IF NOT EXISTS idx_spans_type    ON spans(request_id, type);

CREATE TABLE IF NOT EXISTS logs (
  id          TEXT PRIMARY KEY,
  request_id  TEXT,
  trace_id    TEXT,
  span_id     TEXT,
  at          INTEGER,
  level       TEXT,
  message     TEXT,
  source      TEXT,
  attrs_json  TEXT
);
CREATE INDEX IF NOT EXISTS idx_logs_request ON logs(request_id);

CREATE TABLE IF NOT EXISTS exceptions (
  id          TEXT PRIMARY KEY,
  request_id  TEXT,
  span_id     TEXT,
  type        TEXT,
  message     TEXT,
  stack       TEXT,
  at          INTEGER
);
CREATE INDEX IF NOT EXISTS idx_exceptions_request ON exceptions(request_id);
`

// rawDB opens a database file with no store code and no pragmas, as another tool would.
func rawDB(t testing.TB, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// v021Services is the service each fixture request i of writeV021DB took part in.
func v021Services(i int) (entry string, spans []string) {
	switch i % 3 {
	case 0:
		return "gateway", []string{"gateway", "billing"} // gateway calling billing
	case 1:
		return "billing", []string{"billing"}
	default:
		return "", nil // no service.name anywhere
	}
}

// writeV021DB writes a database exactly as v0.2.1 left it (user_version 0, no meta, no
// request_services) holding n requests, each with a span per service it took part in, a log
// and an exception.
func writeV021DB(t testing.TB, path string, n int) {
	t.Helper()
	db := rawDB(t, path)
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(v021Schema); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insReq, _ := tx.Prepare(`INSERT INTO requests (id,trace_id,service,kind,method,path,route,status_code,started_at,ended_at,duration_ms,error)
		VALUES (?,?,?,'http','GET',?,'',200,?,?,1,0)`)
	insSpan, _ := tx.Prepare(`INSERT INTO spans (span_id,request_id,trace_id,name,type,started_at,ended_at,duration_ms,status,attrs_json)
		VALUES (?,?,?,'op','internal',?,?,1,'ok',?)`)
	insLog, _ := tx.Prepare(`INSERT INTO logs (id,request_id,trace_id,at,level,message,source) VALUES (?,?,?,?,'info','hello','console')`)
	insExc, _ := tx.Prepare(`INSERT INTO exceptions (id,request_id,type,message,at) VALUES (?,?,'Error','boom',?)`)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%032x", i+1)
		at := int64(1_000_000 * (i + 1))
		entry, spans := v021Services(i)
		if _, err := insReq.Exec(id, id, entry, fmt.Sprintf("/v021/%d", i), at, at+1000); err != nil {
			t.Fatal(err)
		}
		attrs := []string{"{}"} // a span without service.name, as from an SDK with no resource
		for _, svc := range spans {
			attrs = append(attrs, fmt.Sprintf(`{"service.name":%q}`, svc))
		}
		for k, a := range attrs {
			if _, err := insSpan.Exec(fmt.Sprintf("s%d-%s", k, id), id, id, at, at+1000, a); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := insLog.Exec("log_"+id, id, id, at); err != nil {
			t.Fatal(err)
		}
		if _, err := insExc.Exec("exc_"+id, id, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// schemaState describes everything migration 1 decides: the schema version, every table and
// index with its SQL, the requests columns and the meta rows.
func schemaState(t testing.TB, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&b, "user_version %d\n", v)
	query := func(q string, ncol int) {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			vals := make([]sql.NullString, ncol)
			dst := make([]any, ncol)
			for i := range vals {
				dst[i] = &vals[i]
			}
			if err := rows.Scan(dst...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				fmt.Fprintf(&b, "%q ", v.String)
			}
			b.WriteString("\n")
		}
	}
	query("SELECT type, name, sql FROM sqlite_master ORDER BY type, name", 3)
	query("SELECT name, type FROM pragma_table_info('requests') ORDER BY cid", 2)
	if hasTable(t, db, "meta") {
		query("SELECT key, value FROM meta ORDER BY key", 2)
	}
	return b.String()
}

func hasTable(t testing.TB, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// threeTraces is the agent-loop REQ-110 fixture (the shape of examples/distributed): one trace
// served only by gateway, one only by billing, and one entering at gateway and calling billing.
func threeTraces() Batch {
	span := func(id, rid, svc string, typ model.SpanType) model.Span {
		return model.Span{SpanID: id, RequestID: rid, TraceID: rid, Type: typ,
			Attributes: map[string]any{"service.name": svc}}
	}
	return Batch{
		Requests: []model.Request{
			{ID: "aaaa0000000000000000000000000001", TraceID: "aaaa0000000000000000000000000001", Service: "gateway", Kind: model.KindHTTP, Method: "GET", Path: "/health", StatusCode: 200, StartedAt: 100},
			{ID: "bbbb0000000000000000000000000002", TraceID: "bbbb0000000000000000000000000002", Service: "billing", Kind: model.KindHTTP, Method: "POST", Path: "/charge", StatusCode: 500, Error: true, StartedAt: 200},
			{ID: "cccc0000000000000000000000000003", TraceID: "cccc0000000000000000000000000003", Service: "gateway", Kind: model.KindHTTP, Method: "POST", Path: "/checkout", StatusCode: 200, StartedAt: 300},
		},
		Spans: []model.Span{
			span("a-srv", "aaaa0000000000000000000000000001", "gateway", model.SpanHTTPServer),
			span("b-srv", "bbbb0000000000000000000000000002", "billing", model.SpanHTTPServer),
			span("c-srv", "cccc0000000000000000000000000003", "gateway", model.SpanHTTPServer),
			span("c-cli", "cccc0000000000000000000000000003", "gateway", model.SpanHTTPClient),
			span("c-bil", "cccc0000000000000000000000000003", "billing", model.SpanHTTPServer),
		},
	}
}

func ids(reqs []model.Request) []string {
	out := []string{}
	for _, r := range reqs {
		out = append(out, r.ID)
	}
	return out
}

func serviceRows(t testing.TB, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SELECT request_id || ' ' || service FROM request_services ORDER BY request_id, service")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}
