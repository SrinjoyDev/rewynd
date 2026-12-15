//go:build !windows

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestRunForwardsInterrupt: on macOS and Linux, rewynd run passes Ctrl+C on to the app, waits for
// it to flush and exit, and exits with its code.
func TestRunForwardsInterrupt(t *testing.T) {
	holdOTLPPort(t)
	dir := t.TempDir()
	cmd := exec.Command(testBinary(t), "rewynd", "run", "--", testBinary(t), "wait-interrupt", dir)
	cmd.Env = append(os.Environ(), helperEnv+"=1", "REWYND_HOME="+t.TempDir())
	// A session of its own has no terminal, even when the tests run in one, so the app gets the
	// Ctrl+C below only if rewynd run forwards it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if !waitForFile(filepath.Join(dir, "child.ready"), 30*time.Second) {
		_ = cmd.Process.Kill()
		t.Fatalf("the app under rewynd run did not start\n%s", out.String())
	}

	// Only rewynd run is signalled, so the app sees Ctrl+C only if rewynd run forwards it.
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 3 {
		t.Fatalf("rewynd run exited with %d (%v) after Ctrl+C, want the app's 3\n%s", code, err, out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "child.stopped")); err != nil {
		t.Error("the app never received the forwarded Ctrl+C")
	}
}

// TestForwardDecision: rewynd run forwards SIGTERM always, and Ctrl+C unless it is the first one
// and the terminal delivered it to the app as well (uv run's rule, astral-sh/uv#11009).
func TestForwardDecision(t *testing.T) {
	for _, tc := range []struct {
		name              string
		signal            os.Signal
		interrupts        int
		terminalDelivered bool
		want              bool
	}{
		{"first Ctrl+C the terminal also gave the app", os.Interrupt, 1, true, false},
		{"second Ctrl+C the terminal also gave the app", os.Interrupt, 2, true, true},
		{"Ctrl+C with no terminal, or from kill", os.Interrupt, 1, false, true},
		{"SIGTERM, which only rewynd run gets", syscall.SIGTERM, 0, false, true},
		{"SIGTERM after a Ctrl+C the terminal delivered", syscall.SIGTERM, 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := forward(tc.signal, tc.interrupts, tc.terminalDelivered); got != tc.want {
				t.Errorf("forward(%v, %d, %v) = %v, want %v", tc.signal, tc.interrupts, tc.terminalDelivered, got, tc.want)
			}
		})
	}
}
