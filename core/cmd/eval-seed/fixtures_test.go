package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/SrinjoyDev/rewynd/core/internal/diag"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/otlp"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestDashboardFixtures records -fixtures dashboard through the core's real OTLP/gRPC server and
// checks that each fixture is the request the browser tests drive, at its fixed id and time.
func TestDashboardFixtures(t *testing.T) {
	db := filepath.Join(t.TempDir(), "dashboard.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := otlp.NewGRPCServer(st)
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	n, err := seedDashboard(conn)
	if err != nil {
		t.Fatalf("seedDashboard: %v", err)
	}
	listed, err := st.ListRequests(store.ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if n != 9 || len(listed) != 9 {
		t.Fatalf("seeded %d, recorded %d requests, want the 9 fixtures", n, len(listed))
	}

	// Newest first, a second apart from dashBase, so the list order is fixed.
	order := []string{ordersID, usersID, checkoutID, payID, jobID, feedID, loginID, xssID, bigID}
	for k, l := range listed {
		if l.ID != order[k] {
			t.Errorf("request %d is %s, want %s", k, l.ID, order[k])
		}
		if want := dashBase + int64(len(order)-1-k)*1_000_000_000; l.StartedAt != want {
			t.Errorf("%s started at %d, want %d", l.ID, l.StartedAt, want)
		}
	}

	get := func(id string) *model.Request {
		t.Helper()
		r, err := st.GetRequest(id)
		if err != nil {
			t.Fatalf("GetRequest %s: %v", id, err)
		}
		return r
	}
	type summary struct {
		Kind, Service, Method, Path string
		Status                      int
		Error                       bool
		Counts                      model.Counts
	}
	sum := func(r *model.Request) summary {
		return summary{r.Kind, r.Service, r.Method, r.Path, r.StatusCode, r.Error, r.Counts}
	}
	detections := func(r *model.Request) []model.DetectionType {
		var out []model.DetectionType
		for _, d := range r.Detections {
			out = append(out, d.Type)
		}
		return out
	}

	t.Run("orders-500", func(t *testing.T) {
		r := get(ordersID)
		if got, want := sum(r), (summary{"http", "api", "POST", "/api/orders", 500, true, model.Counts{Queries: 2, Logs: 3, Exceptions: 1}}); got != want {
			t.Errorf("summary %+v, want %+v", got, want)
		}
		if q := r.Queries[1]; !strings.HasPrefix(q.Statement, "INSERT INTO orders") || !q.Error ||
			!reflect.DeepEqual(q.Params, []model.QueryParam{{Key: "0", Value: "7"}, {Key: "1", Value: "null"}}) {
			t.Errorf("failed INSERT %+v, want its two parameters and the error", q)
		}
		if r.Exceptions[0].Type != "QueryFailedError" || r.Logs[0].Source != "pino" || r.Logs[2].Level != "error" {
			t.Errorf("exception %q, logs %+v, want QueryFailedError and pino's info, warn and error", r.Exceptions[0].Type, r.Logs)
		}
		if r.Request == nil || r.Request.Headers["authorization"] != "[redacted]" || !strings.Contains(r.Request.Body, `"card_number":"[redacted]"`) {
			t.Errorf("request payload %+v, want the authorization header and the card number redacted", r.Request)
		}
		if len(diag.Diagnose(r)) == 0 {
			t.Error("diagnose found no problem in POST /api/orders → 500")
		}
	})
	t.Run("users-n-plus-one", func(t *testing.T) {
		r := get(usersID)
		if got, want := sum(r), (summary{"http", "api", "GET", "/api/users", 200, false, model.Counts{Queries: 11}}); got != want {
			t.Errorf("summary %+v, want %+v", got, want)
		}
		if got := detections(r); !reflect.DeepEqual(got, []model.DetectionType{model.DetectNPlusOne}) || r.Detections[0].Evidence["count"] != 10 {
			t.Errorf("detections %+v, want one n_plus_one of 10", r.Detections)
		}
	})
	t.Run("pay-502", func(t *testing.T) {
		r := get(payID)
		if got, want := sum(r), (summary{"http", "api", "POST", "/api/pay", 502, true, model.Counts{Outbound: 1}}); got != want {
			t.Errorf("summary %+v, want %+v", got, want)
		}
		if o := r.Outbound[0]; o.StatusCode != 500 || !o.Error {
			t.Errorf("outbound %+v, want the upstream's failed 500", o)
		}
		if p := diag.Diagnose(r); len(p) == 0 || p[0].Type != "outbound_error" {
			t.Errorf("problems %+v, want the failed outbound call first", p)
		}
	})
	t.Run("email-job", func(t *testing.T) {
		r := get(jobID)
		if got, want := sum(r), (summary{"job", "worker", "process", "email.send", 0, true, model.Counts{Exceptions: 1}}); got != want {
			t.Errorf("summary %+v, want %+v", got, want)
		}
	})
	t.Run("checkout-distributed", func(t *testing.T) {
		r := get(checkoutID)
		if got, want := sum(r), (summary{"http", "gateway", "POST", "/api/checkout", 200, false, model.Counts{Queries: 1, Outbound: 1, Logs: 2}}); got != want {
			t.Errorf("summary %+v, want %+v", got, want)
		}
		services := map[string]bool{}
		for _, sp := range r.Spans {
			services[sp.Service] = true
		}
		if !services["gateway"] || !services["billing"] || r.Queries[0].Service != "billing" {
			t.Errorf("services %v, query by %q, want gateway and billing, the query billing's", services, r.Queries[0].Service)
		}
		if !strings.HasSuffix(r.Request.Body, "...[truncated]") || len(r.Request.Body) != 16*1024+len("...[truncated]") {
			t.Errorf("body of %d bytes, want the shim's 16 KB cut", len(r.Request.Body))
		}
		if r.Logs[0].Source != "console" || r.Logs[1].Source != "winston" {
			t.Errorf("log sources %q, %q, want console then winston", r.Logs[0].Source, r.Logs[1].Source)
		}
	})
	t.Run("feed-healthy", func(t *testing.T) {
		r := get(feedID)
		if got, want := sum(r), (summary{"http", "api", "GET", "/api/feed", 200, false, model.Counts{Queries: 3}}); got != want {
			t.Errorf("summary %+v, want %+v", got, want)
		}
		if p := diag.Diagnose(r); len(p) != 0 || len(r.Detections) != 0 {
			t.Errorf("problems %+v, detections %+v, want none", p, r.Detections)
		}
	})
	t.Run("xss-recorded-literally", func(t *testing.T) {
		r := get(xssID)
		x := xssMarkup
		texts := map[string]string{
			"path":            r.Path,
			"span name":       r.Spans[1].Name,
			"statement":       r.Queries[0].Statement,
			"parameter":       r.Queries[0].Params[0].Value,
			"request header":  r.Request.Headers["x-note"],
			"body":            r.Request.Body,
			"response header": r.Response.Headers["x-echo"],
			"outbound URL":    r.Outbound[0].URL,
			"exception":       r.Exceptions[0].Message,
			"log":             r.Logs[0].Message,
			"attribute":       r.Spans[0].Attributes["app.note"].(string),
			"stack":           r.Exceptions[0].Stack,
		}
		for where, text := range texts {
			if !strings.Contains(text, x) {
				t.Errorf("%s %q does not carry the markup", where, text)
			}
		}
		if r.Request.Headers[x] != "header named with markup" {
			t.Errorf("request headers %q, want one named with the markup", r.Request.Headers)
		}
	})
	t.Run("big-trace", func(t *testing.T) {
		r := get(bigID)
		if len(r.Spans) != 5000 || r.Path != "/api/big/5000" {
			t.Errorf("%d spans on %s, want 5000 on /api/big/5000", len(r.Spans), r.Path)
		}
	})
	t.Run("secrets-redacted", func(t *testing.T) {
		r := get(loginID)
		var params []string
		for _, q := range r.Queries {
			for _, p := range q.Params {
				params = append(params, p.Key+"="+p.Value)
			}
		}
		want := []string{"0=dev@example.com", "1=[redacted]", "0=[redacted]", "1=7", "0=7", "1=[redacted]", "0=7", "1=[redacted:auth]", "0=[redacted:jwt]", "id=7", "password=[redacted]"}
		if !reflect.DeepEqual(params, want) {
			t.Errorf("parameters %q, want %q", params, want)
		}
		// None of the secrets reached the database file.
		for _, path := range []string{db, db + "-wal"} {
			b, err := os.ReadFile(path)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			for _, secret := range dashboardSecrets {
				if bytes.Contains(b, []byte(secret)) {
					t.Errorf("%s holds the secret %q", filepath.Base(path), secret)
				}
			}
		}
	})
}

// TestDashboardFixturesAreFixed runs `eval-seed -fixtures dashboard` twice against a recording
// server: both runs send the same bytes, every span starts within the fixtures' fixed ten seconds,
// and the line it prints names the set.
func TestDashboardFixturesAreFixed(t *testing.T) {
	var runs [2][]byte
	for k := range runs {
		rec, addr := startRecorder(t)
		stdout, stderr, err := runMain(t, "-addr", addr, "-fixtures", "dashboard")
		if err != nil {
			t.Fatalf("eval-seed -fixtures dashboard: %v\n%s", err, stderr)
		}
		if stdout != "" || !regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d seeded 9 dashboard fixtures\n$`).MatchString(stderr) {
			t.Errorf("stdout %q, stderr %q, want only the line \"seeded 9 dashboard fixtures\"", stdout, stderr)
		}
		if len(rec.traces) != 9 || len(rec.logs) != 3 {
			t.Fatalf("%d trace and %d log exports, want 9 and 3", len(rec.traces), len(rec.logs))
		}
		var b bytes.Buffer
		for _, req := range rec.traces {
			for _, rs := range req.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, sp := range ss.Spans {
						if start := int64(sp.StartTimeUnixNano); start < dashBase || start >= dashBase+10_000_000_000 {
							t.Fatalf("span %q starts at %d, outside the fixed ten seconds from %d", sp.Name, start, dashBase)
						}
					}
				}
			}
			if _, err := deterministic.MarshalTo(&b, req); err != nil {
				t.Fatal(err)
			}
		}
		for _, req := range rec.logs {
			if _, err := deterministic.MarshalTo(&b, req); err != nil {
				t.Fatal(err)
			}
		}
		runs[k] = b.Bytes()
	}
	if !bytes.Equal(runs[0], runs[1]) {
		t.Error("two runs of -fixtures dashboard sent different bytes")
	}
}

// TestUnknownFixturesRefused: a fixture set eval-seed does not have is refused before anything is sent.
func TestUnknownFixturesRefused(t *testing.T) {
	rec, addr := startRecorder(t)
	_, stderr, err := runMain(t, "-addr", addr, "-fixtures", "nosuch")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("err %v, want exit status 1", err)
	}
	if !strings.Contains(stderr, `unknown -fixtures "nosuch": the fixture sets are dashboard and perf`) {
		t.Errorf("stderr %q, want it to name the unknown set", stderr)
	}
	if len(rec.traces)+len(rec.logs) != 0 {
		t.Errorf("%d exports sent, want none", len(rec.traces)+len(rec.logs))
	}
}
