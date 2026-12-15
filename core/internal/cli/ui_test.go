package cli

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/uiprobe"
)

// Registered by a variable, not an init: run_test.go's init dispatches helpers, and every package
// variable is set before any init runs.
var _ = func() bool {
	helpers["open-url"] = func(args []string) int { return recordOpen(args, false) }
	helpers["open-url-and-stay"] = func(args []string) int { return recordOpen(args, true) }
	return true
}()

// recordOpen is the browser the ui tests name in $BROWSER, so that no real one ever starts:
// open-url <dir> <args...> appends its arguments to dir/opened, one call per line. With stay, it
// then keeps running until dir/stop appears (1 min cap), as a browser xdg-open starts in the
// foreground does.
func recordOpen(args []string, stay bool) int {
	f, err := os.OpenFile(filepath.Join(args[0], "opened"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 5
	}
	_, err = fmt.Fprintf(f, "%q\n", args[1:])
	f.Close()
	if err != nil {
		return 5
	}
	if stay && !waitForFile(filepath.Join(args[0], "stop"), time.Minute) {
		return 4
	}
	return 0
}

// browser is a $BROWSER of recordOpen's.
type browser struct{ dir string }

func newBrowser(t *testing.T, helper string) (browser, string) {
	t.Helper()
	b := browser{dir: t.TempDir()}
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.dir, "stop"), nil, 0o600) })
	return b, "BROWSER=" + testBinary(t) + " " + helper + " " + b.dir
}

// opened returns what the browser was asked to open, one line per call, once it has been asked
// want times (10 s at most). Asked for none, it first gives an opener rewynd ui might have started
// half a second to show up.
func (b browser) opened(t *testing.T, want int) []string {
	t.Helper()
	read := func() []string {
		data, _ := os.ReadFile(filepath.Join(b.dir, "opened"))
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")[:strings.Count(string(data), "\n")]
	}
	if want == 0 {
		time.Sleep(500 * time.Millisecond)
	}
	for deadline := time.Now().Add(10 * time.Second); len(read()) < want && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	return read()
}

// args is how recordOpen writes a call that was given url as its one argument.
func opening(url string) string { return fmt.Sprintf("%q", []string{url}) }

// runUI runs `rewynd ui args...` with its data directory at home and env added, and returns its
// exit code, its output and how long it took. It runs in the test's own directory, which the
// core and the browser it starts inherit and which outlives them.
func runUI(t *testing.T, home string, env []string, args ...string) (int, string, time.Duration) {
	t.Helper()
	start := time.Now()
	code, out := runRewynd(t, "", append([]string{"REWYND_HOME=" + home}, env...), append([]string{"ui"}, args...)...)
	return code, out, time.Since(start)
}

// autoStartedCore returns the environment under which the core rewynd ui starts can be stopped,
// and the real core rather than the stand-in when real is set. When the test ends it stops that
// core and waits for it to be gone.
func autoStartedCore(t *testing.T, real bool) []string {
	t.Helper()
	if dialOK(config.DefaultOTLPAddr) {
		t.Skipf("%s is in use, so rewynd ui would start no core", config.DefaultOTLPAddr)
	}
	stop := filepath.Join(t.TempDir(), "stop")
	t.Cleanup(func() {
		if err := os.WriteFile(stop, nil, 0o600); err != nil {
			t.Error(err)
		}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(stop + ".done"); (err == nil || !real) && !dialOK(config.DefaultOTLPAddr) {
				return
			}
		}
		t.Errorf("the core rewynd ui started did not stop")
	})
	env := []string{coreStopEnv + "=" + stop}
	if real {
		env = append(env, realCoreEnv+"=1")
	}
	return env
}

// fakeDashboard serves h on a free loopback port, as a dashboard, or another program holding the
// dashboard's port, would, and returns its address.
func fakeDashboard(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// rewyndMeta answers GET /api/v1/meta as the dashboard does, its ui_url naming its own address.
func rewyndMeta(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/meta" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"api_version":1,"product":"rewynd","version":"test","ui_url":"http://%s/"}`, r.Host)
}

// unusedAddr is a loopback address nothing listens on.
func unusedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func noDashboardError(port string) string {
	return "error: a rewynd core is running without the dashboard (older version or port " + port +
		" busy). Stop it and run `rewynd ui` again.\n"
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// TestUIStartsTheCore is AC-1 and AC-2 against the real core on its default addresses. With the
// core stopped, rewynd ui starts it detached, waits for its dashboard, prints and opens
// http://127.0.0.1:4319/ and exits 0, and the core keeps running. Run again, it starts no second
// core; with --no-open it opens nothing.
func TestUIStartsTheCore(t *testing.T) {
	if dialOK(config.DefaultUIAddr) {
		t.Skipf("%s is in use, so the core rewynd ui starts would serve no dashboard", config.DefaultUIAddr)
	}
	home := filepath.Join(t.TempDir(), "rewynd")
	b, browserEnv := newBrowser(t, "open-url")
	env := append(autoStartedCore(t, true), browserEnv, "REWYND_UI_ADDR=")
	const want = "rewynd dashboard: http://127.0.0.1:4319/\n"

	code, out, took := runUI(t, home, env)
	if code != 0 || out != want {
		t.Fatalf("rewynd ui with the core stopped: exit %d after %v, output %q; want 0 and %q", code, took, out, want)
	}
	if got := b.opened(t, 1); len(got) != 1 || got[0] != opening("http://127.0.0.1:4319/") {
		t.Errorf("the browser was asked to open %q, want only http://127.0.0.1:4319/", got)
	}
	// The core is the detached one ensureDaemon started, writing to core.log, and it outlives
	// rewynd ui: it still records and still serves the dashboard.
	startupLines := func() int {
		log, _ := os.ReadFile(filepath.Join(home, "core.log"))
		return strings.Count(string(log), "rewynd core listening on "+config.DefaultOTLPAddr+" ")
	}
	if n := startupLines(); n != 1 {
		t.Errorf("core.log has %d startup lines, want the one of the core rewynd ui started", n)
	}
	if url := uiprobe.Meta(uiprobe.Client(), config.DefaultUIAddr); !dialOK(config.DefaultOTLPAddr) || url != "http://127.0.0.1:4319/" {
		t.Fatalf("after rewynd ui exited: OTLP answers %v, the dashboard reports %q; want the core still running", dialOK(config.DefaultOTLPAddr), url)
	}

	code, out, _ = runUI(t, home, env)
	if code != 0 || out != want {
		t.Errorf("rewynd ui with the core running: exit %d, output %q; want 0 and %q", code, out, want)
	}
	if got := b.opened(t, 2); len(got) != 2 || got[1] != opening("http://127.0.0.1:4319/") {
		t.Errorf("the browser was asked to open %q, want http://127.0.0.1:4319/ twice", got)
	}
	code, out, _ = runUI(t, home, env, "--no-open")
	if code != 0 || out != want {
		t.Errorf("rewynd ui --no-open: exit %d, output %q; want 0 and %q", code, out, want)
	}
	if got := b.opened(t, 0); len(got) != 2 {
		t.Errorf("after rewynd ui twice and rewynd ui --no-open once, the browser was asked to open %q", got)
	}
	if n := startupLines(); n != 1 {
		t.Errorf("core.log has %d startup lines after rewynd ui ran three times, want 1: a second core started", n)
	}
}

// TestUIRefusesACoreItStartedWithoutTheDashboard is AC-4 with the real core rewynd ui starts: with
// REWYND_UI_ADDR=off, or with the dashboard's port held by another program, the core starts and
// records without a dashboard, and rewynd ui exits 1 with REQ-002 criterion 5's message, opening
// nothing.
func TestUIRefusesACoreItStartedWithoutTheDashboard(t *testing.T) {
	for _, tc := range []struct {
		name, uiAddr, port, logs string
	}{
		{"REWYND_UI_ADDR=off", "off", "4319", " — dashboard disabled — db "},
		{"the dashboard's port held by another program", "", "", "rewynd: dashboard disabled ("},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.uiAddr == "" {
				tc.uiAddr = fakeDashboard(t, func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, "<!doctype html><title>another dev server</title>")
				})
				_, tc.port, _ = net.SplitHostPort(tc.uiAddr)
			}
			home := filepath.Join(t.TempDir(), "rewynd")
			b, browserEnv := newBrowser(t, "open-url")
			code, out, _ := runUI(t, home, append(autoStartedCore(t, true), browserEnv, "REWYND_UI_ADDR="+tc.uiAddr))
			if want := noDashboardError(tc.port); code != 1 || out != want {
				t.Errorf("exit %d, output %q; want 1 and %q", code, out, want)
			}
			if got := b.opened(t, 0); len(got) != 0 {
				t.Errorf("the browser was asked to open %q", got)
			}
			log, _ := os.ReadFile(filepath.Join(home, "core.log"))
			if !strings.Contains(string(log), tc.logs) || !dialOK(config.DefaultOTLPAddr) {
				t.Errorf("the core rewynd ui started is not recording without its dashboard; its log:\n%s", log)
			}
		})
	}
}

// TestUIWithTheCoreRunning is AC-2: with a core running, rewynd ui starts none, and prints and
// opens the URL its dashboard reports; --no-open prints it and opens nothing.
func TestUIWithTheCoreRunning(t *testing.T) {
	holdOTLPPort(t)
	addr := fakeDashboard(t, rewyndMeta)
	home := filepath.Join(t.TempDir(), "rewynd")
	b, browserEnv := newBrowser(t, "open-url")
	env := []string{browserEnv, "REWYND_UI_ADDR=" + addr}
	url := "http://" + addr + "/"

	code, out, _ := runUI(t, home, env)
	if want := "rewynd dashboard: " + url + "\n"; code != 0 || out != want {
		t.Errorf("rewynd ui: exit %d, output %q; want 0 and %q", code, out, want)
	}
	if got := b.opened(t, 1); len(got) != 1 || got[0] != opening(url) {
		t.Errorf("the browser was asked to open %q, want only %s", got, url)
	}
	code, out, _ = runUI(t, home, env, "--no-open")
	if want := "rewynd dashboard: " + url + "\n"; code != 0 || out != want {
		t.Errorf("rewynd ui --no-open: exit %d, output %q; want 0 and %q", code, out, want)
	}
	if got := b.opened(t, 0); len(got) != 1 {
		t.Errorf("after rewynd ui and rewynd ui --no-open, the browser was asked to open %q", got)
	}
	if exists(home) {
		t.Errorf("rewynd ui created %s: it started a core although one was running", home)
	}
}

// TestUIRefusesACoreWithoutTheDashboard is AC-4: when the core answers OTLP but no rewynd dashboard
// answers its address within 3 s, rewynd ui exits 1 with REQ-002 criterion 5's message, naming the
// port it expected the dashboard on, and opens nothing. With REWYND_UI_ADDR=off there is nothing
// to wait for.
func TestUIRefusesACoreWithoutTheDashboard(t *testing.T) {
	holdOTLPPort(t)
	for _, tc := range []struct {
		name, uiAddr string
		answer       http.HandlerFunc // nil: nothing listens there
	}{
		{name: "a core older than the dashboard: nothing answers"},
		{name: "another program holds the port", answer: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "<!doctype html><title>another dev server</title>")
		}},
		{name: "another program answers meta for another product", answer: func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"product":"grafana","ui_url":"http://%s/"}`, r.Host)
		}},
		{name: "REWYND_UI_ADDR=off", uiAddr: "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			port := "4319"
			if tc.uiAddr == "" {
				tc.uiAddr = unusedAddr(t)
				if tc.answer != nil {
					tc.uiAddr = fakeDashboard(t, tc.answer)
				}
				_, port, _ = net.SplitHostPort(tc.uiAddr)
			}
			home := filepath.Join(t.TempDir(), "rewynd")
			b, browserEnv := newBrowser(t, "open-url")
			code, out, took := runUI(t, home, []string{browserEnv, "REWYND_UI_ADDR=" + tc.uiAddr})
			if want := noDashboardError(port); code != 1 || out != want {
				t.Errorf("exit %d, output %q; want 1 and %q", code, out, want)
			}
			if tc.uiAddr != "off" && (took < probeWait-probeInterval || took > 15*time.Second) {
				t.Errorf("rewynd ui gave up after %v; it should ask for 3 s, then stop", took)
			}
			if got := b.opened(t, 0); len(got) != 0 {
				t.Errorf("the browser was asked to open %q", got)
			}
			if exists(home) {
				t.Errorf("rewynd ui created %s: it started a core although one was running", home)
			}
		})
	}
}

// TestUIDeepLinks is AC-5: --path opens that page of the dashboard, a request's detail or the load
// view, with its query.
func TestUIDeepLinks(t *testing.T) {
	holdOTLPPort(t)
	addr := fakeDashboard(t, rewyndMeta)
	for _, path := range []string{
		"/",
		"/requests/6928a80f",
		"/requests/6928a80f1c2b4e0d9a7f3b5c8e1d2a4f",
		"/load",
		"/load?service=billing&service=gateway&last=100",
		"/?status=5xx&q=api%2Forders",
	} {
		t.Run(path, func(t *testing.T) {
			b, browserEnv := newBrowser(t, "open-url")
			url := "http://" + addr + path
			code, out, _ := runUI(t, filepath.Join(t.TempDir(), "rewynd"), []string{browserEnv, "REWYND_UI_ADDR=" + addr}, "--path", path)
			if want := "rewynd dashboard: " + url + "\n"; code != 0 || out != want {
				t.Errorf("exit %d, output %q; want 0 and %q", code, out, want)
			}
			if got := b.opened(t, 1); len(got) != 1 || got[0] != opening(url) {
				t.Errorf("the browser was asked to open %q, want only %s", got, url)
			}
		})
	}
}

// TestUIRefusesAnInvalidPath is AC-5 and threat T13: a --path that is not a dashboard page is
// refused before anything runs, so neither a core nor a browser starts, and no shell ever sees it.
func TestUIRefusesAnInvalidPath(t *testing.T) {
	for _, path := range []string{
		"/;rm -rf ~",
		"/requests/6928a80f;id",
		"$(touch pwned)",
		"/load?x=$(touch pwned)",
		"/load?x=`touch pwned`",
		"/load && touch pwned",
		"/load\ntouch pwned",
		"//evil.example/",
		"http://evil.example/",
		"/requests/../../etc/passwd",
		"/load#x",
	} {
		t.Run(path, func(t *testing.T) {
			dir, home := t.TempDir(), filepath.Join(t.TempDir(), "rewynd")
			b, browserEnv := newBrowser(t, "open-url")
			code, out := runRewynd(t, dir, []string{"REWYND_HOME=" + home, browserEnv}, "ui", "--path", path)
			want := fmt.Sprintf("error: --path %q is not a dashboard page: use /requests/<id> or /load, optionally followed by ?<query>\n", path)
			if code != 1 || out != want {
				t.Errorf("exit %d, output %q; want 1 and %q", code, out, want)
			}
			if got := b.opened(t, 0); len(got) != 0 {
				t.Errorf("the browser was asked to open %q", got)
			}
			if exists(home) || exists(filepath.Join(dir, "pwned")) {
				t.Errorf("something ran: %s exists %v, %s exists %v", home, exists(home), filepath.Join(dir, "pwned"), exists(filepath.Join(dir, "pwned")))
			}
		})
	}
}

// TestDashboardPage: the --path rule of Technical Design §5.2, case by case.
func TestDashboardPage(t *testing.T) {
	for path, want := range map[string]bool{
		"/":                  true,
		"/requests/6928":     true,
		"/requests/6928a80f": true,
		"/requests/6928a80f1c2b4e0d9a7f3b5c8e1d2a4f": true,
		"/load":                          true,
		"/load?":                         true,
		"/load?service=billing&last=100": true,
		"/?status=5xx&q=a%20b._,-":       true,
		"/requests/692":                  false, // under 4 hex digits
		"/requests/6928a80f1c2b4e0d9a7f3b5c8e1d2a4f0": false, // over 32
		"/requests/6928A80F":                          false,
		"/requests/":                                  false,
		"/requests":                                   false,
		"/load/":                                      false,
		"/loads":                                      false,
		"/stats":                                      false,
		"requests/6928a80f":                           false,
		"":                                            false, // no --path is not an empty one; rewynd ui never checks ""
		"/load?q=a b":                                 false,
		"/load?q=<script>":                            false,
		"/load?q=a/b":                                 false,
		"/load?q='x'":                                 false,
		"/load?q=\"x\"":                               false,
		"/load?q=a;b":                                 false,
		"/load?q=a|b":                                 false,
		"/load#top":                                   false,
		"/load\n":                                     false,
		"/;rm -rf ~":                                  false,
		"//evil.example/":                             false,
		"/\\evil.example":                             false,
		"/requests/6928a80f/..":                       false,
	} {
		if got := dashboardPage.MatchString(path); got != want {
			t.Errorf("dashboardPage.MatchString(%q) = %v, want %v", path, got, want)
		}
	}
}

// TestUIRefusesANonLoopbackAddress: a REWYND_UI_ADDR off the loopback interface is refused as
// `rewynd serve` refuses it, before a core is started (NFR-001).
func TestUIRefusesANonLoopbackAddress(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rewynd")
	code, out, _ := runUI(t, home, []string{"REWYND_UI_ADDR=0.0.0.0:4319", "BROWSER=" + filepath.Join(t.TempDir(), "none")})
	if want := "error: REWYND_UI_ADDR \"0.0.0.0:4319\": the dashboard only binds a loopback address\n"; code != 1 || out != want {
		t.Errorf("exit %d, output %q; want 1 and %q", code, out, want)
	}
	if exists(home) {
		t.Errorf("rewynd ui created %s: it started a core for an address it refuses", home)
	}
}

// TestUIWithoutABrowser is AC-3: when no browser can be launched, rewynd ui prints the URL and
// "open this URL in your browser" and exits 0, and it never waits on a browser it did start.
func TestUIWithoutABrowser(t *testing.T) {
	holdOTLPPort(t)
	addr := fakeDashboard(t, rewyndMeta)
	url := "http://" + addr + "/"
	noBrowser := "rewynd dashboard: " + url + "\nopen this URL in your browser\n"

	t.Run("no opener on PATH", func(t *testing.T) {
		code, out, took := runUI(t, filepath.Join(t.TempDir(), "rewynd"), []string{"BROWSER=", "PATH=" + t.TempDir(), "REWYND_UI_ADDR=" + addr})
		if code != 0 || out != noBrowser {
			t.Errorf("exit %d after %v, output %q; want 0 and %q", code, took, out, noBrowser)
		}
	})
	t.Run("$BROWSER names a program that is not installed", func(t *testing.T) {
		code, out, took := runUI(t, filepath.Join(t.TempDir(), "rewynd"), []string{"BROWSER=rewynd-test-no-such-browser", "REWYND_UI_ADDR=" + addr})
		if code != 0 || out != noBrowser {
			t.Errorf("exit %d after %v, output %q; want 0 and %q", code, took, out, noBrowser)
		}
	})
	t.Run("a browser that keeps running", func(t *testing.T) {
		b, browserEnv := newBrowser(t, "open-url-and-stay")
		code, out, took := runUI(t, filepath.Join(t.TempDir(), "rewynd"), []string{browserEnv, "REWYND_UI_ADDR=" + addr})
		if want := "rewynd dashboard: " + url + "\n"; code != 0 || out != want || took > 10*time.Second {
			t.Errorf("exit %d after %v, output %q; want 0 and %q at once", code, took, out, want)
		}
		if got := b.opened(t, 1); len(got) != 1 || got[0] != opening(url) {
			t.Errorf("the browser was asked to open %q, want only %s", got, url)
		}
	})
}

// TestEnsureDaemonReportsWhetherItStartedTheCore: ensureDaemon starts a core when none answers and
// says so, and starts no second one while it runs.
func TestEnsureDaemonReportsWhetherItStartedTheCore(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rewynd") // removed only once the core has stopped
	env := autoStartedCore(t, false)
	t.Setenv("REWYND_HOME", home)
	t.Setenv("REWYND_UI_ADDR", "off")
	t.Setenv(helperEnv, "1") // the core ensureDaemon starts is this binary's stand-in
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	if started, err := ensureDaemon(); err != nil || !started {
		t.Fatalf("with no core: ensureDaemon() = %v, %v; want a core started", started, err)
	}
	if started, err := ensureDaemon(); err != nil || started {
		t.Errorf("with the core running: ensureDaemon() = %v, %v; want none started", started, err)
	}
}
