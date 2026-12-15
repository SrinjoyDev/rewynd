package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// --service on ls, watch, tail and last-error (agent-loop REQ-110, REQ-171 criterion 2). The
// contract seed is unscoped by design, so these tests record the distributed shape of
// examples/distributed themselves, through an in-process OTLP receiver as a running core does.
// They use only what the package had before --service, so the same file shows the regression on
// the base commit.

// Trace ids are 16 bytes; a request's id is its trace id in hex.
var (
	healthTrace   = []byte("health--svcscope") // gateway only, 200
	chargeTrace   = []byte("charge--svcscope") // billing only, 500
	checkoutTrace = []byte("checkout-svscope") // enters at gateway (502) and calls billing (500)
	gwFailTrace   = []byte("gw-fail-svcscope") // gateway only, 503, newer than all of the above
)

func reqID(trace []byte) string { return hex.EncodeToString(trace) }

func httpSpan(kind tracepb.Span_SpanKind, trace []byte, span, parent, method, target string, status int, start int64) *tracepb.Span {
	s := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	urlKey := "url.path"
	if kind == tracepb.Span_SPAN_KIND_CLIENT {
		urlKey = "url.full"
	}
	sp := &tracepb.Span{TraceId: trace, SpanId: []byte(span), Name: method + " " + target, Kind: kind,
		StartTimeUnixNano: uint64(start), EndTimeUnixNano: uint64(start + 20_000_000),
		Attributes: []*commonpb.KeyValue{s("http.request.method", method), s(urlKey, target),
			{Key: "http.response.status_code", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: int64(status)}}}}}
	if parent != "" {
		sp.ParentSpanId = []byte(parent)
	}
	return sp
}

func server(trace []byte, span, parent, method, path string, status int, start int64) *tracepb.Span {
	return httpSpan(tracepb.Span_SPAN_KIND_SERVER, trace, span, parent, method, path, status, start)
}

// at is the start of the n-th seeded request, 10 s apart, as in the contract seed.
func at(n int64) int64 { return contracttest.Base + n*10_000_000_000 }

func recordHealth(r *contracttest.Recorder) {
	r.Traces("gateway", server(healthTrace, "health01", "", "GET", "/health", 200, at(0)))
}

func recordCharge(r *contracttest.Recorder) {
	r.Traces("billing", server(chargeTrace, "charge01", "", "POST", "/charge", 500, at(1)))
}

// recordCheckout records gateway's POST /checkout, whose call to billing ran in billing. The
// downstream service exports first, as it does in examples/distributed.
func recordCheckout(r *contracttest.Recorder) {
	r.Traces("billing", server(checkoutTrace, "chkbil01", "chkcli01", "POST", "/charge", 500, at(2)+5_000_000))
	r.Traces("gateway",
		server(checkoutTrace, "chksrv01", "", "POST", "/checkout", 502, at(2)),
		httpSpan(tracepb.Span_SPAN_KIND_CLIENT, checkoutTrace, "chkcli01", "chksrv01", "POST", "http://billing/charge", 500, at(2)+2_000_000))
}

func recordGatewayFail(r *contracttest.Recorder) {
	r.Traces("gateway", server(gwFailTrace, "gwfail01", "", "GET", "/gw-fail", 503, at(3)))
}

// serviceFixture records the given requests into a buffer of the test's own.
func serviceFixture(t *testing.T, record ...func(*contracttest.Recorder)) (fixture, *contracttest.Recorder) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rec := contracttest.Record(t, st)
	for _, fn := range record {
		fn(rec)
	}
	return fixture{st: st, db: db, home: t.TempDir()}, rec
}

// threeTraces is REQ-110 criterion 1's fixture: gateway only, billing only, gateway -> billing.
func threeTraces(t *testing.T) (fixture, *contracttest.Recorder) {
	return serviceFixture(t, recordHealth, recordCharge, recordCheckout)
}

// runEnv is fixture.run with extra environment variables for the child.
func (f fixture) runEnv(t *testing.T, env []string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := contracttest.Command(ctx, t, cliHelperVar, f.home, f.db, args...)
	cmd.Env = append(cmd.Env, env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	r := result{}
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState == nil {
			t.Fatalf("rewynd %s: %v", strings.Join(args, " "), err)
		}
		r.exit = cmd.ProcessState.ExitCode()
	}
	r.stdout, r.stderr = out.Bytes(), errb.Bytes()
	return r
}

// idsOf lists the ids of a decoded `ls --json` (null when nothing matched) or one request.
func idsOf(t *testing.T, v any) []string {
	t.Helper()
	switch v := v.(type) {
	case nil:
		return []string{}
	case map[string]any:
		return []string{v["id"].(string)}
	case []any:
		out := []string{}
		for _, r := range v {
			out = append(out, r.(map[string]any)["id"].(string))
		}
		return out
	}
	t.Fatalf("not a request or a list of requests: %v", v)
	return nil
}

var (
	health   = reqID(healthTrace)
	charge   = reqID(chargeTrace)
	checkout = reqID(checkoutTrace)
	gwFail   = reqID(gwFailTrace)
)

// TestLsService is REWYND-036 AC-1 and AC-3: REQ-110 criteria 1, 2 and 6, with the AND of the
// other filters.
func TestLsService(t *testing.T) {
	f, _ := threeTraces(t)
	cases := []struct {
		args []string
		want []string // newest first
	}{
		{[]string{"ls", "--json"}, []string{checkout, charge, health}},
		{[]string{"ls", "--service", "billing", "--json"}, []string{checkout, charge}},
		{[]string{"ls", "--service", "gateway", "--json"}, []string{checkout, health}},
		{[]string{"ls", "--service", "gateway,billing", "--json"}, []string{checkout, charge, health}},
		{[]string{"ls", "--service=billing,gateway", "--json"}, []string{checkout, charge, health}},
		{[]string{"ls", "--service", " billing , gateway ", "--json"}, []string{checkout, charge, health}},
		{[]string{"ls", "--service", "billing", "--status", "5xx", "--json"}, []string{checkout, charge}},
		{[]string{"ls", "--service", "gateway", "--status", "2xx", "--json"}, []string{health}},
		{[]string{"ls", "--service", "billing", "--path", "check", "--json"}, []string{checkout}},
		{[]string{"ls", "--service", "billing", "--last", "1", "--json"}, []string{checkout}},
		// AC-3: exact and case-sensitive, and a name no request carries is an empty result.
		{[]string{"ls", "--service", "Billing", "--json"}, []string{}},
		{[]string{"ls", "--service", "bill", "--json"}, []string{}},
		{[]string{"ls", "--service", "orders", "--json"}, []string{}},
		// AC-4: a name is a bound parameter, never SQL.
		{[]string{"ls", "--service", "billing' OR '1'='1", "--json"}, []string{}},
		{[]string{"ls", "--service", "x') OR 1=1 --", "--json"}, []string{}},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args[1:], " "), func(t *testing.T) {
			if got := idsOf(t, f.json(t, c.args...)); !slices.Equal(got, c.want) {
				t.Errorf("rewynd %s = %v, want %v", strings.Join(c.args, " "), got, c.want)
			}
		})
	}

	t.Run("table, no match", func(t *testing.T) {
		r := f.run(t, "ls", "--service", "orders")
		if r.exit != 0 || len(r.stdout) > 0 || string(r.stderr) != "no requests recorded\n" {
			t.Errorf("exit %d, stdout %q, stderr %q; want the usual empty line on stderr", r.exit, r.stdout, r.stderr)
		}
	})
	t.Run("table", func(t *testing.T) {
		r := f.run(t, "ls", "--service", "billing")
		out := string(r.stdout)
		if r.exit != 0 || len(r.stderr) > 0 || !strings.Contains(out, "/checkout") || !strings.Contains(out, "/charge") || strings.Contains(out, "/health") {
			t.Errorf("exit %d, stderr %q, stdout:\n%s", r.exit, r.stderr, out)
		}
	})
}

// TestLastErrorService is AC-2: the newest 5xx whose trace touched the service.
func TestLastErrorService(t *testing.T) {
	f, rec := threeTraces(t)
	recordGatewayFail(rec)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"last-error", "--json"}, gwFail},
		// checkout entered at gateway, but its call ran in billing.
		{[]string{"last-error", "--service", "billing", "--json"}, checkout},
		{[]string{"last-error", "--service", "gateway", "--json"}, gwFail},
		{[]string{"last-error", "--service", "billing,gateway", "--json"}, gwFail},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args[1:], " "), func(t *testing.T) {
			if got := idsOf(t, f.json(t, c.args...)); !slices.Equal(got, []string{c.want}) {
				t.Errorf("rewynd %s = %v, want %s", strings.Join(c.args, " "), got, c.want)
			}
		})
	}
	t.Run("text", func(t *testing.T) {
		r := f.run(t, "last-error", "--service", "billing")
		if r.exit != 0 || !strings.HasPrefix(string(r.stdout), "POST /checkout  ->  502") {
			t.Errorf("exit %d, stderr %q, stdout:\n%s", r.exit, r.stderr, r.stdout)
		}
	})

	// Billing has only a 2xx here, while gateway has a 5xx.
	quiet, _ := serviceFixture(t, recordGatewayFail, func(r *contracttest.Recorder) {
		r.Traces("billing", server([]byte("balance-svcscope"), "balanc01", "", "GET", "/balance", 200, at(4)))
	})
	for _, c := range []struct{ service, msg string }{
		{"billing", `no 5xx requests recorded for service "billing"`},
		{"orders", `no 5xx requests recorded for service "orders"`},
		{"billing,orders", `no 5xx requests recorded for services "billing", "orders"`},
	} {
		t.Run("none for "+c.service, func(t *testing.T) {
			for _, args := range [][]string{{"last-error", "--service", c.service}, {"last-error", "--service", c.service, "--json"}} {
				r := quiet.run(t, args...)
				if r.exit == 0 || len(r.stdout) > 0 || string(r.stderr) != "error: "+c.msg+"\n" {
					t.Errorf("rewynd %s: exit %d, stdout %q, stderr %q; want %q", strings.Join(args, " "), r.exit, r.stdout, r.stderr, c.msg)
				}
			}
		})
	}
	t.Run("unscoped still finds gateway's", func(t *testing.T) {
		if got := idsOf(t, quiet.json(t, "last-error", "--json")); !slices.Equal(got, []string{gwFail}) {
			t.Errorf("last-error = %v, want %s", got, gwFail)
		}
	})
}

// TestWatchService is AC-2: a scoped watch ignores a newer gateway-only 5xx, whether it is
// already recorded or arrives while the watch waits.
func TestWatchService(t *testing.T) {
	f, rec := threeTraces(t)
	recordGatewayFail(rec)
	t.Run("recorded", func(t *testing.T) {
		if got := idsOf(t, f.json(t, "watch", "--status", "5xx", "--json", "--timeout", "5s")); !slices.Equal(got, []string{gwFail}) {
			t.Errorf("unscoped watch = %v, want the newest 5xx %s", got, gwFail)
		}
		if got := idsOf(t, f.json(t, "watch", "--service", "billing", "--status", "5xx", "--json", "--timeout", "5s")); !slices.Equal(got, []string{checkout}) {
			t.Errorf("watch --service billing = %v, want %s", got, checkout)
		}
	})
	t.Run("no match times out", func(t *testing.T) {
		r := f.run(t, "watch", "--service", "Billing", "--json", "--timeout", "0s")
		if r.exit == 0 || len(r.stdout) > 0 || !strings.HasPrefix(string(r.stderr), "error: timed out after 0s with no matching request") {
			t.Errorf("exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
		}
	})
	t.Run("arriving", func(t *testing.T) {
		live, rec := serviceFixture(t, recordHealth)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := contracttest.Command(ctx, t, cliHelperVar, live.home, live.db, "watch", "--service", "billing", "--status", "5xx", "--json", "--timeout", "30s")
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// The gateway-only 5xx starts later and is recorded first: an unscoped watch would take it.
		recordGatewayFail(rec)
		time.Sleep(600 * time.Millisecond) // a few polls
		recordCharge(rec)
		if err := cmd.Wait(); err != nil {
			t.Fatalf("watch: %v, stderr %q", err, errb.String())
		}
		v, err := contracttest.Decode(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if got := idsOf(t, v); !slices.Equal(got, []string{charge}) {
			t.Errorf("watch --service billing = %v, want %s", got, charge)
		}
	})
}

// TestTailService is AC-2: a scoped tail prints only the arrivals whose trace ran in the
// service, including one that entered at another service.
func TestTailService(t *testing.T) {
	f, _ := threeTraces(t)
	got := tailPaths(t, f, nil, "billing", []string{"tail", "--json", "--service", "billing"}, func(r *contracttest.Recorder) {
		r.Traces("gateway", server([]byte("gw-arrival-svcsc"), "gwarri01", "", "GET", "/gw-arrival", 200, at(5)))
		r.Traces("billing", server([]byte("bl-arrival-svcsc"), "blarri01", "", "POST", "/bl-arrival", 201, at(6)))
		// Gateway exports first here, so tail never sees the row with billing's span as its root:
		// it matches the scope only once billing's span is recorded.
		gb := []byte("gb-arrival-svcsc")
		r.Traces("gateway", server(gb, "gbsrv001", "", "POST", "/gb-arrival", 200, at(7)),
			httpSpan(tracepb.Span_SPAN_KIND_CLIENT, gb, "gbcli001", "gbsrv001", "POST", "http://billing/charge", 200, at(7)+2_000_000))
		r.Traces("billing", server(gb, "gbbill01", "gbcli001", "POST", "/charge", 200, at(7)+5_000_000))
	}, 2)
	slices.Sort(got)
	if want := []string{"/bl-arrival", "/gb-arrival"}; !slices.Equal(got, want) {
		t.Errorf("tail --service billing printed %v, want %v", got, want)
	}
}

// tailPaths runs `rewynd <args>` (a tail) with env, waits until it prints a sync request recorded
// in syncService, then records the arrivals and returns the paths tail printed for them: want
// of them, plus any that show up within a few polls after.
func tailPaths(t *testing.T, f fixture, env []string, syncService string, args []string, arrive func(*contracttest.Recorder), want int) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := contracttest.Command(ctx, t, cliHelperVar, f.home, f.db, args...)
	cmd.Env = append(cmd.Env, env...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	next := func(wait time.Duration) (string, bool) {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("tail exited; stderr %q", stderr.String())
			}
			v, err := contracttest.Decode([]byte(l))
			if err != nil {
				t.Fatalf("tail printed a line that is not one JSON value: %q", l)
			}
			obj, _ := v.(map[string]any)
			path, _ := obj["path"].(string)
			return path, true
		case <-time.After(wait):
			return "", false
		}
	}

	rec := contracttest.Record(t, f.st)
	for n := 1; ; n++ {
		if n > 40 {
			t.Fatal("tail printed none of the sync requests")
		}
		rec.Traces(syncService, server([]byte(fmt.Sprintf("sync-%011d", n)), fmt.Sprintf("sync%04d", n), "", "GET", tailSyncPath, 200, at(100)+int64(n)))
		if _, ok := next(500 * time.Millisecond); ok {
			break
		}
	}
	arrive(rec)
	var got []string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		wait := 10 * time.Second
		if len(got) >= want {
			wait = 700 * time.Millisecond // a few polls more, so an extra line shows up
		}
		path, ok := next(wait)
		if !ok {
			break
		}
		if path != tailSyncPath {
			got = append(got, path)
		}
	}
	return got
}

// TestServiceRefusals is AC-4: every scoped command refuses a bad --service before it reads or
// waits, with one line on stderr; stats too (REWYND-038).
func TestServiceRefusals(t *testing.T) {
	f, _ := threeTraces(t)
	bad := map[string]string{
		"empty item":     "billing,,gateway",
		"empty":          "",
		"trailing":       "billing,",
		"21 names":       strings.TrimSuffix(strings.Repeat("svc,", 21), ","),
		"129 characters": strings.Repeat("s", 129),
	}
	commands := [][]string{
		{"ls", "--json"},
		{"watch", "--json", "--timeout", "30s"},
		{"tail", "--json"},
		{"last-error", "--json"},
		{"stats", "--json"},
	}
	for name, value := range bad {
		for _, c := range commands {
			t.Run(c[0]+"/"+name, func(t *testing.T) {
				start := time.Now()
				r := f.run(t, append(c, "--service", value)...)
				stderr := string(r.stderr)
				if r.exit == 0 || len(r.stdout) > 0 || !strings.HasPrefix(stderr, "error: invalid --service") || strings.Count(stderr, "\n") != 1 {
					t.Errorf("exit %d, stdout %q, stderr %q; want one line starting error: invalid --service", r.exit, r.stdout, stderr)
				}
				if c[0] == "watch" && time.Since(start) > 10*time.Second {
					t.Errorf("watch waited %v before refusing", time.Since(start))
				}
			})
		}
	}
	t.Run("20 names of 128 characters are accepted", func(t *testing.T) {
		names := make([]string, 20)
		for i := range names {
			names[i] = fmt.Sprintf("%03d%s", i, strings.Repeat("s", 125))
		}
		names[19] = "billing"
		if got := idsOf(t, f.json(t, "ls", "--service", strings.Join(names, ","), "--json")); !slices.Equal(got, []string{checkout, charge}) {
			t.Errorf("ls = %v, want billing's two", got)
		}
	})
}

// TestCLIIgnoresREWYND_SERVICE is AC-5 and REQ-171 criterion 2: REWYND_SERVICE is the MCP
// server's default only (D-105). With it set, every CLI read answers as if it were unset, and
// --service alone scopes.
func TestCLIIgnoresREWYND_SERVICE(t *testing.T) {
	f, rec := threeTraces(t)
	recordGatewayFail(rec) // so a billing scope would change every answer below
	env := []string{"REWYND_SERVICE=billing"}
	for _, args := range [][]string{
		{"ls", "--json"},
		{"last-error", "--json"},
		{"watch", "--status", "5xx", "--json", "--timeout", "5s"},
		{"stats", "--json"},
		{"ls", "--service", "gateway", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			want := f.run(t, args...)
			got := f.runEnv(t, env, args...)
			if got.exit != 0 || want.exit != 0 || !bytes.Equal(got.stdout, want.stdout) || !bytes.Equal(got.stderr, want.stderr) {
				t.Errorf("with REWYND_SERVICE=billing: exit %d, stderr %q, stdout\n%s\nwithout: exit %d, stderr %q, stdout\n%s",
					got.exit, got.stderr, got.stdout, want.exit, want.stderr, want.stdout)
			}
		})
	}
	t.Run("the answers are unscoped", func(t *testing.T) {
		if got := idsOf(t, f.json(t, "ls", "--json")); !slices.Equal(got, []string{gwFail, checkout, charge, health}) {
			t.Errorf("ls = %v", got)
		}
		if got := idsOf(t, f.json(t, "last-error", "--json")); !slices.Equal(got, []string{gwFail}) {
			t.Errorf("last-error = %v", got)
		}
	})
	t.Run("tail", func(t *testing.T) {
		got := tailPaths(t, f, env, "gateway", []string{"tail", "--json"}, func(r *contracttest.Recorder) {
			r.Traces("gateway", server([]byte("gw-arrival-svcsc"), "gwarri01", "", "GET", "/gw-arrival", 200, at(5)))
		}, 1)
		if !slices.Equal(got, []string{"/gw-arrival"}) {
			t.Errorf("tail with REWYND_SERVICE=billing printed %v, want the gateway arrival", got)
		}
	})
}
