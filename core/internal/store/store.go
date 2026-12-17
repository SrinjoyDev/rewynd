// Package store is rewynd's SQLite-backed memory: a single writer, many readers (WAL).
// Raw spans/logs/exceptions go in; correlated Requests come out, assembled at read time.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/detect"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	_ "modernc.org/sqlite"
)

type Store struct {
	db  *sql.DB
	wmu sync.Mutex       // serialize writes; WAL handles concurrent reads
	now func() time.Time // the core's clock: recorded_at and last_clear_at

	sweepFrom string // the request_services row the next Prune's orphan sweep starts after (wmu)
}

// idsPerStatement bounds every IN (…) list built from ids or names, far below SQLite's 32,766
// bound variables, so listing or pruning a buffer of any size never fails with "too many SQL
// variables". It is 500, not the 5,000 the scale rule allows, because modernc.org/sqlite
// v1.52.0 binds in O(n²) (conn.go bind scans every argument for each placeholder): enriching
// 50,000 listed requests measured 3.26 s with 5,000 ids per statement and 1.53 s with 500.
const idsPerStatement = 500

// dsnParams apply to every pooled connection, because the driver runs each _pragma on every
// connection it opens; _txlock makes every Begin a BEGIN IMMEDIATE, so a writer in another
// process waits out busy_timeout for the write lock instead of failing with SQLITE_BUSY when a
// deferred transaction tries to upgrade its lock.
const dsnParams = "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(0)&_txlock=immediate"

// dsn appends the parameters to the path as it is. It is not made a file: URI, so a Windows
// drive path such as C:\Users\me\rewynd.sqlite opens the file it names.
func dsn(path string) string { return path + "?" + dsnParams }

// Batch is one OTLP export decoded into rows. Requests carry only the http_server-derived
// summary; child spans/logs/exceptions are stored raw and re-joined on read.
type Batch struct {
	Requests   []model.Request
	Spans      []model.Span
	Logs       []model.Log
	Exceptions []model.Exception
}

func Open(path string) (*Store, error) {
	// The driver splits its name at the first '?', so such a path would open another file.
	if strings.Contains(path, "?") {
		return nil, fmt.Errorf("database path %q must not contain '?'", path)
	}
	// Create a missing database private to its user before the driver opens it; SQLite gives
	// the -wal and -shm files the database's mode, so they are private too.
	if f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		f.Close()
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	// Additive migrations for DBs created before a column existed. ADD COLUMN errors with
	// "duplicate column name" once applied, which is the idempotent no-op we want.
	for _, m := range []string{
		"ALTER TABLE requests ADD COLUMN kind TEXT",
	} {
		if _, err := db.Exec(m); err != nil && !isDuplicateColumn(err) {
			db.Close()
			return nil, fmt.Errorf("migrate %q: %w", m, err)
		}
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, now: time.Now}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// A request keeps one exception per type and message (REQ-152, D-114): the same exception can
// arrive as a span event and as a log record, in either order, in one batch or in two, so
// insertExceptionOnce stores none when the request already has a match. It runs inside the
// batch's transaction, so it also sees the rows the batch stored before it. Its lookup repeats
// that the request id is not empty, which lets SQLite use migration 2's partial index. A row with
// no request id is always stored, because nothing ties two of them to one occurrence; retention
// bounds them.
const (
	insertException = `
		INSERT INTO exceptions (id,request_id,span_id,type,message,stack,at)
		VALUES (?1,?2,?3,?4,?5,?6,?7) ON CONFLICT(id) DO NOTHING`
	insertExceptionOnce = `
		INSERT INTO exceptions (id,request_id,span_id,type,message,stack,at)
		SELECT ?1,?2,?3,?4,?5,?6,?7
		WHERE NOT EXISTS (SELECT 1 FROM exceptions WHERE request_id=?2 AND request_id<>'' AND type=?4 AND message=?5)
		ON CONFLICT(id) DO NOTHING`
)

// WriteBatch stores one decoded export in one transaction and stamps it with the next
// meta.ingest_seq: a new request records it as recorded_seq (with the core's clock as
// recorded_at), and every request the batch touches gets it as updated_seq.
func (s *Store) WriteBatch(b Batch) error {
	if len(b.Requests)+len(b.Spans)+len(b.Logs)+len(b.Exceptions) == 0 {
		return nil // nothing to record, so the recording position does not move
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// One sequence value per batch. The daemon is the only ingest writer and holds wmu, so
	// values commit in the order they are allocated.
	var seq int64
	if err := tx.QueryRow("UPDATE meta SET value = value + 1 WHERE key = 'ingest_seq' RETURNING value").Scan(&seq); err != nil {
		return fmt.Errorf("ingest sequence: %w", err)
	}
	recordedAt := s.now().UnixNano()
	ex := onePrepare{tx: tx, stmts: map[string]*sql.Stmt{}}

	for _, r := range b.Requests {
		// One trace id can carry several server spans (a distributed call: gateway -> service).
		// They share this row's id (the trace id), so keep the earliest-starting one — the entry
		// service — as the canonical root, regardless of which export arrives last. The upsert
		// never changes recorded_seq or recorded_at, so late data cannot make an old request new.
		if _, err := ex.Exec(`
			INSERT INTO requests (id,trace_id,service,kind,method,path,route,status_code,started_at,ended_at,duration_ms,error,req_json,resp_json,recorded_seq,recorded_at,updated_seq)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
			  service=excluded.service, kind=excluded.kind, method=excluded.method, path=excluded.path, route=excluded.route,
			  status_code=excluded.status_code, started_at=excluded.started_at,
			  ended_at=excluded.ended_at, duration_ms=excluded.duration_ms, error=excluded.error,
			  req_json=COALESCE(excluded.req_json, requests.req_json),
			  resp_json=COALESCE(excluded.resp_json, requests.resp_json)
			WHERE excluded.started_at <= requests.started_at`,
			r.ID, r.TraceID, r.Service, r.Kind, r.Method, r.Path, r.Route, r.StatusCode,
			r.StartedAt, r.EndedAt, r.DurationMs, boolToInt(r.Error),
			jsonOrNil(r.Request), jsonOrNil(r.Response),
			seq, recordedAt, seq,
		); err != nil {
			return fmt.Errorf("insert request: %w", err)
		}
	}

	for _, sp := range b.Spans {
		if _, err := ex.Exec(`
			INSERT INTO spans (span_id,request_id,trace_id,parent_span_id,name,type,started_at,ended_at,duration_ms,status,attrs_json,db_system,db_statement,db_statement_norm,http_method,http_url,http_status_code)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(span_id) DO NOTHING`,
			sp.SpanID, sp.RequestID, sp.TraceID, sp.ParentSpanID, sp.Name, string(sp.Type),
			sp.StartedAt, sp.EndedAt, sp.DurationMs, sp.Status, marshalAttrs(sp.Attributes),
			attr(sp, "db.system"), attr(sp, "db.statement"), attr(sp, "db.statement.norm"),
			attr(sp, "http.method"), attr(sp, "http.url"), attrInt(sp, "http.status_code"),
		); err != nil {
			return fmt.Errorf("insert span: %w", err)
		}
	}

	for _, l := range b.Logs {
		if _, err := ex.Exec(`
			INSERT INTO logs (id,request_id,trace_id,span_id,at,level,message,source,attrs_json)
			VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
			l.ID, l.RequestID, l.TraceID, l.SpanID, l.At, l.Level, l.Message, l.Source, marshalAttrs(l.Attributes),
		); err != nil {
			return fmt.Errorf("insert log: %w", err)
		}
	}

	for _, e := range b.Exceptions {
		query := insertException
		if e.RequestID != "" {
			query = insertExceptionOnce
		}
		if _, err := ex.Exec(query, e.ID, e.RequestID, e.SpanID, e.Type, e.Message, e.Stack, e.At); err != nil {
			return fmt.Errorf("insert exception: %w", err)
		}
	}

	// A span may arrive before its request's root, so its row is stored before the request is.
	if err := insertServices(tx, batchServices(b), false); err != nil {
		return err
	}
	// Mark every request the batch touched as changed, including one that only gained late
	// spans, logs or exceptions. Logs that belong to no request carry an empty id.
	for _, part := range chunk(batchRequestIDs(b), idsPerStatement) {
		in, args := inClause(part)
		if _, err := tx.Exec("UPDATE requests SET updated_seq=? WHERE id IN "+in, append([]any{seq}, args...)...); err != nil {
			return fmt.Errorf("stamp updated_seq: %w", err)
		}
	}

	return tx.Commit()
}

// onePrepare runs each distinct statement of a transaction through one prepared statement, so
// a batch of n rows parses its SQL once instead of n times. The transaction closes them.
type onePrepare struct {
	tx    *sql.Tx
	stmts map[string]*sql.Stmt
}

func (p onePrepare) Exec(query string, args ...any) (sql.Result, error) {
	st, ok := p.stmts[query]
	if !ok {
		var err error
		if st, err = p.tx.Prepare(query); err != nil {
			return nil, err
		}
		p.stmts[query] = st
	}
	return st.Exec(args...)
}

// serviceRow is one request_services row: a service that took part in a request.
type serviceRow struct{ requestID, service string }

// batchServices lists, once each, every request's entry service (empty included, so every
// request has a row and the backfill can tell it apart) and every service a span ran in.
func batchServices(b Batch) []serviceRow {
	seen := map[serviceRow]bool{}
	var rows []serviceRow
	add := func(r serviceRow) {
		if !seen[r] {
			seen[r] = true
			rows = append(rows, r)
		}
	}
	for _, r := range b.Requests {
		add(serviceRow{r.ID, r.Service})
	}
	for _, sp := range b.Spans {
		if svc := attrService(sp.Attributes); svc != "" && sp.RequestID != "" {
			add(serviceRow{sp.RequestID, svc})
		}
	}
	return rows
}

// batchRequestIDs lists, once each, the non-empty request ids a batch touches.
func batchRequestIDs(b Batch) []string {
	seen := map[string]bool{"": true}
	var ids []string
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, r := range b.Requests {
		add(r.ID)
	}
	for _, sp := range b.Spans {
		add(sp.RequestID)
	}
	for _, l := range b.Logs {
		add(l.RequestID)
	}
	for _, e := range b.Exceptions {
		add(e.RequestID)
	}
	return ids
}

// insertServices adds request_services rows, ignoring those already present, at most
// idsPerStatement bound values per statement. With existingOnly it skips rows whose request
// is not stored.
func insertServices(tx *sql.Tx, rows []serviceRow, existingOnly bool) error {
	for start := 0; start < len(rows); start += idsPerStatement / 2 {
		part := rows[start:min(start+idsPerStatement/2, len(rows))]
		args := make([]any, 0, 2*len(part))
		for _, r := range part {
			args = append(args, r.requestID, r.service)
		}
		q := "INSERT OR IGNORE INTO request_services (request_id,service) SELECT column1,column2 FROM (VALUES " +
			strings.TrimSuffix(strings.Repeat("(?,?),", len(part)), ",") + ")"
		if existingOnly {
			q += " WHERE EXISTS (SELECT 1 FROM requests WHERE requests.id = column1)"
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return fmt.Errorf("insert request services: %w", err)
		}
	}
	return nil
}

type ListOptions struct {
	StatusClass string // "2xx" | "3xx" | "4xx" | "5xx" | ""
	PathLike    string
	HasError    bool
	Slow        bool
	SlowMs      float64
	Limit       int

	// Every field below is off at its zero value, so callers that leave it unset keep their
	// results. Values are always bound as parameters.
	Kind             string   // "http" (a row without a kind is HTTP) | "job"
	InvolvesServices []string // the entry service or any span of the trace ran in one of them
	EntryServices    []string // the request's entry service is one of them
	Search           string   // path substring with LIKE wildcards taken literally, or an id prefix
	Method           string
	Route            string    // the route, or the path when there is no route (stats' endpoint key)
	Endpoint         *Endpoint // the requests of one endpoint
	ChangedSince     int64     // updated_seq > ChangedSince
	Before           *Cursor   // only rows after this position in (started_at DESC, id DESC)
	RecordedAfterSeq int64     // first recorded after this ingest_seq (recorded_seq > it)
	RecordedAfter    int64     // first recorded after this core time, unix ns (recorded_at > it)
}

// Endpoint is what makes two requests runs of one endpoint: the entry service, the kind, the
// method (a job's operation) and the route, or the path when there is no route. It is the load
// view's endpoint (stats' endpointRoute) with the kind added, so a job never pairs with an HTTP
// request.
type Endpoint struct {
	Service, Kind, Method, Route string
}

// endpointColumns read a row's Endpoint, field by field: a row without a service has the empty
// one, and a row without a kind is HTTP, as scanRequestRow reads it.
var endpointColumns = []string{"COALESCE(service,'')", "COALESCE(NULLIF(kind,''),'http')", "COALESCE(method,'')", "COALESCE(NULLIF(route,''),path)"}

// EndpointOf is the endpoint of the request with exactly this id and its position in the list
// order, from one primary-key read; ErrNotFound when no request has the id.
func (s *Store) EndpointOf(id string) (Endpoint, Cursor, error) {
	var e Endpoint
	var at Cursor
	err := s.db.QueryRow("SELECT "+strings.Join(endpointColumns, ",")+",started_at,id FROM requests WHERE id=?", id).
		Scan(&e.Service, &e.Kind, &e.Method, &e.Route, &at.StartedAt, &at.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return Endpoint{}, Cursor{}, ErrNotFound
	}
	return e, at, err
}

// idPrefix is search text that may also be the start of a request id.
var idPrefix = regexp.MustCompile(`^[0-9a-f]{4,32}$`)

// filter turns the options into a WHERE clause and its bound arguments.
func (o ListOptions) filter() (string, []any, error) {
	if n := len(o.InvolvesServices) + len(o.EntryServices); n > idsPerStatement {
		return "", nil, fmt.Errorf("too many services in a filter (%d, at most %d)", n, idsPerStatement)
	}
	where, args := []string{}, []any{}
	switch o.StatusClass {
	case "2xx":
		// The unary + keeps SQLite off idx_requests_status for the common class. Through it,
		// SQLite read every 2xx row and sorted them all before the limit: 175 ms for 50 rows of
		// a service at 50,000 requests. Without it, SQLite reads the list order and stops at the
		// limit, in 23 ms. 4xx and 5xx are rare, so the status index suits them.
		where = append(where, "+status_code>=200 AND +status_code<300")
	case "3xx":
		where = append(where, "status_code>=300 AND status_code<400")
	case "4xx":
		where = append(where, "status_code>=400 AND status_code<500")
	case "5xx":
		where = append(where, "status_code>=500")
	}
	if o.HasError {
		where = append(where, "error=1")
	}
	if o.PathLike != "" {
		where = append(where, "path LIKE ?")
		args = append(args, "%"+o.PathLike+"%")
	}
	if o.Slow {
		ms := o.SlowMs
		if ms <= 0 {
			ms = 500
		}
		where = append(where, "duration_ms>=?")
		args = append(args, ms)
	}
	switch o.Kind {
	case "":
	case model.KindHTTP:
		where = append(where, "COALESCE(NULLIF(kind,''),'http')='http'") // scanRequestRow's rule
	default:
		where = append(where, "kind=?")
		args = append(args, o.Kind)
	}
	if len(o.InvolvesServices) > 0 {
		// The unary + stops SQLite driving the query from every row of the services and then
		// sorting them all; it scans the list order and tests membership, stopping at the
		// limit. At 50,000 requests a page of a service in half of them took 25 ms, not 129 ms.
		in, inArgs := inClause(o.InvolvesServices)
		where = append(where, "+id IN (SELECT request_id FROM request_services WHERE service IN "+in+")")
		args = append(args, inArgs...)
	}
	if len(o.EntryServices) > 0 {
		in, inArgs := inClause(o.EntryServices)
		where = append(where, "service IN "+in)
		args = append(args, inArgs...)
	}
	if o.Search != "" {
		like := "path LIKE ? ESCAPE '\\'"
		if idPrefix.MatchString(o.Search) {
			lo, hi := prefixRange(o.Search)
			where = append(where, "("+like+" OR (id>=? AND id<?))")
			args = append(args, likeContains(o.Search), lo, hi)
		} else {
			where = append(where, like)
			args = append(args, likeContains(o.Search))
		}
	}
	if o.Method != "" {
		where = append(where, "method=?")
		args = append(args, o.Method)
	}
	if o.Route != "" {
		where = append(where, "COALESCE(NULLIF(route,''),path)=?")
		args = append(args, o.Route)
	}
	if e := o.Endpoint; e != nil {
		where = append(where, strings.Join(endpointColumns, "=? AND ")+"=?")
		args = append(args, e.Service, e.Kind, e.Method, e.Route)
	}
	// A delta or a wait starts from a recent position, so it matches few rows. The likelihood
	// hint lets SQLite read them through their index instead of scanning the whole list order:
	// a wait for a 5xx at 50,000 requests took 0.3 ms, not 38 ms.
	if o.ChangedSince > 0 {
		where = append(where, "likelihood(updated_seq>?, 0.001)")
		args = append(args, o.ChangedSince)
	}
	if o.RecordedAfterSeq > 0 {
		where = append(where, "likelihood(recorded_seq>?, 0.001)")
		args = append(args, o.RecordedAfterSeq)
	}
	if o.RecordedAfter > 0 {
		where = append(where, "recorded_at>?")
		args = append(args, o.RecordedAfter)
	}
	// As a row value, the position is a range of the list order's index, which SQLite reads from
	// the position and stops at the limit. As started_at<? OR (started_at=? AND id<?), a page of
	// one or two rows made SQLite read and sort every older row: previous_of's newest match at
	// 50,000 requests took 31 ms p95, not 0.3 ms.
	if o.Before != nil {
		where = append(where, "(started_at,id)<(?,?)")
		args = append(args, o.Before.StartedAt, o.Before.ID)
	}
	if len(where) == 0 {
		return "", args, nil
	}
	return " WHERE " + strings.Join(where, " AND "), args, nil
}

// likeContains is a LIKE pattern matching s anywhere, with %, _ and \ in s taken literally
// (used with ESCAPE '\').
func likeContains(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// prefixRange is the half-open primary-key range [lo, hi) of the ids that start with p: hi is
// p with its last byte raised by one, the smallest string above every extension of p.
func prefixRange(p string) (lo, hi string) {
	b := []byte(p)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < 0xff {
			b[i]++
			return p, string(b[:i+1])
		}
	}
	return p, p // no text id contains the byte 0xff, so nothing starts with p
}

const requestColumns = "id,trace_id,service,kind,method,path,route,status_code,started_at,ended_at,duration_ms,error"

// position is where a listed row stands in the recording order: the ingest_seq of the batch
// that last touched it, and the ingest_seq and core time of the batch that first recorded it.
// Each is 0 for a row an older core recorded.
type position struct{ updatedSeq, recordedSeq, recordedAt int64 }

// listQuery is the list query over a WHERE clause, its limit bound last.
func listQuery(where string) string {
	return "SELECT " + requestColumns + ",COALESCE(updated_seq,0),COALESCE(recorded_seq,0),COALESCE(recorded_at,0) FROM requests" +
		where + " ORDER BY started_at DESC, id DESC LIMIT ?"
}

// listRows runs the list query: the filters, newest first by (started_at, id), at most limit
// rows, each with its position.
func (s *Store) listRows(opts ListOptions, limit int) ([]model.Request, []position, error) {
	where, args, err := opts.filter()
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.Query(listQuery(where), append(args, limit)...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var reqs []model.Request
	var pos []position
	for rows.Next() {
		var p position
		r, err := scanRequestRow(rows, &p.updatedSeq, &p.recordedSeq, &p.recordedAt)
		if err != nil {
			return nil, nil, err
		}
		reqs = append(reqs, r)
		pos = append(pos, p)
	}
	return reqs, pos, rows.Err()
}

func (s *Store) ListRequests(opts ListOptions) ([]model.Request, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 200
	}
	reqs, _, err := s.listRows(opts, limit)
	if err != nil {
		return nil, err
	}
	if len(reqs) == 0 {
		return reqs, nil
	}
	if err := s.enrichSummaries(reqs); err != nil {
		return nil, err
	}
	return reqs, nil
}

// enrichSummaries fills Counts and the N+1 detection flag for a page of requests using a
// handful of grouped queries (no per-request round trips), idsPerStatement ids at a time.
func (s *Store) enrichSummaries(reqs []model.Request) error {
	return s.enrichSummariesBy(reqs, idsPerStatement)
}

// enrichSummariesBy enriches size ids per statement. Every grouped query groups by request, and
// each request is in exactly one chunk, so the chunks' results merge without overlap.
func (s *Store) enrichSummariesBy(reqs []model.Request, size int) error {
	byID := map[string]*model.Request{}
	ids := make([]string, len(reqs))
	for i := range reqs {
		byID[reqs[i].ID] = &reqs[i]
		ids[i] = reqs[i].ID
	}
	for _, part := range chunk(ids, size) {
		if err := s.enrichChunk(part, byID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) enrichChunk(ids []string, byID map[string]*model.Request) error {
	in, inArgs := inClause(ids)

	spanRows, err := s.db.Query("SELECT request_id,type,COUNT(*) FROM spans WHERE request_id IN "+in+" GROUP BY request_id,type", inArgs...)
	if err != nil {
		return err
	}
	for spanRows.Next() {
		var rid, typ string
		var n int
		if err := spanRows.Scan(&rid, &typ, &n); err != nil {
			spanRows.Close()
			return err
		}
		if r := byID[rid]; r != nil {
			switch model.SpanType(typ) {
			case model.SpanDBQuery:
				r.Counts.Queries = n
			case model.SpanHTTPClient:
				r.Counts.Outbound = n
			}
		}
	}
	spanRows.Close()

	if err := s.countInto("SELECT request_id,COUNT(*) FROM logs WHERE request_id IN "+in+" GROUP BY request_id", inArgs, byID, func(r *model.Request, n int) { r.Counts.Logs = n }); err != nil {
		return err
	}
	if err := s.countInto("SELECT request_id,COUNT(*) FROM exceptions WHERE request_id IN "+in+" GROUP BY request_id", inArgs, byID, func(r *model.Request, n int) { r.Counts.Exceptions = n }); err != nil {
		return err
	}

	return s.nPlusOneGroups(" AND request_id IN "+in, inArgs, func(rid, norm string, c int) {
		if r := byID[rid]; r != nil {
			r.Detections = append(r.Detections, model.Detection{
				RequestID: rid, Type: model.DetectNPlusOne, Severity: "high",
				Title:    fmt.Sprintf("N+1 query — %d identical statements", c),
				Evidence: map[string]any{"statement_normalized": norm, "count": c},
			})
		}
	})
}

func (s *Store) countInto(query string, args []any, byID map[string]*model.Request, set func(*model.Request, int)) error {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rid string
		var n int
		if err := rows.Scan(&rid, &n); err != nil {
			return err
		}
		if r := byID[rid]; r != nil {
			set(r, n)
		}
	}
	return rows.Err()
}

// GetRequest returns the full correlated trace for an id (exact or unambiguous prefix).
func (s *Store) GetRequest(idOrPrefix string) (*model.Request, error) {
	id, err := s.resolveID(idOrPrefix)
	if err != nil {
		return nil, err
	}
	row := s.db.QueryRow("SELECT id,trace_id,service,kind,method,path,route,status_code,started_at,ended_at,duration_ms,error FROM requests WHERE id=?", id)
	r, err := scanRequestRow(row)
	if err != nil {
		return nil, err
	}

	var reqJSON, respJSON sql.NullString
	if err := s.db.QueryRow("SELECT req_json, resp_json FROM requests WHERE id=?", id).Scan(&reqJSON, &respJSON); err == nil {
		if reqJSON.String != "" {
			_ = json.Unmarshal([]byte(reqJSON.String), &r.Request)
		}
		if respJSON.String != "" {
			_ = json.Unmarshal([]byte(respJSON.String), &r.Response)
		}
	}

	spanRows, err := s.db.Query("SELECT span_id,parent_span_id,trace_id,name,type,started_at,ended_at,duration_ms,status,attrs_json,db_system,db_statement,db_statement_norm,http_method,http_url,http_status_code FROM spans WHERE request_id=? ORDER BY started_at", id)
	if err != nil {
		return nil, err
	}
	defer spanRows.Close()
	for spanRows.Next() {
		var sp model.Span
		var attrs sql.NullString
		var dbSys, dbStmt, dbNorm, hMethod, hURL sql.NullString
		var hStatus sql.NullInt64
		if err := spanRows.Scan(&sp.SpanID, &sp.ParentSpanID, &sp.TraceID, &sp.Name, &sp.Type,
			&sp.StartedAt, &sp.EndedAt, &sp.DurationMs, &sp.Status, &attrs,
			&dbSys, &dbStmt, &dbNorm, &hMethod, &hURL, &hStatus); err != nil {
			return nil, err
		}
		sp.RequestID = id
		sp.Attributes = unmarshalAttrs(attrs.String)
		sp.Service = attrService(sp.Attributes)
		r.Spans = append(r.Spans, sp)
		switch sp.Type {
		case model.SpanDBQuery:
			r.Queries = append(r.Queries, model.Query{
				SpanID: sp.SpanID, RequestID: id, Service: sp.Service, DBSystem: dbSys.String,
				Statement: dbStmt.String, StatementNormalized: dbNorm.String,
				DurationMs: sp.DurationMs, StartedAt: sp.StartedAt, Error: sp.Status == "error",
				Params: queryParams(sp.Attributes),
			})
		case model.SpanHTTPClient:
			r.Outbound = append(r.Outbound, model.Outbound{
				SpanID: sp.SpanID, RequestID: id, Service: sp.Service, Method: hMethod.String, URL: hURL.String,
				StatusCode: int(hStatus.Int64), DurationMs: sp.DurationMs, StartedAt: sp.StartedAt,
				Error: sp.Status == "error",
			})
		}
	}

	if err := s.loadLogs(&r, id); err != nil {
		return nil, err
	}
	if err := s.loadExceptions(&r, id); err != nil {
		return nil, err
	}

	r.Detections = detect.NPlusOne(id, r.Queries, detect.DefaultNPlusOneThreshold)
	// Detail reads only: list summaries keep only the N+1 flag, so list queries stay cheap.
	r.Detections = append(r.Detections, detect.DuplicateOutbound(&r)...)
	r.Detections = append(r.Detections, detect.SlowQueries(id, r.Queries, 0)...)
	r.Detections = append(r.Detections, detect.SlowRequest(id, r.DurationMs, 0)...)
	r.Counts = model.Counts{
		Queries: len(r.Queries), Outbound: len(r.Outbound),
		Logs: len(r.Logs), Exceptions: len(r.Exceptions),
	}
	return &r, nil
}

func (s *Store) loadLogs(r *model.Request, id string) error {
	rows, err := s.db.Query("SELECT id,trace_id,span_id,at,level,message,source,attrs_json FROM logs WHERE request_id=? ORDER BY at", id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var l model.Log
		var attrs sql.NullString
		if err := rows.Scan(&l.ID, &l.TraceID, &l.SpanID, &l.At, &l.Level, &l.Message, &l.Source, &attrs); err != nil {
			return err
		}
		l.RequestID = id
		l.Attributes = unmarshalAttrs(attrs.String)
		l.Service = attrService(l.Attributes)
		r.Logs = append(r.Logs, l)
	}
	return rows.Err()
}

func (s *Store) loadExceptions(r *model.Request, id string) error {
	rows, err := s.db.Query("SELECT id,span_id,type,message,stack,at FROM exceptions WHERE request_id=? ORDER BY at", id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e model.Exception
		if err := rows.Scan(&e.ID, &e.SpanID, &e.Type, &e.Message, &e.Stack, &e.At); err != nil {
			return err
		}
		e.RequestID = id
		r.Exceptions = append(r.Exceptions, e)
	}
	return rows.Err()
}

func (s *Store) resolveID(p string) (string, error) {
	var id string
	err := s.db.QueryRow("SELECT id FROM requests WHERE id=?", p).Scan(&id)
	if err == nil {
		return id, nil
	}
	rows, err := s.db.Query("SELECT id FROM requests WHERE id LIKE ? LIMIT 2", p+"%")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var matches []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return "", err
		}
		matches = append(matches, m)
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no request matches %q", p)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("ambiguous id %q (matches multiple)", p)
	}
}

// Clear empties the buffer in one transaction, so no reader sees requests gone while their
// spans remain, and records the clear: clear_epoch counts clears and last_clear_at is when the
// newest one happened (unix ns, the core's clock). ingest_seq is never reset.
func (s *Store) Clear() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range []string{"requests", "spans", "logs", "exceptions", "request_services"} {
		if _, err := tx.Exec("DELETE FROM " + t); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("UPDATE meta SET value = value + 1 WHERE key = 'clear_epoch'"); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE meta SET value = ? WHERE key = 'last_clear_at'", s.now().UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Count() (int, error) {
	var n int
	return n, s.db.QueryRow("SELECT COUNT(*) FROM requests").Scan(&n)
}

type rowScanner interface{ Scan(...any) error }

// scanRequestRow reads the requestColumns, then any extra columns into extra.
func scanRequestRow(row rowScanner, extra ...any) (model.Request, error) {
	var r model.Request
	var service, kind, route sql.NullString
	var errInt sql.NullInt64
	if err := row.Scan(append([]any{&r.ID, &r.TraceID, &service, &kind, &r.Method, &r.Path, &route,
		&r.StatusCode, &r.StartedAt, &r.EndedAt, &r.DurationMs, &errInt}, extra...)...); err != nil {
		return r, err
	}
	r.SchemaVersion = model.SchemaVersion
	r.Service = service.String
	r.Kind = kind.String
	if r.Kind == "" {
		r.Kind = model.KindHTTP // rows written before kinds existed are HTTP
	}
	r.Route = route.String
	r.Error = errInt.Int64 != 0
	return r, nil
}

// chunk splits ids into consecutive parts of at most size.
func chunk(ids []string, size int) [][]string {
	var parts [][]string
	for len(ids) > size {
		parts = append(parts, ids[:size])
		ids = ids[size:]
	}
	if len(ids) > 0 {
		parts = append(parts, ids)
	}
	return parts
}

func inClause(ids []string) (string, []any) {
	ph := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		ph[i] = "?"
		args[i] = id
	}
	return "(" + strings.Join(ph, ",") + ")", args
}

func isDuplicateColumn(err error) bool { return strings.Contains(err.Error(), "duplicate column") }

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func marshalAttrs(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return string(b)
}

func unmarshalAttrs(s string) map[string]any {
	if s == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	return m
}

// attrService pulls the OTel resource service the ingester stamped onto a span/log's attributes.
func attrService(m map[string]any) string {
	if s, ok := m["service.name"].(string); ok {
		return s
	}
	return ""
}

// queryParams reads the parameters ingest stored on a query span under rewynd.db.params. A query
// recorded without them, as every query an older core recorded is, has none.
func queryParams(m map[string]any) []model.QueryParam {
	list, _ := m["rewynd.db.params"].([]any)
	var out []model.QueryParam
	for _, e := range list {
		p, _ := e.(map[string]any)
		key, kok := p["key"].(string)
		value, vok := p["value"].(string)
		if kok && vok {
			out = append(out, model.QueryParam{Key: key, Value: value})
		}
	}
	return out
}

func jsonOrNil(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return string(b)
}

func attr(sp model.Span, key string) any {
	if v, ok := sp.Attributes[key]; ok {
		return fmt.Sprint(v)
	}
	return nil
}

func attrInt(sp model.Span, key string) any {
	v, ok := sp.Attributes[key]
	if !ok {
		return nil
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return n
	case float64:
		return int(n)
	}
	return nil
}
