//go:build !windows

package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/stats"
)

// setUmask pins the umask to the common 022, under which a directory created 0755 is readable
// by every account on the machine. The tests then see the modes rewynd asks for.
func setUmask(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
}

func perm(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// Regression: before 0700, every CLI command created the data directory 0755 on first use.
func TestOpenStoreCreatesAPrivateDataDir(t *testing.T) {
	setUmask(t)
	home := filepath.Join(t.TempDir(), "rewynd")
	t.Setenv("REWYND_HOME", home)
	t.Setenv("REWYND_DB", "")
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Count(); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(home, "rewynd.sqlite")
	for path, want := range map[string]fs.FileMode{home: 0o700, db: 0o600, db + "-wal": 0o600, db + "-shm": 0o600} {
		if got := perm(t, path); got != want {
			t.Errorf("%s is %04o, want %04o", path, got, want)
		}
	}
	if err := saveBaseline("before", stats.Stats{Total: 1}, nil); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]fs.FileMode{filepath.Join(home, "snapshots"): 0o700, filepath.Join(home, "snapshots", "before.json"): 0o600} {
		if got := perm(t, path); got != want {
			t.Errorf("%s is %04o, want %04o", path, got, want)
		}
	}
}

// Only the daemon tightens. A CLI command run against an open data directory leaves every
// existing mode as it found it.
func TestCLINeverChangesModes(t *testing.T) {
	setUmask(t)
	home := filepath.Join(t.TempDir(), "rewynd")
	t.Setenv("REWYND_HOME", home)
	t.Setenv("REWYND_DB", "")
	db := filepath.Join(home, "rewynd.sqlite")
	snapshots := filepath.Join(home, "snapshots")
	before := filepath.Join(snapshots, "before.json")
	if err := os.MkdirAll(snapshots, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(before, []byte(`{"total":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	want := map[string]fs.FileMode{home: 0o755, db: 0o644, snapshots: 0o755, before: 0o644}
	for path, m := range want {
		if err := os.Chmod(path, m); err != nil {
			t.Fatal(err)
		}
	}

	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Count(); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := saveBaseline("before", stats.Stats{Total: 2}, nil); err != nil {
		t.Fatal(err)
	}
	// Rewriting a baseline writes a new file through a temporary file and a rename, so it is
	// 0600 like any file rewynd creates; nothing that exists is chmodded.
	want[before] = 0o600
	for path, m := range want {
		if got := perm(t, path); got != m {
			t.Errorf("the CLI changed %s from %04o to %04o", path, m, got)
		}
	}
}
