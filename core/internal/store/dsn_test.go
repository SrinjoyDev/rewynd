package store

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestDSNKeepsThePathAsIs is AC-2: the parameters follow the path as it is, never as a file:
// URI, so the driver (which splits its name at the first '?' and opens the part before it)
// opens exactly the file named, a Windows drive path included.
func TestDSNKeepsThePathAsIs(t *testing.T) {
	for _, p := range []string{
		`C:\Users\Jane Doe\AppData\Roaming\rewynd\rewynd.sqlite`,
		`D:\a\rewynd\rewynd\core\rewynd.sqlite`,
		`C:/Users/jane/rewynd.sqlite`,
		`\\server\share\rewynd.sqlite`,
		"/home/jane/.config/rewynd/rewynd.sqlite",
		"relative/rewynd.sqlite",
	} {
		d := dsn(p)
		if strings.HasPrefix(d, "file:") {
			t.Errorf("dsn(%q) = %q is a file: URI", p, d)
		}
		name, params, _ := strings.Cut(d, "?")
		if name != p || params != dsnParams {
			t.Errorf("dsn(%q) = %q: the driver would open %q with %q", p, d, name, params)
		}
	}
	for _, want := range []string{"journal_mode(WAL)", "busy_timeout(5000)", "synchronous(NORMAL)", "foreign_keys(0)", "_txlock=immediate"} {
		if !strings.Contains(dsnParams, want) {
			t.Errorf("dsnParams %q lacks %s", dsnParams, want)
		}
	}
}

// TestOpenUsesTheNameAsGiven is AC-2 on Linux and macOS: a name shaped like a Windows drive
// path is not read as a URI scheme. Here it is one file name in the working directory, and the
// store must create and use exactly that file.
func TestOpenUsesTheNameAsGiven(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("on Windows this name is a real drive path; dsn_windows_test.go opens one")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	const name = `C:\Users\Jane Doe\rewynd.sqlite`
	st, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteBatch(Batch{Requests: threeTraces().Requests}); err != nil {
		t.Fatal(err)
	}
	if n, err := st.Count(); err != nil || n != 3 {
		t.Fatalf("count = %d, %v", n, err)
	}
	st.Close()
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("the database is not the file named: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), name) {
			t.Errorf("Open created %q besides the named file", e.Name())
		}
	}
}

// TestOpenRefusesAQuestionMark: the driver would cut the name at '?' and open another file.
func TestOpenRefusesAQuestionMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a?b.sqlite")
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "must not contain '?'") {
		t.Fatalf("Open(%q) = %v, want a refusal", path, err)
	}
}
