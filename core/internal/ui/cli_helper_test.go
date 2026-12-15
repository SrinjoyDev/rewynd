package ui_test

import (
	"fmt"
	"os"

	"github.com/SrinjoyDev/rewynd/core/internal/cli"
)

// The load API's equality tests compare it with the real `rewynd stats` (REWYND-014). Package ui
// cannot import the CLI, which imports it through the daemon, but this external test package
// can: when the test binary is re-run with REWYND_UI_TEST_CLI=1, it is rewynd, exactly as
// cmd/rewynd's main runs it. It is an init, so package ui keeps its TestMain free.
func init() {
	if os.Getenv("REWYND_UI_TEST_CLI") != "1" {
		return
	}
	if err := cli.Execute("0.0.0-uitest"); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	os.Exit(0)
}
