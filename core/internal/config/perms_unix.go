//go:build !windows

package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// TightenPerms makes an existing data directory private to its user. When any group or other
// bit is set, the directory and snapshots/ become 0700, and the database, its -wal and -shm
// files and each snapshot file become 0600. It logs one line per path it changes, naming only
// the path and its old and new modes. Each path is checked with Lstat before Chmod and a
// symlink is never changed, so tightening cannot reach anything outside the data directory.
// It tries every path and returns the failures joined.
func TightenPerms(dir string, logf func(string, ...any)) error {
	db := filepath.Join(dir, dbFile)
	snapshots := filepath.Join(dir, "snapshots")
	errs := []error{
		tighten(dir, true, logf),
		tighten(db, false, logf),
		tighten(db+"-wal", false, logf),
		tighten(db+"-shm", false, logf),
		tighten(snapshots, true, logf),
	}
	entries, err := os.ReadDir(snapshots)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for _, e := range entries {
		errs = append(errs, tighten(filepath.Join(snapshots, e.Name()), false, logf))
	}
	return errors.Join(errs...)
}

// tighten sets one directory to 0700 or one regular file to 0600 if others can reach it. A
// missing path, a symlink, or anything that is not the expected kind is left alone.
func tighten(path string, isDir bool, logf func(string, ...any)) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if (isDir && !fi.IsDir()) || (!isDir && !fi.Mode().IsRegular()) {
		return nil
	}
	want := fs.FileMode(0o600)
	if isDir {
		want = 0o700
	}
	old := fi.Mode().Perm()
	if old&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(path, want); err != nil {
		return err
	}
	logf("rewynd: tightened permissions on %q from %04o to %04o", path, uint32(old), uint32(want))
	return nil
}
