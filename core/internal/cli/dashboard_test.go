package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The CLI points to the dashboard (REWYND-016: dashboard REQ-003, REQ-055 criteria 1 and 2,
// Technical Design §5.2 and §5.8): rewynd run's line when it starts the core, rewynd status's
// dashboard and log lines and --json dashboard_url, and the open: line that ends the text of
// show, diagnose and last-error, whose JSON never changes.

// Registered by a variable, not an init: run_test.go's init dispatches helpers, and every package
// variable is set before any init runs.
var _ = func() bool {
	// say <words...>: an app that writes its words to stderr and exits 0.
	helpers["say"] = func(args []string) int {
		fmt.Fprintln(os.Stderr, strings.Join(args, " "))
		return 0
	}
	return true
}()

// countingDashboard serves h as fakeDashboard does and counts the requests it receives.
func countingDashboard(t *testing.T, h http.HandlerFunc) (addr string, asked func() int) {
	t.Helper()
	var n atomic.Int64
	addr = fakeDashboard(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	})
	return addr, func() int { return int(n.Load()) }
}

// anotherDevServer is another program holding the dashboard's port.
func anotherDevServer(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, "<!doctype html><title>another dev server</title>")
}

// childRan is what the app runApp starts prints.
const childRan = "child ran\n"

// runApp runs `rewynd run -- <app that says child ran>` with its data directory at home and env
// added, and returns its exit code, its output, stdout and stderr together, and how long it took.
func runApp(t *testing.T, home string, env []string) (int, string, time.Duration) {
	t.Helper()
	start := time.Now()
	code, out := runRewynd(t, "", append([]string{"REWYND_HOME=" + home}, env...), "run", "--", testBinary(t), "say", "child", "ran")
	return code, out, time.Since(start)
}

// TestRunAnnouncesTheDashboardOfTheCoreItStarts is AC-1 against the real core on its default
// addresses: when rewynd run starts the core itself it prints `rewynd: recording — dashboard at
// http://127.0.0.1:4319/` to stderr once, before the app runs; run again with the core running,
// it prints nothing new; and it never opens a browser.
func TestRunAnnouncesTheDashboardOfTheCoreItStarts(t *testing.T) {
	if dialOK(config.DefaultUIAddr) {
		t.Skipf("%s is in use, so the core rewynd run starts would serve no dashboard", config.DefaultUIAddr)
	}
	home := filepath.Join(t.TempDir(), "rewynd") // removed only once the core has stopped
	b, browserEnv := newBrowser(t, "open-url")
	env := append(autoStartedCore(t, true), browserEnv, "REWYND_UI_ADDR=")

	code, out, took := runApp(t, home, env)
	if want := "rewynd: recording — dashboard at http://127.0.0.1:4319/\n" + childRan; code != 0 || out != want {
		t.Fatalf("rewynd run with the core stopped: exit %d after %v, output %q; want 0 and %q", code, took, out, want)
	}
	code, out, _ = runApp(t, home, env)
	if code != 0 || out != childRan {
		t.Errorf("rewynd run with the core running: exit %d, output %q; want 0 and only the app's %q", code, out, childRan)
	}
	if got := b.opened(t, 0); len(got) != 0 {
		t.Errorf("rewynd run asked the browser to open %q; it must never open one (TD-02)", got)
	}
}

// TestRunAnnouncesOnlyADashboardThatAnswers is AC-1 with the stand-in core: rewynd run that starts
// the core prints the URL the dashboard's meta reports, and prints nothing when no rewynd
// dashboard answers within the core's 3 s readiness wait, or when the dashboard is off.
func TestRunAnnouncesOnlyADashboardThatAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		uiAddr func(t *testing.T) string
		line   bool
	}{
		{"the dashboard answers", func(t *testing.T) string { return fakeDashboard(t, rewyndMeta) }, true},
		{"nothing answers", unusedAddr, false},
		{"another program holds the port", func(t *testing.T) string { return fakeDashboard(t, anotherDevServer) }, false},
		{"REWYND_UI_ADDR=off", func(*testing.T) string { return "off" }, false},
		{"REWYND_UI_ADDR off the loopback interface", func(*testing.T) string { return "0.0.0.0:4319" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "rewynd")
			uiAddr := tc.uiAddr(t)
			b, browserEnv := newBrowser(t, "open-url")
			code, out, took := runApp(t, home, append(autoStartedCore(t, false), browserEnv, "REWYND_UI_ADDR="+uiAddr))
			want := childRan
			if tc.line {
				want = "rewynd: recording — dashboard at http://" + uiAddr + "/\n" + childRan
			}
			if code != 0 || out != want {
				t.Errorf("exit %d after %v, output %q; want 0 and %q", code, took, out, want)
			}
			if took > 10*time.Second {
				t.Errorf("rewynd run took %v to start the app; it waits for the dashboard only within the core's 3 s readiness wait", took)
			}
			if log, _ := os.ReadFile(filepath.Join(home, coreLogName)); !strings.Contains(string(log), "stand-in core listening") {
				t.Errorf("rewynd run started no core; core.log:\n%s", log)
			}
			if got := b.opened(t, 0); len(got) != 0 {
				t.Errorf("the browser was asked to open %q", got)
			}
		})
	}
}

// TestRunStaysQuietWhenTheCoreRuns is AC-1: with a core already running, rewynd run prints
// nothing new and does not even ask the dashboard.
func TestRunStaysQuietWhenTheCoreRuns(t *testing.T) {
	holdOTLPPort(t)
	addr, asked := countingDashboard(t, rewyndMeta)
	b, browserEnv := newBrowser(t, "open-url")
	code, out, _ := runApp(t, filepath.Join(t.TempDir(), "rewynd"), []string{browserEnv, "REWYND_UI_ADDR=" + addr})
	if code != 0 || out != childRan {
		t.Errorf("exit %d, output %q; want 0 and only the app's %q", code, out, childRan)
	}
	if n := asked(); n != 0 {
		t.Errorf("rewynd run asked the dashboard %d times though it started no core", n)
	}
	if got := b.opened(t, 0); len(got) != 0 {
		t.Errorf("the browser was asked to open %q", got)
	}
}

// TestStatusPointsToTheDashboard is AC-2: rewynd status prints a dashboard: line with the URL, or
// dashboard: not available, and the core log's path; --json adds dashboard_url, a string or null,
// and keeps running, addr and requests as they were.
func TestStatusPointsToTheDashboard(t *testing.T) {
	f := newFixture(t)
	h, err := f.st.Head()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		uiAddr func(t *testing.T) string
		up     bool
	}{
		{"the dashboard answers", func(t *testing.T) string { return fakeDashboard(t, rewyndMeta) }, true},
		{"nothing answers", unusedAddr, false},
		{"another program holds the port", func(t *testing.T) string { return fakeDashboard(t, anotherDevServer) }, false},
		{"REWYND_UI_ADDR=off", func(*testing.T) string { return "off" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uiAddr := tc.uiAddr(t)
			env := []string{"REWYND_UI_ADDR=" + uiAddr}
			want := "not available"
			var wantURL any // JSON null
			if tc.up {
				want = "http://" + uiAddr + "/"
				wantURL = want
			}

			r := f.runEnv(t, env, "status")
			lines := strings.Split(strings.TrimSuffix(string(r.stdout), "\n"), "\n")
			if r.exit != 0 || len(r.stderr) > 0 || len(lines) != 4 {
				t.Fatalf("status: exit %d, stderr %q, stdout %q; want 0 and four lines", r.exit, r.stderr, r.stdout)
			}
			if !strings.HasPrefix(lines[0], "core: ") || !strings.HasSuffix(lines[0], " ("+config.DefaultOTLPAddr+")") ||
				lines[1] != fmt.Sprintf("requests buffered: %d", h.Count) {
				t.Errorf("status changed its first lines: %q", lines[:2])
			}
			if lines[2] != "dashboard: "+want {
				t.Errorf("status prints %q, want %q", lines[2], "dashboard: "+want)
			}
			if wantLog := "core log: " + filepath.Join(f.home, "core.log"); lines[3] != wantLog {
				t.Errorf("status prints %q, want %q", lines[3], wantLog)
			}

			r = f.runEnv(t, env, "status", "--json")
			if r.exit != 0 || len(r.stderr) > 0 {
				t.Fatalf("status --json: exit %d, stderr %q", r.exit, r.stderr)
			}
			v, err := contracttest.Decode(r.stdout)
			if err != nil {
				t.Fatal(err)
			}
			obj := contracttest.At(v)
			if got := slices.Sorted(maps.Keys(obj)); !slices.Equal(got, []string{"addr", "cursor", "dashboard_url", "requests", "running"}) {
				t.Errorf("status --json keys = %v", got)
			}
			if got, ok := obj["dashboard_url"]; !ok || got != wantURL {
				t.Errorf("status --json dashboard_url = %#v (present %v), want %#v", got, ok, wantURL)
			}
			if _, ok := obj["running"].(bool); !ok || obj["addr"] != config.DefaultOTLPAddr || obj["requests"] != json.Number(fmt.Sprint(h.Count)) {
				t.Errorf("status --json changed running, addr or requests: %v", obj)
			}
		})
	}
}

// Requests of linkFixture: failing's id shares 10 characters with sibling's, so its short id is
// 11 characters, which the link must use; clean is unique at 8 and has no problems.
const (
	failing = "abcdef0123aa0000000000000000000a"
	sibling = "abcdef0123bb0000000000000000000b"
	clean   = "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f"
)

// linkFixture is a buffer of its own holding failing (the newest, a 500 with an exception),
// sibling and clean, recorded now, so watch and last-error return failing.
func linkFixture(t *testing.T) fixture {
	t.Helper()
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UnixNano()
	req := func(id, method, path string, status int, ago int64) model.Request {
		return model.Request{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP, Method: method, Path: path,
			StatusCode: status, Error: status >= 500, StartedAt: now - ago, EndedAt: now - ago + 5e7, DurationMs: 50}
	}
	if err := st.WriteBatch(store.Batch{
		Requests: []model.Request{
			req(failing, "POST", "/api/orders", 500, 1e9),
			req(sibling, "GET", "/api/orders", 200, 2e9),
			req(clean, "GET", "/api/health", 200, 3e9),
		},
		Exceptions: []model.Exception{{ID: "exc-1", RequestID: failing, Type: "TypeError",
			Message: "cannot read properties of undefined", Stack: "TypeError: cannot read properties of undefined\n    at createOrder (orders.js:12:3)", At: now - 1e9 + 1e7}},
	}); err != nil {
		t.Fatal(err)
	}
	return fixture{st: st, db: db, home: t.TempDir()}
}

// TestRequestTextEndsWithTheDashboardLink is AC-3's text half: show, diagnose (with problems and
// without) and last-error end with `open: <dashboard>/requests/<short id>` when the dashboard
// answers, the short id being the shortest unique prefix of at least 8 characters, and print
// exactly what they printed before when it does not.
func TestRequestTextEndsWithTheDashboardLink(t *testing.T) {
	f := linkFixture(t)
	dashboard := fakeDashboard(t, rewyndMeta)
	other := fakeDashboard(t, anotherDevServer)
	for _, tc := range []struct {
		args  []string
		short string
	}{
		{[]string{"show", failing}, "abcdef0123a"},
		{[]string{"diagnose", failing}, "abcdef0123a"},
		{[]string{"diagnose", clean}, "6928a80f"},
		{[]string{"last-error"}, "abcdef0123a"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			run := func(uiAddr string) string {
				t.Helper()
				r := f.runEnv(t, []string{"REWYND_UI_ADDR=" + uiAddr}, tc.args...)
				if r.exit != 0 || len(r.stderr) > 0 {
					t.Fatalf("with REWYND_UI_ADDR=%s: exit %d, stderr %q", uiAddr, r.exit, r.stderr)
				}
				return string(r.stdout)
			}
			without := run("off")
			if strings.Contains(without, "open:") || without == "" {
				t.Fatalf("with the dashboard off the output is %q", without)
			}
			for name, uiAddr := range map[string]string{"nothing answers": unusedAddr(t), "another program holds the port": other} {
				if got := run(uiAddr); got != without {
					t.Errorf("%s: output\n%s\nwant exactly what it prints with the dashboard off:\n%s", name, got, without)
				}
			}
			want := without + "\nopen: http://" + dashboard + "/requests/" + tc.short + "\n"
			if got := run(dashboard); got != want {
				t.Errorf("with the dashboard answering: output\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestRequestJSONUnchangedWithTheDashboard is AC-3's JSON half: with the dashboard answering, the
// JSON of show, diagnose, watch and last-error is byte for byte what it is without one, and none
// of them asks the dashboard.
func TestRequestJSONUnchangedWithTheDashboard(t *testing.T) {
	f := linkFixture(t)
	dashboard, asked := countingDashboard(t, rewyndMeta)
	for _, args := range [][]string{
		{"show", failing, "--json"},
		{"diagnose", failing, "--json"},
		{"diagnose", clean, "--json"},
		{"watch", "--status", "5xx", "--json", "--timeout", "5s"},
		{"last-error", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			with := f.runEnv(t, []string{"REWYND_UI_ADDR=" + dashboard}, args...)
			without := f.runEnv(t, []string{"REWYND_UI_ADDR=off"}, args...)
			if with.exit != 0 || without.exit != 0 || len(with.stderr) > 0 {
				t.Fatalf("exit %d and %d, stderr %q", with.exit, without.exit, with.stderr)
			}
			if !bytes.Equal(with.stdout, without.stdout) {
				t.Errorf("with the dashboard:\n%s\nwithout:\n%s", with.stdout, without.stdout)
			}
			if bytes.Contains(with.stdout, []byte("dashboard_url")) || bytes.Contains(with.stdout, []byte("/requests/")) {
				t.Errorf("the JSON carries a dashboard link:\n%s", with.stdout)
			}
		})
	}
	if n := asked(); n != 0 {
		t.Errorf("the JSON commands asked the dashboard %d times", n)
	}
}

// TestMCPPointsToTheDashboard is AC-4 through `rewynd mcp` itself, which finds the dashboard where
// its own REWYND_UI_ADDR puts it: get_request carries dashboard_url beside request, and nothing
// when the dashboard is off.
func TestMCPPointsToTheDashboard(t *testing.T) {
	f := linkFixture(t)
	dashboard := fakeDashboard(t, rewyndMeta)
	out, errText := callTool(t, f.mcpSession(t, []string{"REWYND_UI_ADDR=" + dashboard}), "get_request", map[string]any{"id": failing[:11]})
	if want := "http://" + dashboard + "/requests/abcdef0123a"; errText != "" || out["dashboard_url"] != want {
		t.Errorf("get_request = %v (%q), want dashboard_url %s", out, errText, want)
	}
	if req, _ := out["request"].(map[string]any); req["id"] != failing || req["dashboard_url"] != nil {
		t.Errorf("get_request's request = %v, want %s with no dashboard_url inside", req, failing)
	}
	out, errText = callTool(t, f.mcpSession(t, []string{"REWYND_UI_ADDR=off"}), "get_request", map[string]any{"id": failing})
	if _, ok := out["dashboard_url"]; errText != "" || ok {
		t.Errorf("get_request with the dashboard off = %v (%q), want no dashboard_url", out, errText)
	}
}
