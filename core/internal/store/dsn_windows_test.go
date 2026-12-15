package store

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestOpenWindowsDrivePath is AC-2 on Windows: the store opens a database at a drive-letter
// path, in both separator forms, and the file is where the path says.
func TestOpenWindowsDrivePath(t *testing.T) {
	dir := t.TempDir()
	if !regexp.MustCompile(`^[A-Za-z]:$`).MatchString(filepath.VolumeName(dir)) {
		t.Fatalf("temp dir %q has no drive letter", dir)
	}
	for _, path := range []string{filepath.Join(dir, "back.sqlite"), filepath.ToSlash(filepath.Join(dir, "forward.sqlite"))} {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("Open(%q): %v", path, err)
		}
		if err := st.WriteBatch(threeTraces()); err != nil {
			t.Fatal(err)
		}
		if n, err := st.Count(); err != nil || n != 3 {
			t.Fatalf("count = %d, %v", n, err)
		}
		st.Close()
		if _, err := os.Stat(filepath.FromSlash(path)); err != nil {
			t.Fatalf("no database at %q: %v", path, err)
		}
	}
}
