//go:build !windows

package baseline

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/stats"
)

// setUmask pins the common 022, under which a file created 0644 is readable by every account on
// the machine, so the tests see the modes Save asks for whatever the shell's umask is.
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

// AC-1: a baseline is written 0600 in a snapshots directory created 0700, with or without replace.
func TestSaveWritesPrivateFiles(t *testing.T) {
	setUmask(t)
	h := home(t)
	if err := Save("before", stats.Snapshot{Stats: summary(1)}, false); err != nil {
		t.Fatal(err)
	}
	if err := Save("after", stats.Snapshot{Stats: summary(1)}, true); err != nil {
		t.Fatal(err)
	}
	snaps := filepath.Join(h, "snapshots")
	for path, want := range map[string]fs.FileMode{
		h:                                   0o700,
		snaps:                               0o700,
		filepath.Join(snaps, "before.json"): 0o600,
		filepath.Join(snaps, "after.json"):  0o600,
	} {
		if got := perm(t, path); got != want {
			t.Errorf("%s is %04o, want %04o", path, got, want)
		}
	}
}

// Replacing a baseline an older release wrote 0644 writes a new file, 0600. Save never changes
// the mode of anything that exists: an open snapshots directory stays as it is, and only the
// daemon tightens it.
func TestReplaceWritesANewPrivateFile(t *testing.T) {
	setUmask(t)
	h := home(t)
	snaps := filepath.Join(h, "snapshots")
	old := filepath.Join(snaps, "before.json")
	if err := os.MkdirAll(snaps, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte(`{"total":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{h, snaps} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := Save("before", stats.Snapshot{Stats: summary(2)}, true); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]fs.FileMode{h: 0o755, snaps: 0o755, old: 0o600} {
		if got := perm(t, path); got != want {
			t.Errorf("%s is %04o, want %04o", path, got, want)
		}
	}
	if got, _ := Load("before"); got.Total != 2 {
		t.Errorf("total = %d, want the replacement's 2", got.Total)
	}
}

// A baseline file the process cannot read is listed as unreadable, not dropped, and does not
// break the list.
func TestListUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	h := home(t)
	if err := Save("ok", stats.Snapshot{Stats: summary(1), SavedAt: "2026-10-28T10:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	if err := Save("locked", stats.Snapshot{Stats: summary(1), SavedAt: "2026-10-28T09:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(h, "snapshots", "locked.json")
	mtime := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(locked, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o600) })
	got, err := List()
	if err != nil {
		t.Fatal(err)
	}
	want := []Info{ // the unreadable file falls back to its modification time
		{Name: "ok", SavedAt: "2026-10-28T10:00:00Z", Readable: true, Writable: true},
		{Name: "locked", SavedAt: "2026-10-27T00:00:00Z", Readable: false, Writable: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("List = %+v, want %+v", got, want)
	}
}
