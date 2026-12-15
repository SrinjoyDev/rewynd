package ui

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

var update = flag.Bool("update", false, "rewrite the golden responses under testdata")

// testUIAddr is the address the test dashboards say they are bound to.
const testUIAddr = "127.0.0.1:4319"

type fixture struct {
	st     *store.Store
	opts   Options
	stderr *syncBuffer
}

// newFixture is a dashboard over a fresh store, with test assets and its stderr captured.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("REWYND_MAX_REQUESTS", "")
	dbPath := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	stderr := &syncBuffer{}
	return &fixture{st: st, stderr: stderr, opts: Options{
		Store:        st,
		Version:      "0.3.0-test",
		BuildID:      "0.3.0-test+0123456789ab",
		DataDir:      filepath.Dir(dbPath),
		DBPath:       dbPath,
		Capacity:     1000,
		OTLPHTTPAddr: "127.0.0.1:4318",
		OTLPGRPCAddr: "127.0.0.1:4317",
		UIAddr:       testUIAddr,
		Assets:       testAssets(),
		Stderr:       stderr,
	}}
}

func testAssets() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html><title>rewynd test shell</title>\n")},
		"manifest.json":        {Data: []byte(`{"test":true}` + "\n")},
		"assets/x":             {Data: []byte("asset x")},
		"assets/app-1234.js":   {Data: []byte("export {};\n")},
		"assets/dir/inner.css": {Data: []byte("body{}\n")},
	}
}

// withRoutes is the dashboard's full handler with extra routes, such as a test mutation route,
// behind the same middleware.
func withRoutes(o Options, add func(s *server, mux *http.ServeMux)) http.Handler {
	s := newServer(o)
	mux := s.routes()
	add(s, mux)
	return s.handler(mux)
}

// send serves one request. Its Host is the dashboard's own address unless header names one.
func send(h http.Handler, method, target string, header http.Header, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = testUIAddr
	for k, v := range header {
		if k == "Host" {
			req.Host = v[0]
			continue
		}
		req.Header[k] = v
	}
	if body == "" {
		req.ContentLength = 0
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ok is a handler that answers 200 with the request body it received.
var ok = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append([]byte("ok:"), b...))
})

// decodeProblem reads a Problem Details response, failing unless it is one with the given status.
func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, slug string) map[string]any {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", ct)
	}
	var p map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("not JSON: %v: %s", err, rec.Body)
	}
	if p["type"] != "urn:rewynd:problem:"+slug || p["status"] != float64(status) || p["api_version"] != float64(1) {
		t.Fatalf("problem = %v, want type urn:rewynd:problem:%s, status %d, api_version 1", p, slug, status)
	}
	if d, _ := p["detail"].(string); d == "" || strings.ContainsAny(d, "\r\n") {
		t.Fatalf("detail %q must be one non-empty line", p["detail"])
	}
	return p
}

// syncBuffer is a bytes.Buffer safe for the rate limiter's timer goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func (b *syncBuffer) lines() []string {
	return strings.FieldsFunc(b.String(), func(r rune) bool { return r == '\n' })
}
