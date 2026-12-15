package store

import (
	"sync"

	"github.com/SrinjoyDev/rewynd/core/internal/detect"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// nPlusOneGroups runs the list's N+1 rule over the spans that also satisfy and (a condition on
// spans with its arguments, or "" for every span): each statement of a request that ran at least
// detect.DefaultNPlusOneThreshold times, with its count. It is the rule's one definition, for
// ListRequests' enrichment and ListForStats alike, so the two flag the same requests.
func (s *Store) nPlusOneGroups(and string, args []any, each func(requestID, norm string, count int)) error {
	rows, err := s.db.Query("SELECT request_id,db_statement_norm,COUNT(*) c FROM spans WHERE type=? AND db_statement_norm IS NOT NULL AND db_statement_norm!=''"+and+" GROUP BY request_id,db_statement_norm HAVING c>=?",
		append(append([]any{string(model.SpanDBQuery)}, args...), detect.DefaultNPlusOneThreshold)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rid, norm string
		var c int
		if err := rows.Scan(&rid, &norm, &c); err != nil {
			return err
		}
		each(rid, norm, c)
	}
	return rows.Err()
}

// passShare is the share of the buffer from which ListForStats flags N+1 with one pass over every
// query span instead of the list's own ids: the pass streams idx_spans_nplus1 in order, with no
// lookups, so it costs less than looking up the queries of half the buffer's requests (at 50,000
// requests, measured interleaved: 0.5 s for the pass beside the listing, against 0.9 s for a
// lookup per request). It also bounds a scoped list's cost by the whole buffer's.
const passShare = 2 // the list may hold at least 1/passShare of the buffer

// ListForStats lists what stats.Compute reads, for the dashboard's load figures: the requests
// ListRequests returns for opts (the same filters, order and limit, each row scanned the same
// way), with an n_plus_one detection where ListRequests has one, and no counts or detection
// detail. ListRequests also counts every span, log and exception of the page, which is most of
// its 3.9 s for a whole buffer of 50,000 requests. The CLI and MCP keep ListRequests.
//
// When the list may hold half the buffer or more (passShare), the N+1 rule runs once over every
// query span beside the listing, on another of the pool's readers; a shorter list looks up its
// own rows' queries, idsPerStatement ids at a time. Either way it only reads, through the pool,
// and never takes the write mutex, so ingest is never blocked; the rule's rows are streamed, and
// only the ids of flagged requests are kept.
func (s *Store) ListForStats(opts ListOptions) ([]model.Request, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = 200
	}
	total, err := s.Count()
	if err != nil {
		return nil, err
	}
	var reqs []model.Request
	nPlusOne := map[string]bool{}
	if passShare*min(limit, total) >= total {
		var pass sync.WaitGroup
		var passErr error
		pass.Go(func() { passErr = s.nPlusOneGroups("", nil, func(rid, _ string, _ int) { nPlusOne[rid] = true }) })
		reqs, _, err = s.listRows(opts, limit)
		pass.Wait()
		if err == nil {
			err = passErr
		}
	} else if reqs, _, err = s.listRows(opts, limit); err == nil {
		ids := make([]string, len(reqs))
		for i := range reqs {
			ids[i] = reqs[i].ID
		}
		for _, part := range chunk(ids, idsPerStatement) {
			in, inArgs := inClause(part)
			if err = s.nPlusOneGroups(" AND request_id IN "+in, inArgs, func(rid, _ string, _ int) { nPlusOne[rid] = true }); err != nil {
				break
			}
		}
	}
	if err != nil {
		return nil, err
	}
	for i := range reqs {
		if nPlusOne[reqs[i].ID] {
			reqs[i].Detections = []model.Detection{{RequestID: reqs[i].ID, Type: model.DetectNPlusOne}}
		}
	}
	return reqs, nil
}
