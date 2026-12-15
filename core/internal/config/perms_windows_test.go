//go:build windows

package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestTightenPermsChangesNothingOnWindows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rewynd")
	if err := os.MkdirAll(filepath.Join(dir, "snapshots"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]fs.FileMode{
		filepath.Join(dir, "rewynd.sqlite"):            0o666,
		filepath.Join(dir, "snapshots", "before.json"): 0o444, // read-only attribute set
	}
	for path, perm := range files {
		if err := os.WriteFile(path, nil, perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
	}
	before := map[string]fs.FileMode{}
	for _, path := range []string{dir, filepath.Join(dir, "snapshots"), filepath.Join(dir, "rewynd.sqlite"), filepath.Join(dir, "snapshots", "before.json")} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = fi.Mode()
	}
	if err := TightenPerms(dir, func(format string, _ ...any) { t.Errorf("logged on Windows: %s", format) }); err != nil {
		t.Fatal(err)
	}
	for path, was := range before {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != was {
			t.Errorf("%s changed from %v to %v on Windows", path, was, fi.Mode())
		}
	}
}
