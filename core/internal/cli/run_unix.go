//go:build !windows

package cli

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

// relaySignals forwards Ctrl+C and SIGTERM to the child, so the app can flush its spans and exit
// in its own time while rewynd run waits for it. A Ctrl+C typed in the terminal already reaches
// the child when the child is in rewynd run's process group and that group is the terminal's
// foreground group, so the first such Ctrl+C is not forwarded: the app would see it twice, and
// some apps, uvicorn among them, take a second Ctrl+C as "exit now". A second Ctrl+C, a Ctrl+C the
// terminal cannot have delivered, and SIGTERM are forwarded. This is the rule uv run follows
// (astral-sh/uv#11009). stop ends the relay.
func relaySignals(child *os.Process) (stop func()) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		interrupts := 0
		for s := range sigs {
			if s == os.Interrupt {
				interrupts++
			}
			if forward(s, interrupts, s == os.Interrupt && terminalDelivers(child.Pid)) {
				_ = child.Signal(s)
			}
		}
	}()
	return func() { signal.Stop(sigs) }
}

// forward reports whether rewynd run forwards s to the child, when s is the interrupts-th Ctrl+C
// so far and terminalDelivered says the terminal delivered it to the child as well.
func forward(s os.Signal, interrupts int, terminalDelivered bool) bool {
	return s != os.Interrupt || interrupts > 1 || !terminalDelivered
}

// terminalDelivers reports whether a Ctrl+C typed in rewynd run's terminal reaches the child pid
// too: the child is in rewynd run's process group, and that group is the terminal's foreground
// group. With no controlling terminal it reports false.
func terminalDelivers(pid int) bool {
	tty, err := unix.Open("/dev/tty", unix.O_RDONLY|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(tty)
	foreground, err := unix.IoctlGetInt(tty, unix.TIOCGPGRP)
	if err != nil {
		return false
	}
	group, err := unix.Getpgid(pid)
	return err == nil && group == unix.Getpgrp() && group == foreground
}
