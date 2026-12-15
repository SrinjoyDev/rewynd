//go:build linux

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// countInterruptsJS is the Node app for TestRunCtrlCInATerminalReachesTheAppOnce: the
// count-interrupts helper's behaviour, in JavaScript.
const countInterruptsJS = `
const fs = require('node:fs');
const path = require('node:path');
const dir = process.argv[1];
let interrupts = 0;
process.on('SIGINT', () => {
  if (interrupts++ === 0) {
    setTimeout(() => {
      fs.writeFileSync(path.join(dir, 'interrupts'), String(interrupts));
      process.exit(3);
    }, 1000);
  }
});
fs.writeFileSync(path.join(dir, 'child.ready'), '');
setInterval(() => {}, 1000);
`

// TestRunCtrlCInATerminalReachesTheAppOnce: one Ctrl+C typed in the terminal reaches the app under
// rewynd run once. The terminal sends it to rewynd run and the app alike, so rewynd run must not
// forward it as well; apps such as uvicorn take a second Ctrl+C as "exit now". The app then exits
// in its own time, with its own code.
func TestRunCtrlCInATerminalReachesTheAppOnce(t *testing.T) {
	apps := map[string]func(dir string) []string{
		"go": func(dir string) []string { return []string{testBinary(t), "count-interrupts", dir} },
		"node": func(dir string) []string {
			return []string{"node", "-e", countInterruptsJS, dir}
		},
	}
	for name, app := range apps {
		t.Run(name, func(t *testing.T) {
			if name == "node" {
				if _, err := exec.LookPath("node"); err != nil {
					if os.Getenv("CI") != "" {
						t.Fatal("node is not on PATH; every CI runner has it, so this test must run there")
					}
					t.Skip("node is not installed")
				}
			}
			holdOTLPPort(t)
			dir := t.TempDir()
			ptmx, tty := openPTY(t)

			cmd := exec.Command(testBinary(t), append([]string{"rewynd", "run", "--"}, app(dir)...)...)
			cmd.Dir = t.TempDir() // no node_modules/@rewynd/shim above it, so Node runs bare
			// TERM=dumb: nothing behind this pty answers the colour query a terminal answers at
			// once, which lipgloss would otherwise wait 5 s for.
			cmd.Env = append(os.Environ(), helperEnv+"=1", "REWYND_HOME="+t.TempDir(), "TERM=dumb")
			cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
			// rewynd run leads a session whose controlling terminal is the pty, so its process
			// group, which the app joins, is the terminal's foreground group.
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			tty.Close()
			screen := readAll(ptmx)
			if !waitForFile(filepath.Join(dir, "child.ready"), 30*time.Second) {
				_ = cmd.Process.Kill()
				t.Fatalf("the app under rewynd run did not start\n%s", screen())
			}

			if _, err := ptmx.Write([]byte{0x03}); err != nil { // Ctrl+C, as typed
				t.Fatal(err)
			}
			err := cmd.Wait()
			if code := cmd.ProcessState.ExitCode(); code != 3 {
				t.Fatalf("rewynd run exited with %d (%v) after Ctrl+C, want the app's 3\n%s", code, err, screen())
			}
			got, err := os.ReadFile(filepath.Join(dir, "interrupts"))
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := strconv.Atoi(string(got)); n != 1 {
				t.Errorf("one Ctrl+C reached the app %s times, want once\n%s", got, screen())
			}
		})
	}
}

// openPTY opens a new pseudo-terminal: ptmx is the side a person types into, tty the terminal a
// command runs on.
func openPTY(t *testing.T) (ptmx, tty *os.File) {
	t.Helper()
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ptmx.Close() })
	if err := unix.IoctlSetPointerInt(int(ptmx.Fd()), unix.TIOCSPTLCK, 0); err != nil { // unlockpt
		t.Fatal(err)
	}
	n, err := unix.IoctlGetUint32(int(ptmx.Fd()), unix.TIOCGPTN) // ptsname
	if err != nil {
		t.Fatal(err)
	}
	tty, err = os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return ptmx, tty
}

// readAll keeps reading what the terminal shows, so the command never blocks writing to it, and
// returns a function giving everything shown so far.
func readAll(ptmx *os.File) func() string {
	var mu sync.Mutex
	var shown bytes.Buffer
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			mu.Lock()
			shown.Write(buf[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return shown.String()
	}
}
