//go:build windows

package cli

import (
	"os"
	"os/signal"
	"syscall"
)

// relaySignals forwards nothing on Windows: Go implements only Kill there, and the console
// already delivers Ctrl+C, and the close event, to every process attached to it, the child
// included. It still claims both, so that rewynd run waits for the child to flush and exit
// instead of being ended at once and handing back the prompt while the app is still writing.
// stop ends the claim.
func relaySignals(*os.Process) (stop func()) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	return func() { signal.Stop(sigs) }
}
