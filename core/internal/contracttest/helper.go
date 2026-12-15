package contracttest

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Command re-executes the running test binary as a helper process: the package's TestMain sees
// helperVar=1 and acts as rewynd (the CLI, or `rewynd mcp`), so a golden is the output of the
// real command in its own process. The environment is the caller's without any REWYND_ or OTEL_
// variable, so neither the developer's recording nor their settings leak in, plus REWYND_HOME
// and REWYND_DB pointing at the test's own directory and database.
func Command(ctx context.Context, t testing.TB, helperVar, home, db string, args ...string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("contracttest: locate test binary: %v", err)
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = []string{helperVar + "=1", "REWYND_HOME=" + home, "REWYND_DB=" + db}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if u := strings.ToUpper(k); strings.HasPrefix(u, "REWYND_") || strings.HasPrefix(u, "OTEL_") || u == strings.ToUpper(helperVar) {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	return cmd
}
