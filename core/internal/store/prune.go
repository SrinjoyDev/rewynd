package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// Retention (agent-loop requirements REQ-120 and REQ-121, D-108). Every prune tick keeps the
// newest max requests with every row they caused, and bounds the rows that belong to no request:
//
//   - Rows with no request id (logs emitted outside any span; the spans and exceptions of an
//     export that carried no trace id): at most noRequestMultiplier × max per table, the newest
//     by time, and while the buffer is full none older than its oldest request's start.
//   - Orphan traces (a trace id with spans, logs or exceptions but no request row: a timer job's
//     queries, or children whose root has not arrived yet): one is deleted when the buffer is
//     full and its newest row is both over orphanGrace old and older than the oldest retained
//     request's start; independently, while orphan spans, logs or exceptions number more than
//     noRequestMultiplier × max, whole orphan traces go, oldest newest-row first, until they fit.
const (
	noRequestMultiplier = 10
	orphanGrace         = 10 * time.Minute // lets a root that arrives after its children adopt them
)

// A prune deletes in transactions of about pruneTxBudget, each ending at a trace boundary, and
// lets ingest take the write lock between them (NFR-104 allows 250 ms per hold). A transaction
// deletes whole units of about pruneUnitRows rows, so it overruns the budget by one unit at most.
// Between transactions it pauses pruneBreather: Go's mutex lets a running goroutine take the
// lock back ahead of one it has just woken, so without the pause an ingest waiting on one batch
// could wait through the next one too. At 50,000 requests ingest's longest wait during a prune
// was 205–228 ms with 50 ms batches and no pause, and 84 ms with these values.
const (
	pruneTxBudget = 25 * time.Millisecond
	pruneUnitRows = 256
	pruneBreather = 2 * time.Millisecond
)

// afterPruneBatch, when set by a test, is told how long each prune transaction held the write lock.
var afterPruneBatch func(held time.Duration)

// errCleared stops a prune whose buffer was cleared since the tick began: what it chose to delete
// is gone already, and rows recorded since the clear are the next tick's to judge.
var errCleared = errors.New("the buffer was cleared during the prune")

// Prune enforces the ring buffer and the retention above. It chooses what to delete with reads
// outside the write lock, then deletes in short transactions, each removing whole requests or
// orphan traces (every row that carries the id, request_services included), so no transaction
// leaves a trace partly deleted and no IN list is sized by the buffer.
func (s *Store) Prune(max int) error {
	if max <= 0 {
		return nil
	}
	err := s.prune(max)
	if errors.Is(err, errCleared) {
		return nil
	}
	return err
}

func (s *Store) prune(max int) error {
	now := s.now()
	epoch, err := clearEpoch(s.db)
	if err != nil {
		return err
	}
	evicted, err := s.evictable(max)
	if err != nil {
		return err
	}
	if err := s.deleteTraces(epoch, evicted, false); err != nil {
		return err
	}

	// The window: the start of the oldest request the ring buffer keeps, once it is full.
	var oldest int64
	full := true
	if err := s.db.QueryRow("SELECT started_at FROM requests ORDER BY started_at DESC, id DESC LIMIT 1 OFFSET ?", max-1).Scan(&oldest); errors.Is(err, sql.ErrNoRows) {
		full = false
	} else if err != nil {
		return err
	}
	limit := noRequestMultiplier * max
	for _, t := range []struct{ table, at string }{{"logs", "at"}, {"exceptions", "at"}, {"spans", "started_at"}} {
		if err := s.trimNoRequestRows(epoch, t.table, t.at, limit, full, oldest); err != nil {
			return err
		}
	}

	expiredBefore := int64(math.MinInt64) // below capacity no orphan expires, only the cap applies
	if full {
		expiredBefore = min(now.Add(-orphanGrace).UnixNano(), oldest)
	}
	orphans, err := s.prunableOrphans(limit, expiredBefore)
	if err != nil {
		return err
	}
	if err := s.deleteTraces(epoch, orphans, true); err != nil {
		return err
	}
	return s.sweepServices()
}

// clearEpoch reads meta.clear_epoch, which every Clear increments.
func clearEpoch(q interface {
	QueryRow(string, ...any) *sql.Row
}) (int64, error) {
	var epoch int64
	err := q.QueryRow("SELECT value FROM meta WHERE key = 'clear_epoch'").Scan(&epoch)
	return epoch, err
}

// inBatches runs step until it reports no more work, in transactions that each hold the write
// lock for about pruneTxBudget and release it in between, so ingest waits at most one
// transaction rather than a whole tick. It stops with errCleared when the buffer was cleared
// after the tick read epoch.
func (s *Store) inBatches(epoch int64, step func(*sql.Tx) (more bool, err error)) error {
	for more := true; more; {
		var err error
		if more, err = s.batch(epoch, step); err != nil {
			return err
		}
		// Copy what the batch wrote into the database file now, outside the write lock, so the
		// WAL stays short and no later commit, ingest's included, runs SQLite's automatic
		// checkpoint while holding the lock. At 50,000 requests this took the longest hold from
		// 97–128 ms to 86 ms and ingest's p95 during a prune from 134–145 ms to 85 ms. A passive
		// checkpoint never waits; when busy it does less, and the automatic one still runs.
		_, _ = s.db.Exec("PRAGMA wal_checkpoint(PASSIVE)")
		if more {
			time.Sleep(pruneBreather)
		}
	}
	return nil
}

func (s *Store) batch(epoch int64, step func(*sql.Tx) (bool, error)) (more bool, err error) {
	s.wmu.Lock()
	start := time.Now()
	defer func() {
		held := time.Since(start)
		s.wmu.Unlock()
		if afterPruneBatch != nil {
			afterPruneBatch(held)
		}
	}()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if current, err := clearEpoch(tx); err != nil {
		return false, err
	} else if current != epoch {
		return false, errCleared
	}
	for more = true; more && time.Since(start) < pruneTxBudget; {
		if more, err = step(tx); err != nil {
			return false, err
		}
	}
	return more, tx.Commit()
}

// traceSize is a request or an orphan trace and about how many rows deleting it removes.
type traceSize struct {
	id   string
	rows int
}

// evictable lists the requests beyond the newest max, oldest first, with their row counts.
func (s *Store) evictable(max int) ([]traceSize, error) {
	return queryTraceSizes(s.db, `SELECT id, 2 + (SELECT COUNT(*) FROM spans WHERE request_id = r.id)
		+ (SELECT COUNT(*) FROM logs WHERE request_id = r.id) + (SELECT COUNT(*) FROM exceptions WHERE request_id = r.id)
		FROM (SELECT id, started_at FROM requests ORDER BY started_at DESC, id DESC LIMIT -1 OFFSET ?) r
		ORDER BY started_at, id`, max)
}

// prunableOrphans lists, oldest first, the orphan traces to delete: those whose newest row is
// before expiredBefore, and those beyond the newest traces whose spans, logs and exceptions each
// fit in limit. Ordered by newest row, both rules cut the same list, so together they delete
// its oldest part. The orphan ids are found on the request_id indexes, so only orphan rows are
// read whole.
func (s *Store) prunableOrphans(limit int, expiredBefore int64) ([]traceSize, error) {
	return queryTraceSizes(s.db, `WITH orphan(id, newest, spans, logs, excs) AS (
			SELECT request_id, MAX(MAX(started_at, COALESCE(ended_at, started_at))), COUNT(*), 0, 0 FROM spans
			WHERE request_id IN (SELECT request_id FROM spans WHERE request_id <> '' GROUP BY request_id
				HAVING request_id NOT IN (SELECT id FROM requests))
			GROUP BY request_id
			UNION ALL
			SELECT request_id, MAX(at), 0, COUNT(*), 0 FROM logs
			WHERE request_id IN (SELECT request_id FROM logs WHERE request_id <> '' GROUP BY request_id
				HAVING request_id NOT IN (SELECT id FROM requests))
			GROUP BY request_id
			UNION ALL
			SELECT request_id, MAX(at), 0, 0, COUNT(*) FROM exceptions WHERE request_id <> '' GROUP BY request_id
			HAVING request_id NOT IN (SELECT id FROM requests)
		), trace AS (
			SELECT id, MAX(newest) newest, SUM(spans) spans, SUM(logs) logs, SUM(excs) excs FROM orphan GROUP BY id
		), kept AS ( -- each kind's rows in this trace and every newer one
			SELECT id, newest, spans + logs + excs n,
				SUM(spans) OVER newer spans_upto, SUM(logs) OVER newer logs_upto, SUM(excs) OVER newer excs_upto
			FROM trace WINDOW newer AS (ORDER BY newest DESC, id DESC ROWS UNBOUNDED PRECEDING)
		)
		SELECT id, 1 + n FROM kept
		WHERE newest < ?1 OR spans_upto > ?2 OR logs_upto > ?2 OR excs_upto > ?2
		ORDER BY newest, id`, expiredBefore, limit)
}

func queryTraceSizes(db *sql.DB, query string, args ...any) ([]traceSize, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []traceSize
	for rows.Next() {
		var t traceSize
		if err := rows.Scan(&t.id, &t.rows); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// deleteTraces deletes the requests (or, with orphans, the orphan traces) and every row carrying
// their ids, in units of whole traces of about pruneUnitRows rows and at most idsPerStatement ids.
func (s *Store) deleteTraces(epoch int64, traces []traceSize, orphans bool) error {
	units := packTraces(traces)
	if len(units) == 0 {
		return nil
	}
	next := 0
	return s.inBatches(epoch, func(tx *sql.Tx) (bool, error) {
		if err := deleteUnit(tx, units[next], orphans); err != nil {
			return false, err
		}
		next++
		return next < len(units), nil
	})
}

// packTraces groups whole traces into units; a trace larger than a unit is a unit of its own.
func packTraces(traces []traceSize) [][]string {
	var units [][]string
	var unit []string
	rows := 0
	for _, t := range traces {
		if len(unit) > 0 && (rows+t.rows > pruneUnitRows || len(unit) == idsPerStatement) {
			units = append(units, unit)
			unit, rows = nil, 0
		}
		unit = append(unit, t.id)
		rows += t.rows
	}
	if len(unit) > 0 {
		units = append(units, unit)
	}
	return units
}

func deleteUnit(tx *sql.Tx, ids []string, orphans bool) error {
	tables := []string{"requests", "spans", "logs", "exceptions", "request_services"}
	if orphans {
		// A root that arrived since the orphan was chosen made it a request: its rows are now
		// pruned only with that request.
		in, args := inClause(ids)
		adopted, err := tx.Query("SELECT id FROM requests WHERE id IN "+in, args...)
		if err != nil {
			return err
		}
		skip := map[string]bool{}
		for adopted.Next() {
			var id string
			if err := adopted.Scan(&id); err != nil {
				adopted.Close()
				return err
			}
			skip[id] = true
		}
		adopted.Close()
		if err := adopted.Err(); err != nil {
			return err
		}
		ids = slices.DeleteFunc(ids, func(id string) bool { return skip[id] })
		tables = tables[1:]
	}
	if len(ids) == 0 {
		return nil
	}
	in, args := inClause(ids)
	for _, t := range tables {
		col := "request_id"
		if t == "requests" {
			col = "id"
		}
		if _, err := tx.Exec("DELETE FROM "+t+" WHERE "+col+" IN "+in, args...); err != nil {
			return err
		}
	}
	return nil
}

// trimNoRequestRows deletes, from table, the rows with no request id beyond the newest limit by
// at (then by rowid, the order they were stored in) and, while the buffer is full, those whose at
// is before oldest. The rows are chosen outside the write lock and deleted by rowid, each
// statement re-checking the cut, so a rowid reused since is never deleted unless it is past it.
func (s *Store) trimNoRequestRows(epoch int64, table, at string, limit int, full bool, oldest int64) error {
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE request_id = ''").Scan(&n); err != nil || n == 0 {
		return err
	}
	// Every row up to the cut (cutAt, cutRowid), inclusive, goes.
	var cutAt, cutRowid int64
	cut := false
	if n > limit {
		if err := s.db.QueryRow("SELECT "+at+", rowid FROM "+table+" WHERE request_id = '' ORDER BY "+at+" DESC, rowid DESC LIMIT 1 OFFSET ?", limit).
			Scan(&cutAt, &cutRowid); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		} else if err == nil {
			cut = true
		}
	}
	if full && oldest > math.MinInt64 && (!cut || oldest-1 >= cutAt) {
		cutAt, cutRowid, cut = oldest-1, math.MaxInt64, true
	}
	if !cut {
		return nil
	}
	past := "request_id = '' AND (" + at + " < ? OR (" + at + " = ? AND rowid <= ?))"
	rowids, err := int64Column(s.db, "SELECT rowid FROM "+table+" WHERE "+past+" ORDER BY "+at+", rowid", cutAt, cutAt, cutRowid)
	if err != nil || len(rowids) == 0 {
		return err
	}
	return s.inBatches(epoch, func(tx *sql.Tx) (bool, error) {
		part := rowids[:min(pruneUnitRows, len(rowids))]
		rowids = rowids[len(part):]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := []any{cutAt, cutAt, cutRowid}
		for _, r := range part {
			args = append(args, r)
		}
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE "+past+" AND rowid IN ("+ph+")", args...); err != nil {
			return false, fmt.Errorf("prune %s with no request: %w", table, err)
		}
		return len(rowids) > 0, nil
	})
}

func int64Column(db *sql.DB, query string, args ...any) ([]int64, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// sweepServices runs the bounded orphan sweep of request_services in a transaction of its own.
func (s *Store) sweepServices() error {
	s.wmu.Lock()
	start := time.Now()
	defer func() {
		held := time.Since(start)
		s.wmu.Unlock()
		if afterPruneBatch != nil {
			afterPruneBatch(held)
		}
	}()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	next, err := sweepOrphanServices(tx, s.sweepFrom)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.sweepFrom = next
	return nil
}

// sweepBatch is how many request_services rows one prune checks for orphans, so a prune with
// nothing to evict stays cheap however large the index is (at 50,000 requests a full sweep
// took 90 ms of every 15 s tick).
const sweepBatch = 5000

// sweepOrphanServices deletes, among the sweepBatch request_services rows after from, those
// whose request is gone (a v0.2.1 client's Clear leaves them behind), keeping a trace whose
// spans are stored and whose root has not arrived yet. It returns where the next sweep starts:
// successive prunes cover the whole table, then begin again.
func sweepOrphanServices(tx *sql.Tx, from string) (string, error) {
	var n int
	var last sql.NullString
	if err := tx.QueryRow("SELECT COUNT(*), MAX(request_id) FROM (SELECT request_id FROM request_services WHERE request_id > ? ORDER BY request_id LIMIT ?)",
		from, sweepBatch).Scan(&n, &last); err != nil {
		return from, err
	}
	if n == 0 {
		return "", nil
	}
	if _, err := tx.Exec(`DELETE FROM request_services WHERE request_id > ? AND request_id <= ?
		AND NOT EXISTS (SELECT 1 FROM requests WHERE requests.id = request_services.request_id)
		AND NOT EXISTS (SELECT 1 FROM spans WHERE spans.request_id = request_services.request_id)`, from, last.String); err != nil {
		return from, err
	}
	if n < sweepBatch {
		return "", nil // reached the end
	}
	return last.String, nil
}
