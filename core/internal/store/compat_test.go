package store_test

// The v0.2.1 compatibility proof (dashboard REQ-060 criterion 4, agent-loop NFR-110). It runs
// only when REWYND_COMPAT_BIN names a rewynd binary built from tag v0.2.1, as the store-compat
// job in .github/workflows/ci.yml does.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/SrinjoyDev/rewynd/core/internal/ingest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

const compatBinEnv = "REWYND_COMPAT_BIN"

func compatBin(t *testing.T) string {
	t.Helper()
	bin := os.Getenv(compatBinEnv)
	if bin == "" {
		t.Skipf("%s is not set: build tag v0.2.1 and point it at that rewynd binary", compatBinEnv)
	}
	return bin
}

// compatEnv is the environment for the v0.2.1 binary: no inherited REWYND_ or OTEL_ setting,
// a private data directory, and the database under test.
func compatEnv(home, db string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "REWYND_") && !strings.HasPrefix(kv, "OTEL_") {
			env = append(env, kv)
		}
	}
	return append(env, "REWYND_HOME="+home, "REWYND_DB="+db)
}

// oldCLI runs the v0.2.1 binary and fails the test unless it exits 0.
func oldCLI(t *testing.T, bin, home, db string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = compatEnv(home, db)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("v0.2.1 rewynd %s: %v\nstderr: %s", strings.Join(args, " "), err, stderr.String())
	}
	t.Logf("v0.2.1 rewynd %s: exit 0, %d bytes on stdout", strings.Join(args, " "), stdout.Len())
	return stdout.Bytes()
}

// compatExports are the requests both tests record: a failing request with exceptions and
// logs, a distributed gateway-to-billing trace, a job, and plain requests.
func compatExports() []*coltracepb.ExportTraceServiceRequest {
	exports := []*coltracepb.ExportTraceServiceRequest{sessionSpans("compat-failing01")}
	trace := []byte("compat-distrib01")
	exports = append(exports,
		exportFor("billing",
			&tracepb.Span{TraceId: trace, SpanId: []byte("cbsrv001"), ParentSpanId: []byte("cgcli001"), Name: "POST /charge",
				Kind: tracepb.Span_SPAN_KIND_SERVER, StartTimeUnixNano: 3000, EndTimeUnixNano: 7000,
				Attributes: kv(s("http.request.method", "POST"), s("url.path", "/charge"), i("http.response.status_code", 200))},
			&tracepb.Span{TraceId: trace, SpanId: []byte("cbdb0001"), ParentSpanId: []byte("cbsrv001"), Name: "INSERT",
				Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: 4000, EndTimeUnixNano: 5000,
				Attributes: kv(s("db.system", "postgresql"), s("db.statement", "INSERT INTO charges (amount) VALUES ($1)"))}),
		exportFor("gateway",
			&tracepb.Span{TraceId: trace, SpanId: []byte("cgsrv001"), Name: "GET /checkout",
				Kind: tracepb.Span_SPAN_KIND_SERVER, StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
				Attributes: kv(s("http.request.method", "GET"), s("url.path", "/checkout"), i("http.response.status_code", 200))},
			&tracepb.Span{TraceId: trace, SpanId: []byte("cgcli001"), ParentSpanId: []byte("cgsrv001"), Name: "POST billing",
				Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: 2000, EndTimeUnixNano: 8000,
				Attributes: kv(s("http.request.method", "POST"), s("url.full", "http://billing/charge"), i("http.response.status_code", 200))}),
		exportFor("worker", &tracepb.Span{TraceId: []byte("compat-jobflow01"), SpanId: []byte("cjob0001"), Name: "orders process",
			Kind: tracepb.Span_SPAN_KIND_CONSUMER, StartTimeUnixNano: 500, EndTimeUnixNano: 900,
			Attributes: kv(s("messaging.destination.name", "orders"), s("messaging.operation", "process"))}),
	)
	for n := 0; n < 5; n++ {
		exports = append(exports, exportFor("api", &tracepb.Span{
			TraceId: []byte(fmt.Sprintf("compat-plain-%03d", n)), SpanId: []byte(fmt.Sprintf("cpl%05d", n)), Name: "GET /items",
			Kind: tracepb.Span_SPAN_KIND_SERVER, StartTimeUnixNano: uint64(10_000 + n), EndTimeUnixNano: uint64(20_000 + n),
			Attributes: kv(s("http.request.method", "GET"), s("url.path", fmt.Sprintf("/items/%d", n)), i("http.response.status_code", 200)),
		}))
	}
	return exports
}

const compatRequests = 8 // compatExports' traces

func compatIDs() []string {
	var out []string
	for _, tr := range []string{"compat-failing01", "compat-distrib01", "compat-jobflow01"} {
		out = append(out, hex.EncodeToString([]byte(tr)))
	}
	for n := 0; n < 5; n++ {
		out = append(out, hex.EncodeToString([]byte(fmt.Sprintf("compat-plain-%03d", n))))
	}
	slices.Sort(out)
	return out
}

func lsIDs(t *testing.T, out []byte) []string {
	t.Helper()
	var reqs []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &reqs); err != nil {
		t.Fatalf("ls --json is not a request list: %v\n%s", err, out)
	}
	var got []string
	for _, r := range reqs {
		got = append(got, r.ID)
	}
	slices.Sort(got)
	return got
}

// TestCompatV021ReadsANewDatabase is AC-9: the v0.2.1 CLI runs ls --json, show --json,
// stats --json and clear on a database the new core wrote, and the new core then carries on.
func TestCompatV021ReadsANewDatabase(t *testing.T) {
	bin := compatBin(t)
	home := t.TempDir()
	db := filepath.Join(home, "new.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range compatExports() {
		if err := st.WriteBatch(ingest.DecodeTraces(e)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.WriteBatch(ingest.DecodeLogs(sessionLogs("compat-failing01"))); err != nil {
		t.Fatal(err)
	}
	before, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("new core wrote %d requests at %s (ingest_seq %d, schema v1)", before.Count, before.Cursor, before.IngestSeq)

	if got := lsIDs(t, oldCLI(t, bin, home, db, "ls", "--json")); !slices.Equal(got, compatIDs()) {
		t.Fatalf("v0.2.1 ls --json listed %v, want %v", got, compatIDs())
	}
	for _, id := range compatIDs() {
		var shown struct {
			ID     string `json:"id"`
			Counts struct {
				Queries, Outbound, Logs, Exceptions int
			} `json:"counts"`
		}
		if err := json.Unmarshal(oldCLI(t, bin, home, db, "show", id, "--json"), &shown); err != nil {
			t.Fatal(err)
		}
		want, err := st.GetRequest(id)
		if err != nil {
			t.Fatal(err)
		}
		if shown.ID != id || shown.Counts.Queries != want.Counts.Queries || shown.Counts.Outbound != want.Counts.Outbound ||
			shown.Counts.Logs != want.Counts.Logs || shown.Counts.Exceptions != want.Counts.Exceptions {
			t.Fatalf("v0.2.1 show %s --json = %+v, the new core reads %+v", id, shown, want.Counts)
		}
	}
	var stats struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(oldCLI(t, bin, home, db, "stats", "--json"), &stats); err != nil || stats.Total != compatRequests {
		t.Fatalf("v0.2.1 stats --json total = %d (%v), want %d", stats.Total, err, compatRequests)
	}
	oldCLI(t, bin, home, db, "clear")

	// The new core reads the result: v0.2.1's clear emptied the four tables it knows, kept
	// meta (so ingest_seq and the cursor's database stay), and left request_services rows that
	// match no request, which Services ignores and the next prune deletes.
	after, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	if after.Count != 0 || after.DBID != before.DBID || after.IngestSeq != before.IngestSeq || after.ClearEpoch != 0 {
		t.Fatalf("head after the v0.2.1 clear = %+v, want count 0 with db_id %s and ingest_seq %d kept", after, before.DBID, before.IngestSeq)
	}
	if svcs, err := st.Services(); err != nil || len(svcs) != 0 {
		t.Fatalf("services after the v0.2.1 clear = %+v (%v), want none", svcs, err)
	}
	if err := st.Prune(1000); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(ingest.DecodeTraces(compatExports()[0])); err != nil {
		t.Fatal(err)
	}
	if h, _ := st.Head(); h.IngestSeq != before.IngestSeq+1 || h.Count != 1 {
		t.Fatalf("head after a new write = %+v, want ingest_seq %d and one request", h, before.IngestSeq+1)
	}
	if svcs, _ := st.Services(); !slices.Equal(svcs, []store.ServiceCount{{Name: "api", Requests: 1}}) {
		t.Fatalf("services after prune and a new write = %+v, want only api", svcs)
	}
	st.Close()
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// TestCompatNewCoreMigratesV021Database is AC-9: a database the v0.2.1 core recorded over
// OTLP is migrated in place by the new core, keeps every request, gets its service index from
// the backfill, and stays readable by the v0.2.1 CLI afterwards.
func TestCompatNewCoreMigratesV021Database(t *testing.T) {
	bin := compatBin(t)
	home := t.TempDir()
	db := filepath.Join(home, "v021.sqlite")
	addr, grpcAddr := freeAddr(t), freeAddr(t)

	core := exec.Command(bin, "serve", "--addr", addr, "--grpc-addr", grpcAddr)
	core.Env = compatEnv(home, db)
	var coreErr bytes.Buffer
	core.Stderr = &coreErr
	if err := core.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		if runtime.GOOS == "windows" {
			core.Process.Kill()
		} else {
			core.Process.Signal(os.Interrupt)
		}
		core.Wait()
	}
	defer stop()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the v0.2.1 core never listened on %s:\n%s", addr, coreErr.String())
		}
	}
	for _, e := range compatExports() {
		body, err := proto.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post("http://"+addr+"/v1/traces", "application/x-protobuf", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the v0.2.1 core answered %d to an export", resp.StatusCode)
		}
	}
	if got := lsIDs(t, oldCLI(t, bin, home, db, "ls", "--json")); !slices.Equal(got, compatIDs()) {
		t.Fatalf("the v0.2.1 core recorded %v, want %v", got, compatIDs())
	}
	stop()
	t.Logf("v0.2.1 core stopped; its stderr:\n%s", coreErr.String())

	raw := openRaw(t, db)
	var version, metaTables int
	raw.QueryRow("PRAGMA user_version").Scan(&version)
	raw.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name IN ('meta', 'request_services')").Scan(&metaTables)
	if version != 0 || metaTables != 0 {
		t.Fatalf("the v0.2.1 database has user_version %d and %d schema-v1 tables, want 0 and 0", version, metaTables)
	}

	st, err := store.Open(db)
	if err != nil {
		t.Fatalf("the new core could not open the v0.2.1 database: %v", err)
	}
	defer st.Close()
	raw.QueryRow("PRAGMA user_version").Scan(&version)
	if version != 2 {
		t.Fatalf("user_version after the new core opened it = %d, want 2", version)
	}
	reqs, err := st.ListRequests(store.ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(reqs); !slices.Equal(sorted(got), compatIDs()) {
		t.Fatalf("after migration the new core lists %v, want %v", got, compatIDs())
	}
	var stamped int
	raw.QueryRow("SELECT COUNT(*) FROM requests WHERE recorded_seq IS NOT NULL").Scan(&stamped)
	if stamped != 0 {
		t.Fatalf("%d v0.2.1 rows look newly recorded, want 0", stamped)
	}
	if err := st.Backfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []store.ServiceCount{{Name: "api", Requests: 6}, {Name: "billing", Requests: 1}, {Name: "gateway", Requests: 1}, {Name: "worker", Requests: 1}}
	if svcs, err := st.Services(); err != nil || !slices.Equal(svcs, want) {
		t.Fatalf("services after the backfill = %+v (%v), want %+v", svcs, err, want)
	}
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("migrated in place: user_version 2, %d requests kept, cursor %s, services %+v", h.Count, h.Cursor, want)

	// The v0.2.1 CLI still reads the migrated database, rows the new core adds included.
	if err := st.WriteBatch(ingest.DecodeTraces(exportFor("api", &tracepb.Span{
		TraceId: []byte("compat-after-mig"), SpanId: []byte("caft0001"), Name: "GET /after",
		Kind: tracepb.Span_SPAN_KIND_SERVER, StartTimeUnixNano: 30_000, EndTimeUnixNano: 31_000,
		Attributes: kv(s("http.request.method", "GET"), s("url.path", "/after"), i("http.response.status_code", 200)),
	}))); err != nil {
		t.Fatal(err)
	}
	if got := lsIDs(t, oldCLI(t, bin, home, db, "ls", "--json")); len(got) != compatRequests+1 {
		t.Fatalf("v0.2.1 ls --json on the migrated database listed %d requests, want %d", len(got), compatRequests+1)
	}
	oldCLI(t, bin, home, db, "show", hex.EncodeToString([]byte("compat-after-mig")), "--json")
	oldCLI(t, bin, home, db, "stats", "--json")
}

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func ids(reqs []model.Request) []string {
	var out []string
	for _, r := range reqs {
		out = append(out, r.ID)
	}
	return out
}

func sorted(s []string) []string { return slices.Sorted(slices.Values(s)) }
