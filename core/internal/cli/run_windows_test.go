//go:build windows

package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
)

// Registered by a variable, not an init: run_test.go's init dispatches helpers, and every package
// variable is set before any init runs.
var _ = func() bool { helpers["console"] = consoleHelper; return true }()

// TestRunStartsCmdScript: rewynd run starts a command that resolves to a .cmd file on PATH, as
// npm does on Windows, from a folder whose path has a space, passes its arguments on and exits
// with its code (REQ-147).
func TestRunStartsCmdScript(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "my tools")
	writeFiles(t, bin, map[string]string{
		"fake-tool.cmd": "@echo off\r\n>\"%~dp0args.txt\" echo %*\r\nexit /b 7\r\n",
	})
	holdOTLPPort(t)

	code, out := runRewynd(t, "", []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")},
		"run", "fake-tool", "run", "dev")
	if code != 7 {
		t.Fatalf("rewynd run fake-tool exited with %d, want the script's 7\n%s", code, out)
	}
	args, err := os.ReadFile(filepath.Join(bin, "args.txt"))
	if err != nil {
		t.Fatalf("fake-tool.cmd did not run: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(args)); got != "run dev" {
		t.Errorf("fake-tool.cmd got arguments %q, want %q", got, "run dev")
	}
}

// TestRunCtrlC presses Ctrl+C on a console of its own: GenerateConsoleCtrlEvent reaches every
// process on a console, so it must not be the one go test runs on. The app gets the event from
// the console, flushes and exits; rewynd run waits for it, exits with its code and prints
// nothing. The core rewynd run started is detached, so it ignores the event and outlives that
// console, and `rewynd status` from another process reports it running (REQ-147, NFR-105).
func TestRunCtrlC(t *testing.T) {
	if dialOK(config.DefaultOTLPAddr) {
		t.Skipf("something already listens on %s; this test needs rewynd run to start its own core", config.DefaultOTLPAddr)
	}
	dir := t.TempDir()
	stop := filepath.Join(dir, "core.stop")
	t.Cleanup(func() {
		// Stop the stand-in core and let it release the port before the next test.
		_ = os.WriteFile(stop, nil, 0o644)
		for i := 0; i < 100 && dialOK(config.DefaultOTLPAddr); i++ {
			time.Sleep(50 * time.Millisecond)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	console := exec.CommandContext(ctx, testBinary(t), "console", dir)
	console.Env = append(os.Environ(), helperEnv+"=1", "REWYND_HOME="+t.TempDir(), coreStopEnv+"="+stop)
	if out, err := console.CombinedOutput(); err != nil {
		t.Fatalf("console helper: %v\n%s", err, out)
	}

	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return string(b)
	}
	if got := read("rewynd.exit"); got != "3" {
		t.Errorf("rewynd run exited with %s after Ctrl+C, want the app's 3: it must wait for the app\n%s", got, read("rewynd.out"))
	}
	if _, err := os.Stat(filepath.Join(dir, "child.stopped")); err != nil {
		t.Error("the app never received Ctrl+C")
	}
	if out := read("rewynd.out"); out != "" {
		t.Errorf("rewynd run printed %q after Ctrl+C, want nothing (no signal-forwarding error)", out)
	}
	if !dialOK(config.DefaultOTLPAddr) {
		t.Fatal("the core rewynd run started did not survive Ctrl+C and the end of its console")
	}
	if code, out := runRewynd(t, "", nil, "status"); code != 0 || !strings.Contains(out, "core: running") {
		t.Errorf("rewynd status from a new process exited with %d and printed %q, want the core running", code, out)
	}
}

// consoleHelper (console <dir>) moves to a new console, starts `rewynd run` there with an app that
// waits for Ctrl+C, presses Ctrl+C once the app is ready, and writes rewynd run's output and exit
// code into dir.
func consoleHelper(args []string) int {
	dir := args[0]
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	call := func(name string, a ...uintptr) error {
		if r, _, err := kernel32.NewProc(name).Call(a...); r == 0 {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	_ = call("FreeConsole") // fails harmlessly when this process has no console
	if err := call("AllocConsole"); err != nil {
		return fail(err)
	}
	// Ignoring Ctrl+C is inherited: make sure rewynd run and the app start out receiving it.
	if err := call("SetConsoleCtrlHandler", 0, 0); err != nil {
		return fail(err)
	}

	out, err := os.Create(filepath.Join(dir, "rewynd.out"))
	if err != nil {
		return fail(err)
	}
	defer out.Close()
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	rewynd := exec.Command(exe, "rewynd", "run", "--", exe, "wait-interrupt", dir)
	rewynd.Stdout, rewynd.Stderr = out, out
	if err := rewynd.Start(); err != nil {
		return fail(err)
	}
	done := make(chan struct{})
	go func() { _ = rewynd.Wait(); close(done) }()
	if !waitForFile(filepath.Join(dir, "child.ready"), 30*time.Second) {
		_ = rewynd.Process.Kill()
		<-done
		return fail(fmt.Errorf("the app under rewynd run did not start"))
	}

	// This process ignores the Ctrl+C it is about to press; everything else on the console gets it.
	const ctrlCEvent = 0
	if err := call("SetConsoleCtrlHandler", 0, 1); err != nil {
		return fail(err)
	}
	if err := call("GenerateConsoleCtrlEvent", ctrlCEvent, 0); err != nil {
		return fail(err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = rewynd.Process.Kill()
		<-done
		return fail(fmt.Errorf("rewynd run did not exit within 30s of Ctrl+C"))
	}
	code := strconv.Itoa(rewynd.ProcessState.ExitCode())
	if err := os.WriteFile(filepath.Join(dir, "rewynd.exit"), []byte(code), 0o644); err != nil {
		return fail(err)
	}
	return 0
}
