package ui

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/SrinjoyDev/rewynd/core/internal/export"
)

// exportCSP lets the exported document keep its inline stylesheet if a browser shows it instead
// of downloading it, while scripts, forms and plugins stay disabled (Technical Design §6.2).
const exportCSP = "sandbox; default-src 'none'; style-src 'unsafe-inline'"

// exportRequest answers the document `rewynd export <id> -o <file>` writes, byte for byte, as a
// download named rewynd-<short id>.html (REQ-051).
func (s *server) exportRequest(w http.ResponseWriter, r *http.Request) {
	if _, perr := queryParams(r, nil); perr != nil {
		s.invalidParam(w, perr)
		return
	}
	id, _, ok := s.resolve(w, r)
	if !ok {
		return
	}
	req, ok := s.getRequest(w, id)
	if !ok {
		return
	}
	short, err := s.o.Store.ShortIDs([]string{id})
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	doc := export.HTML(req)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="rewynd-`+short[id]+`.html"`) // hex: nothing to escape
	h.Set("Content-Security-Policy", exportCSP)
	h.Set("Content-Length", strconv.Itoa(len(doc)))
	_, _ = io.WriteString(w, doc)
}

// clearResponse is POST /api/v1/clear.
type clearResponse struct {
	APIVersion int    `json:"api_version"`
	Cleared    bool   `json:"cleared"`
	ClearEpoch int64  `json:"clear_epoch"`
	Cursor     string `json:"cursor"`
}

// clearBuffer empties the whole buffer, every service's recordings, through the store.Clear the
// CLI, TUI and MCP use (REQ-050). It is reached only through mutationGuard, which has checked
// the origin, the token, the JSON media type and the 4 KiB bound (threat T3); its body must be
// {}. As `rewynd clear --json` does, it reads the cursor before clearing, so a request recorded
// after the clear is never behind it (agent-loop REQ-102), and it reports the clear_epoch the
// head shows after the clear. A retry clears an empty buffer and answers the same way.
func (s *server) clearBuffer(w http.ResponseWriter, r *http.Request) {
	if _, perr := queryParams(r, nil); perr != nil {
		s.invalidParam(w, perr)
		return
	}
	var body map[string]json.RawMessage
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&body); err != nil || body == nil || len(body) > 0 || dec.Decode(new(any)) != io.EOF {
		s.invalidParam(w, &paramError{"body", "the body must be the empty JSON object {}"})
		return
	}
	before, err := s.o.Store.Head()
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	if err := s.o.Store.Clear(); err != nil {
		s.storeUnavailable(w, err)
		return
	}
	after, err := s.o.Store.Head()
	if err != nil {
		s.storeUnavailable(w, err)
		return
	}
	writeJSON(w, clearResponse{APIVersion: apiVersion, Cleared: true, ClearEpoch: after.ClearEpoch, Cursor: before.Cursor})
}
