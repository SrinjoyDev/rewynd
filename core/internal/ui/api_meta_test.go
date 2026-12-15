package ui

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestMetaDescribesTheCore is AC-8: meta names the product and reports the core's version, build,
// the store's schema version, database, capacity, its own URL, the OTLP addresses and the token.
func TestMetaDescribesTheCore(t *testing.T) {
	f := newFixture(t)
	var m map[string]any
	rec := send(New(f.opts), "GET", "/api/v1/meta", nil, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, Content-Type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	schema, err := f.st.SchemaVersion()
	if err != nil || schema != 2 {
		t.Fatalf("the store reports schema %d (%v), want 2", schema, err)
	}
	want := map[string]any{
		"api_version":    float64(1),
		"product":        "rewynd",
		"version":        "0.3.0-test",
		"build_id":       "0.3.0-test+0123456789ab",
		"schema_version": float64(schema),
		"db_path":        f.opts.DBPath,
		"capacity":       float64(1000),
		"ui_url":         "http://127.0.0.1:4319/",
		"otlp":           map[string]any{"http": "127.0.0.1:4318", "grpc": "127.0.0.1:4317"},
	}
	for k, v := range want {
		if got, _ := json.Marshal(m[k]); string(got) != mustJSON(t, v) {
			t.Errorf("%s = %s, want %s", k, got, mustJSON(t, v))
		}
	}
	if tok, _ := m["token"].(string); !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(tok) {
		t.Errorf("token = %q, want 64 hex characters", m["token"])
	}
	if len(m) != len(want)+1 {
		t.Errorf("meta has %d fields, want %d: %s", len(m), len(want)+1, rec.Body)
	}

	// With gRPC disabled, otlp.grpc is null, not missing and not "".
	f.opts.OTLPGRPCAddr = ""
	rec = send(New(f.opts), "GET", "/api/v1/meta", nil, "")
	if !strings.Contains(rec.Body.String(), `"otlp":{"http":"127.0.0.1:4318","grpc":null}`) {
		t.Errorf("with gRPC disabled, meta = %s", rec.Body)
	}
}

// TestHeadServesTheStoreHead is AC-8: head is store.Head, the same cursor the agent loop takes,
// in the Technical Design §6.3 shape, with null bounds while the buffer is empty.
func TestHeadServesTheStoreHead(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	empty := decodeHead(t, send(h, "GET", "/api/v1/head", nil, ""))
	if empty["oldest_started_at"] != nil || empty["newest_started_at"] != nil || empty["count"] != float64(0) {
		t.Errorf("empty head = %v, want null bounds and count 0", empty)
	}

	seed(t, f.st)
	got := decodeHead(t, send(h, "GET", "/api/v1/head", nil, ""))
	sh, err := f.st.Head()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"api_version": 1, "build_id": f.opts.BuildID, "db_id": sh.DBID, "ingest_seq": sh.IngestSeq,
		"clear_epoch": sh.ClearEpoch, "count": sh.Count, "capacity": 1000,
		"oldest_started_at": *sh.OldestStartedAt, "newest_started_at": *sh.NewestStartedAt, "cursor": sh.Cursor,
	}
	if mustJSON(t, got) != mustJSON(t, want) {
		t.Errorf("head = %s\nwant %s", mustJSON(t, got), mustJSON(t, want))
	}
	if sh.Count != 2 || sh.Cursor != store.FormatCursor(sh.DBID, sh.IngestSeq) {
		t.Errorf("store head %+v: want the two seeded requests and its cursor", sh)
	}
}

// TestMetaAndHeadGoldens pins the JSON the frontend's contract test decodes (Technical Design
// §6.3): testdata/*.json, regenerated with `go test ./internal/ui -update`. Values that differ
// per run (the token, the database's id and path) are replaced by placeholders.
func TestMetaAndHeadGoldens(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	broken := newFixture(t)
	broken.st.Close()
	sh, _ := f.st.Head()
	golden(t, "head-empty.json", send(h, "GET", "/api/v1/head", nil, ""), f, sh.DBID)
	seed(t, f.st)
	golden(t, "meta.json", send(h, "GET", "/api/v1/meta", nil, ""), f, sh.DBID)
	golden(t, "head.json", send(h, "GET", "/api/v1/head", nil, ""), f, sh.DBID)
	golden(t, "store-unavailable.json", send(New(broken.opts), "GET", "/api/v1/head", nil, ""), broken, "")
	golden(t, "forbidden.json", send(h, "GET", "/api/v1/head", http.Header{"Host": {"attacker.example:4319"}}, ""), f, "")
}

// TestStoreReadFailureIsStoreUnavailable is AC-8 (REQ-073): when the store cannot be read, meta
// and head answer 503 store-unavailable with the database's path and the error, never an empty
// buffer.
func TestStoreReadFailureIsStoreUnavailable(t *testing.T) {
	closed := newFixture(t)
	closed.st.Close()

	// A damaged database: another program dropped the table the head is read from.
	damaged := newFixture(t)
	raw, err := sql.Open("sqlite", damaged.opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("DROP TABLE meta"); err != nil {
		t.Fatal(err)
	}

	for name, f := range map[string]*fixture{"a closed store": closed, "a damaged database": damaged} {
		h := New(f.opts)
		for _, path := range []string{"/api/v1/head", "/api/v1/meta"} {
			if name == "a damaged database" && path == "/api/v1/meta" {
				continue // its schema version is still readable
			}
			p := decodeProblem(t, send(h, "GET", path, nil, ""), http.StatusServiceUnavailable, "store-unavailable")
			if p["db_path"] != f.opts.DBPath || p["title"] != "Store unavailable" {
				t.Errorf("%s, %s: problem %v, want db_path %q", name, path, p, f.opts.DBPath)
			}
			if d := p["detail"].(string); !strings.Contains(d, "closed") && !strings.Contains(d, "no such table") {
				t.Errorf("%s, %s: detail %q does not say what failed", name, path, d)
			}
		}
	}
}

// TestDashboardReadsNeverWaitForAWriter is AC-9 (NFR-011): while a WriteBatch holds the store's
// write mutex, blocked behind another process's write lock, meta and head still answer at once.
func TestDashboardReadsNeverWaitForAWriter(t *testing.T) {
	f := newFixture(t)
	seed(t, f.st)
	raw, err := sql.Open("sqlite", f.opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn, err := raw.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil { // the write lock
		t.Fatal(err)
	}
	writing := make(chan error, 1)
	go func() {
		writing <- f.st.WriteBatch(store.Batch{Requests: []model.Request{{ID: "ffff0000000000000000000000000003", TraceID: "ffff0000000000000000000000000003", StartedAt: 3e12}}})
	}()
	select {
	case err := <-writing:
		t.Fatalf("WriteBatch finished while another process held the write lock: %v", err)
	case <-time.After(200 * time.Millisecond): // it holds the write mutex, waiting out busy_timeout
	}

	h := New(f.opts)
	for _, path := range []string{"/api/v1/head", "/api/v1/meta"} {
		start := time.Now()
		rec := send(h, "GET", path, nil, "")
		if rec.Code != http.StatusOK || time.Since(start) > time.Second {
			t.Errorf("%s during a blocked write: status %d after %v; want 200 at once", path, rec.Code, time.Since(start))
		}
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := <-writing; err != nil {
		t.Fatalf("the write after the lock was released: %v", err)
	}
}

// BenchmarkHead measures the head's server time (the performance checklist: at most 2 ms), at
// the default buffer of 1,000 requests.
func BenchmarkHead(b *testing.B) {
	dbPath := filepath.Join(b.TempDir(), "rewynd.sqlite")
	st, err := store.Open(dbPath)
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	reqs := make([]model.Request, 1000)
	for i := range reqs {
		id := fmt.Sprintf("%032x", i+1)
		reqs[i] = model.Request{ID: id, TraceID: id, Method: "GET", Path: "/x", StatusCode: 200, StartedAt: int64(i+1) * 1e9}
	}
	if err := st.WriteBatch(store.Batch{Requests: reqs}); err != nil {
		b.Fatal(err)
	}
	h := New(Options{Store: st, UIAddr: testUIAddr, Capacity: 1000})
	if c, _ := st.Count(); c != 1000 {
		b.Fatalf("seeded %d requests, want 1000", c)
	}
	b.ResetTimer()
	for b.Loop() {
		if rec := send(h, "GET", "/api/v1/head", nil, ""); rec.Code != http.StatusOK {
			b.Fatal(rec.Code)
		}
	}
}

// seed records two requests one second apart.
func seed(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.WriteBatch(store.Batch{Requests: []model.Request{
		{ID: "aaaa0000000000000000000000000001", TraceID: "aaaa0000000000000000000000000001", Service: "api", Method: "GET", Path: "/a", StatusCode: 200, StartedAt: 1_761_600_000_000_000_000, EndedAt: 1_761_600_000_010_000_000},
		{ID: "bbbb0000000000000000000000000002", TraceID: "bbbb0000000000000000000000000002", Service: "api", Method: "POST", Path: "/b", StatusCode: 500, Error: true, StartedAt: 1_761_600_001_000_000_000, EndedAt: 1_761_600_001_020_000_000},
	}}); err != nil {
		t.Fatal(err)
	}
}

func decodeHead(t *testing.T, rec interface{ Result() *http.Response }) map[string]any {
	t.Helper()
	res := rec.Result()
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("head: status %d, Cache-Control %q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
	var m map[string]any
	if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var norm any
	_ = json.Unmarshal(b, &norm)
	b, _ = json.Marshal(norm)
	return string(b)
}

// golden compares a response's body, indented, with testdata/<name>, after checking that it is
// JSON of the expected media type. The values that change per run (the token, the database's id
// and path) are replaced by placeholder strings, so the files stay valid input for the frontend's
// TypeScript decoders.
func golden(t *testing.T, name string, rec interface{ Result() *http.Response }, f *fixture, dbID string) {
	t.Helper()
	res := rec.Result()
	if ct := res.Header.Get("Content-Type"); ct != "application/json" && ct != "application/problem+json" {
		t.Fatalf("%s: Content-Type %q", name, ct)
	}
	raw := new(bytes.Buffer)
	_, _ = raw.ReadFrom(res.Body)
	var body bytes.Buffer
	if err := json.Indent(&body, raw.Bytes(), "", "  "); err != nil {
		t.Fatalf("%s: %v: %s", name, err, raw)
	}
	got := regexp.MustCompile(`"token": "[0-9a-f]{64}"`).ReplaceAllString(body.String(), `"token": "<64 hex: the per-process token>"`)
	if dbID != "" {
		got = strings.ReplaceAll(got, dbID, "<db_id>")
	}
	got = strings.ReplaceAll(got, f.opts.DBPath, "/home/dev/.config/rewynd/rewynd.sqlite")
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/ui -update to write it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden:\n%s\nwant:\n%s", name, got, want)
	}
}
