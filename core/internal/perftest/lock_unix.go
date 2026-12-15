//go:build unix

package perftest

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// held is the lock file, open for as long as this process runs.
var held *os.File

// HoldMachine makes this test binary the only performance run on the machine until it exits: it
// takes an exclusive lock on $TMPDIR/rewynd-perf.lock, waiting while another holds it. `go test
// -tags perf ./internal/ui ./internal/store` runs the two packages' binaries at once, and one
// seeding 50,000 requests would distort the other's figures. The perf-tagged files of both
// packages call it from an init. It holds only in a binary `go test` runs, which passes
// -test.paniconexit0: a copy of the binary that a test runs as a helper must not wait for its parent.
func HoldMachine() {
	if held != nil || !slices.Contains(os.Args[1:], "-test.paniconexit0") {
		return
	}
	f, err := os.OpenFile(filepath.Join(os.TempDir(), "rewynd-perf.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "perftest: the machine lock:", err)
		os.Exit(1)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintln(os.Stderr, "perftest: waiting for another performance run on this machine to finish")
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			fmt.Fprintln(os.Stderr, "perftest: the machine lock:", err)
			os.Exit(1)
		}
	}
	held = f
}
