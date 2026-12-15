package store

import (
	"database/sql"
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// Cursor is a position in the list order (started_at DESC, id DESC). ListPage returns the one
// after its last row, to pass back as ListOptions.Before; the zero Cursor means no more rows.
type Cursor struct {
	StartedAt int64
	ID        string
}

// PageOptions selects one page of the dashboard list: the ListOptions filters, ChangedSince for
// the rows changed since a head and Before for older pages. Limit is the page size, 200 when it
// is 0 or less.
type PageOptions struct {
	ListOptions
}

// Item is one list row with what the dashboard and the agent loop's waits need beside the
// model: the ingest_seq of the batch that last touched it, the ingest_seq and core time (unix
// ns) of the batch that first recorded it, each 0 for a row an older core recorded, and its
// short id.
type Item struct {
	Request     model.Request
	UpdatedSeq  int64
	RecordedSeq int64
	RecordedAt  int64
	ShortID     string
}

// shortIDMin is how many characters of an id the CLI and the agents use (mcp/server.go).
const shortIDMin = 8

// ListPage returns one keyset page of the list, newest first, with the Cursor of the next page.
func (s *Store) ListPage(o PageOptions) ([]Item, Cursor, error) {
	limit := o.Limit
	if limit <= 0 {
		limit = 200
	}
	reqs, pos, err := s.listRows(o.ListOptions, limit+1)
	if err != nil {
		return nil, Cursor{}, err
	}
	var next Cursor
	if len(reqs) > limit {
		reqs, pos = reqs[:limit], pos[:limit]
		last := reqs[limit-1]
		next = Cursor{StartedAt: last.StartedAt, ID: last.ID}
	}
	items := make([]Item, len(reqs))
	if len(reqs) == 0 {
		return items, next, nil
	}
	if err := s.enrichSummaries(reqs); err != nil {
		return nil, Cursor{}, err
	}
	ids := make([]string, len(reqs))
	for i, r := range reqs {
		ids[i] = r.ID
	}
	short, err := s.ShortIDs(ids)
	if err != nil {
		return nil, Cursor{}, err
	}
	for i, r := range reqs {
		items[i] = Item{Request: r, UpdatedSeq: pos[i].updatedSeq, RecordedSeq: pos[i].recordedSeq,
			RecordedAt: pos[i].recordedAt, ShortID: short[r.ID]}
	}
	return items, next, nil
}

// ShortID is id's short id, the one ListPage gives its row: its shortest prefix of at least 8
// characters that no other recorded id shares. The CLI's and the MCP tools' dashboard links name
// a request by it (Technical Design §5.8).
func (s *Store) ShortID(id string) (string, error) {
	short, err := s.ShortIDs([]string{id})
	if err != nil {
		return "", err
	}
	return short[id], nil
}

// ShortIDs maps each id to its short id, the one ListPage gives each row: its shortest prefix of
// at least 8 characters that no other recorded id shares, from one probe of the primary key per
// id for its two neighbours in sorted order, all in one statement per idsPerStatement ids.
func (s *Store) ShortIDs(ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for _, part := range chunk(ids, idsPerStatement) {
		_, args := inClause(part)
		rows, err := s.db.Query("SELECT v.column1, (SELECT MAX(id) FROM requests WHERE id<v.column1), (SELECT MIN(id) FROM requests WHERE id>v.column1) FROM (VALUES "+
			strings.TrimSuffix(strings.Repeat("(?),", len(part)), ",")+") v", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var prev, next sql.NullString
			if err := rows.Scan(&id, &prev, &next); err != nil {
				rows.Close()
				return nil, err
			}
			n := max(commonPrefixLen(id, prev.String), commonPrefixLen(id, next.String)) + 1
			out[id] = id[:min(max(n, shortIDMin), len(id))]
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func commonPrefixLen(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}
