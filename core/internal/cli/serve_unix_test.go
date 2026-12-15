//go:build !windows

package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
)

// TestServeServesTheDashboardOnItsDefaultAddress is AC-1 with no dashboard flags: GET
// http://127.0.0.1:4319/ answers 200 with the dashboard's HTML, meta reports the version
// `rewynd version` prints, and the startup line names the URL.
func TestServeServesTheDashboardOnItsDefaultAddress(t *testing.T) {
	skipIfListening(t, config.DefaultUIAddr)
	s := startServe(t, nil)
	if !strings.Contains(s.startup, " — dashboard http://127.0.0.1:4319/ — db ") {
		t.Errorf("startup line = %q", s.startup)
	}
	res, body := httpGet(t, "http://127.0.0.1:4319/")
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
		t.Fatalf("GET / = %d %.80q", res.StatusCode, body)
	}
	_, version := runRewynd(t, t.TempDir(), nil, "version")
	if meta := dashboardMeta(t, "127.0.0.1:4319"); "rewynd "+meta["version"].(string)+"\n" != version {
		t.Errorf("meta version %q, but rewynd version prints %q", meta["version"], version)
	}
	if res, _ := httpGet(t, "http://"+s.addr+"/v1/nothing"); res.StatusCode != http.StatusNotFound {
		t.Errorf("OTLP/HTTP other path = %d, want 404", res.StatusCode)
	}
	if status := postEmptyExport(t, s.addr); status != http.StatusOK {
		t.Errorf("POST /v1/traces = %d", status)
	}
}

// TestServeTakesTheDashboardAddressFromTheEnvironment is AC-1: REWYND_UI_ADDR moves the dashboard,
// and nothing listens on 4319.
func TestServeTakesTheDashboardAddressFromTheEnvironment(t *testing.T) {
	skipIfListening(t, config.DefaultUIAddr)
	moved := freeAddr(t, "127.0.0.1")
	s := startServe(t, []string{"REWYND_UI_ADDR=" + moved})
	if res, _ := httpGet(t, "http://"+moved+"/"); res.StatusCode != http.StatusOK {
		t.Errorf("GET / on %s = %d", moved, res.StatusCode)
	}
	if listening(config.DefaultUIAddr) {
		t.Errorf("something listens on %s although REWYND_UI_ADDR=%s", config.DefaultUIAddr, moved)
	}
	if !strings.Contains(s.startup, " — dashboard http://"+moved+"/ — ") {
		t.Errorf("startup line = %q", s.startup)
	}
}

// TestServeWithoutTheDashboard is AC-1: --no-ui, and REWYND_UI_ADDR=off with no flags, bind
// nothing on the dashboard's port, ingest still works, and the startup line reads "dashboard
// disabled".
func TestServeWithoutTheDashboard(t *testing.T) {
	skipIfListening(t, config.DefaultUIAddr)
	for name, run := range map[string]func() *serving{
		"--no-ui":             func() *serving { return startServe(t, nil, "--no-ui") },
		"REWYND_UI_ADDR=off":  func() *serving { return startServe(t, []string{"REWYND_UI_ADDR=off"}) },
		"--no-ui and an addr": func() *serving { return startServe(t, []string{"REWYND_UI_ADDR=127.0.0.1:4319"}, "--no-ui") },
	} {
		s := run()
		if !strings.Contains(s.startup, " — dashboard disabled — db ") {
			t.Errorf("%s: startup line = %q", name, s.startup)
		}
		if listening(config.DefaultUIAddr) {
			t.Errorf("%s: something listens on %s", name, config.DefaultUIAddr)
		}
		if status := postEmptyExport(t, s.addr); status != http.StatusOK {
			t.Errorf("%s: POST /v1/traces = %d", name, status)
		}
		s.stop()
	}
}

// TestServeUIAddrOverridesTheEnvironment is AC-1: an explicit --ui-addr wins over REWYND_UI_ADDR,
// whether the variable turns the dashboard off or names another address.
func TestServeUIAddrOverridesTheEnvironment(t *testing.T) {
	flag, fromEnv := freeAddr(t, "127.0.0.1"), freeAddr(t, "127.0.0.1")
	for _, env := range []string{"REWYND_UI_ADDR=off", "REWYND_UI_ADDR=" + fromEnv} {
		s := startServe(t, []string{env}, "--ui-addr", flag)
		if res, _ := httpGet(t, "http://"+flag+"/api/v1/head"); res.StatusCode != http.StatusOK {
			t.Errorf("%s --ui-addr %s: head = %d", env, flag, res.StatusCode)
		}
		if listening(fromEnv) {
			t.Errorf("%s --ui-addr %s: something listens on %s", env, flag, fromEnv)
		}
		s.stop()
	}
}

// TestServeAcceptsLoopbackDashboardAddresses is AC-2's accepted half: 127.0.0.0/8, [::1] and
// localhost, which binds 127.0.0.1.
func TestServeAcceptsLoopbackDashboardAddresses(t *testing.T) {
	v4 := freeAddr(t, "127.0.0.2")
	_, port, _ := net.SplitHostPort(freeAddr(t, "127.0.0.1"))
	for _, tc := range []struct{ flag, url string }{
		{v4, "http://" + v4 + "/"},
		{"localhost:" + port, "http://127.0.0.1:" + port + "/"},
		{freeAddr(t, "::1"), ""},
	} {
		s := startServe(t, nil, "--ui-addr", tc.flag)
		url := tc.url
		if url == "" {
			url = "http://" + tc.flag + "/"
		}
		if !strings.Contains(s.startup, " — dashboard "+url+" — ") {
			t.Errorf("--ui-addr %s: startup line = %q, want the dashboard at %s", tc.flag, s.startup, url)
		}
		if res, _ := httpGet(t, url+"api/v1/head"); res.StatusCode != http.StatusOK {
			t.Errorf("--ui-addr %s: head = %d", tc.flag, res.StatusCode)
		}
		s.stop()
	}
}

// TestServeRefusesANonLoopbackDashboard is AC-2 (NFR-001): a dashboard address off the loopback
// interface makes `rewynd serve` exit non-zero with the loopback error, having bound nothing and
// created nothing. The OTLP ports are held, so a bind attempt would have failed differently.
func TestServeRefusesANonLoopbackDashboard(t *testing.T) {
	held := holdAddr(t)
	for _, tc := range []struct {
		env  []string
		args []string
		want string
	}{
		{nil, []string{"--ui-addr", "0.0.0.0:4319"}, `error: --ui-addr "0.0.0.0:4319": the dashboard only binds a loopback address`},
		{nil, []string{"--ui-addr", "192.168.1.20:4319"}, `error: --ui-addr "192.168.1.20:4319": the dashboard only binds a loopback address`},
		{nil, []string{"--ui-addr", ":4319"}, `error: --ui-addr ":4319": the dashboard only binds a loopback address`},
		{nil, []string{"--ui-addr", "::"}, `error: --ui-addr "::": the dashboard only binds a loopback address`},
		{nil, []string{"--ui-addr", "[::]:4319"}, `error: --ui-addr "[::]:4319": the dashboard only binds a loopback address`},
		{nil, []string{"--ui-addr", "example.com:4319"}, `error: --ui-addr "example.com:4319": the dashboard only binds a loopback address`},
		{nil, []string{"--ui-addr="}, `error: --ui-addr "": the dashboard only binds a loopback address`},
		{[]string{"REWYND_UI_ADDR=0.0.0.0:4319"}, nil, `error: REWYND_UI_ADDR "0.0.0.0:4319": the dashboard only binds a loopback address`},
		{[]string{"REWYND_UI_ADDR=dev.example:4319"}, nil, `error: REWYND_UI_ADDR "dev.example:4319": the dashboard only binds a loopback address`},
		{nil, []string{"--ui-addr", "127.0.0.1:4319", "--no-ui"}, "error: if any flags in the group [ui-addr no-ui] are set none of the others can be; [no-ui ui-addr] were all set"},
	} {
		home := filepath.Join(t.TempDir(), "never")
		env := append([]string{"REWYND_HOME=" + home, "REWYND_DB="}, tc.env...)
		args := append([]string{"serve", "--addr", held, "--grpc-addr", held}, tc.args...)
		code, out := runRewynd(t, t.TempDir(), env, args...)
		if code == 0 || !strings.HasPrefix(out, tc.want+"\n") {
			t.Errorf("rewynd %s with %v: exit %d, output %q; want non-zero and %q", strings.Join(args, " "), tc.env, code, out, tc.want)
		}
		if _, err := os.Stat(home); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("rewynd %s: the refused start created %s", strings.Join(args, " "), home)
		}
	}
}

// TestServeAssetsDirIsADevelopmentAid: REWYND_UI_ASSETS_DIR serves the dashboard from disk, and a
// directory that does not exist is refused at once.
func TestServeAssetsDirIsADevelopmentAid(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"index.html": "<!doctype html><title>watch build</title>\n", "assets/app-1.js": "export {};\n"})
	ui := freeAddr(t, "127.0.0.1")
	startServe(t, []string{"REWYND_UI_ASSETS_DIR=" + dir}, "--ui-addr", ui)
	if _, body := httpGet(t, "http://"+ui+"/"); body != "<!doctype html><title>watch build</title>\n" {
		t.Errorf("GET / = %q, want the directory's index.html", body)
	}
	if res, body := httpGet(t, "http://"+ui+"/assets/app-1.js"); res.StatusCode != http.StatusOK || body != "export {};\n" {
		t.Errorf("GET /assets/app-1.js = %d %q", res.StatusCode, body)
	}

	missing := filepath.Join(dir, "missing")
	code, out := runRewynd(t, t.TempDir(), []string{"REWYND_UI_ASSETS_DIR=" + missing}, "serve", "--ui-addr", ui)
	if code == 0 || out != "error: REWYND_UI_ASSETS_DIR="+missing+" is not a directory\n" {
		t.Errorf("a missing assets directory: exit %d, %q", code, out)
	}
}

// serving is a `rewynd serve` process started by startServe.
type serving struct {
	addr    string // its OTLP/HTTP address
	startup string // its startup line
	stop    func() string
}

// startServe runs `rewynd serve args...` as a process of its own on free OTLP ports, under a
// fresh REWYND_HOME and env, and waits for its startup line. stop interrupts it, as Ctrl+C
// does, and returns all it wrote to stderr; the test's cleanup calls it too.
func startServe(t *testing.T, env []string, args ...string) *serving {
	t.Helper()
	addr := freeAddr(t, "127.0.0.1")
	cmd := exec.Command(testBinary(t), append([]string{"rewynd", "serve", "--addr", addr, "--grpc-addr", freeAddr(t, "127.0.0.1")}, args...)...)
	cmd.Env = append(append(os.Environ(), helperEnv+"=1", "REWYND_HOME="+filepath.Join(t.TempDir(), "rewynd"),
		"REWYND_DB=", "REWYND_UI_ADDR=", "REWYND_UI_ASSETS_DIR=", "REWYND_MAX_REQUESTS="), env...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logged strings.Builder
	startup := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			mu.Lock()
			logged.WriteString(sc.Text() + "\n")
			mu.Unlock()
			if strings.HasPrefix(sc.Text(), "rewynd core listening on ") {
				startup <- sc.Text()
			}
		}
	}()
	var once sync.Once
	s := &serving{addr: addr}
	s.stop = func() string {
		once.Do(func() {
			_ = cmd.Process.Signal(os.Interrupt)
			<-done
			_ = cmd.Wait()
		})
		mu.Lock()
		defer mu.Unlock()
		return logged.String()
	}
	t.Cleanup(func() { s.stop() })
	select {
	case s.startup = <-startup:
	case <-done:
		t.Fatalf("rewynd serve %s exited before serving:\n%s", strings.Join(args, " "), s.stop())
	case <-time.After(10 * time.Second):
		t.Fatalf("rewynd serve %s printed no startup line:\n%s", strings.Join(args, " "), s.stop())
	}
	return s
}

// freeAddr is a free port on host, as host:port.
func freeAddr(t *testing.T, host string) string {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// holdAddr listens on a free port until the test ends and returns its address.
func holdAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

func listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func skipIfListening(t *testing.T, addr string) {
	t.Helper()
	if listening(addr) {
		t.Skipf("%s is in use by another program", addr)
	}
}

func httpGet(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func dashboardMeta(t *testing.T, uiAddr string) map[string]any {
	t.Helper()
	_, body := httpGet(t, "http://"+uiAddr+"/api/v1/meta")
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("meta: %v: %s", err, body)
	}
	return m
}

// postEmptyExport posts an empty OTLP trace export, which the receiver accepts.
func postEmptyExport(t *testing.T, addr string) int {
	t.Helper()
	res, err := http.Post("http://"+addr+"/v1/traces", "application/x-protobuf", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}
