package store

import (
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// Head is the store's change document, polled by the dashboard: where the recording order
// stands, how many clears there have been, and what the buffer holds. Its Cursor is the same
// position the agent loop's watch and wait_for_request take.
type Head struct {
	DBID            string
	IngestSeq       int64
	ClearEpoch      int64
	Count           int
	Capacity        int    // the ring-buffer size this process is configured with
	OldestStartedAt *int64 // unix ns; nil when the buffer is empty
	NewestStartedAt *int64
	Cursor          string
}

// Head reads the change document in one statement, so its parts agree with each other.
func (s *Store) Head() (Head, error) {
	var h Head
	var oldest, newest sql.NullInt64
	if err := s.db.QueryRow(`SELECT
		(SELECT value FROM meta WHERE key = 'db_id'),
		(SELECT value FROM meta WHERE key = 'ingest_seq'),
		(SELECT value FROM meta WHERE key = 'clear_epoch'),
		(SELECT COUNT(*) FROM requests),
		(SELECT MIN(started_at) FROM requests),
		(SELECT MAX(started_at) FROM requests)`).Scan(&h.DBID, &h.IngestSeq, &h.ClearEpoch, &h.Count, &oldest, &newest); err != nil {
		return Head{}, err
	}
	if oldest.Valid {
		h.OldestStartedAt, h.NewestStartedAt = &oldest.Int64, &newest.Int64
	}
	h.Capacity = config.MaxRequests()
	h.Cursor = FormatCursor(h.DBID, h.IngestSeq)
	return h, nil
}

// LastClearAt is when the buffer was last cleared (unix ns, the core's clock), or nil if never.
// A v0.2.1 client's clear does not record it.
func (s *Store) LastClearAt() (*int64, error) {
	var at sql.NullInt64
	if err := s.db.QueryRow("SELECT value FROM meta WHERE key = 'last_clear_at'").Scan(&at); err != nil {
		return nil, err
	}
	if !at.Valid {
		return nil, nil
	}
	return &at.Int64, nil
}

// ErrNotFound means no recorded request has the id.
var ErrNotFound = errors.New("no such request")

// UpdatedSeq is the ingest_seq of the batch that last touched the request: the detail's ETag.
// It is 0 for a request an older core recorded and nothing has touched since.
func (s *Store) UpdatedSeq(id string) (int64, error) {
	var seq sql.NullInt64
	err := s.db.QueryRow("SELECT updated_seq FROM requests WHERE id=?", id).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return seq.Int64, err
}

// ServiceCount is one service seen in the buffer and how many requests it took part in.
type ServiceCount struct {
	Name     string
	Requests int
}

// Services lists every named service of the recorded requests, by name, each with the number
// of requests whose entry service or any span ran in it. Rows left by a v0.2.1 client's clear
// match no request and are not counted.
func (s *Store) Services() ([]ServiceCount, error) {
	return s.services(servicesByName)
}

// ServicesPresent reports which of names Services lists: the services a recorded request's
// entry or any of its spans ran in. It probes request_services through its index once per name
// and stops at the first recorded request, so checking a service filter never counts every
// service of the buffer.
func (s *Store) ServicesPresent(names []string) (map[string]bool, error) {
	present := make(map[string]bool, len(names))
	for _, part := range chunk(names, idsPerStatement) {
		_, args := inClause(part)
		rows, err := s.db.Query(servicesPresentQuery(len(part)), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return nil, err
			}
			present[name] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return present, nil
}

// servicesPresentQuery tests n bound names, with Services' rule: a named service, joined to a
// request that still exists.
func servicesPresentQuery(n int) string {
	return `SELECT v.column1 FROM (VALUES ` + strings.TrimSuffix(strings.Repeat("(?),", n), ",") + `) v
		WHERE v.column1 != '' AND EXISTS (SELECT 1 FROM request_services rs JOIN requests r ON r.id = rs.request_id
		WHERE rs.service = v.column1)`
}

// ServicesNewestFirst is Services ordered by the start of each service's newest request,
// newest first, then by name: the order get_stats lists them in (agent-loop REQ-114).
func (s *Store) ServicesNewestFirst() ([]ServiceCount, error) {
	return s.services(servicesNewestFirst)
}

// The ORDER BY clauses of servicesQuery.
const (
	servicesByName      = "rs.service"
	servicesNewestFirst = "MAX(r.started_at) DESC, rs.service"
)

// servicesQuery counts each named service's requests in one statement, ordered by order, one of
// the constant clauses above (never input).
func servicesQuery(order string) string {
	return `SELECT rs.service, COUNT(*) FROM request_services rs
		JOIN requests r ON r.id = rs.request_id
		WHERE rs.service != '' GROUP BY rs.service ORDER BY ` + order
}

func (s *Store) services(order string) ([]ServiceCount, error) {
	rows, err := s.db.Query(servicesQuery(order))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServiceCount{}
	for rows.Next() {
		var c ServiceCount
		if err := rows.Scan(&c.Name, &c.Requests); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Resolve returns up to max requests (20 when max is 0 or less) whose id starts with prefix,
// newest first, in the list shape: a deep link's match, or the candidates of an ambiguous one.
func (s *Store) Resolve(prefix string, max int) ([]model.Request, error) {
	if prefix == "" {
		return nil, errors.New("empty id prefix")
	}
	if max <= 0 {
		max = 20
	}
	lo, hi := prefixRange(prefix)
	rows, err := s.db.Query("SELECT "+requestColumns+" FROM requests WHERE id>=? AND id<? ORDER BY started_at DESC, id DESC LIMIT ?",
		lo, hi, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reqs := []model.Request{}
	for rows.Next() {
		r, err := scanRequestRow(rows)
		if err != nil {
			return nil, err
		}
		reqs = append(reqs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(reqs) == 0 {
		return reqs, nil
	}
	return reqs, s.enrichSummaries(reqs)
}

// A cursor is the recording position "rc1.<db_id>.<ingest_seq>": opaque to its users, shared
// by the dashboard's head and the agent loop's waits, and valid across restarts and clears.
var (
	ErrInvalidCursor = errors.New("invalid cursor")
	ErrForeignCursor = errors.New("cursor belongs to a different recording database")
)

var cursorPattern = regexp.MustCompile(`^rc1\.([0-9a-f]{16})\.(0|[1-9][0-9]{0,18})$`)

// FormatCursor is the cursor of position seq in the database dbID.
func FormatCursor(dbID string, seq int64) string {
	return "rc1." + dbID + "." + strconv.FormatInt(seq, 10)
}

// ParseCursor returns the position of c, which must be a cursor of the database dbID: a
// malformed one is ErrInvalidCursor and one from another database is ErrForeignCursor.
func ParseCursor(c, dbID string) (int64, error) {
	m := cursorPattern.FindStringSubmatch(c)
	if m == nil {
		return 0, ErrInvalidCursor
	}
	seq, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return 0, ErrInvalidCursor
	}
	if m[1] != dbID {
		return 0, ErrForeignCursor
	}
	return seq, nil
}
