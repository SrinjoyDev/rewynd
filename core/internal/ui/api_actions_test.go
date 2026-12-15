package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/export"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// ownPost is the dashboard page's own state-changing request: its origin, the token it read
// from meta, and JSON.
func ownPost(t *testing.T, h http.Handler) http.Header {
	t.Helper()
	var meta struct{ Token string }
	if err := json.Unmarshal(send(h, "GET", "/api/v1/meta", nil, "").Body.Bytes(), &meta); err != nil || meta.Token == "" {
		t.Fatalf("meta: %v", err)
	}
	return http.Header{"Origin": {"http://127.0.0.1:4319"}, "Sec-Fetch-Site": {"same-origin"},
		"Content-Type": {"application/json"}, "X-Rewynd-Token": {meta.Token}}
}

// TestClearEmptiesTheBuffer is AC-6 (REQ-050, REQ-012 criterion 3): the dashboard's own POST
// /api/v1/clear empties the buffer through store.Clear, answering the cursor read before the
// clear and the clear_epoch after it; rewynd ls then lists nothing, and saved baselines are
// untouched. A retry answers the same way.
func TestClearEmptiesTheBuffer(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	baseline := filepath.Join(f.opts.DataDir, "snapshots", "before.json")
	if err := os.MkdirAll(filepath.Dir(baseline), 0o700); err != nil {
		t.Fatal(err)
	}
	saved := []byte(`{"total":4,"latency":{"p50_ms":12}}` + "\n")
	if err := os.WriteFile(baseline, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := f.st.Head()

	rec := send(h, "POST", "/api/v1/clear", ownPost(t, h), "{}")
	golden(t, "clear.json", rec, f, before.DBID)
	got := decodeJSON[clearResponse](t, send(h, "POST", "/api/v1/clear", ownPost(t, h), "{}"), http.StatusOK)
	after, _ := f.st.Head()
	if got != (clearResponse{APIVersion: 1, Cleared: true, ClearEpoch: after.ClearEpoch, Cursor: before.Cursor}) || after.ClearEpoch != before.ClearEpoch+2 {
		t.Errorf("the retried clear answered %+v; want cleared, the head's clear_epoch %d and the cursor %s", got, after.ClearEpoch, before.Cursor)
	}
	if reqs, err := f.st.ListRequests(store.ListOptions{Limit: 1000}); err != nil || len(reqs) != 0 || after.Count != 0 {
		t.Errorf("after the clear the store lists %d requests (%v), head count %d", len(reqs), err, after.Count)
	}
	if ls := bytes.TrimSpace(rewynd(t, f.opts.DBPath, "ls", "--json")); string(ls) != "null" && string(ls) != "[]" {
		t.Errorf("rewynd ls --json after the clear: %s", ls)
	}
	if b, err := os.ReadFile(baseline); err != nil || !bytes.Equal(b, saved) {
		t.Errorf("the saved baseline changed or went: %q, %v", b, err)
	}
	if p := getPage(t, h, ""); len(p.Items) != 0 {
		t.Errorf("the list holds %d requests after the clear", len(p.Items))
	}
}

// TestClearOnlyThroughTheGuardedPost is AC-6 and threat T3: GET is 405, and a request without
// the token, of another media type, too large or with a body other than {} clears nothing.
func TestClearOnlyThroughTheGuardedPost(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	own := ownPost(t, h)
	without := func(k string) http.Header { out := own.Clone(); out.Del(k); return out }
	for _, c := range []struct {
		name   string
		method string
		header http.Header
		body   string
		status int
		slug   string
	}{
		{"GET", "GET", nil, "", http.StatusMethodNotAllowed, ""},
		{"GET with the token", "GET", own, "", http.StatusMethodNotAllowed, ""},
		{"DELETE", "DELETE", own, "", http.StatusMethodNotAllowed, ""},
		{"no token", "POST", without("X-Rewynd-Token"), "{}", http.StatusForbidden, "forbidden"},
		{"no origin", "POST", without("Origin"), "{}", http.StatusForbidden, "forbidden"},
		{"a cross-origin form post", "POST", http.Header{"Origin": {"https://attacker.example"}, "Sec-Fetch-Site": {"cross-site"},
			"Content-Type": {"application/x-www-form-urlencoded"}}, "a=1", http.StatusForbidden, "forbidden"},
		{"text/plain", "POST", with(own, "Content-Type", "text/plain"), "{}", http.StatusUnsupportedMediaType, "unsupported-media-type"},
		{"over 4 KiB", "POST", own, `{"pad":"` + strings.Repeat("x", 4100) + `"}`, http.StatusRequestEntityTooLarge, "too-large"},
		{"an empty body", "POST", own, "", http.StatusBadRequest, "invalid-parameter"},
		{"null", "POST", own, "null", http.StatusBadRequest, "invalid-parameter"},
		{"an array", "POST", own, "[]", http.StatusBadRequest, "invalid-parameter"},
		{"a field", "POST", own, `{"service":"api"}`, http.StatusBadRequest, "invalid-parameter"},
		{"two objects", "POST", own, "{}{}", http.StatusBadRequest, "invalid-parameter"},
		{"not JSON", "POST", own, "{", http.StatusBadRequest, "invalid-parameter"},
		{"a query parameter", "POST", own, "{}", http.StatusBadRequest, "invalid-parameter"},
	} {
		target := "/api/v1/clear"
		if c.name == "a query parameter" {
			target += "?service=api"
		}
		rec := send(h, c.method, target, c.header, c.body)
		if c.slug == "" {
			if rec.Code != c.status || rec.Header().Get("Allow") != "POST" {
				t.Errorf("%s: %d, Allow %q; want %d", c.name, rec.Code, rec.Header().Get("Allow"), c.status)
			}
		} else {
			decodeProblem(t, rec, c.status, c.slug)
		}
		if h, _ := f.st.Head(); h.Count != 4 || h.ClearEpoch != 0 {
			t.Fatalf("%s cleared the buffer: count %d, clear_epoch %d", c.name, h.Count, h.ClearEpoch)
		}
	}
}

// TestExportIsADownloadInASandbox is AC-5: the export is export.HTML's document, an attachment
// named rewynd-<short id>.html under the sandbox CSP, with the other security headers kept;
// unknown, ambiguous and malformed ids are refused as the detail refuses them.
func TestExportIsADownloadInASandbox(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	rec := send(h, "GET", "/api/v1/requests/bbbb0000/export", nil, "")
	req, _ := f.st.GetRequest(idOrders)
	if rec.Code != http.StatusOK || rec.Body.String() != export.HTML(req) {
		t.Fatalf("export: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	for k, v := range map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Content-Disposition":     `attachment; filename="rewynd-bbbb0000.html"`,
		"Content-Security-Policy": "sandbox; default-src 'none'; style-src 'unsafe-inline'",
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
	} {
		if got := rec.Header().Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	decodeProblem(t, send(h, "GET", "/api/v1/requests/0123abcd/export", nil, ""), http.StatusNotFound, "not-found")
	decodeProblem(t, send(h, "GET", "/api/v1/requests/xyz/export", nil, ""), http.StatusBadRequest, "invalid-parameter")
	if rec := send(h, "POST", "/api/v1/requests/"+idOrders+"/export", ownPost(t, h), "{}"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST export: %d", rec.Code)
	}
}
