package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// REQ-032, AC-3 and AC-5: what the dashboard API serves for a request is what the rewynd CLI
// prints for it. The CLI here is the real command, built from cmd/rewynd and run in its own
// process over the same database, not a copy of its code: ui cannot import cli (cli -> daemon ->
// ui), and the API repeats only printJSON's encoder, which these tests hold to the CLI's bytes.

func TestMain(m *testing.M) {
	code := m.Run()
	if built.dir != "" {
		os.RemoveAll(built.dir)
	}
	os.Exit(code)
}

// built is the rewynd binary, built once for every test that runs it.
var built struct {
	once sync.Once
	dir  string
	path string
	err  error
}

// rewyndBinary builds cmd/rewynd with the toolchain running the tests (go test exports its
// GOROOT), into a directory TestMain removes.
func rewyndBinary(t *testing.T) string {
	t.Helper()
	built.once.Do(func() {
		goTool := filepath.Join(os.Getenv("GOROOT"), "bin", "go")
		if _, err := os.Stat(goTool); os.Getenv("GOROOT") == "" || err != nil {
			if goTool, built.err = exec.LookPath("go"); built.err != nil {
				return
			}
		}
		if built.dir, built.err = os.MkdirTemp("", "rewynd-ui-test-"); built.err != nil {
			return
		}
		exe := filepath.Join(built.dir, "rewynd")
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		out, err := exec.Command(goTool, "build", "-o", exe, "github.com/SrinjoyDev/rewynd/core/cmd/rewynd").CombinedOutput()
		if err != nil {
			built.err = fmt.Errorf("go build ./cmd/rewynd: %v\n%s", err, out)
			return
		}
		built.path = exe
	})
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.path
}

// rewynd runs the built binary over db, with REWYND_HOME in a directory of the test's own and
// none of the developer's REWYND_ or OTEL_ settings, and returns its stdout.
func rewynd(t *testing.T, db string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, rewyndBinary(t), args...)
	cmd.Env = []string{"REWYND_HOME=" + filepath.Dir(db), "REWYND_DB=" + db}
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(strings.ToUpper(k), "REWYND_") && !strings.HasPrefix(strings.ToUpper(k), "OTEL_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("rewynd %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return out.Bytes()
}

// The edge cases the six contract-golden requests (contracttest.Seed: an error with an
// exception, an N+1, a failed outbound call, a job, a two-service trace with every model field,
// a clean 404) leave out: values redaction rewrote at ingest, query parameters, and two ids
// whose first 8 characters are the same.
var (
	idRedacted = "e0ffee03000000000000000000000001"
	idTwinA    = "e0ffee041000000000000000000000aa"
	idTwinB    = "e0ffee042000000000000000000000bb"
)

// Test credentials, put together at run time so that no line of this file looks like one to a
// secret scanner. None is valid for anything.
var (
	testPassword = "equality-test-password-v1"
	testBearer   = "equality-test-bearer-v1"
	testJWT      = "eyJhbGciOiJIUzI1NiJ9" + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"equality-test"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte("equality-test-signature"))
	testAWSKey = "AKIA" + "EQUALITYTEST0001"
)

func recordEdgeCases(t *testing.T, st *store.Store) {
	t.Helper()
	rec := contracttest.Record(t, st)
	t0 := contracttest.Base + 60_000_000_000
	trace := mustHex(idRedacted)
	root := otlpSpan(trace, "e0ffee0300000001", "", "POST /api/login", tracepb.Span_SPAN_KIND_SERVER, t0, t0+42_000_000,
		otlpStr("http.method", "POST"), otlpStr("http.target", "/api/login"), otlpStr("http.route", "/api/login"),
		otlpInt("http.status_code", 401),
		otlpStr("rewynd.request.headers", `{"authorization":"Bearer `+testBearer+`","content-type":"application/json"}`),
		otlpStr("rewynd.request.body", `{"email":"ada@example.com","password":"`+testPassword+`"}`))
	root.Events = []*tracepb.Span_Event{{Name: "exception", TimeUnixNano: uint64(t0 + 30_000_000), Attributes: []*commonpb.KeyValue{
		otlpStr("exception.type", "AuthError"), otlpStr("exception.message", "key "+testAWSKey+" refused"),
		otlpStr("exception.stacktrace", "AuthError: key refused\n    at login (auth.js:12:7)")}}}
	query := otlpSpan(trace, "e0ffee0300000002", "e0ffee0300000001", "SELECT users", tracepb.Span_SPAN_KIND_CLIENT, t0+2_000_000, t0+9_000_000,
		otlpStr("db.system", "postgresql"), otlpStr("db.query.text", "SELECT id FROM users WHERE email = $1 AND password_hash = $2"),
		otlpStr("db.query.parameter.0", "ada@example.com"), otlpStr("db.query.parameter.1", testPassword))
	rec.Traces("auth", root, query)
	rec.Logs("auth", "@rewynd/shim/console", &logspb.LogRecord{TimeUnixNano: uint64(t0 + 10_000_000), TraceId: trace,
		SpanId: mustHex("e0ffee0300000001"), SeverityText: "INFO",
		Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "login refused token=" + testJWT}}})

	for i, id := range []string{idTwinA, idTwinB} {
		start := t0 + int64(i+1)*1_000_000_000
		rec.Traces("auth", otlpSpan(mustHex(id), fmt.Sprintf("e0ffee04%08x", i+1), "", "GET /health", tracepb.Span_SPAN_KIND_SERVER,
			start, start+1_000_000, otlpStr("http.method", "GET"), otlpStr("http.target", "/health"), otlpInt("http.status_code", 200)))
	}
}

func TestAPIEqualsCLI(t *testing.T) {
	st, db := contracttest.Seed(t)
	recordEdgeCases(t, st)
	h := New(Options{Store: st, UIAddr: testUIAddr, Capacity: 1000, BuildID: "0.3.0-test+0123456789ab"})

	// Every request in the buffer, through the API's own list.
	page := decodeJSON[requestPage](t, send(h, "GET", "/api/v1/requests?limit=500", nil, ""), http.StatusOK)
	if len(page.Items) != len(contracttest.Seeded)+3 || page.NextBefore != nil {
		t.Fatalf("the list holds %d requests (next_before %v), want every one of the %d recorded", len(page.Items), page.NextBefore, len(contracttest.Seeded)+3)
	}
	covered := map[string]bool{}
	for _, it := range page.Items {
		id := it.Request.ID
		detailRec := send(h, "GET", "/api/v1/requests/"+id, nil, "")
		detail := decodeJSON[map[string]json.RawMessage](t, detailRec, http.StatusOK)
		show := rewynd(t, db, "show", id, "--json")

		// The request equals `rewynd show <id> --json`, value for value.
		if !sameJSON(t, detail["request"], show) {
			t.Errorf("%s: the API's request differs from rewynd show --json:\n%s\nwant\n%s", id, detail["request"], show)
		}
		// Its problems equal the problems of `rewynd diagnose <id> --json`, null included.
		var diagnose map[string]json.RawMessage
		if err := json.Unmarshal(rewynd(t, db, "diagnose", id, "--json"), &diagnose); err != nil {
			t.Fatal(err)
		}
		if !sameJSON(t, detail["problems"], diagnose["problems"]) {
			t.Errorf("%s: problems %s, want rewynd diagnose --json's %s", id, detail["problems"], diagnose["problems"])
		}
		// ?format=cli is exactly the bytes rewynd show <id> --json prints.
		cli := send(h, "GET", "/api/v1/requests/"+id+"?format=cli", nil, "")
		if cli.Code != http.StatusOK || cli.Header().Get("Content-Type") != "application/json" || !bytes.Equal(cli.Body.Bytes(), show) {
			t.Errorf("%s: ?format=cli answered %d %q with %d bytes that differ from rewynd show --json's %d", id, cli.Code,
				cli.Header().Get("Content-Type"), cli.Body.Len(), len(show))
		}
		if cli.Header().Get("ETag") != detailRec.Header().Get("ETag") {
			t.Errorf("%s: ?format=cli ETag %q, detail ETag %q", id, cli.Header().Get("ETag"), detailRec.Header().Get("ETag"))
		}

		// The short id the API gives resolves, in the API and in the CLI, to the same request.
		var short string
		_ = json.Unmarshal(detail["short_id"], &short)
		if short != it.ShortID || !strings.HasPrefix(id, short) || len(short) < 8 {
			t.Errorf("%s: short_id %q (list %q)", id, short, it.ShortID)
		}
		if got := send(h, "GET", "/api/v1/requests/"+short+"?format=cli", nil, ""); !bytes.Equal(got.Body.Bytes(), show) {
			t.Errorf("%s: the short id %s serves other bytes (%d)", id, short, got.Code)
		}
		if !bytes.Equal(rewynd(t, db, "show", short, "--json"), show) {
			t.Errorf("%s: rewynd show %s --json is not the same request", id, short)
		}

		// AC-5: the export is byte for byte the file `rewynd export <id> -o` writes.
		file := filepath.Join(t.TempDir(), "export.html")
		rewynd(t, db, "export", id, "-o", file)
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		exp := send(h, "GET", "/api/v1/requests/"+id+"/export", nil, "")
		if exp.Code != http.StatusOK || !bytes.Equal(exp.Body.Bytes(), want) {
			t.Errorf("%s: the export answered %d with %d bytes that differ from rewynd export -o's %d", id, exp.Code, exp.Body.Len(), len(want))
		}
		if cd := exp.Header().Get("Content-Disposition"); cd != `attachment; filename="rewynd-`+short+`.html"` {
			t.Errorf("%s: Content-Disposition %q", id, cd)
		}
		covered[id] = true
	}

	// The edge cases are among them, and look as the CLI shows them.
	for _, id := range append([]string{idRedacted, idTwinA, idTwinB}, seededIDs()...) {
		if !covered[id] {
			t.Errorf("%s was not compared", id)
		}
	}
	redacted := rewynd(t, db, "show", idRedacted, "--json")
	for _, marker := range []string{`"authorization": "[redacted]"`, `"value": "[redacted]"`, `"value": "ada@example.com"`,
		"[redacted:jwt]", "[redacted:aws_key]"} {
		if !bytes.Contains(redacted, []byte(marker)) {
			t.Errorf("rewynd show %s --json lacks %q, so the redacted fixture proves less than it claims", idRedacted, marker)
		}
	}
	for _, secret := range []string{testPassword, testBearer, testJWT, testAWSKey} {
		if bytes.Contains(redacted, []byte(secret)) {
			t.Errorf("a test credential reached the store")
		}
	}
	for _, id := range []string{idTwinA, idTwinB} {
		if got := shortIDOf(page, id); got != id[:9] {
			t.Errorf("%s: short id %q, want the 9 characters no other id shares", id, got)
		}
	}
}

// TestAPIListEqualsCLI: the list's rows are `rewynd ls --json`'s rows, value for value, with no
// filter and with each filter the two share (REQ-013 criteria 1 to 3 and 5).
func TestAPIListEqualsCLI(t *testing.T) {
	st, db := contracttest.Seed(t)
	recordEdgeCases(t, st)
	h := New(Options{Store: st, UIAddr: testUIAddr, Capacity: 1000})
	for _, c := range []struct{ query, args string }{
		{"", ""},
		{"status=2xx", "--status 2xx"},
		{"status=4xx", "--status 4xx"},
		{"status=5xx", "--status 5xx"},
		{"error=1", "--has-error"},
		{"slow=500", "--slow --slow-ms 500"},
		{"slow=1", "--slow --slow-ms 1"},
		{"service=orders", "--service orders"},
		{"service=inventory&service=worker", "--service inventory,worker"},
	} {
		page := decodeJSON[requestPage](t, send(h, "GET", "/api/v1/requests?limit=500&"+c.query, nil, ""), http.StatusOK)
		rows := make([]json.RawMessage, len(page.Items))
		for i, it := range page.Items {
			rows[i], _ = json.Marshal(it.Request)
		}
		got, _ := json.Marshal(rows)
		ls := rewynd(t, db, append([]string{"ls", "--json", "--last", "500"}, strings.Fields(c.args)...)...)
		if !sameJSON(t, got, ls) || len(page.Items) == 0 {
			t.Errorf("?%s: the API lists %s\nrewynd ls %s --json lists %s", c.query, got, c.args, ls)
		}
	}
}

func seededIDs() []string {
	var ids []string
	for _, s := range contracttest.Seeded {
		ids = append(ids, s.ID)
	}
	return ids
}

func shortIDOf(p requestPage, id string) string {
	for _, it := range p.Items {
		if it.Request.ID == id {
			return it.ShortID
		}
	}
	return ""
}

// sameJSON reports whether two JSON documents hold the same value, numbers compared exactly
// (timestamps are nanoseconds, past float64's exact range).
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	return reflect.DeepEqual(decodeNumbers(t, a), decodeNumbers(t, b))
}

func decodeNumbers(t *testing.T, b []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("not JSON: %v: %.200s", err, b)
	}
	return v
}

// decodeJSON decodes a response that must have the given status and be application/json.
func decodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var v T
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d (%q), want %d application/json: %.300s", rec.Code, rec.Header().Get("Content-Type"), status, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %v: %.300s", err, rec.Body)
	}
	return v
}

func otlpSpan(trace []byte, spanID, parentID, name string, kind tracepb.Span_SpanKind, start, end int64, attrs ...*commonpb.KeyValue) *tracepb.Span {
	sp := &tracepb.Span{TraceId: trace, SpanId: mustHex(spanID), Name: name, Kind: kind,
		StartTimeUnixNano: uint64(start), EndTimeUnixNano: uint64(end), Attributes: attrs}
	if parentID != "" {
		sp.ParentSpanId = mustHex(parentID)
	}
	return sp
}

func otlpStr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func otlpInt(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}
