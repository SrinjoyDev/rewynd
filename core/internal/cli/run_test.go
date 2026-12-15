package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/daemon"
)

// helperEnv marks a run of this test binary as one of the helpers below rather than the tests:
// rewynd itself, the command rewynd run starts, or the core rewynd run starts. The tests run
// `rewynd run` end to end that way, as a real process with a real exit code.
const helperEnv = "REWYND_TEST_HELPER"

// coreStopEnv names the file whose existence stops the stand-in core.
const coreStopEnv = "REWYND_TEST_CORE_STOP"

// realCoreEnv, set to 1, makes the core ensureDaemon starts the real one instead of the stand-in.
const realCoreEnv = "REWYND_TEST_CORE_REAL"

var helpers = map[string]func(args []string) int{
	// rewynd <args>: the CLI, exactly as cmd/rewynd/main.go runs it.
	"rewynd": func(args []string) int {
		root := newRoot("test")
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		return 0
	},
	// exit <code>: a command that exits with the given code.
	"exit": func(args []string) int {
		code, _ := strconv.Atoi(args[0])
		return code
	},
	// wait-interrupt <dir>: an app that, on Ctrl+C, takes a moment to flush, then exits with 3.
	"wait-interrupt": func(args []string) int {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, os.Interrupt)
		if err := os.WriteFile(filepath.Join(args[0], "child.ready"), nil, 0o644); err != nil {
			return 5
		}
		select {
		case <-sigs:
			time.Sleep(300 * time.Millisecond)
			if err := os.WriteFile(filepath.Join(args[0], "child.stopped"), nil, 0o644); err != nil {
				return 5
			}
			return 3
		case <-time.After(30 * time.Second):
			return 4
		}
	},
	// count-interrupts <dir>: an app that, after its first Ctrl+C, counts any more for a second,
	// writes the count to dir/interrupts, then exits with 3.
	"count-interrupts": func(args []string) int {
		sigs := make(chan os.Signal, 8)
		signal.Notify(sigs, os.Interrupt)
		if err := os.WriteFile(filepath.Join(args[0], "child.ready"), nil, 0o644); err != nil {
			return 5
		}
		select {
		case <-sigs:
		case <-time.After(30 * time.Second):
			return 4
		}
		interrupts := 1
		for more := time.After(time.Second); ; {
			select {
			case <-sigs:
				interrupts++
			case <-more:
				if err := os.WriteFile(filepath.Join(args[0], "interrupts"), []byte(strconv.Itoa(interrupts)), 0o644); err != nil {
					return 5
				}
				return 3
			}
		}
	},
	// serve: the stand-in core that ensureDaemon starts as `<rewynd> serve`. It holds the OTLP
	// address until the stop file appears, so a test can tell whether the core survived, and says
	// on stderr which dashboard address it inherited, so a test can tell where its output went.
	// With realCoreEnv set it is the real core instead, until the stop file appears.
	"serve": func([]string) int {
		if os.Getenv(realCoreEnv) == "1" {
			return realCore()
		}
		ln, err := net.Listen("tcp", config.DefaultOTLPAddr)
		if err != nil {
			return 1
		}
		fmt.Fprintf(os.Stderr, "stand-in core listening on %s with REWYND_UI_ADDR=%s\n", config.DefaultOTLPAddr, os.Getenv("REWYND_UI_ADDR"))
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); {
			if _, err := os.Stat(os.Getenv(coreStopEnv)); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		ln.Close()
		return 0
	},
}

// realCore runs the core as `rewynd serve` does with no flags, with its dashboard where
// REWYND_UI_ADDR puts it (none when it is off), until the stop file appears (2 min cap). Once it
// has stopped and closed its database it writes <stop file>.done.
func realCore() int {
	stop := os.Getenv(coreStopEnv)
	defer os.WriteFile(stop+".done", nil, 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(stop); err == nil {
				cancel()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	opts := daemon.Options{UI: true, UIAddr: config.UIAddr(), Version: "test"}
	if opts.UIAddr == config.UIOff {
		opts.UI, opts.UIAddr = false, ""
	}
	if err := daemon.Run(ctx, opts); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

// init runs a helper instead of the tests. It is an init rather than a TestMain because a package
// has only one TestMain, and this one is left to other tests in package cli.
func init() {
	if os.Getenv(helperEnv) != "1" || len(os.Args) < 2 {
		return
	}
	helper, ok := helpers[os.Args[1]]
	if !ok {
		fmt.Fprintln(os.Stderr, "unknown test helper", os.Args[1])
		os.Exit(2)
	}
	os.Exit(helper(os.Args[2:]))
}

// TestAppendImport is the regression test for REQ-146: the shim's --import must be a valid
// file: URL with no spaces, for Windows drive letters and for paths with a space on any OS.
func TestAppendImport(t *testing.T) {
	for _, tc := range []struct{ name, existing, path, want string }{
		{
			name: "windows drive letter and a space",
			path: `C:\Users\Jane Doe\app\node_modules\@rewynd\shim\src\register.mjs`,
			want: "--import file:///C:/Users/Jane%20Doe/app/node_modules/@rewynd/shim/src/register.mjs",
		},
		{
			name: "unix path with a space",
			path: "/home/jane/my app/node_modules/@rewynd/shim/src/register.mjs",
			want: "--import file:///home/jane/my%20app/node_modules/@rewynd/shim/src/register.mjs",
		},
		{
			name:     "existing NODE_OPTIONS kept, import after a single space",
			existing: "--max-old-space-size=4096",
			path:     "/home/jane/app/node_modules/@rewynd/shim/src/register.mjs",
			want:     "--max-old-space-size=4096 --import file:///home/jane/app/node_modules/@rewynd/shim/src/register.mjs",
		},
		{
			name:     "existing NODE_OPTIONS kept on windows",
			existing: "--max-old-space-size=4096",
			path:     `D:\work\shop\node_modules\@rewynd\shim\dist\register.mjs`,
			want:     "--max-old-space-size=4096 --import file:///D:/work/shop/node_modules/@rewynd/shim/dist/register.mjs",
		},
		{
			name: "windows network share",
			path: `\\wsl.localhost\Ubuntu\home\jane\app\node_modules\@rewynd\shim\src\register.mjs`,
			want: "--import file://wsl.localhost/Ubuntu/home/jane/app/node_modules/@rewynd/shim/src/register.mjs",
		},
		{
			name: "characters a URL path cannot hold",
			path: `/srv/50% "off"/#1/a?b/zoë\x/register.mjs`,
			want: "--import file:///srv/50%25%20%22off%22/%231/a%3Fb/zo%C3%AB%5Cx/register.mjs",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := appendImport(tc.existing, tc.path); got != tc.want {
				t.Errorf("appendImport(%q, %q)\n got %s\nwant %s", tc.existing, tc.path, got, tc.want)
			}
		})
	}
}

// TestChildEnvExportDelays: the child exports span and log batches every 200 ms when the user set
// no delay, and a delay the user set reaches the child untouched (REQ-106 criterion 1).
func TestChildEnvExportDelays(t *testing.T) {
	const bsp, blrp = "OTEL_BSP_SCHEDULE_DELAY", "OTEL_BLRP_SCHEDULE_DELAY"
	for _, tc := range []struct {
		name      string
		user      map[string]string // the user's own environment; a missing key is unset
		bsp, blrp string            // the one value the child must see
	}{
		{name: "neither set", bsp: "200", blrp: "200"},
		{name: "span delay set", user: map[string]string{bsp: "5000"}, bsp: "5000", blrp: "200"},
		{name: "log delay set", user: map[string]string{blrp: "1000"}, bsp: "200", blrp: "1000"},
		{name: "both set", user: map[string]string{bsp: "0", blrp: "30000"}, bsp: "0", blrp: "30000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{bsp, blrp} {
				t.Setenv(k, "") // restored after the test
				if v, ok := tc.user[k]; ok {
					os.Setenv(k, v)
				} else {
					os.Unsetenv(k)
				}
			}
			env := childEnv()
			for k, want := range map[string]string{bsp: tc.bsp, blrp: tc.blrp} {
				if got := envValues(env, k); len(got) != 1 || got[0] != want {
					t.Errorf("child env has %s = %q, want exactly [%q]", k, got, want)
				}
			}
		})
	}
}

// TestChildEnvDotnetSwitches: the child gets the three .NET automatic instrumentation switches as
// "true" when the user set none, and a value the user set reaches the child untouched (REQ-153).
func TestChildEnvDotnetSwitches(t *testing.T) {
	const (
		formatted = "OTEL_DOTNET_AUTO_LOGS_INCLUDE_FORMATTED_MESSAGE"
		sqlClient = "OTEL_DOTNET_AUTO_SQLCLIENT_SET_DBSTATEMENT_FOR_TEXT"
		efCore    = "OTEL_DOTNET_AUTO_ENTITYFRAMEWORKCORE_SET_DBSTATEMENT_FOR_TEXT"
	)
	for _, tc := range []struct {
		name string
		user map[string]string // the user's own environment; a missing key is unset
		want map[string]string // the one value the child must see
	}{
		{
			name: "none set",
			want: map[string]string{formatted: "true", sqlClient: "true", efCore: "true"},
		},
		{
			name: "formatted message turned off",
			user: map[string]string{formatted: "false"},
			want: map[string]string{formatted: "false", sqlClient: "true", efCore: "true"},
		},
		{
			name: "statement switches turned off",
			user: map[string]string{sqlClient: "false", efCore: "False"},
			want: map[string]string{formatted: "true", sqlClient: "false", efCore: "False"},
		},
		{
			name: "all set",
			user: map[string]string{formatted: "true", sqlClient: "0", efCore: "1"},
			want: map[string]string{formatted: "true", sqlClient: "0", efCore: "1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{formatted, sqlClient, efCore} {
				t.Setenv(k, "") // restored after the test
				if v, ok := tc.user[k]; ok {
					os.Setenv(k, v)
				} else {
					os.Unsetenv(k)
				}
			}
			env := childEnv()
			for k, want := range tc.want {
				if got := envValues(env, k); len(got) != 1 || got[0] != want {
					t.Errorf("child env has %s = %q, want exactly [%q]", k, got, want)
				}
			}
		})
	}
}

// envValues returns every value env gives key, in order.
func envValues(env []string, key string) []string {
	var vals []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			vals = append(vals, v)
		}
	}
	return vals
}

// TestRunExitsWithChildCode: `rewynd run` exits with the code its command exited with (REQ-147).
func TestRunExitsWithChildCode(t *testing.T) {
	holdOTLPPort(t)
	code, out := runRewynd(t, "", nil, "run", "--", testBinary(t), "exit", "7")
	if code != 7 {
		t.Fatalf("rewynd run exited with %d, want the child's 7\n%s", code, out)
	}
}

// TestRunNpmScriptFromPathWithSpace runs `rewynd run npm run dev` (npm.cmd on Windows) in a
// project whose path has a space, with NODE_OPTIONS already set. Node must load the shim from
// the --import URL rewynd run adds, in the app's own process, and keep the user's option
// (REQ-146, REQ-147). The shim here is a stand-in that only records where it was loaded.
func TestRunNpmScriptFromPathWithSpace(t *testing.T) {
	npm, err := exec.LookPath("npm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("npm is not on PATH; every CI runner has it, so this test must run there")
		}
		t.Skip("npm is not installed")
	}
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(npm), ".cmd") {
		t.Fatalf("npm resolves to %s; this test is meant to start npm.cmd", npm)
	}
	t.Logf("npm resolves to %s", npm)

	app := filepath.Join(t.TempDir(), "my app")
	shimLog, appLog := filepath.Join(app, "shim.log"), filepath.Join(app, "app.log")
	writeFiles(t, app, map[string]string{
		"package.json": `{"name": "my-app", "private": true, "scripts": {"dev": "node app.mjs"}}`,
		"app.mjs": `import { writeFileSync } from 'node:fs';
writeFileSync(process.env.REWYND_TEST_APP_LOG, process.env.NODE_OPTIONS ?? '');
`,
		"node_modules/@rewynd/shim/src/register.mjs": `import { appendFileSync } from 'node:fs';
import { basename } from 'node:path';
appendFileSync(process.env.REWYND_TEST_SHIM_LOG, basename(process.argv[1] ?? '') + '\n');
`,
	})
	holdOTLPPort(t)

	code, out := runRewynd(t, app, []string{
		"NODE_OPTIONS=--max-old-space-size=4096",
		"REWYND_TEST_SHIM_LOG=" + shimLog,
		"REWYND_TEST_APP_LOG=" + appLog,
		"npm_config_update_notifier=false",
	}, "run", "npm", "run", "dev")
	if code != 0 {
		t.Fatalf("rewynd run npm run dev exited with %d\n%s", code, out)
	}
	loaded, err := os.ReadFile(shimLog)
	if err != nil {
		t.Fatalf("the shim was never loaded: %v\n%s", err, out)
	}
	if !strings.Contains("\n"+string(loaded), "\napp.mjs\n") {
		t.Errorf("the shim was not loaded in the app's process; it was loaded for: %q", loaded)
	}
	nodeOptions, err := os.ReadFile(appLog)
	if err != nil {
		t.Fatalf("the app did not run: %v\n%s", err, out)
	}
	if want := "--max-old-space-size=4096 --import file:///"; !strings.HasPrefix(string(nodeOptions), want) ||
		!strings.Contains(string(nodeOptions), "/my%20app/node_modules/@rewynd/shim/src/register.mjs") {
		t.Errorf("app's NODE_OPTIONS = %q, want the user's option, one space, then the shim's file URL", nodeOptions)
	}
}

// runRewynd runs this test binary as `rewynd <args>` in dir with env added, and returns its exit
// code and combined output.
func runRewynd(t *testing.T, dir string, env []string, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, testBinary(t), append([]string{"rewynd"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), helperEnv+"=1", "REWYND_HOME="+t.TempDir()), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("rewynd %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

// holdOTLPPort makes the core look running, so rewynd run under test starts no core of its own.
// A core that is already running serves the same purpose.
func holdOTLPPort(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", config.DefaultOTLPAddr)
	if err != nil {
		if dialOK(config.DefaultOTLPAddr) {
			return
		}
		t.Fatalf("cannot listen on %s: %v", config.DefaultOTLPAddr, err)
	}
	t.Cleanup(func() { ln.Close() })
}

func testBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// waitForFile reports whether path appeared within d.
func waitForFile(path string, d time.Duration) bool {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
