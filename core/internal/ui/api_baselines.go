package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/baseline"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
)

const nameParam = "name"

// maxComparableName bounds a name the comparison reads, so that <name>.json still fits a file
// name of 255 bytes.
const maxComparableName = 250

// baselinesResponse is GET /api/v1/baselines (Technical Design §6.3).
type baselinesResponse struct {
	APIVersion int             `json:"api_version"`
	Baselines  []baseline.Info `json:"baselines"`
}

// baselines lists every snapshot, newest first, with whether it parses and whether the dashboard
// may replace or delete it (REQ-037 criteria 5 and 6).
func (a *loadAPI) baselines(w http.ResponseWriter, _ *http.Request) {
	infos, err := baseline.List()
	if err != nil {
		writeProblem(w, slugInternal, "the snapshots directory could not be read: "+err.Error(), nil)
		return
	}
	writeJSON(w, baselinesResponse{APIVersion: apiVersion, Baselines: infos})
}

// compareResponse is GET /api/v1/baselines/{name}/compare (Technical Design §6.3).
type compareResponse struct {
	APIVersion    int           `json:"api_version"`
	Baseline      baseline.Info `json:"baseline"`
	CurrentScope  stats.Scope   `json:"current_scope"`
	ScopeMismatch bool          `json:"scope_mismatch"`
	Diff          stats.Diff    `json:"diff"`
}

// compare is `rewynd stats --baseline <name> --json` over a scope (REQ-037): stats.Compare of the
// baseline against the current figures, with scope_mismatch when the baseline covers other flows.
// Any baseline in snapshots/ can be compared, including CLI names the dashboard may not write.
func (a *loadAPI) compare(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue(nameParam)
	if len(name) > maxComparableName {
		writeProblem(w, slugInvalidParameter, fmt.Sprintf("a baseline name is at most %d bytes", maxComparableName), map[string]any{"param": nameParam})
		return
	}
	sc, err := a.queryScope(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	base, err := baseline.Load(name)
	switch {
	case errors.Is(err, baseline.ErrInvalidName):
		writeProblem(w, slugInvalidParameter, "a baseline name must name a file in snapshots/", map[string]any{"param": nameParam})
		return
	case errors.Is(err, baseline.ErrNotFound):
		writeProblem(w, slugNotFound, fmt.Sprintf("no baseline %q", name), map[string]any{nameParam: name})
		return
	case err != nil:
		writeProblem(w, slugUnreadableBaseline, fmt.Sprintf("baseline %q is not a readable snapshot", name), map[string]any{nameParam: name})
		return
	}
	res, ok := a.current(w, sc, serviceParam)
	if !ok {
		return
	}
	// A baseline saved unsplit, as every CLI baseline is, is compared with unsplit figures, so
	// its endpoints pair with the current ones (Technical Design §5.7).
	cur := res.figures(splitByService(base.Stats)).stats
	writeJSON(w, compareResponse{
		APIVersion:    apiVersion,
		Baseline:      infoOf(name, base),
		CurrentScope:  sc.value(),
		ScopeMismatch: !stats.SameScope(base.Scope, sc.recorded()),
		Diff:          stats.Compare(base.Stats, cur),
	})
}

// splitByService reports whether a summary's endpoints carry their service.
func splitByService(s stats.Stats) bool {
	for _, e := range s.Endpoints {
		if e.Service != "" {
			return true
		}
	}
	return false
}

// infoOf describes a loaded baseline as baseline.List does: its saved time, or the file's
// modification time when it records none.
func infoOf(name string, s stats.Snapshot) baseline.Info {
	info := baseline.Info{Name: name, Scope: s.Scope, Readable: true, Writable: baseline.ValidName(name)}
	at, err := time.Parse(time.RFC3339, s.SavedAt)
	if err != nil {
		if p, perr := baseline.Path(name); perr == nil {
			if fi, serr := os.Stat(p); serr == nil {
				at = fi.ModTime()
			}
		}
	}
	if !at.IsZero() {
		info.SavedAt = at.UTC().Format(time.RFC3339)
	}
	return info
}

// saveRequest is the body of POST /api/v1/baselines.
type saveRequest struct {
	Name     string   `json:"name"`
	Services []string `json:"services"`
	Last     *int     `json:"last"`
	Replace  bool     `json:"replace"`
}

// savedResponse answers a save: the BaselineInfo of what was written, with the API version every
// response carries.
type savedResponse struct {
	APIVersion int `json:"api_version"`
	baseline.Info
}

// save stores the current figures over a scope as a named baseline (REQ-036), in the file
// `rewynd stats --baseline` reads, with the scope it covers as the CLI records it. A name that is
// taken is replaced only when the request says so: 201 when created, 200 when replaced, 409
// otherwise. The mutation guard has already checked the origin, the token, JSON and the size.
//
// The figures are exactly what `rewynd stats --save` writes for the same scope: never split by
// service, even when the stats view splits them, because the file is shared with the CLI, which
// never splits (Technical Design §6.4) and so could not pair a split baseline's endpoints with
// its own. The dashboard's comparison then equals `rewynd stats --baseline` (REQ-037 criterion 3).
func (a *loadAPI) save(w http.ResponseWriter, r *http.Request) {
	var req saveRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		writeProblem(w, slugInvalidParameter, "the body is one JSON object {name, services?, last?, replace?}", map[string]any{"param": "body"})
		return
	}
	if !baseline.ValidName(req.Name) {
		writeProblem(w, slugInvalidParameter, "a baseline name is 1 to 64 letters, digits, '.', '_' or '-', starting with a letter or digit, without '..'", map[string]any{"param": nameParam})
		return
	}
	sc, err := a.scopeOf(req.Services, "services", req.Last)
	if err != nil {
		a.fail(w, err)
		return
	}
	res, ok := a.current(w, sc, "services")
	if !ok {
		return
	}
	snap := stats.Snapshot{
		Stats:   res.figures(false).stats, // what `rewynd stats --save` writes for this scope
		Scope:   sc.recorded(),
		SavedAt: time.Now().UTC().Format(time.RFC3339),
	}
	status := http.StatusCreated
	err = baseline.Save(req.Name, snap, false)
	if errors.Is(err, baseline.ErrExists) && req.Replace {
		status, err = http.StatusOK, baseline.Save(req.Name, snap, true)
	}
	switch {
	case errors.Is(err, baseline.ErrExists):
		writeProblem(w, slugConflict, fmt.Sprintf("baseline %q exists; send replace: true to replace it", req.Name), map[string]any{nameParam: req.Name})
		return
	case err != nil:
		writeProblem(w, slugInternal, "the baseline could not be written: "+err.Error(), nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(savedResponse{APIVersion: apiVersion,
		Info: baseline.Info{Name: req.Name, SavedAt: snap.SavedAt, Scope: snap.Scope, Readable: true, Writable: true}})
}

// remove deletes a baseline the dashboard could have written (REQ-038): 204, then `rewynd stats
// --baseline <name>` reports that there is no such baseline.
func (a *loadAPI) remove(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue(nameParam)
	if !baseline.ValidName(name) {
		writeProblem(w, slugInvalidParameter, "the dashboard deletes only baselines whose name it could have saved", map[string]any{"param": nameParam})
		return
	}
	switch err := baseline.Delete(name); {
	case errors.Is(err, baseline.ErrNotFound):
		writeProblem(w, slugNotFound, fmt.Sprintf("no baseline %q", name), map[string]any{nameParam: name})
	case err != nil:
		writeProblem(w, slugInternal, "the baseline could not be deleted: "+err.Error(), nil)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
