package ui

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/diag"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// requestRoutes registers the request API of Technical Design §6.2: the list and its deltas,
// one request's detail and export, the service filter's options and clear. Each handler
// validates its input (params.go), calls one store method and the package the CLI uses for the
// same output, and encodes the result, so nothing here can disagree with the CLI (REQ-032).
func (s *server) requestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/requests", s.listRequests)
	mux.HandleFunc("GET /api/v1/requests/{id}", s.requestDetail)
	mux.HandleFunc("GET /api/v1/requests/{id}/export", s.exportRequest)
	mux.HandleFunc("GET /api/v1/services", s.services)
	mux.HandleFunc("POST /api/v1/clear", s.clearBuffer)
}

// listItem is one row of the list: the request in the list shape of `rewynd ls --json`, its
// shortest unique id prefix, and the ingest_seq of the batch that last touched it.
type listItem struct {
	ShortID    string        `json:"short_id"`
	UpdatedSeq int64         `json:"updated_seq"`
	Request    model.Request `json:"request"`
}

// requestPage is GET /api/v1/requests (§6.3 RequestPage).
type requestPage struct {
	APIVersion int        `json:"api_version"`
	Items      []listItem `json:"items"`
	NextBefore *string    `json:"next_before"`
	// UnmatchedIDs and Reset answer changed_since only: the changed rows that no longer match,
	// and whether more rows changed than a delta returns.
	UnmatchedIDs *[]string `json:"unmatched_ids,omitempty"`
	Reset        bool      `json:"reset,omitempty"`
}

// listRequests answers one keyset page of the list, newest first, or with changed_since the
// rows changed since a head.
func (s *server) listRequests(w http.ResponseWriter, r *http.Request) {
	q, perr, err := s.parseList(r)
	switch {
	case err != nil:
		s.storeUnavailable(w, err)
		return
	case perr != nil:
		s.invalidParam(w, perr)
		return
	}
	var page requestPage
	if q.delta {
		page, err = s.delta(q)
	} else {
		page, err = s.page(q)
	}
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	page.APIVersion = apiVersion
	writeJSON(w, page)
}

// page is one page of at most q.limit rows after q.before. A list capped by last stops after
// its last N rows: each token carries how many are still to come.
func (s *server) page(q listQuery) (requestPage, error) {
	limit, remaining := q.limit, q.last
	opts := store.PageOptions{ListOptions: q.filter}
	if q.before != nil {
		opts.Before = &q.before.Cursor
		remaining = q.before.remaining
	}
	if remaining > 0 {
		limit = min(limit, remaining)
	}
	opts.Limit = limit // always explicit: the store reads 0 as 200
	items, next, err := s.o.Store.ListPage(opts)
	if err != nil {
		return requestPage{}, err
	}
	page := requestPage{Items: listItems(items)}
	if next.ID != "" && (remaining == 0 || remaining > len(items)) {
		tok := pageToken{Cursor: next}
		if remaining > 0 {
			tok.remaining = remaining - len(items)
		}
		token := tok.String()
		page.NextBefore = &token
	}
	return page, nil
}

// delta is the rows changed after q.changedSince (updated_seq greater than it) that match the
// filters, newest first, and the ids of changed rows that no longer match. A row first recorded
// after changedSince cannot be on the page yet, so it is never listed as unmatched. With last,
// a changed row past the newest last matches has left the page's window, so it is unmatched
// too. When more than maxDelta rows changed, the page must reset instead.
func (s *server) delta(q listQuery) (requestPage, error) {
	changed := store.ListOptions{ChangedSince: q.changedSince, Limit: maxDelta + 1}
	matching := q.filter
	matching.ChangedSince, matching.Limit = q.changedSince, maxDelta+1
	if q.last > 0 {
		// Rows past the newest last changed matches are past the newest last matches too.
		matching.Limit = min(matching.Limit, q.last)
	}
	unmatched := []string{}
	page := requestPage{Items: []listItem{}, UnmatchedIDs: &unmatched}

	matched, _, err := s.o.Store.ListPage(store.PageOptions{ListOptions: matching})
	if err != nil {
		return requestPage{}, err
	}
	all := matched
	if q.filtered() {
		if all, _, err = s.o.Store.ListPage(store.PageOptions{ListOptions: changed}); err != nil {
			return requestPage{}, err
		}
	}
	if len(all) > maxDelta || len(matched) > maxDelta {
		page.Reset = true
		return page, nil
	}
	page.Items = listItems(matched)
	if q.filtered() {
		match := make(map[string]bool, len(matched))
		for _, it := range matched {
			match[it.Request.ID] = true
		}
		for _, it := range all {
			// recorded_seq is 0 for a row an older core recorded, which the page may hold.
			if !match[it.Request.ID] && it.RecordedSeq <= q.changedSince {
				unmatched = append(unmatched, it.Request.ID)
			}
		}
	}
	return page, nil
}

func listItems(items []store.Item) []listItem {
	out := make([]listItem, len(items))
	for i, it := range items {
		out[i] = listItem{ShortID: it.ShortID, UpdatedSeq: it.UpdatedSeq, Request: it.Request}
	}
	return out
}

// requestDetail is GET /api/v1/requests/{id} (§6.3 RequestDetail): the request exactly as
// store.GetRequest assembles it for `rewynd show --json`, and its problems exactly as
// diag.Diagnose gives them to `rewynd diagnose --json`.
type requestDetail struct {
	APIVersion int            `json:"api_version"`
	ShortID    string         `json:"short_id"`
	UpdatedSeq int64          `json:"updated_seq"`
	Request    *model.Request `json:"request"`
	Problems   []diag.Problem `json:"problems"`
}

// requestDetail answers one request's detail with the ETag "u<updated_seq>", 304 when the page
// already holds that version, and with ?format=cli the exact bytes `rewynd show <id> --json`
// prints, so the page copies the CLI's JSON without re-serialising it (TD-19, REQ-052).
func (s *server) requestDetail(w http.ResponseWriter, r *http.Request) {
	vals, perr := queryParams(r, []string{"format"})
	if perr == nil && vals.Has("format") && vals.Get("format") != "cli" {
		perr = &paramError{"format", "format must be cli"}
	}
	if perr != nil {
		s.invalidParam(w, perr)
		return
	}
	id, seq, ok := s.resolve(w, r)
	if !ok {
		return
	}
	// The version is read before the request, so the ETag is never newer than the body: a body
	// newer than its ETag only costs the page one more fetch.
	etag := `"u` + strconv.FormatInt(seq, 10) + `"`
	if noneMatch(r.Header.Get("If-None-Match"), etag) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	req, ok := s.getRequest(w, id)
	if !ok {
		return
	}
	if vals.Get("format") == "cli" {
		w.Header().Set("ETag", etag)
		writeCLIJSON(w, req)
		return
	}
	short, err := s.o.Store.ShortIDs([]string{id})
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	w.Header().Set("ETag", etag)
	writeJSON(w, requestDetail{APIVersion: apiVersion, ShortID: short[id], UpdatedSeq: seq, Request: req,
		Problems: diag.Diagnose(req)})
}

// candidate is one request an ambiguous id prefix matches.
type candidate struct {
	ShortID    string `json:"short_id"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	StatusCode int    `json:"status_code"`
	StartedAt  int64  `json:"started_at"`
}

// resolve finds the request the path's id names, as the CLI resolves an id: the request with
// exactly that id, else the only one whose id starts with it. The exact match costs one
// primary-key read, so a conditional refetch by full id costs no more. It answers the refusal
// itself: 400 for a malformed id, 404 when nothing matches, 409 with up to maxCandidates
// requests, newest first, when several do.
func (s *server) resolve(w http.ResponseWriter, r *http.Request) (id string, updatedSeq int64, ok bool) {
	id = r.PathValue("id")
	if perr := checkID(id); perr != nil {
		s.invalidParam(w, perr)
		return "", 0, false
	}
	seq, err := s.o.Store.UpdatedSeq(id)
	if err == nil {
		return id, seq, true
	}
	if !errors.Is(err, store.ErrNotFound) {
		s.storeUnavailable(w, err)
		return "", 0, false
	}
	matches, err := s.o.Store.Resolve(id, maxCandidates+1)
	if err != nil {
		s.storeUnavailable(w, err)
		return "", 0, false
	}
	switch len(matches) {
	case 0:
		s.notFound(w, id)
		return "", 0, false
	case 1:
		full := matches[0].ID
		if seq, err = s.o.Store.UpdatedSeq(full); err == nil {
			return full, seq, true
		}
		if errors.Is(err, store.ErrNotFound) { // cleared or evicted since
			s.notFound(w, id)
		} else {
			s.storeUnavailable(w, err)
		}
		return "", 0, false
	}
	matches = matches[:min(len(matches), maxCandidates)]
	ids := make([]string, len(matches))
	for i, m := range matches {
		ids[i] = m.ID
	}
	short, err := s.o.Store.ShortIDs(ids)
	if err != nil {
		s.storeUnavailable(w, err)
		return "", 0, false
	}
	cands := make([]candidate, len(matches))
	for i, m := range matches {
		cands[i] = candidate{ShortID: short[m.ID], Method: m.Method, Path: m.Path, StatusCode: m.StatusCode, StartedAt: m.StartedAt}
	}
	writeProblem(w, slugAmbiguousID, "id "+id+" matches more than one request", map[string]any{"candidates": cands})
	return "", 0, false
}

// getRequest assembles the request a resolve found. A request cleared or evicted in between is
// not found.
func (s *server) getRequest(w http.ResponseWriter, id string) (*model.Request, bool) {
	req, err := s.o.Store.GetRequest(id)
	if err == nil {
		return req, true
	}
	if _, serr := s.o.Store.UpdatedSeq(id); errors.Is(serr, store.ErrNotFound) {
		s.notFound(w, id)
	} else {
		s.storeUnavailable(w, err)
	}
	return nil, false
}

func (s *server) notFound(w http.ResponseWriter, id string) {
	writeProblem(w, slugNotFound, "no request "+id+" in the buffer; it may have been cleared or evicted", map[string]any{"id": id})
}

// noneMatch reports whether an If-None-Match header names etag, or is "*" (RFC 9110 §13.1.2,
// with the weak comparison it requires).
func noneMatch(header, etag string) bool {
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}

// writeCLIJSON writes v exactly as the CLI's printJSON prints it (core/internal/cli/cli.go): an
// encoding/json Encoder indenting by two spaces, with its trailing newline. ui cannot import
// cli, so this repeats that encoder, and TestAPIEqualsCLI holds the two to the same bytes.
func writeCLIJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// servicesResponse is GET /api/v1/services: every service a recorded request's entry or any of
// its spans ran in, by name, with how many requests it took part in.
type servicesResponse struct {
	APIVersion int            `json:"api_version"`
	Services   []serviceCount `json:"services"`
}

type serviceCount struct {
	Name     string `json:"name"`
	Requests int    `json:"requests"`
}

func (s *server) services(w http.ResponseWriter, r *http.Request) {
	if _, perr := queryParams(r, nil); perr != nil {
		s.invalidParam(w, perr)
		return
	}
	recorded, err := s.o.Store.Services()
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	out := servicesResponse{APIVersion: apiVersion, Services: make([]serviceCount, len(recorded))}
	for i, c := range recorded {
		out.Services[i] = serviceCount{Name: c.Name, Requests: c.Requests}
	}
	writeJSON(w, out)
}
