//go:build !windows

package daemon

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// setUmask pins the umask to the common 022, under which a directory created 0755 is readable
// by every account on the machine. The tests then see the modes rewynd asks for.
func setUmask(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// accepts reports whether something listens on addr.
func accepts(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
	if err == nil {
		c.Close()
	}
	return err == nil
}

// startCore runs the daemon against REWYND_HOME=home on free ports until OTLP/HTTP answers,
// calls check while it runs, stops it, and returns everything it wrote to stderr but its one
// startup line.
func startCore(t *testing.T, home string, check func()) string {
	t.Helper()
	return withoutStartupLine(t, runCore(t, home, Options{}, func(Options) { check() }))
}

// runCore is startCore with opts, whose empty addresses become free ports. check gets the options
// the core runs with; everything the core wrote to stderr is returned.
func runCore(t *testing.T, home string, opts Options, check func(Options)) string {
	t.Helper()
	t.Setenv("REWYND_HOME", home)
	if opts.DBPath == "" {
		t.Setenv("REWYND_DB", "")
	}
	for _, a := range []*string{&opts.Addr, &opts.GRPCAddr, &opts.UIAddr} {
		if *a == "" {
			*a = freeAddr(t)
		}
	}
	addr := opts.Addr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	out := make(chan string)
	go func() { b, _ := io.ReadAll(r); out <- string(b) }()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, opts) }()
	ready := false
	for deadline := time.Now().Add(5 * time.Second); !ready && time.Now().Before(deadline); {
		select {
		case err := <-done:
			os.Stderr = stderr
			t.Fatalf("core exited before serving: %v", err)
		default:
		}
		// Run binds the dashboard after OTLP/HTTP and gRPC, so a core with a dashboard is ready
		// once both answer; under load, the gap between the two binds is long enough to dial into.
		ready = accepts(addr) && (!opts.UI || accepts(opts.UIAddr))
		if !ready {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if ready {
		check(opts)
	}
	cancel()
	runErr := <-done
	os.Stderr = stderr
	w.Close()
	logged := <-out
	if !ready {
		t.Fatalf("core never served on %s; stderr:\n%s", addr, logged)
	}
	if runErr != nil {
		t.Fatalf("core: %v", runErr)
	}
	return logged
}

// withoutStartupLine checks that the core printed its startup line exactly once, and returns
// the rest of what it wrote.
func withoutStartupLine(t *testing.T, logged string) string {
	t.Helper()
	var rest []string
	startup := 0
	for _, line := range strings.SplitAfter(logged, "\n") {
		if strings.HasPrefix(line, "rewynd core listening on ") {
			startup++
			continue
		}
		rest = append(rest, line)
	}
	if startup != 1 {
		t.Fatalf("the core printed %d startup lines, want 1:\n%s", startup, logged)
	}
	return strings.Join(rest, "")
}

func wantModes(t *testing.T, modes map[string]fs.FileMode) {
	t.Helper()
	for path, want := range modes {
		fi, err := os.Lstat(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s is %04o, want %04o", path, got, want)
		}
	}
}

// Regression: before 0700, the first start created the data directory 0755 and the database
// with SQLite's 0644, so every local account could read the recording.
func TestFirstStartCreatesAPrivateDataDir(t *testing.T) {
	setUmask(t)
	home := filepath.Join(t.TempDir(), "rewynd")
	db := filepath.Join(home, "rewynd.sqlite")
	logged := startCore(t, home, func() {
		// The core holds the database open in WAL mode, so -wal and -shm exist now.
		wantModes(t, map[string]fs.FileMode{home: 0o700, db: 0o600, db + "-wal": 0o600, db + "-shm": 0o600})
	})
	if strings.Contains(logged, "tightened") {
		t.Errorf("a first start has nothing to tighten, but logged:\n%s", logged)
	}
}

func TestStartTightensAnOpenDataDir(t *testing.T) {
	setUmask(t)
	home := filepath.Join(t.TempDir(), "rewynd")
	db := filepath.Join(home, "rewynd.sqlite")
	snapshots := filepath.Join(home, "snapshots")
	before := filepath.Join(snapshots, "before.json")

	// What an older version leaves: everything group- and world-readable, with a read client
	// (a TUI, say) holding the database open so its -wal and -shm files exist.
	if err := os.MkdirAll(snapshots, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(before, []byte(`{"total":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	reader, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := reader.Count(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{home, snapshots} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{db, db + "-wal", db + "-shm", before} {
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	logged := startCore(t, home, func() {})
	wantModes(t, map[string]fs.FileMode{
		home: 0o700, db: 0o600, db + "-wal": 0o600, db + "-shm": 0o600, snapshots: 0o700, before: 0o600,
	})
	line := func(path, from, to string) string {
		return fmt.Sprintf("rewynd: tightened permissions on %q from %s to %s\n", path, from, to)
	}
	want := line(home, "0755", "0700") +
		line(db, "0644", "0600") +
		line(db+"-wal", "0644", "0600") +
		line(db+"-shm", "0644", "0600") +
		line(snapshots, "0755", "0700") +
		line(before, "0644", "0600")
	if logged != want {
		t.Fatalf("stderr:\n%s\nwant exactly one line per changed path, naming only it and its modes:\n%s", logged, want)
	}

	if again := startCore(t, home, func() {}); again != "" {
		t.Fatalf("a second start found nothing to tighten, but wrote:\n%s", again)
	}
}
