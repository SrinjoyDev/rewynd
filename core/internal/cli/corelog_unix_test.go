//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
)

// TestAutoStartedCoreWritesCoreLog is AC-10 (TD-17): the core ensureDaemon starts writes its
// stderr to <DataDir>/core.log, created 0600, appended to, and started over once above 1 MiB. The
// core inherits REWYND_UI_ADDR, so REWYND_UI_ADDR=off reaches it.
func TestAutoStartedCoreWritesCoreLog(t *testing.T) {
	if listening(config.DefaultOTLPAddr) {
		t.Skipf("%s is in use, so ensureDaemon would start no core", config.DefaultOTLPAddr)
	}
	setUmask(t)
	big := strings.Repeat("an old line\n", (1<<20)/12+1) // just over 1 MiB
	for _, tc := range []struct {
		name, before, keep string
	}{
		{"no log yet", "", ""},
		{"a small log is appended to", "an earlier core's line\n", "an earlier core's line\n"},
		{"a log over 1 MiB starts over", big, ""},
	} {
		home := filepath.Join(t.TempDir(), "rewynd")
		logPath := filepath.Join(home, "core.log")
		if tc.before != "" {
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(logPath, []byte(tc.before), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		stop := filepath.Join(t.TempDir(), "stop")
		t.Setenv("REWYND_HOME", home)
		t.Setenv("REWYND_UI_ADDR", "off")
		t.Setenv(helperEnv, "1") // the core ensureDaemon starts is this binary's stand-in
		t.Setenv(coreStopEnv, stop)
		if started, err := ensureDaemon(); err != nil || !started {
			t.Fatalf("%s: ensureDaemon() = %v, %v; want a core started", tc.name, started, err)
		}
		want := tc.keep + "stand-in core listening on " + config.DefaultOTLPAddr + " with REWYND_UI_ADDR=off\n"
		var got []byte
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if got, _ = os.ReadFile(logPath); string(got) == want {
				break
			}
		}
		if string(got) != want {
			t.Errorf("%s: core.log holds %d bytes ending %q, want %q", tc.name, len(got), tail(string(got)), want)
		}
		if fi, err := os.Stat(logPath); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: core.log mode %v (%v), want 0600", tc.name, fi.Mode().Perm(), err)
		}
		if err := os.WriteFile(stop, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); listening(config.DefaultOTLPAddr) && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func tail(s string) string {
	if len(s) > 80 {
		return s[len(s)-80:]
	}
	return s
}
