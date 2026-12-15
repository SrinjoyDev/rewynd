//go:build !windows

package config

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

// setUmask pins the umask, so a test sees the modes rewynd asks for rather than the caller's.
// Under the common 022 a directory created 0755 stays readable by everyone.
func setUmask(t *testing.T, mask int) {
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func mode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// mkdir and writeFile chmod after creating, so the caller's umask cannot narrow the fixture.
func mkdir(t *testing.T, path string, perm fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string, perm fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

// openDataDir lays out a data directory as rewynd versions before 0700 left it: everything
// readable by other accounts. The files hold secret-looking content the log must never show.
func openDataDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "rewynd")
	mkdir(t, dir, 0o755)
	mkdir(t, filepath.Join(dir, "snapshots"), 0o755)
	for _, name := range []string{"rewynd.sqlite", "rewynd.sqlite-wal", "rewynd.sqlite-shm", "snapshots/before.json"} {
		writeFile(t, filepath.Join(dir, name), "Authorization: Bearer s3cr3t-token", 0o644)
	}
	return dir
}

func collect(lines *[]string) func(string, ...any) {
	return func(format string, args ...any) { *lines = append(*lines, fmt.Sprintf(format, args...)) }
}

func TestEnsureDataDirIsPrivate(t *testing.T) {
	setUmask(t, 0o022)
	home := filepath.Join(t.TempDir(), "rewynd")
	t.Setenv("REWYND_HOME", home)
	if _, err := EnsureDataDir(); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, home); got != 0o700 {
		t.Fatalf("data directory created %04o, want 0700", got)
	}
}

func TestEnsureDataDirNeverChangesAnExistingMode(t *testing.T) {
	setUmask(t, 0o022)
	home := filepath.Join(t.TempDir(), "rewynd")
	mkdir(t, home, 0o755)
	t.Setenv("REWYND_HOME", home)
	if _, err := EnsureDataDir(); err != nil {
		t.Fatal(err)
	}
	if got := mode(t, home); got != 0o755 {
		t.Fatalf("EnsureDataDir changed an existing directory to %04o; only TightenPerms may", got)
	}
}

func TestTightenPermsMakesAnOpenDataDirPrivate(t *testing.T) {
	dir := openDataDir(t)
	if err := TightenPerms(dir, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]fs.FileMode{
		dir:                                            0o700,
		filepath.Join(dir, "rewynd.sqlite"):            0o600,
		filepath.Join(dir, "rewynd.sqlite-wal"):        0o600,
		filepath.Join(dir, "rewynd.sqlite-shm"):        0o600,
		filepath.Join(dir, "snapshots"):                0o700,
		filepath.Join(dir, "snapshots", "before.json"): 0o600,
	} {
		if got := mode(t, path); got != want {
			t.Errorf("%s is %04o after tightening, want %04o", path, got, want)
		}
	}
}

func TestTightenPermsLogsOnlyPathAndModes(t *testing.T) {
	dir := openDataDir(t)
	var lines []string
	if err := TightenPerms(dir, collect(&lines)); err != nil {
		t.Fatal(err)
	}
	line := func(path, from, to string) string {
		return fmt.Sprintf("rewynd: tightened permissions on %q from %s to %s", path, from, to)
	}
	want := []string{
		line(dir, "0755", "0700"),
		line(filepath.Join(dir, "rewynd.sqlite"), "0644", "0600"),
		line(filepath.Join(dir, "rewynd.sqlite-wal"), "0644", "0600"),
		line(filepath.Join(dir, "rewynd.sqlite-shm"), "0644", "0600"),
		line(filepath.Join(dir, "snapshots"), "0755", "0700"),
		line(filepath.Join(dir, "snapshots", "before.json"), "0644", "0600"),
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("log lines:\n%s\nwant one per changed path:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	shape := regexp.MustCompile(`^rewynd: tightened permissions on "[^"\n]+" from 0[0-7]{3} to 0[0-7]{3}$`)
	for _, l := range lines {
		if !shape.MatchString(l) || strings.Contains(l, "s3cr3t") {
			t.Errorf("log line carries more than a path and modes: %q", l)
		}
	}
}

func TestTightenPermsLeavesAPrivateDataDirAlone(t *testing.T) {
	dir := openDataDir(t)
	if err := TightenPerms(dir, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := TightenPerms(dir, collect(&lines)); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Fatalf("a second pass changed paths again: %q", lines)
	}

	// Only the database exists yet: nothing else to find, nothing to report.
	bare := filepath.Join(t.TempDir(), "rewynd")
	mkdir(t, bare, 0o700)
	writeFile(t, filepath.Join(bare, "rewynd.sqlite"), "", 0o600)
	if err := TightenPerms(bare, collect(&lines)); err != nil || len(lines) != 0 {
		t.Fatalf("private directory with missing files: err %v, lines %q", err, lines)
	}
}

func TestTightenPermsNeverFollowsSymlinks(t *testing.T) {
	dir := openDataDir(t)
	outside := t.TempDir()
	wal := filepath.Join(outside, "elsewhere-wal")
	snap := filepath.Join(outside, "elsewhere.json")
	sub := filepath.Join(outside, "elsewhere-dir")
	writeFile(t, wal, "", 0o644)
	writeFile(t, snap, "", 0o644)
	mkdir(t, sub, 0o755)
	if err := os.Remove(filepath.Join(dir, "rewynd.sqlite-wal")); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(dir, "rewynd.sqlite-wal"):        wal,
		filepath.Join(dir, "snapshots", "linked.json"): snap,
		filepath.Join(dir, "snapshots", "linked-dir"):  sub,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	var lines []string
	if err := TightenPerms(dir, collect(&lines)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]fs.FileMode{wal: 0o644, snap: 0o644, sub: 0o755} {
		if got := mode(t, path); got != want {
			t.Errorf("a symlink was followed out of the data directory: %s is now %04o", path, got)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "-wal") || strings.Contains(l, "linked") {
			t.Errorf("a symlink was reported as changed: %q", l)
		}
	}
	if got := mode(t, filepath.Join(dir, "snapshots", "before.json")); got != 0o600 {
		t.Errorf("real snapshot beside the symlinks is %04o, want 0600", got)
	}
}
