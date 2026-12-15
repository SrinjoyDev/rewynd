package redact

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

func TestSensitiveKey(t *testing.T) {
	for _, k := range []string{
		// REQ-041 criterion 1's list, as written.
		"authorization", "cookie", "set_cookie", "proxy_authorization", "x_api_key", "api_key", "apikey",
		"password", "passwd", "pwd", "secret", "client_secret", "token", "access_token", "refresh_token",
		"id_token", "session", "sessionid", "private_key", "credit_card", "card_number", "cvv", "ssn",
		// The last dot-separated segment, lower-cased, '-' read as '_'.
		"Authorization", "Set-Cookie", "X-Api-Key", "X-API-KEY", "Proxy-Authorization",
		"http.request.header.authorization", "http.request.header.x-api-key", "db.query.parameter.password",
		"user.password", "PASSWORD", "app.Token",
		// camelCase segments, at their word boundaries.
		"apiKey", "accessToken", "refreshToken", "idToken", "clientSecret", "privateKey", "creditCard",
		"cardNumber", "xApiKey", "APIKey", "sessionId", "SessionID",
	} {
		if !SensitiveKey(k) {
			t.Errorf("SensitiveKey(%q) = false, want true", k)
		}
	}
	for _, k := range []string{
		// The whole last segment must be on the list: these name no secret, or only contain one.
		"", ".", "password.", "token_count", "tokens", "password_hash", "user_id", "email", "http.method",
		"session.id", "authorization.scheme", "secretary", "x-request-id", "key", "api", "content-type",
		"gen_ai.usage.input_tokens", "db.statement", "rewynd.request.headers", "service.name",
		"a.very.long.attribute.name.whose.last.segment.is.longer.than.any.word",
	} {
		if SensitiveKey(k) {
			t.Errorf("SensitiveKey(%q) = true, want false", k)
		}
	}
}

func TestSensitiveColumn(t *testing.T) {
	for _, c := range []string{
		"password", "PASSWORD", "password_hash", "user_api_key", "api_key", "apikey", "refresh_token",
		"user_password", "passwordHash", "PasswordHash", "userAPIKey", "cvv", "ssn", "credit_card_number",
		"card_number", "session_token", "sessionid", "secret", "client_secret_v2", "pwd",
		"token_count", // a false positive REQ-041 accepts (risk R2)
	} {
		if !SensitiveColumn(c) {
			t.Errorf("SensitiveColumn(%q) = false, want true", c)
		}
	}
	for _, c := range []string{"", "email", "user_id", "tokens", "passwords", "title", "pass", "secretary",
		"keyring", "apikeys", "created_at", "id", "api", "credit", "card"} {
		if SensitiveColumn(c) {
			t.Errorf("SensitiveColumn(%q) = true, want false", c)
		}
	}
}

func TestBatchRequests(t *testing.T) {
	b := store.Batch{Requests: []model.Request{{
		Method: "POST", Path: "/reset/" + testJWT, Route: "/reset/:token",
		Request: &model.HTTPPayload{
			Headers: map[string]string{
				"authorization": "Bearer opaque-token-1", "cookie": "sid=abc", "x-api-key": "k-123",
				"x-forwarded-auth": "Basic dXNlcjpwYXNz", "x-debug": "trace " + testAWS,
				"content-type": "application/json", "x-empty-token": "", "token": "",
			},
			Query: map[string]string{"access_token": "q-secret", "page": "2"},
			Body:  `{"email":"a@b.example","password":"hunter2","profile":{"ssn":"078-05-1120","nick":"x"}}`,
		},
		Response: &model.HTTPPayload{Headers: map[string]string{"set-cookie": "sid=def", "etag": "W/1"}},
	}}}
	Batch(&b)
	r := b.Requests[0]
	if r.Path != "/reset/"+MarkerJWT || r.Route != "/reset/:token" || r.Method != "POST" {
		t.Errorf("labels = %q %q %q", r.Method, r.Path, r.Route)
	}
	wantHeaders := map[string]string{
		"authorization": Marker, "cookie": Marker, "x-api-key": Marker, "x-forwarded-auth": MarkerAuth,
		"x-debug": "trace " + MarkerAWS, "content-type": "application/json", "x-empty-token": "", "token": "",
	}
	if !reflect.DeepEqual(r.Request.Headers, wantHeaders) {
		t.Errorf("request headers = %v\nwant %v", r.Request.Headers, wantHeaders)
	}
	if want := map[string]string{"access_token": Marker, "page": "2"}; !reflect.DeepEqual(r.Request.Query, want) {
		t.Errorf("query = %v, want %v", r.Request.Query, want)
	}
	if want := `{"email":"a@b.example","password":"[redacted]","profile":{"ssn":"[redacted]","nick":"x"}}`; r.Request.Body != want {
		t.Errorf("body = %s\nwant %s", r.Request.Body, want)
	}
	if want := map[string]string{"set-cookie": Marker, "etag": "W/1"}; !reflect.DeepEqual(r.Response.Headers, want) {
		t.Errorf("response headers = %v, want %v", r.Response.Headers, want)
	}
}

func TestBatchSpanAttributes(t *testing.T) {
	attrs := map[string]any{
		"http.request.header.authorization": []any{"Bearer abc.def"}, // the semconv header form
		"http.request.header.x-trace":       []any{"Bearer xyz", "plain"},
		"user.password":                     "hunter2",
		"app.config": map[string]any{
			"db": map[string]any{"host": "localhost", "Password": "deep-secret", "port": int64(5432)},
			"keys": []any{
				map[string]any{"private_key": testPEM, "name": "signing"},
				"note " + testJWT,
			},
		},
		"session":       int64(12345),
		"token":         nil,
		"cvv":           "",
		"http.url":      "https://api.example/cb?code=" + testJWT,
		"note":          "Basic dXNlcjpwYXNz",
		"plain":         "hello",
		"count":         int64(3),
		"service.name":  "api",
		reqHeadersAttr:  `{"authorization":"[redacted]","x-api-key":"k1","Cookie":["a=1","b=2"],"accept":"*/*"}`,
		respHeadersAttr: `{"set-cookie":"sid=1","x-token":"Bearer t0k"}`,
		reqBodyAttr:     `not json: login ok token=` + testJWT,
	}
	b := store.Batch{Spans: []model.Span{{Name: "GET /cb " + testAWS, Attributes: attrs}}}
	Batch(&b)
	want := map[string]any{
		"http.request.header.authorization": Marker,
		"http.request.header.x-trace":       []any{MarkerAuth, "plain"},
		"user.password":                     Marker,
		"app.config": map[string]any{
			"db": map[string]any{"host": "localhost", "Password": Marker, "port": int64(5432)},
			"keys": []any{
				map[string]any{"private_key": Marker, "name": "signing"},
				"note " + MarkerJWT,
			},
		},
		"session":       Marker,
		"token":         nil, // absent and empty values are kept: a marker always means a value existed
		"cvv":           "",
		"http.url":      "https://api.example/cb?code=" + MarkerJWT,
		"note":          MarkerAuth,
		"plain":         "hello",
		"count":         int64(3),
		"service.name":  "api",
		reqHeadersAttr:  `{"authorization":"[redacted]","x-api-key":"[redacted]","Cookie":"[redacted]","accept":"*/*"}`,
		respHeadersAttr: `{"set-cookie":"[redacted]","x-token":"[redacted:auth]"}`,
		reqBodyAttr:     `not json: login ok token=` + MarkerJWT,
	}
	if got := b.Spans[0].Attributes; !reflect.DeepEqual(got, want) {
		gj, _ := json.MarshalIndent(got, "", " ")
		wj, _ := json.MarshalIndent(want, "", " ")
		t.Errorf("attributes =\n%s\nwant\n%s", gj, wj)
	}
	if got := b.Spans[0].Name; got != "GET /cb "+MarkerAWS {
		t.Errorf("span name = %q", got)
	}
}

// The tokenizer reads the statement as recorded, before the shape scan rewrites it: a JWT literal
// in the SQL text becomes a marker, and the parameter bound to password is still found.
func TestBatchQuerySpan(t *testing.T) {
	stmt := "UPDATE users SET password = $1, note = '" + testJWT + "' WHERE email = $2"
	params := []model.QueryParam{{Key: "0", Value: "hunter2"}, {Key: "1", Value: "a@b.example"}}
	b := store.Batch{Spans: []model.Span{{Type: model.SpanDBQuery, Attributes: map[string]any{
		statementAttr:       stmt,
		"db.query.text":     stmt,
		"db.statement.norm": "UPDATE users SET password = ?, note = ? WHERE email = ?",
		paramsAttr:          params,
	}}}}
	Batch(&b)
	a := b.Spans[0].Attributes
	wantStmt := "UPDATE users SET password = $1, note = '" + MarkerJWT + "' WHERE email = $2"
	if a[statementAttr] != wantStmt || a["db.query.text"] != wantStmt {
		t.Errorf("statement = %q / %q, want %q", a[statementAttr], a["db.query.text"], wantStmt)
	}
	want := []model.QueryParam{{Key: "0", Value: Marker}, {Key: "1", Value: "a@b.example"}}
	if got := a[paramsAttr]; !reflect.DeepEqual(got, want) {
		t.Errorf("params = %v, want %v", got, want)
	}
	if params[0].Value != "hunter2" {
		t.Error("Params changed its input slice")
	}
}

// An application can send its own rewynd.db.params on a span that is not a query; it is an
// ordinary attribute then, and walked like one.
func TestBatchAppSentParamsAttribute(t *testing.T) {
	b := store.Batch{Spans: []model.Span{{Attributes: map[string]any{
		paramsAttr: []any{map[string]any{"key": "token", "value": testJWT}},
	}}}}
	Batch(&b)
	want := []any{map[string]any{"key": "token", "value": MarkerJWT}}
	if got := b.Spans[0].Attributes[paramsAttr]; !reflect.DeepEqual(got, want) {
		t.Errorf("params attribute = %v, want %v", got, want)
	}
}

func TestBatchLogsAndExceptions(t *testing.T) {
	b := store.Batch{
		Logs: []model.Log{{
			Message: "login ok token=" + testJWT,
			Attributes: map[string]any{
				"req":  map[string]any{"headers": map[string]any{"authorization": "Bearer x", "host": "h"}},
				"user": "ada", "password": "hunter2", "msg": "Bearer y",
			},
		}, {
			Message: "Basic auth failed for ada", // free text: only credential shapes are replaced
		}},
		Exceptions: []model.Exception{{
			Type:    "CredentialsError",
			Message: "rejected key " + testAWS + " for us-east-1",
			Stack:   "Error: bad key\n" + testPEM + "\n    at load (key.js:10:5)",
		}},
	}
	Batch(&b)
	l := b.Logs[0]
	if l.Message != "login ok token="+MarkerJWT {
		t.Errorf("message = %q", l.Message)
	}
	wantAttrs := map[string]any{
		"req":  map[string]any{"headers": map[string]any{"authorization": Marker, "host": "h"}},
		"user": "ada", "password": Marker, "msg": MarkerAuth,
	}
	if !reflect.DeepEqual(l.Attributes, wantAttrs) {
		t.Errorf("log attributes = %v, want %v", l.Attributes, wantAttrs)
	}
	if got := b.Logs[1].Message; got != "Basic auth failed for ada" {
		t.Errorf("free-text message = %q", got)
	}
	e := b.Exceptions[0]
	if e.Type != "CredentialsError" || e.Message != "rejected key "+MarkerAWS+" for us-east-1" {
		t.Errorf("exception = %q: %q", e.Type, e.Message)
	}
	if want := "Error: bad key\n" + MarkerPEM + "\n    at load (key.js:10:5)"; e.Stack != want {
		t.Errorf("stack = %q, want %q", e.Stack, want)
	}
}

func TestValue(t *testing.T) {
	body := map[string]any{"event": "login", "password": "hunter2", "nested": []any{map[string]any{"apiKey": "k"}, "Bearer z"}}
	got := Value(body)
	want := map[string]any{"event": "login", "password": Marker, "nested": []any{map[string]any{"apiKey": Marker}, MarkerAuth}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Value = %v, want %v", got, want)
	}
	for _, v := range []any{nil, int64(7), true, 1.5} {
		if got := Value(v); got != v {
			t.Errorf("Value(%v) = %v", v, got)
		}
	}
	if got := Value("token " + testJWT); got != "token "+MarkerJWT {
		t.Errorf("Value(string) = %v", got)
	}
}

func TestBody(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"JSON without secrets is kept byte for byte",
			"{ \"b\": 1,\n  \"a\": [12345678901234567890, 1.50e3, \"\\u00e9\\/\"] }",
			"{ \"b\": 1,\n  \"a\": [12345678901234567890, 1.50e3, \"\\u00e9\\/\"] }"},
		{"only the redacted values change",
			`{ "z": 1, "password" : "hunter2", "a": "x" }`,
			`{ "z": 1, "password" : "[redacted]", "a": "x" }`},
		{"a sensitive key's object or array is replaced whole",
			`{"secret":{"a":"b","c":[1,2]},"token":[1,"x"],"ok":true}`,
			`{"secret":"[redacted]","token":"[redacted]","ok":true}`},
		{"numbers, booleans and empty strings under a sensitive key",
			`{"cvv":123,"session":false,"pwd":"","ssn":null}`,
			`{"cvv":"[redacted]","session":"[redacted]","pwd":"","ssn":null}`},
		{"keys at any depth, inside arrays",
			`[{"user":{"credentials":[{"api_key":"k1"},{"apiKey":"k2"}]}}]`,
			`[{"user":{"credentials":[{"api_key":"[redacted]"},{"apiKey":"[redacted]"}]}}]`},
		{"string values carry rule 4",
			`{"auth":"Bearer abc","note":"t=` + testJWT + `","html":"<b>&` + testAWS + `"}`,
			`{"auth":"[redacted:auth]","note":"t=[redacted:jwt]","html":"<b>&[redacted:aws_key]"}`},
		{"a PEM block with escaped newlines",
			`{"key_pem":"` + strings.ReplaceAll(testPEM, "\n", `\n`) + `"}`,
			`{"key_pem":"[redacted:pem]"}`},
		{"not JSON: free text", "user=ada&token=" + testJWT, "user=ada&token=" + MarkerJWT},
		{"looks like JSON but is not: free text", `{password: hunter2} ` + testJWT, `{password: hunter2} ` + MarkerJWT},
		{"a stream of JSON values (NDJSON), value by value",
			"{\"password\":\"x\"}\n{\"a\":1}\n[{\"token\":\"t\"}]\n",
			"{\"password\":\"[redacted]\"}\n{\"a\":1}\n[{\"token\":\"[redacted]\"}]\n"},
		{"JSON followed by text keeps its redactions",
			`{"password":"x"} trailer ` + testJWT, `{"password":"[redacted]"} trailer ` + MarkerJWT},
		{"a whole value with an auth scheme", "Bearer abc", MarkerAuth},
		{"empty", "", ""},
		{"a body cut by the shim through a sensitive value",
			`{"email":"a@b.example","card_number":"4111111111111111` + truncatedSuffix,
			`{"email":"a@b.example","card_number":"[redacted]` + "\"" + truncatedSuffix},
		{"a body cut by the shim after a sensitive value",
			`{"cvv":"123","items":[{"note":"t=` + testJWT + `"},{"name":"` + truncatedSuffix,
			`{"cvv":"[redacted]","items":[{"note":"t=[redacted:jwt]"},{"name":"` + truncatedSuffix},
		{"a body cut inside a sensitive object",
			`{"a":1,"secret":{"x":"y","z":` + truncatedSuffix,
			`{"a":1,"secret":"[redacted]"` + truncatedSuffix},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := body(c.in); got != c.want {
				t.Errorf("body(%s)\n got %s\nwant %s", c.in, got, c.want)
			}
		})
	}
}

// FuzzBody: a JSON body stays the same JSON shape after redaction.
func FuzzBody(f *testing.F) {
	for _, s := range []string{`{"password":"x","a":[1,{"token":{"b":2}}]}`, `[]`, `{"a":"Bearer x"}`,
		`{"k":"` + testJWT + `"}`, `{"cvv":1` + truncatedSuffix, `[{"x":"é"}]`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := body(in)
		if looksJSON(in) && json.Valid([]byte(in)) && !json.Valid([]byte(out)) {
			t.Fatalf("valid JSON became invalid:\n in %q\nout %q", in, out)
		}
		if again := body(out); again != out {
			t.Fatalf("not idempotent:\n once %q\ntwice %q", out, again)
		}
	})
}

// TestNoOptOut proves the package can read no setting and do no I/O (D-10, AC-5): its code imports
// nothing beyond text handling and the model it redacts, and of the store it uses only the Batch
// type, never a function that could open or write a file.
func TestNoOptOut(t *testing.T) {
	allowed := map[string]bool{
		"encoding/json": true, "regexp": true, "strconv": true, "strings": true,
		"github.com/SrinjoyDev/rewynd/core/internal/model": true,
		"github.com/SrinjoyDev/rewynd/core/internal/store": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := gotoken.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); !allowed[path] {
				t.Errorf("%s imports %s: redaction must not read settings, the environment or files", name, path)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "store" && sel.Sel.Name != "Batch" {
					t.Errorf("%s uses store.%s: redaction only reads and changes a store.Batch", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
}
