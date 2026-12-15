package baseline

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/stats"
)

// home gives the test a data directory of its own and returns it.
func home(t *testing.T) string {
	t.Helper()
	h := filepath.Join(t.TempDir(), "rewynd")
	t.Setenv("REWYND_HOME", h)
	return h
}

func summary(total int) stats.Stats {
	return stats.Stats{Total: total, ErrorRate: 0.25, Latency: stats.Percentiles{P50: 40, P95: 340, P99: 900, Max: 1200},
		Endpoints: []stats.Endpoint{{Method: "GET", Route: "/api/users", Count: total, P95Ms: 340, MaxMs: 1200}}}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"before", "a", "Z", "9", "v1.2_rc-3", "before.", "a" + strings.Repeat("b", 63)} {
		if !ValidName(n) {
			t.Errorf("ValidName(%q) = false, want true", n)
		}
	}
	// Threat T9's table, then more names outside the rule.
	for _, n := range []string{"../x", "..", "a/b", `a\b`, ".hidden", "-x", strings.Repeat("a", 65), "",
		"a..b", "x/..", "_x", "a b", "a:b", "é", "before\x00", "/etc/passwd", `C:\x`} {
		if ValidName(n) {
			t.Errorf("ValidName(%q) = true, want false", n)
		}
	}
}

// files maps every regular file under root to its content.
func files(t *testing.T, root string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		got[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Threat T9: no name makes Save or Delete touch a file outside snapshots/, and Delete refuses
// every name that fails ValidName. Save is also the CLI's, which has no name rule, so a name
// that stays inside snapshots/ (".hidden", "-x", 65 characters) is saved there.
func TestSaveAndDeleteNeverLeaveSnapshots(t *testing.T) {
	h := home(t)
	root := filepath.Dir(h)
	snaps := filepath.Join(h, "snapshots")
	planted := map[string]string{
		filepath.Join(h, "x.json"):          "outside: the data directory",
		filepath.Join(root, "x.json"):       "outside: above the data directory",
		filepath.Join(snaps, "a", "b.json"): "outside: a subdirectory of snapshots",
	}
	for p, body := range planted {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	names := []string{"../x", "..", "a/b", `a\b`, ".hidden", "-x", strings.Repeat("a", 65), "",
		"../../x", "a/../../x", "/etc/passwd", filepath.Join(h, "x"), "snapshots/../../x"}
	for _, n := range names {
		for _, replace := range []bool{false, true} {
			err := Save(n, stats.Snapshot{Stats: summary(1)}, replace)
			if _, perr := Path(n); perr != nil {
				if !errors.Is(err, ErrInvalidName) {
					t.Errorf("Save(%q, replace %v) = %v, want ErrInvalidName", n, replace, err)
				}
			} else if err != nil && !errors.Is(err, ErrExists) {
				t.Errorf("Save(%q, replace %v) = %v", n, replace, err)
			}
		}
		if err := Delete(n); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidName", n, err)
		}
	}

	for p, body := range files(t, root) {
		if want, ok := planted[p]; ok {
			if body != want {
				t.Errorf("%s was changed", p)
			}
			delete(planted, p)
			continue
		}
		if filepath.Dir(p) != snaps || !strings.HasSuffix(p, ".json") {
			t.Errorf("a file was written outside snapshots/: %s", p)
		}
	}
	for p := range planted {
		t.Errorf("%s was removed", p)
	}
}

func TestPath(t *testing.T) {
	h := home(t)
	p, err := Path("before")
	if err != nil || p != filepath.Join(h, "snapshots", "before.json") {
		t.Errorf("Path(before) = %q, %v", p, err)
	}
	// The CLI's names that fail ValidName but stay inside snapshots/ keep working.
	for _, n := range []string{"before v2", ".hidden", "-x", strings.Repeat("a", 65)} {
		if p, err := Path(n); err != nil || filepath.Dir(p) != filepath.Join(h, "snapshots") {
			t.Errorf("Path(%q) = %q, %v", n, p, err)
		}
	}
	for _, n := range []string{"", "../x", "a/b", "/abs", "a/../../x"} {
		if p, err := Path(n); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Path(%q) = %q, %v, want ErrInvalidName", n, p, err)
		}
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	home(t)
	want := stats.Snapshot{Stats: summary(7), Scope: &stats.Scope{Services: []string{"billing"}, Last: 100}}
	before := time.Now().UTC().Truncate(time.Second)
	if err := Save("before", want, false); err != nil {
		t.Fatal(err)
	}
	got, err := Load("before")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := time.Parse(time.RFC3339, got.SavedAt)
	if err != nil || !strings.HasSuffix(got.SavedAt, "Z") || saved.Before(before) || saved.After(time.Now().Add(time.Second)) {
		t.Errorf("saved_at = %q (%v), want the save time in RFC 3339 UTC", got.SavedAt, err)
	}
	got.SavedAt = ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip = %+v, want %+v", got, want)
	}

	// A saved time the caller set is kept.
	want.SavedAt = "2026-10-28T09:30:00Z"
	if err := Save("dated", want, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load("dated"); got.SavedAt != want.SavedAt {
		t.Errorf("saved_at = %q, want the caller's %q", got.SavedAt, want.SavedAt)
	}
}

func TestLoadErrors(t *testing.T) {
	h := home(t)
	if _, err := Load("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Load(missing) = %v, want ErrNotFound", err)
	}
	if _, err := Load("../x"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Load(../x) = %v, want ErrInvalidName", err)
	}
	if err := os.MkdirAll(filepath.Join(h, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h, "snapshots", "broken.json"), []byte(`{"total": "seven"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("broken"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Load(broken) = %v, want a parse error", err)
	}
}

// AC-2: the release before snapshots carried a scope loaded a baseline with an unmarshal into
// stats.Stats. A file Save writes, scope and saved time included, still loads that way, and a
// file that release wrote loads here as the whole buffer and all services.
func TestSnapshotFilesStayCompatible(t *testing.T) {
	h := home(t)
	st := summary(7)
	if err := Save("new", stats.Snapshot{Stats: st, Scope: &stats.Scope{Last: 100}}, false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(h, "snapshots", "new.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if top["scope"] == nil || top["saved_at"] == nil || top["total"] == nil {
		t.Errorf("the file must carry scope and saved_at beside the summary's fields: %s", b)
	}
	var old stats.Stats // exactly what the v0.2.1 loader did
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatalf("the v0.2.1 loader cannot read a new file: %v", err)
	}
	if !reflect.DeepEqual(old, st) {
		t.Errorf("v0.2.1 loader read %+v, want %+v", old, st)
	}

	legacy, err := json.MarshalIndent(st, "", "  ") // exactly what the v0.2.1 CLI wrote
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h, "snapshots", "old.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load("old")
	if err != nil {
		t.Fatal(err)
	}
	if got.Scope != nil || got.SavedAt != "" || !reflect.DeepEqual(got.Stats, st) {
		t.Errorf("a v0.2.1 file = %+v, want its summary with no scope (whole buffer, all services)", got)
	}
}

func snapshotFiles(t *testing.T, h string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(h, "snapshots"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestSaveReplace(t *testing.T) {
	h := home(t)
	if err := Save("before", stats.Snapshot{Stats: summary(1)}, false); err != nil {
		t.Fatal(err)
	}
	if err := Save("before", stats.Snapshot{Stats: summary(2)}, false); !errors.Is(err, ErrExists) {
		t.Errorf("Save over an existing baseline without replace = %v, want ErrExists", err)
	}
	if got, _ := Load("before"); got.Total != 1 {
		t.Errorf("a refused save changed the baseline: total %d, want 1", got.Total)
	}
	if err := Save("before", stats.Snapshot{Stats: summary(3)}, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load("before"); got.Total != 3 {
		t.Errorf("replace did not overwrite: total %d, want 3", got.Total)
	}
	if names := snapshotFiles(t, h); !reflect.DeepEqual(names, []string{"before.json"}) {
		t.Errorf("snapshots/ holds %v, want only before.json (no temporary files left)", names)
	}
}

// Where the file system has no hard links, Save without replace still refuses an existing
// baseline and still publishes a new one.
func TestSaveWithoutHardLinks(t *testing.T) {
	h := home(t)
	link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }
	t.Cleanup(func() { link = os.Link })
	if err := Save("before", stats.Snapshot{Stats: summary(1)}, false); err != nil {
		t.Fatal(err)
	}
	if err := Save("before", stats.Snapshot{Stats: summary(2)}, false); !errors.Is(err, ErrExists) {
		t.Errorf("Save over an existing baseline without replace = %v, want ErrExists", err)
	}
	if got, _ := Load("before"); got.Total != 1 {
		t.Errorf("a refused save changed the baseline: total %d, want 1", got.Total)
	}
	if names := snapshotFiles(t, h); !reflect.DeepEqual(names, []string{"before.json"}) {
		t.Errorf("snapshots/ holds %v, want only before.json", names)
	}
}

// Savers racing for one new name: exactly one wins, and the file is the winner's.
func TestSaveWithoutReplaceHasOneWinner(t *testing.T) {
	h := home(t)
	const n = 16
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = Save("race", stats.Snapshot{Stats: summary(i + 1)}, false)
		}()
	}
	wg.Wait()
	winner := -1
	for i, err := range errs {
		switch {
		case err == nil && winner >= 0:
			t.Errorf("savers %d and %d both created the baseline", winner, i)
		case err == nil:
			winner = i
		case !errors.Is(err, ErrExists):
			t.Errorf("saver %d: %v", i, err)
		}
	}
	got, err := Load("race")
	if err != nil || winner < 0 || got.Total != winner+1 {
		t.Errorf("baseline total %d (%v), want the winner's %d", got.Total, err, winner+1)
	}
	if names := snapshotFiles(t, h); !reflect.DeepEqual(names, []string{"race.json"}) {
		t.Errorf("snapshots/ holds %v, want only race.json", names)
	}
}

// A reader never sees a half-written baseline while it is being replaced.
func TestReplaceIsAtomicForReaders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses a rename over a file another handle has open; the atomicity is POSIX rename's")
	}
	home(t)
	big := func(total int) stats.Snapshot {
		s := summary(total)
		for i := range 1000 {
			s.Endpoints = append(s.Endpoints, stats.Endpoint{Method: "GET", Route: fmt.Sprintf("/api/items/%d", i), Count: total})
		}
		return stats.Snapshot{Stats: s}
	}
	if err := Save("hot", big(1), true); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var readErr error
	go func() {
		defer close(done)
		for i := 0; i < 150 && readErr == nil; i++ {
			if s, err := Load("hot"); err != nil {
				readErr = err
			} else if len(s.Endpoints) != 1001 {
				readErr = fmt.Errorf("read %d endpoints, want 1001", len(s.Endpoints))
			}
		}
	}()
	for i := 2; ; i++ {
		select {
		case <-done:
			if readErr != nil {
				t.Errorf("a reader saw a partial baseline: %v", readErr)
			}
			return
		default:
		}
		if err := Save("hot", big(i), true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDelete(t *testing.T) {
	h := home(t)
	if err := Save("before", stats.Snapshot{Stats: summary(1)}, false); err != nil {
		t.Fatal(err)
	}
	if err := Delete("before"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("before"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Load after Delete = %v, want ErrNotFound", err)
	}
	if err := Delete("before"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete = %v, want ErrNotFound", err)
	}
	// A baseline the CLI saved under a name outside the rule cannot be deleted from here.
	if err := Save("before v2", stats.Snapshot{Stats: summary(1)}, true); err != nil {
		t.Fatal(err)
	}
	if err := Delete("before v2"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Delete(before v2) = %v, want ErrInvalidName", err)
	}
	if _, err := os.Stat(filepath.Join(h, "snapshots", "before v2.json")); err != nil {
		t.Errorf("the CLI-named baseline was removed: %v", err)
	}
}

func TestListEmpty(t *testing.T) {
	home(t)
	got, err := List()
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("List with no snapshots directory = %#v, %v, want an empty list", got, err)
	}
}

// AC-4: every *.json file, newest first, with its saved time (or its modification time when it
// records none), its scope, whether it parses as a snapshot, and whether its name is writable by
// the dashboard. A file the CLI saved under a name outside the rule is readable but not writable.
func TestList(t *testing.T) {
	h := home(t)
	snaps := filepath.Join(h, "snapshots")
	if err := Save("after", stats.Snapshot{Stats: summary(2), Scope: &stats.Scope{Services: []string{"billing"}}, SavedAt: "2026-10-28T10:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	if err := Save("before", stats.Snapshot{Stats: summary(1), SavedAt: "2026-10-28T09:00:00.25+01:00"}, false); err != nil {
		t.Fatal(err)
	}
	// Written by the v0.2.1 CLI: no saved_at, a name the dashboard may not write.
	legacy, _ := json.MarshalIndent(summary(3), "", "  ")
	write := func(name string, body []byte, mtime time.Time) {
		t.Helper()
		p := filepath.Join(snaps, name)
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write("load test 1.json", legacy, time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC))
	write("broken.json", []byte("{not json"), time.Date(2026, 10, 28, 11, 0, 0, 0, time.UTC))
	write("notes.txt", []byte("not a baseline"), time.Now())
	write(".json", []byte("{}"), time.Now())
	if err := os.Mkdir(filepath.Join(snaps, "folder.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	got, err := List()
	if err != nil {
		t.Fatal(err)
	}
	want := []Info{
		{Name: "broken", SavedAt: "2026-10-28T11:00:00Z", Readable: false, Writable: true},
		{Name: "after", SavedAt: "2026-10-28T10:00:00Z", Scope: &stats.Scope{Services: []string{"billing"}}, Readable: true, Writable: true},
		{Name: "before", SavedAt: "2026-10-28T08:00:00Z", Readable: true, Writable: true},
		{Name: "load test 1", SavedAt: "2026-10-27T12:00:00Z", Readable: true, Writable: false},
	}
	if !reflect.DeepEqual(got, want) {
		gj, _ := json.MarshalIndent(got, "", "  ")
		wj, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("List =\n%s\nwant\n%s", gj, wj)
	}
	// Every listed name loads exactly as listed.
	for _, in := range got {
		if _, err := Load(in.Name); (err == nil) != in.Readable {
			t.Errorf("Load(%q) = %v, but List says readable %v", in.Name, err, in.Readable)
		}
	}
}
