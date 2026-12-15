// Package baseline stores named load summaries, the baselines `rewynd stats --save` writes and
// `--baseline` compares against, as <DataDir>/snapshots/<name>.json. The CLI and the dashboard
// share this one implementation of the file format.
package baseline

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
)

var (
	// ErrExists is returned by Save, without replace, when the baseline already exists.
	ErrExists = errors.New("baseline already exists")
	// ErrNotFound is returned by Load and Delete when there is no such baseline.
	ErrNotFound = errors.New("no such baseline")
	// ErrInvalidName is returned for a name that cannot be a baseline in snapshots/, and by
	// Delete for a name that fails ValidName.
	ErrInvalidName = errors.New("invalid baseline name")
)

const ext = ".json"

var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidName reports whether the dashboard may create, replace or delete a baseline of this name:
// 1 to 64 letters, digits, '.', '_' or '-', starting with a letter or digit, and never "..".
func ValidName(n string) bool {
	return namePattern.MatchString(n) && !strings.Contains(n, "..")
}

// dir is the snapshots directory.
func dir() string {
	return filepath.Join(config.DataDir(), "snapshots")
}

// Path returns the file of the baseline called name. It refuses any name whose file would not
// sit directly in the snapshots directory, so no name reaches a file outside it. It applies no
// other rule: names the CLI saved without ValidName stay reachable.
func Path(name string) (string, error) {
	d, file := dir(), name+ext
	p := filepath.Join(d, file)
	if name == "" || !filepath.IsLocal(file) || filepath.Dir(p) != d {
		return "", fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	return p, nil
}

// Save writes s as the baseline called name, stamping SavedAt with the current time when it is
// empty. It writes a temporary file in the snapshots directory, mode 0600, and then moves it into
// place, so a crash never leaves a half-written baseline. Without replace, an existing baseline
// is left as it is and ErrExists is returned. A missing snapshots directory is created 0700.
func Save(name string, s stats.Snapshot, replace bool) error {
	p, err := Path(name)
	if err != nil {
		return err
	}
	if s.SavedAt == "" {
		s.SavedAt = time.Now().UTC().Format(time.RFC3339)
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	d := filepath.Dir(p)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(d, ".baseline-*.tmp") // 0600, and never *.json, so List skips it
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone after a rename; cleans up after a link or a failure
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if replace {
		return os.Rename(tmp, p)
	}
	return publishNew(tmp, p, name)
}

// link is os.Link, replaceable in tests.
var link = os.Link

// publishNew moves the finished temporary file to path only if no baseline is there yet. A hard
// link does that atomically; where the file system has no hard links, an existence check
// followed by a rename stands in.
func publishNew(tmp, path, name string) error {
	err := link(tmp, path)
	if err == nil {
		return nil
	}
	exists := fmt.Errorf("%w: %q", ErrExists, name)
	if errors.Is(err, fs.ErrExist) {
		return exists
	}
	if _, serr := os.Lstat(path); serr == nil {
		return exists
	} else if !errors.Is(serr, fs.ErrNotExist) {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads the baseline called name.
func Load(name string) (stats.Snapshot, error) {
	p, err := Path(name)
	if err != nil {
		return stats.Snapshot{}, err
	}
	return read(p, name)
}

func read(path, name string) (stats.Snapshot, error) {
	var s stats.Snapshot
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// Info describes one baseline file. SavedAt is the saved time it records, or the file's
// modification time when it records none (RFC 3339, UTC). Scope is nil for a baseline of the
// whole buffer and all services, and for an unreadable file. Readable says whether the file
// parses as a snapshot; Writable whether its name passes ValidName, so the dashboard may replace
// or delete it.
type Info struct {
	Name     string       `json:"name"`
	SavedAt  string       `json:"saved_at"`
	Scope    *stats.Scope `json:"scope"`
	Readable bool         `json:"readable"`
	Writable bool         `json:"writable"`
}

// List returns every *.json file in the snapshots directory, newest first. Only regular files
// are read; anything else is listed as unreadable. No snapshots directory means no baselines.
func List() ([]Info, error) {
	d := dir()
	entries, err := os.ReadDir(d)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	type listed struct {
		info Info
		at   time.Time
	}
	var all []listed
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ext)
		if !ok || name == "" || e.IsDir() {
			continue
		}
		l := listed{info: Info{Name: name, Writable: ValidName(name)}}
		if fi, err := e.Info(); err == nil {
			l.at = fi.ModTime()
		}
		p := filepath.Join(d, e.Name())
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			l.at = fi.ModTime()
			if s, err := read(p, name); err == nil {
				l.info.Readable, l.info.Scope = true, s.Scope
				if t, err := time.Parse(time.RFC3339, s.SavedAt); err == nil {
					l.at = t
				}
			}
		}
		if !l.at.IsZero() {
			l.info.SavedAt = l.at.UTC().Format(time.RFC3339)
		}
		all = append(all, l)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if a, b := all[i].at, all[j].at; !a.Equal(b) {
			return a.After(b)
		}
		return all[i].info.Name < all[j].info.Name
	})
	infos := make([]Info, len(all))
	for i, l := range all {
		infos[i] = l.info
	}
	return infos, nil
}

// Delete removes the baseline called name. It refuses a name that fails ValidName: the dashboard
// deletes only baselines it could have written.
func Delete(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	p, err := Path(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %q", ErrNotFound, name)
	} else if err != nil {
		return err
	}
	return nil
}
