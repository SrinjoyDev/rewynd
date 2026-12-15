package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	"github.com/SrinjoyDev/rewynd/core/internal/cli"
	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/otlp"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
	"github.com/SrinjoyDev/rewynd/core/internal/ui"
)

// REQ-041 criterion 5, NFR-008 and threat T12: OTLP carrying every redaction case is posted to a
// real receiver, over OTLP/HTTP and over OTLP/gRPC, and the SQLite file and its -wal are then
// read byte by byte. None of the original secrets may be in them; `rewynd show --json`,
// `rewynd export` and the dashboard API must show the markers in their place, with the text
// around them unchanged.

// redactionCLIVar makes the re-executed test binary act as the rewynd CLI. It is dispatched from
// an init, because this package's TestMain belongs to restart_test.go.
const redactionCLIVar = "REWYND_TEST_REDACTION_CLI"

func init() {
	if os.Getenv(redactionCLIVar) != "1" {
		return
	}
	if err := cli.Execute("0.0.0-redaction-test"); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Test credentials, each unique and made of characters no encoder on the way to disk escapes, so
// a leak shows up as these exact bytes. They are put together at run time, so that no line of this
// file looks like a credential to a secret scanner. None is valid for anything.
func fake(kind string) string { return "redaction-test-" + kind + "-v1" }

// fakeJWT is a JWT whose payload names where it was sent.
func fakeJWT(subject string) string {
	enc := base64.RawURLEncoding
	return "eyJhbGciOiJIUzI1NiJ9" + "." + enc.EncodeToString([]byte(`{"sub":"`+subject+`"}`)) + "." +
		enc.EncodeToString([]byte("signature-"+subject+"-redaction-test"))
}

var (
	secPassword    = fake("password")
	secAuthHeader  = fake("auth-header")
	secAPIKey      = fake("api-key")
	secCookie      = fake("cookie")
	secFwdBearer   = fake("fwd-bearer")
	secCard        = fake("card")
	secCVV         = fake("cvv")
	secSSN         = fake("ssn")
	secRespCookie  = fake("resp-cookie")
	secPositional  = fake("positional")
	secSetToken    = fake("set-token")
	secHash        = fake("hash")
	secQuestion    = fake("question")
	secValues      = fake("values")
	secPyNamed     = fake("py-named")
	secNamedParam  = fake("named-param")
	secSDKAuth     = fake("sdk-auth")
	secArrayBearer = fake("array-bearer")
	secDeep        = fake("deep")
	secLogAttr     = fake("log-attr")
	secLogAuth     = fake("log-auth")
	secStructBody  = fake("struct-body")

	jwtLog  = fakeJWT("log")
	jwtBody = fakeJWT("body")
	jwtSQL  = fakeJWT("sql")
	jwtURL  = fakeJWT("url")
	awsKey  = "AKIA" + "REDACTTEST000001"

	pemLine1  = "MIIE" + strings.Repeat("redactionScanTestKeyLineOne", 2)
	pemLine2  = "MIIE" + strings.Repeat("redactionScanTestKeyLineTwo", 2)
	pemHeader = "BEGIN RSA " + "PRIVATE KEY"
	pemBlock  = "-----" + pemHeader + "-----\n" + pemLine1 + "\n" + pemLine2 + "\n-----" + "END RSA PRIVATE KEY-----"
)

// secrets names every original that must never be stored. The PEM block is checked line by line,
// as a stored copy may have its line breaks escaped, and each JWT by its signature too. A leak is
// reported by name, so no test output ever holds a secret.
var secrets = func() map[string]string {
	m := map[string]string{
		"password": secPassword, "authorization header": secAuthHeader, "x-api-key": secAPIKey, "cookie": secCookie,
		"bearer header": secFwdBearer, "card number": secCard, "cvv": secCVV, "ssn": secSSN, "set-cookie": secRespCookie,
		"$2 parameter": secPositional, "SET token parameter": secSetToken, "password_hash parameter": secHash,
		"? parameter": secQuestion, "values string": secValues, "%(pw)s parameter": secPyNamed,
		"named parameter": secNamedParam, "SDK authorization": secSDKAuth, "array bearer": secArrayBearer,
		"nested attribute": secDeep, "log attribute": secLogAttr, "log authorization": secLogAuth,
		"structured log body": secStructBody, "AWS key id": awsKey, "PEM line 1": pemLine1, "PEM line 2": pemLine2,
		"PEM header": pemHeader,
	}
	for where, jwt := range map[string]string{"log": jwtLog, "body": jwtBody, "SQL": jwtSQL, "URL": jwtURL} {
		m["JWT in "+where] = jwt
		m["JWT signature in "+where] = jwt[strings.LastIndexByte(jwt, '.')+1:]
	}
	return m
}()

// kept is text recorded beside the secrets that redaction must leave alone. Finding it in the same
// bytes shows the scan reads what was stored, so finding no secret there means something.
var kept = []string{
	"alice@example.com", "bob@example.com", "dave@example.com", "x-request-id-canary-42", "Leave at the door",
	"login ok token=", "bad key ", "at loadKey (key.js:10:5)", "plain-canary-trace", "user=ada;note=jwt ",
	"FROM users WHERE email", "payment accepted",
}

var (
	traceShim  = []byte("redact-trace-A01")
	traceSDK   = []byte("redact-trace-B01")
	traceForm  = []byte("redact-trace-C01")
	spanShim   = []byte("spanA000")
	spanSDK    = []byte("spanB000")
	spanForm   = []byte("spanC000")
	idShim     = hex.EncodeToString(traceShim)
	idSDK      = hex.EncodeToString(traceSDK)
	idForm     = hex.EncodeToString(traceForm)
	scanBudget = 3000 // bytes: rows this small never spill onto SQLite overflow pages
)

func strVal(v string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}
}

func arr(k string, vs ...string) *commonpb.KeyValue {
	a := &commonpb.ArrayValue{}
	for _, v := range vs {
		a.Values = append(a.Values, strVal(v))
	}
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: a}}}
}

func kvlist(kvs ...*commonpb.KeyValue) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: kvs}}}
}

func nested(k string, kvs ...*commonpb.KeyValue) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: kvlist(kvs...)}
}

// query is one CLIENT database span under the shim request's server span.
func query(n int, system, stmt string, attrs ...*commonpb.KeyValue) *tracepb.Span {
	return &tracepb.Span{
		TraceId: traceShim, SpanId: []byte(fmt.Sprintf("query%03d", n)), ParentSpanId: spanShim, Name: "db.query",
		Kind: tracepb.Span_SPAN_KIND_CLIENT, StartTimeUnixNano: uint64(2000 + n), EndTimeUnixNano: uint64(3000 + n),
		Attributes: append(kv(s("db.system", system), s("db.query.text", stmt)), attrs...),
	}
}

func redactionFixture() (*coltracepb.ExportTraceServiceRequest, *collogspb.ExportLogsServiceRequest) {
	shimServer := &tracepb.Span{
		TraceId: traceShim, SpanId: spanShim, Name: "POST /api/orders", Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
		Attributes: kv(
			s("http.method", "POST"), s("http.target", "/api/orders"), s("http.route", "/api/orders"), i("http.status_code", 500),
			// Headers and a body as an older or foreign shim might send them, unredacted.
			s("rewynd.request.headers", `{"authorization":"Bearer `+secAuthHeader+`","x-api-key":"`+secAPIKey+`","cookie":"sid=`+secCookie+
				`","x-forwarded-auth":"Bearer `+secFwdBearer+`","x-request-id":"x-request-id-canary-42","content-type":"application/json"}`),
			s("rewynd.request.body", `{"email":"alice@example.com","password":"`+secPassword+`","payment":{"card_number":"`+secCard+
				`","cvv":"`+secCVV+`"},"profile":{"ssn":"`+secSSN+`"},"note":"Leave at the door"}`),
			s("rewynd.response.headers", `{"set-cookie":["sid=`+secRespCookie+`"],"content-type":"application/json"}`),
		),
		Events: []*tracepb.Span_Event{{Name: "exception", TimeUnixNano: 5000, Attributes: kv(
			s("exception.type", "Error"),
			s("exception.message", "bad key "+awsKey+" for us-east-1"),
			s("exception.stacktrace", "Error: bad key\n"+pemBlock+"\n    at loadKey (key.js:10:5)"),
		)}},
	}
	shimSpans := []*tracepb.Span{
		shimServer,
		query(1, "postgresql", "SELECT id FROM users WHERE email = $1 AND password = $2",
			s("db.query.parameter.0", "alice@example.com"), s("db.query.parameter.1", secPositional)),
		query(2, "postgresql", "UPDATE users SET token = $1 WHERE id = $2", arr("db.postgresql.values", secSetToken, "42")),
		query(3, "postgresql", "INSERT INTO users (email, password_hash) VALUES ($1, $2)",
			s("db.query.parameter.0", "bob@example.com"), s("db.query.parameter.1", secHash)),
		query(4, "mysql", "SELECT * FROM accounts WHERE api_key = ? AND owner = ?",
			s("db.query.parameter.0", secQuestion), s("db.query.parameter.1", "carol")),
		query(5, "postgresql", "UPDATE users SET password = %s WHERE id = %s", s("db.statement.parameters", "('"+secValues+"', 7)")),
		query(6, "postgresql", "SELECT * FROM users WHERE password = %(pw)s AND email = %(email)s",
			s("db.query.parameter.pw", secPyNamed), s("db.query.parameter.email", "dave@example.com")),
		query(7, "postgresql", "SELECT * FROM login_audit WHERE id = :id",
			s("db.query.parameter.password", secNamedParam), s("db.query.parameter.id", "9")),
		query(8, "postgresql", "SELECT id FROM audit_notes WHERE note = '"+jwtSQL+"'"),
	}
	// An SDK with no rewynd shim: OpenTelemetry's own header attributes, a token in the URL, and a
	// secret deep inside a structured attribute.
	sdkServer := &tracepb.Span{
		TraceId: traceSDK, SpanId: spanSDK, Name: "GET /callback", Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
		Attributes: kv(
			s("http.request.method", "GET"), s("url.path", "/callback"), i("http.response.status_code", 200),
			s("url.full", "https://app.example/callback?code="+jwtURL),
			arr("http.request.header.authorization", "Bearer "+secSDKAuth),
			arr("http.request.header.x-trace", "Bearer "+secArrayBearer, "plain-canary-trace"),
			nested("app.config", nested("db", s("host", "localhost"), s("password", secDeep))),
		),
	}
	formServer := &tracepb.Span{
		TraceId: traceForm, SpanId: spanForm, Name: "POST /login", Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: 1000, EndTimeUnixNano: 9000,
		Attributes: kv(
			s("http.method", "POST"), s("http.target", "/login"), i("http.status_code", 302),
			s("rewynd.request.headers", `{"content-type":"application/x-www-form-urlencoded"}`),
			s("rewynd.request.body", "user=ada;note=jwt "+jwtBody), // not JSON
		),
	}
	traces := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{
		{Resource: &resourcepb.Resource{Attributes: kv(s("service.name", "shop-api"), s("telemetry.sdk.language", "nodejs"))},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: append(shimSpans, formServer)}}},
		{Resource: &resourcepb.Resource{Attributes: kv(s("service.name", "java-api"), s("telemetry.sdk.language", "java"))},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{sdkServer}}}},
	}}

	logRecord := func(n int, body *commonpb.AnyValue, attrs ...*commonpb.KeyValue) *logspb.LogRecord {
		return &logspb.LogRecord{TimeUnixNano: uint64(4000 + n), TraceId: traceShim, SpanId: spanShim,
			SeverityText: "INFO", Body: body, Attributes: attrs}
	}
	logs := &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: kv(s("service.name", "shop-api"), s("telemetry.sdk.language", "nodejs"))},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "@rewynd/shim/console"}, LogRecords: []*logspb.LogRecord{
			logRecord(1, strVal("login ok token="+jwtLog)),
			logRecord(2, strVal("payment accepted"), s("password", secLogAttr),
				nested("req", nested("headers", s("authorization", "Bearer "+secLogAuth), s("host", "localhost")))),
			logRecord(3, kvlist(s("event", "login"), s("password", secStructBody))),
		}}},
	}}}
	return traces, logs
}

func TestRedactionReachesNoByteOnDisk(t *testing.T) {
	// Settings someone might expect to turn redaction off; there is none (D-10), so they change nothing.
	for _, k := range []string{"REWYND_REDACT", "REWYND_REDACTION", "REWYND_NO_REDACT", "REWYND_DISABLE_REDACTION"} {
		t.Setenv(k, "0")
	}
	for _, c := range []struct {
		name string
		send func(t *testing.T, st *store.Store, traces *coltracepb.ExportTraceServiceRequest, logs *collogspb.ExportLogsServiceRequest)
	}{
		{"otlp-http", sendHTTP},
		{"otlp-grpc", sendGRPC},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			db := filepath.Join(dir, "rewynd.sqlite")
			st, err := store.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			stderr := captureStderr(t)
			traces, logs := redactionFixture()
			c.send(t, st, traces, logs)
			if leak := secretIn(stderr()); leak != "" {
				t.Errorf("the core's stderr holds the %s", leak)
			}

			// The file and its -wal while the core holds the store open, as a running core leaves them.
			wal, err := os.ReadFile(db + "-wal")
			if err != nil || len(wal) == 0 {
				t.Fatalf("no -wal to scan (%v): the records are expected there before a checkpoint", err)
			}
			main, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			assertScan(t, "rewynd.sqlite + rewynd.sqlite-wal", append(main, wal...))
			assertRowsFitPages(t, db)

			assertShow(t, dir, db)
			assertExport(t, dir, db)
			assertAPI(t, st, dir, db)

			// Closing checkpoints the -wal into the file, which must hold no secret either.
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			main, err = os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			assertScan(t, "rewynd.sqlite after checkpoint", main)
		})
	}
}

func sendHTTP(t *testing.T, st *store.Store, traces *coltracepb.ExportTraceServiceRequest, logs *collogspb.ExportLogsServiceRequest) {
	srv := httptest.NewServer(otlp.NewReceiver(st).Handler())
	defer srv.Close()
	for path, msg := range map[string]proto.Message{"/v1/traces": traces, "/v1/logs": logs} {
		body, err := proto.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post(srv.URL+path, "application/x-protobuf", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s: status %d", path, resp.StatusCode)
		}
	}
}

func sendGRPC(t *testing.T, st *store.Store, traces *coltracepb.ExportTraceServiceRequest, logs *collogspb.ExportLogsServiceRequest) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := otlp.NewGRPCServer(st)
	go gs.Serve(lis)
	defer gs.Stop()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := coltracepb.NewTraceServiceClient(conn).Export(ctx, traces); err != nil {
		t.Fatalf("gRPC trace export: %v", err)
	}
	if _, err := collogspb.NewLogsServiceClient(conn).Export(ctx, logs); err != nil {
		t.Fatalf("gRPC log export: %v", err)
	}
}

// captureStderr sends os.Stderr, which the receiver writes its refusals to, into a buffer until the
// returned function is called; it returns what was written.
func captureStderr(t *testing.T) func() string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	var out *string
	stop := func() string {
		if out == nil {
			os.Stderr = old
			w.Close()
			s := <-done
			out = &s
		}
		return *out
	}
	t.Cleanup(func() { stop() })
	return stop
}

// scrub prints v for a failure message with every secret in it replaced by its name, longest
// first, so a JWT is named before its own signature.
func scrub(v any) string {
	out := fmt.Sprintf("%+v", v)
	names := slices.SortedFunc(maps.Keys(secrets), func(a, b string) int { return len(secrets[b]) - len(secrets[a]) })
	for _, name := range names {
		out = strings.ReplaceAll(out, secrets[name], "<"+name+">")
	}
	return out
}

// secretIn names the first secret s holds, or returns "".
func secretIn(s string) string {
	names := slices.Sorted(maps.Keys(secrets))
	for _, name := range names {
		if strings.Contains(s, secrets[name]) {
			return name
		}
	}
	return ""
}

func assertScan(t *testing.T, what string, b []byte) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		if bytes.Contains(b, []byte(secrets[name])) {
			t.Errorf("%s holds the %s", what, name)
		}
	}
	for _, k := range kept {
		if !bytes.Contains(b, []byte(k)) {
			t.Errorf("%s does not hold the kept text %q, so the scan proves nothing", what, k)
		}
	}
}

// assertRowsFitPages checks that every stored value is far below what fits on one SQLite page, so
// no recorded text spills onto an overflow page, where a secret could be split by a page header
// and slip past the byte scan.
func assertRowsFitPages(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var page int
	if err := db.QueryRow("PRAGMA page_size").Scan(&page); err != nil || page < 4096 {
		t.Fatalf("page_size = %d (%v)", page, err)
	}
	for _, q := range []string{
		"SELECT COALESCE(MAX(LENGTH(attrs_json)), 0) FROM spans",
		"SELECT COALESCE(MAX(LENGTH(req_json)), 0) + COALESCE(MAX(LENGTH(resp_json)), 0) FROM requests",
		"SELECT COALESCE(MAX(LENGTH(message) + LENGTH(attrs_json)), 0) FROM logs",
		"SELECT COALESCE(MAX(LENGTH(message) + LENGTH(stack)), 0) FROM exceptions",
	} {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 || n > scanBudget {
			t.Errorf("%s = %d bytes: want 1..%d so every row stays on its page", q, n, scanBudget)
		}
	}
}

// rewynd runs the real CLI against db and returns its stdout; its stderr must hold no secret.
func rewynd(t *testing.T, home, db string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := contracttest.Command(ctx, t, redactionCLIVar, home, db, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("rewynd %s: %v (stderr %d bytes, secret: %q)", strings.Join(args, " "), err, errb.Len(), secretIn(errb.String()))
	}
	if leak := secretIn(errb.String()); leak != "" {
		t.Errorf("rewynd %s wrote the %s to stderr", strings.Join(args, " "), leak)
	}
	return out.Bytes()
}

func show(t *testing.T, home, db, id string) (model.Request, []byte) {
	t.Helper()
	out := rewynd(t, home, db, "show", id, "--json")
	if leak := secretIn(string(out)); leak != "" {
		t.Errorf("show %s --json holds the %s", id, leak)
	}
	var r model.Request
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("show %s --json: %v", id, err)
	}
	return r, out
}

func assertShow(t *testing.T, home, db string) {
	t.Helper()
	const R = "[redacted]"

	r, _ := show(t, home, db, idShim)
	for k, want := range map[string]string{
		"authorization": R, "x-api-key": R, "cookie": R, "x-forwarded-auth": "[redacted:auth]",
		"x-request-id": "x-request-id-canary-42", "content-type": "application/json",
	} {
		if got := r.Request.Headers[k]; got != want {
			t.Errorf("request header %s = %s, want %q", k, scrub(got), want)
		}
	}
	wantBody := `{"email":"alice@example.com","password":"[redacted]","payment":{"card_number":"[redacted]","cvv":"[redacted]"},"profile":{"ssn":"[redacted]"},"note":"Leave at the door"}`
	if r.Request == nil || r.Request.Body != wantBody {
		t.Errorf("request body = %s\nwant %s", scrub(r.Request), wantBody)
	}
	if r.Response == nil || r.Response.Headers["set-cookie"] != R {
		t.Errorf("response = %s, want set-cookie %s", scrub(r.Response), R)
	}
	params := map[string]string{}
	for _, q := range r.Queries {
		var b strings.Builder
		for _, p := range q.Params {
			fmt.Fprintf(&b, "%s=%s;", p.Key, p.Value)
		}
		params[q.Statement] = b.String()
	}
	for stmt, want := range map[string]string{
		"SELECT id FROM users WHERE email = $1 AND password = $2":           "0=alice@example.com;1=[redacted];",
		"UPDATE users SET token = $1 WHERE id = $2":                         "0=[redacted];1=42;",
		"INSERT INTO users (email, password_hash) VALUES ($1, $2)":          "0=bob@example.com;1=[redacted];",
		"SELECT * FROM accounts WHERE api_key = ? AND owner = ?":            "0=[redacted];1=carol;",
		"UPDATE users SET password = %s WHERE id = %s":                      "values=[redacted];",
		"SELECT * FROM users WHERE password = %(pw)s AND email = %(email)s": "email=dave@example.com;pw=[redacted];",
		"SELECT * FROM login_audit WHERE id = :id":                          "id=9;password=[redacted];",
		"SELECT id FROM audit_notes WHERE note = '[redacted:jwt]'":          "",
	} {
		if got, ok := params[stmt]; !ok || got != want {
			t.Errorf("query %s params = %s (recorded: %v), want %q", scrub(stmt), scrub(got), ok, want)
		}
	}
	if len(r.Exceptions) != 1 {
		t.Fatalf("exceptions = %s", scrub(r.Exceptions))
	}
	if e := r.Exceptions[0]; e.Message != "bad key [redacted:aws_key] for us-east-1" ||
		e.Stack != "Error: bad key\n[redacted:pem]\n    at loadKey (key.js:10:5)" {
		t.Errorf("exception = %s / %s", scrub(e.Message), scrub(e.Stack))
	}
	var messages []string
	for _, l := range r.Logs {
		messages = append(messages, l.Message)
		if l.Message == "payment accepted" {
			req, _ := l.Attributes["req"].(map[string]any)
			headers, _ := req["headers"].(map[string]any)
			if l.Attributes["password"] != R || headers["authorization"] != R || headers["host"] != "localhost" {
				t.Errorf("log attributes = %s", scrub(l.Attributes))
			}
		}
	}
	for _, want := range []string{"login ok token=[redacted:jwt]", "payment accepted", "map[event:login password:[redacted]]"} {
		if !strings.Contains(strings.Join(messages, "\n"), want) {
			t.Errorf("logs %s lack %q", scrub(messages), want)
		}
	}

	r, _ = show(t, home, db, idSDK)
	a := r.Spans[0].Attributes
	if a["http.request.header.authorization"] != R ||
		fmt.Sprint(a["http.request.header.x-trace"]) != "[[redacted:auth] plain-canary-trace]" ||
		a["url.full"] != "https://app.example/callback?code=[redacted:jwt]" {
		t.Errorf("SDK span attributes = %s", scrub(a))
	}
	if cfg, _ := a["app.config"].(map[string]any); fmt.Sprint(cfg["db"]) != "map[host:localhost password:[redacted]]" {
		t.Errorf("app.config = %s", scrub(a["app.config"]))
	}

	r, _ = show(t, home, db, idForm)
	if r.Request == nil || r.Request.Body != "user=ada;note=jwt [redacted:jwt]" {
		t.Errorf("non-JSON body = %s", scrub(r.Request))
	}
}

func assertExport(t *testing.T, home, db string) {
	t.Helper()
	for id, markers := range map[string][]string{
		idShim: {"[redacted]", "[redacted:auth]", "[redacted:jwt]", "[redacted:aws_key]", "[redacted:pem]", "Leave at the door"},
		idSDK:  {},
		idForm: {"user=ada;note=jwt [redacted:jwt]"},
	} {
		file := filepath.Join(home, "export-"+id+".html")
		rewynd(t, home, db, "export", id, "-o", file)
		doc, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if leak := secretIn(string(doc)); leak != "" {
			t.Errorf("export %s holds the %s", id, leak)
		}
		for _, m := range markers {
			if !bytes.Contains(doc, []byte(m)) {
				t.Errorf("export %s lacks %q", id, m)
			}
		}
	}
}

// assertAPI is REQ-041 criterion 5's dashboard API: each fixture request's detail is the request
// rewynd show --json prints, so it carries the same markers and no secret, and neither do the
// list, the services, the export or the copy-as-JSON bytes (dashboard AC-7 of REWYND-013).
func assertAPI(t *testing.T, st *store.Store, home, db string) {
	t.Helper()
	h := ui.New(ui.Options{Store: st, UIAddr: "127.0.0.1:4319", Capacity: 1000})
	get := func(target string) []byte {
		t.Helper()
		req := httptest.NewRequest("GET", target, nil)
		req.Host = "127.0.0.1:4319"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, rec.Code, scrub(rec.Body.String()))
		}
		if leak := secretIn(rec.Body.String()); leak != "" {
			t.Errorf("GET %s holds the %s", target, leak)
		}
		return rec.Body.Bytes()
	}
	for id, markers := range map[string][]string{
		idShim: {"[redacted]", "[redacted:auth]", "[redacted:jwt]", "[redacted:aws_key]", "[redacted:pem]", "Leave at the door"},
		idSDK:  {"[redacted]", "[redacted:auth]", "[redacted:jwt]", "plain-canary-trace"},
		idForm: {"user=ada;note=jwt [redacted:jwt]"},
	} {
		_, shown := show(t, home, db, id)
		var detail struct{ Request json.RawMessage }
		if err := json.Unmarshal(get("/api/v1/requests/"+id), &detail); err != nil {
			t.Fatal(err)
		}
		if !sameValue(t, detail.Request, shown) {
			t.Errorf("the API's request %s differs from rewynd show --json", id)
		}
		if cli := get("/api/v1/requests/" + id + "?format=cli"); !bytes.Equal(cli, shown) {
			t.Errorf("?format=cli for %s is not rewynd show --json's bytes", id)
		}
		for _, m := range markers {
			if !bytes.Contains(detail.Request, []byte(m)) {
				t.Errorf("the API's request %s lacks %q", id, m)
			}
		}
		get("/api/v1/requests/" + id + "/export")
	}
	if list := get("/api/v1/requests?limit=500"); !bytes.Contains(list, []byte(idShim)) || !bytes.Contains(list, []byte(idForm)) {
		t.Errorf("the API's list lacks the fixture requests")
	}
	if svc := get("/api/v1/services"); !bytes.Contains(svc, []byte(`{"name":"java-api","requests":1},{"name":"shop-api","requests":2}`)) {
		t.Errorf("services = %s", scrub(string(svc)))
	}
}

// sameValue reports whether two JSON documents hold the same value, numbers compared exactly.
func sameValue(t *testing.T, a, b []byte) bool {
	t.Helper()
	decode := func(raw []byte) any {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	return reflect.DeepEqual(decode(a), decode(b))
}
