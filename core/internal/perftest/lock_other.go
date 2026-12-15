//go:build !unix

package perftest

// HoldMachine does nothing here: the performance checks run on Linux (lock_unix.go).
func HoldMachine() {}
