package ui

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/baseline"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
)

// saveFile writes a baseline with fixed figures and saved time, as another client would.
func saveFile(name string, scope *stats.Scope) error {
	return baseline.Save(name, stats.Snapshot{Stats: stats.Stats{Total: 1}, Scope: scope, SavedAt: "2026-10-01T00:00:00Z"}, true)
}

// snapshotsDir is the fixture's snapshots directory.
func (f *fixture) snapshotsDir() string { return filepath.Join(f.opts.DataDir, "snapshots") }

// files lists a directory's entries by name; none when it does not exist.
func files(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// mutation is the headers of a state-changing request from the dashboard's own page: its Origin,
// the token meta gave it, and JSON.
func mutation(t *testing.T, h http.Handler) http.Header {
	t.Helper()
	token, _ := getJSON(t, h, "/api/v1/meta")["token"].(string)
	return http.Header{"Origin": {"http://" + testUIAddr}, tokenHeader: {token}, "Content-Type": {"application/json"}, "Sec-Fetch-Site": {"same-origin"}}
}

// TestBaselinesList is AC-3's list: every *.json file in snapshots/, newest first by its saved
// time (the file's modification time when it records none), with whether it parses and whether
// the dashboard may write it, exactly as baseline.List reports them (REQ-037 criteria 5 and 6).
func TestBaselinesList(t *testing.T) {
	f := newLoadFixture(t, 20, "api")
	h := New(f.opts)
	if got := getJSON(t, h, "/api/v1/baselines"); mustJSON(t, got) != `{"api_version":1,"baselines":[]}` {
		t.Fatalf("with no snapshots directory: %s", mustJSON(t, got))
	}
	if err := baseline.Save("old", stats.Snapshot{SavedAt: "2026-10-01T00:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save("new", stats.Snapshot{Scope: &stats.Scope{Services: []string{"api"}, Last: 5}, SavedAt: "2026-10-20T00:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	if _, errOut, exit := f.rewynd(t, "stats", "--save", "before v2"); exit != 0 { // a CLI name the dashboard may not write
		t.Fatalf("stats --save: exit %d: %s", exit, errOut)
	}
	write := func(name, content string, mtime time.Time) {
		p := filepath.Join(f.snapshotsDir(), name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write("broken.json", "{not json", time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	write("legacy.json", `{"total":3,"latency":{"p50_ms":1,"p95_ms":2,"p99_ms":3,"max_ms":4},"endpoints":null}`, time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC))
	write("notes.txt", "not a baseline", time.Now())
	if err := os.Mkdir(filepath.Join(f.snapshotsDir(), "dir.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	got := getJSON(t, h, "/api/v1/baselines")
	want, err := baseline.List()
	if err != nil {
		t.Fatal(err)
	}
	equalJSON(t, "the list", got["baselines"], want)
	var names []string
	for _, b := range got["baselines"].([]any) {
		names = append(names, b.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "before v2,new,broken,legacy,old" {
		t.Errorf("order %v, want before v2, new, broken, legacy, old", names)
	}
	flags := map[string]string{}
	for _, b := range got["baselines"].([]any) {
		m := b.(map[string]any)
		flags[m["name"].(string)] = mustJSON(t, map[string]any{"r": m["readable"], "w": m["writable"], "scope": m["scope"]})
	}
	for name, w := range map[string]string{
		"before v2": `{"r":true,"scope":null,"w":false}`,
		"broken":    `{"r":false,"scope":null,"w":true}`,
		"legacy":    `{"r":true,"scope":null,"w":true}`,
		"new":       `{"r":true,"scope":{"last":5,"services":["api"]},"w":true}`,
	} {
		if flags[name] != w {
			t.Errorf("%s: %s, want %s", name, flags[name], w)
		}
	}
}

// TestCompareEqualsRewyndStatsBaseline is AC-3's comparison: the diff equals the real `rewynd
// stats --baseline <name> --json` over the same scope, with scope_mismatch exactly when the CLI
// warns that the baseline covers other flows, and the baseline described as the list does.
func TestCompareEqualsRewyndStatsBaseline(t *testing.T) {
	f := newLoadFixture(t, 260, "gateway", "billing", "orders")
	for _, save := range [][]string{{"--save", "before"}, {"--save", "billing100", "--service", "billing", "--last", "100"}, {"--save", "before v2"}} {
		if _, errOut, exit := f.rewynd(t, append([]string{"stats"}, save...)...); exit != 0 {
			t.Fatalf("stats %v: exit %d: %s", save, exit, errOut)
		}
	}
	seedLoad(t, f.st, 260, 40, []string{"billing", "orders"}) // the code changed; traffic ran again
	h := New(f.opts)
	list, err := baseline.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path string
		cli        []string
		mismatch   bool
		scope      string
	}{
		{"before", "before", nil, false, `{}`},
		{"before", "before", []string{"--service", "billing"}, true, `{"services":["billing"]}`},
		{"before", "before", []string{"--last", "100"}, true, `{"last":100}`},
		{"billing100", "billing100", []string{"--service", "billing", "--last", "100"}, false, `{"services":["billing"],"last":100}`},
		{"billing100", "billing100", []string{"--last", "100"}, true, `{"last":100}`},
		{"before v2", "before%20v2", nil, false, `{}`},
	} {
		q := ""
		for i := 0; i < len(c.cli); i += 2 {
			q += "&" + strings.TrimPrefix(c.cli[i], "--") + "=" + c.cli[i+1]
		}
		target := "/api/v1/baselines/" + c.path + "/compare"
		if q != "" {
			target += "?" + q[1:]
		}
		api := getJSON(t, h, target)
		out, errOut, exit := f.rewynd(t, append([]string{"stats", "--baseline", c.name, "--json"}, c.cli...)...)
		if exit != 0 {
			t.Fatalf("%s: rewynd exit %d: %s", target, exit, errOut)
		}
		var cli any
		if err := json.Unmarshal([]byte(out), &cli); err != nil {
			t.Fatal(err)
		}
		equalJSON(t, target+" diff", api["diff"], cli)
		if api["scope_mismatch"] != c.mismatch || strings.Contains(errOut, "warning: baseline") != c.mismatch {
			t.Errorf("%s: scope_mismatch %v, CLI warning %q; want %v", target, api["scope_mismatch"], errOut, c.mismatch)
		}
		if mustJSON(t, api["current_scope"]) != mustJSON(t, json.RawMessage(c.scope)) || api["api_version"] != float64(1) {
			t.Errorf("%s: current_scope %s, api_version %v; want %s", target, mustJSON(t, api["current_scope"]), api["api_version"], c.scope)
		}
		i := slices.IndexFunc(list, func(b baseline.Info) bool { return b.Name == c.name })
		equalJSON(t, target+" baseline", api["baseline"], list[i])
		if d := api["diff"].(map[string]any); d["cur"].(map[string]any)["total"] == d["base"].(map[string]any)["total"] {
			t.Errorf("%s: the comparison saw no change; the test would prove little", target)
		}
	}
}

// TestCompareSplitBaseline: a baseline saved split by service (no client writes one since
// REWYND-025, but a file may hold one) is compared with the current figures split the same way,
// so each endpoint pairs with itself; a baseline saved unsplit, as the CLI and the dashboard save
// every baseline, is compared unsplit (Technical Design §5.7).
func TestCompareSplitBaseline(t *testing.T) {
	f := newLoadFixture(t, 120, "gateway", "billing")
	h := New(f.opts)
	res, err := newServer(f.opts).newLoadAPI().computeStats(loadScope{})
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save("split", stats.Snapshot{Stats: res.figures(true).stats}, false); err != nil {
		t.Fatal(err)
	}
	if rec := send(h, "POST", "/api/v1/baselines", mutation(t, h), `{"name":"dashboard"}`); rec.Code != http.StatusCreated {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if _, errOut, exit := f.rewynd(t, "stats", "--save", "unsplit"); exit != 0 {
		t.Fatal(errOut)
	}
	for name, split := range map[string]bool{"split": true, "dashboard": false, "unsplit": false} {
		d := getJSON(t, h, "/api/v1/baselines/"+name+"/compare")["diff"].(map[string]any)
		endpoints := d["endpoints"].([]any)
		if len(endpoints) == 0 {
			t.Fatalf("%s: no endpoints", name)
		}
		for _, raw := range endpoints {
			e := raw.(map[string]any)
			if e["new"] != nil || e["gone"] != nil || (e["service"] != nil) != split || e["base_p95_ms"] != e["cur_p95_ms"] {
				t.Errorf("%s: endpoint %v does not pair with itself (split %v)", name, e, split)
			}
		}
	}
}

// TestDashboardSaveComparesInTheCLI is REQ-036 criterion 1 and REQ-037 criterion 3 over two entry
// services, where the stats view splits its endpoints by service: the baseline the dashboard saves
// holds what `rewynd stats --save` would write for the same scope, so `rewynd stats --baseline
// <name> --json` pairs every endpoint, and the dashboard's comparison equals it, before and after
// the traffic changes.
func TestDashboardSaveComparesInTheCLI(t *testing.T) {
	f := newLoadFixture(t, 120, "gateway", "billing")
	h := New(f.opts)
	if shown := getJSON(t, h, "/api/v1/stats"); shown["split_by_service"] != true {
		t.Fatalf("the stats view does not split two services: %v", shown["split_by_service"])
	}
	if rec := send(h, "POST", "/api/v1/baselines", mutation(t, h), `{"name":"before"}`); rec.Code != http.StatusCreated {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if _, errOut, exit := f.rewynd(t, "stats", "--save", "cli"); exit != 0 {
		t.Fatal(errOut)
	}
	saved, err := baseline.Load("before")
	if err != nil {
		t.Fatal(err)
	}
	byCLI, err := baseline.Load("cli")
	if err != nil {
		t.Fatal(err)
	}
	equalJSON(t, "the dashboard's figures and the CLI's", saved.Stats, byCLI.Stats)

	for round, cli := range [][]string{nil, {"--last", "60"}} {
		if round == 1 {
			seedLoad(t, f.st, 120, 40, []string{"billing", "gateway"}) // the traffic changed
		}
		target := "/api/v1/baselines/before/compare"
		if cli != nil {
			target += "?last=60"
		}
		api := getJSON(t, h, target)
		out, errOut, exit := f.rewynd(t, append([]string{"stats", "--baseline", "before", "--json"}, cli...)...)
		if exit != 0 {
			t.Fatalf("%s: rewynd exit %d: %s", target, exit, errOut)
		}
		var diff map[string]any
		if err := json.Unmarshal([]byte(out), &diff); err != nil {
			t.Fatal(err)
		}
		equalJSON(t, target+" diff", api["diff"], diff)
		for _, raw := range diff["endpoints"].([]any) {
			if e := raw.(map[string]any); round == 0 && (e["new"] != nil || e["gone"] != nil || e["service"] != nil) {
				t.Errorf("%s: the CLI does not pair endpoint %v with itself", target, e)
			}
		}
	}
}

// TestCompareRefusals: a missing baseline is 404, a file that is not a snapshot is 422
// unreadable-baseline, and a name that would leave snapshots/ is 400, as is a bad scope.
func TestCompareRefusals(t *testing.T) {
	f := newLoadFixture(t, 20, "api")
	h := New(f.opts)
	if err := saveFile("before", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.snapshotsDir(), "broken.json"), []byte(`["not","a","snapshot"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := decodeProblem(t, send(h, "GET", "/api/v1/baselines/nosuch/compare", nil, ""), http.StatusNotFound, "not-found"); p["name"] != "nosuch" {
		t.Errorf("not-found names %v", p["name"])
	}
	if p := decodeProblem(t, send(h, "GET", "/api/v1/baselines/broken/compare", nil, ""), http.StatusUnprocessableEntity, "unreadable-baseline"); p["name"] != "broken" {
		t.Errorf("unreadable-baseline names %v", p["name"])
	}
	for target, param := range map[string]string{
		"/api/v1/baselines/..%2Fx/compare":                                     "name",
		"/api/v1/baselines/a%2Fb/compare":                                      "name",
		"/api/v1/baselines/..%2F..%2Fetc%2Fpasswd/compare":                     "name",
		"/api/v1/baselines/" + strings.Repeat("n", 251) + "/compare":           "name",
		"/api/v1/baselines/before/compare?last=0":                              "last",
		"/api/v1/baselines/before/compare?service=nosuch":                      "service",
		"/api/v1/baselines/nosuch/compare?service=" + strings.Repeat("s", 257): "service",
	} {
		if p := decodeProblem(t, send(h, "GET", target, nil, ""), http.StatusBadRequest, "invalid-parameter"); p["param"] != param {
			t.Errorf("%.70s: param %v, want %s", target, p["param"], param)
		}
	}
}

// TestSaveBaseline is AC-4: a save with the token creates snapshots/<name>.json (201), private to
// its user, holding the figures the stats view shows and the scope as the CLI records it, and
// `rewynd stats --baseline` reads it. A taken name is 409 conflict without replace, and with
// replace true the baseline is replaced (200).
func TestSaveBaseline(t *testing.T) {
	f := newLoadFixture(t, 120, "gateway", "billing")
	h := New(f.opts)
	guard := mutation(t, h)

	rec := send(h, "POST", "/api/v1/baselines", guard, `{"name":"before"}`)
	if rec.Code != http.StatusCreated || rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("save: status %d, headers %v: %s", rec.Code, rec.Header(), rec.Body)
	}
	created := decodeBody(t, rec.Body.String())
	at, err := time.Parse(time.RFC3339, created["saved_at"].(string))
	if err != nil || time.Since(at) > time.Minute || created["api_version"] != float64(1) || created["name"] != "before" || created["scope"] != nil || created["readable"] != true || created["writable"] != true {
		t.Fatalf("created %v", created)
	}
	path := filepath.Join(f.snapshotsDir(), "before.json")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("snapshots/before.json has mode %v, want 0600", fi.Mode().Perm())
	}
	var file map[string]any
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	// The figures `rewynd stats --save` writes for the same scope: unsplit, though the stats view
	// splits these two services.
	out, errOut, exit := f.rewynd(t, "stats", "--json")
	if exit != 0 {
		t.Fatalf("rewynd stats --json: exit %d: %s", exit, errOut)
	}
	var cliStats map[string]any
	if err := json.Unmarshal([]byte(out), &cliStats); err != nil {
		t.Fatal(err)
	}
	equalJSON(t, "the saved figures", without(file, "saved_at"), cliStats)
	if file["saved_at"] != created["saved_at"] {
		t.Errorf("file saved_at %v, response %v", file["saved_at"], created["saved_at"])
	}
	out, errOut, exit = f.rewynd(t, "stats", "--baseline", "before", "--json")
	if exit != 0 {
		t.Fatalf("rewynd stats --baseline before: exit %d: %s", exit, errOut)
	}
	var diff map[string]any
	if err := json.Unmarshal([]byte(out), &diff); err != nil {
		t.Fatal(err)
	}
	equalJSON(t, "the CLI's reading of the saved baseline", diff["base"], cliStats)
	equalJSON(t, "the dashboard's comparison", getJSON(t, h, "/api/v1/baselines/before/compare")["diff"], diff)
	if _, errOut, exit := f.rewynd(t, "stats", "--baseline", "before"); exit != 0 {
		t.Fatalf("rewynd stats --baseline before (text): exit %d: %s", exit, errOut)
	}

	// A scoped save records its scope as `rewynd stats --save --service --last` does: the CLI
	// compares the same scope against it without a warning, and with the API's figures.
	if rec := send(h, "POST", "/api/v1/baselines", guard, `{"name":"billing-50","services":["billing"],"last":50}`); rec.Code != http.StatusCreated {
		t.Fatalf("scoped save: %d %s", rec.Code, rec.Body)
	}
	raw, _ = os.ReadFile(filepath.Join(f.snapshotsDir(), "billing-50.json"))
	_ = json.Unmarshal(raw, &file)
	if mustJSON(t, file["scope"]) != `{"last":50,"services":["billing"]}` {
		t.Errorf("recorded scope %s", mustJSON(t, file["scope"]))
	}
	out, errOut, _ = f.rewynd(t, "stats", "--baseline", "billing-50", "--service", "billing", "--last", "50", "--json")
	_ = json.Unmarshal([]byte(out), &diff)
	api := getJSON(t, h, "/api/v1/baselines/billing-50/compare?service=billing&last=50")
	equalJSON(t, "the scoped comparison", api["diff"], diff)
	if strings.Contains(errOut, "warning") || api["scope_mismatch"] != false {
		t.Errorf("same scope: CLI says %q, scope_mismatch %v", errOut, api["scope_mismatch"])
	}

	// A taken name: 409 without replace, and the file is left as it was, even when the figures
	// have changed since.
	before, _ := os.ReadFile(path)
	seedLoad(t, f.st, 120, 30, []string{"gateway"})
	rec = send(h, "POST", "/api/v1/baselines", guard, `{"name":"before"}`)
	if p := decodeProblem(t, rec, http.StatusConflict, "conflict"); p["name"] != "before" {
		t.Errorf("conflict names %v", p["name"])
	}
	if now, _ := os.ReadFile(path); string(now) != string(before) {
		t.Error("a refused save changed the file")
	}
	rec = send(h, "POST", "/api/v1/baselines", guard, `{"name":"before","replace":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("replace: %d %s", rec.Code, rec.Body)
	}
	after, _ := os.ReadFile(path)
	_ = json.Unmarshal(after, &file)
	if string(after) == string(before) || file["total"] != getJSON(t, h, "/api/v1/stats")["stats"].(map[string]any)["total"] {
		t.Errorf("replace did not write the current figures: total %v", file["total"])
	}
	if rec := send(h, "POST", "/api/v1/baselines", guard, `{"name":"fresh","replace":true}`); rec.Code != http.StatusCreated {
		t.Errorf("replace of a new name: %d, want 201", rec.Code)
	}
	if got := files(t, f.snapshotsDir()); strings.Join(got, ",") != "before.json,billing-50.json,fresh.json" {
		t.Errorf("snapshots/ holds %v", got)
	}
}

// TestSaveRefusesT9Names is AC-4 and threat T9: every name of the table, and the other names
// REQ-036 refuses, is 400 and writes nothing anywhere, inside snapshots/ or outside it.
func TestSaveRefusesT9Names(t *testing.T) {
	f := newLoadFixture(t, 20, "api")
	h := New(f.opts)
	guard := mutation(t, h)
	if rec := send(h, "POST", "/api/v1/baselines", guard, `{"name":"kept"}`); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	dataDir, parent := files(t, f.opts.DataDir), files(t, filepath.Dir(f.opts.DataDir))
	names := []string{"../x", "..", "a/b", `a\b`, ".hidden", "-x", strings.Repeat("n", 65), "",
		"a..b", "a b", "/abs", "../../x", `..\x`, "x/../../y", "kept/../../z", "\x00", "n\n", "é"}
	for _, name := range names {
		body, _ := json.Marshal(map[string]any{"name": name, "replace": true})
		if p := decodeProblem(t, send(h, "POST", "/api/v1/baselines", guard, string(body)), http.StatusBadRequest, "invalid-parameter"); p["param"] != "name" {
			t.Errorf("%q: param %v, want name", name, p["param"])
		}
	}
	if got := files(t, f.snapshotsDir()); strings.Join(got, ",") != "kept.json" {
		t.Errorf("snapshots/ holds %v after the refusals", got)
	}
	if got := files(t, f.opts.DataDir); !slices.Equal(got, dataDir) {
		t.Errorf("the data directory changed: %v, was %v", got, dataDir)
	}
	if got := files(t, filepath.Dir(f.opts.DataDir)); !slices.Equal(got, parent) {
		t.Errorf("the directory above the data directory changed: %v, was %v", got, parent)
	}
}

// TestBaselineMutationsNeedTheGuard is AC-4, AC-5 and NFR-004: a save or delete without the
// dashboard's origin and token, or in another form than JSON, is refused by the mutation guard
// and changes nothing.
func TestBaselineMutationsNeedTheGuard(t *testing.T) {
	f := newLoadFixture(t, 20, "api")
	h := New(f.opts)
	good := mutation(t, h)
	if rec := send(h, "POST", "/api/v1/baselines", good, `{"name":"kept"}`); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	with := func(edit func(http.Header)) http.Header {
		hd := http.Header{}
		for k, v := range good {
			hd[k] = v
		}
		edit(hd)
		return hd
	}
	refusals := []struct {
		name   string
		header http.Header
		body   string
		status int
	}{
		{"no token", with(func(h http.Header) { h.Del(tokenHeader) }), `{"name":"x"}`, http.StatusForbidden},
		{"a wrong token", with(func(h http.Header) { h.Set(tokenHeader, strings.Repeat("0", 64)) }), `{"name":"x"}`, http.StatusForbidden},
		{"no Origin", with(func(h http.Header) { h.Del("Origin") }), `{"name":"x"}`, http.StatusForbidden},
		{"another origin", with(func(h http.Header) { h.Set("Origin", "https://attacker.example") }), `{"name":"x"}`, http.StatusForbidden},
		{"a cross-site form", http.Header{"Origin": {"https://attacker.example"}, "Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"cross-site"}}, `name=x`, http.StatusForbidden},
		{"text/plain", with(func(h http.Header) { h.Set("Content-Type", "text/plain") }), `{"name":"x"}`, http.StatusUnsupportedMediaType},
		{"a body over 4 KiB", good, `{"name":"x","services":["` + strings.Repeat("s", 4100) + `"]}`, http.StatusRequestEntityTooLarge},
	}
	for _, r := range refusals {
		if rec := send(h, "POST", "/api/v1/baselines", r.header, r.body); rec.Code != r.status {
			t.Errorf("save with %s: status %d, want %d", r.name, rec.Code, r.status)
		}
		if r.status == http.StatusForbidden {
			if rec := send(h, "DELETE", "/api/v1/baselines/kept", r.header, ""); rec.Code != http.StatusForbidden {
				t.Errorf("delete with %s: status %d, want 403", r.name, rec.Code)
			}
		}
	}
	if got := files(t, f.snapshotsDir()); strings.Join(got, ",") != "kept.json" {
		t.Errorf("snapshots/ holds %v after the refused requests", got)
	}
	if rec := send(h, "GET", "/api/v1/baselines/kept", nil, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET on the delete route: %d, want 405", rec.Code)
	}
}

// TestSaveBodyValidation is NFR-009 for the save body: one JSON object of the known fields, a
// valid name, and a scope within the §6.1 bounds of recorded services. Refusals write nothing.
func TestSaveBodyValidation(t *testing.T) {
	f := newLoadFixture(t, 20, "api")
	h := New(f.opts)
	guard := mutation(t, h)
	for body, param := range map[string]string{
		`not json`:                            "body",
		`{"name":"a","colour":"red"}`:         "body",
		`{"name":"a"} {"name":"b"}`:           "body",
		`{"name":5}`:                          "body",
		`{"name":"a","last":1.5}`:             "body",
		`{"name":"a","services":"api"}`:       "body",
		`[]`:                                  "body",
		`{"name":"a","last":0}`:               "last",
		`{"name":"a","last":1001}`:            "last",
		`{"name":"a","services":[""]}`:        "services",
		`{"name":"a","services":["a\u0000"]}`: "services",
		`{"name":"a","services":["nosuch"]}`:  "services",
		`{"name":"a","services":["api",` + strings.Repeat(`"x",`, 50) + `"y"]}`: "services",
	} {
		if p := decodeProblem(t, send(h, "POST", "/api/v1/baselines", guard, body), http.StatusBadRequest, "invalid-parameter"); p["param"] != param {
			t.Errorf("%.50s: param %v, want %s", body, p["param"], param)
		}
	}
	if got := files(t, f.snapshotsDir()); len(got) != 0 {
		t.Errorf("refused saves wrote %v", got)
	}
	for _, body := range []string{`{"name":"a","last":null,"services":null}`, `{"name":"b","services":[],"last":1000}`, `{"name":"c","services":["api","api"]}`} {
		if rec := send(h, "POST", "/api/v1/baselines", guard, body); rec.Code != http.StatusCreated {
			t.Errorf("%s: status %d: %s", body, rec.Code, rec.Body)
		}
	}
}

// TestDeleteBaseline is AC-5: a delete with the token is 204, after which `rewynd stats
// --baseline <name>` reports that no such baseline exists; a second delete is 404, and a name
// the dashboard could not have saved is 400 and leaves its file alone.
func TestDeleteBaseline(t *testing.T) {
	f := newLoadFixture(t, 20, "api")
	h := New(f.opts)
	guard := mutation(t, h)
	if rec := send(h, "POST", "/api/v1/baselines", guard, `{"name":"before"}`); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	for _, name := range []string{".hidden", "before v2"} {
		if _, errOut, exit := f.rewynd(t, "stats", "--save", name); exit != 0 {
			t.Fatal(errOut)
		}
	}
	if _, _, exit := f.rewynd(t, "stats", "--baseline", "before"); exit != 0 {
		t.Fatal("the baseline is not readable before the delete")
	}
	rec := send(h, "DELETE", "/api/v1/baselines/before", guard, "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("delete: status %d, body %q", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(f.snapshotsDir(), "before.json")); !os.IsNotExist(err) {
		t.Errorf("snapshots/before.json after the delete: %v", err)
	}
	_, errOut, exit := f.rewynd(t, "stats", "--baseline", "before")
	if exit != 1 || !strings.Contains(errOut, `no baseline "before"`) {
		t.Errorf("rewynd stats --baseline before after the delete: exit %d, %q", exit, errOut)
	}
	if p := decodeProblem(t, send(h, "DELETE", "/api/v1/baselines/before", guard, ""), http.StatusNotFound, "not-found"); p["name"] != "before" {
		t.Errorf("not-found names %v", p["name"])
	}
	// The mux itself redirects a ".." segment to the cleaned path, so no handler sees it. Its status
	// is 307 since Go 1.26 (core/go.mod's toolchain line) and 301 before.
	if rec := send(h, "DELETE", "/api/v1/baselines/..", guard, ""); (rec.Code != http.StatusTemporaryRedirect && rec.Code != http.StatusMovedPermanently) || rec.Header().Get("Location") != "/api/v1" {
		t.Errorf("DELETE /api/v1/baselines/..: status %d to %q, want the mux's redirect to /api/v1", rec.Code, rec.Header().Get("Location"))
	}
	for _, target := range []string{".hidden", "before%20v2", "a..b", "-x", "..%2Fx", "%2E%2E", strings.Repeat("n", 65)} {
		if p := decodeProblem(t, send(h, "DELETE", "/api/v1/baselines/"+target, guard, ""), http.StatusBadRequest, "invalid-parameter"); p["param"] != "name" {
			t.Errorf("%s: param %v", target, p["param"])
		}
	}
	if got := files(t, f.snapshotsDir()); strings.Join(got, ",") != ".hidden.json,before v2.json" {
		t.Errorf("snapshots/ holds %v, want the two CLI baselines untouched", got)
	}
}

// TestBaselineGoldens pins the baseline JSON the frontend's contract test decodes. The saved time
// the API stamps on a save is replaced by a fixed time; the others are fixed by the test.
func TestBaselineGoldens(t *testing.T) {
	f := newLoadFixture(t, 12, "gateway", "billing")
	h := New(f.opts)
	guard := mutation(t, h)
	if err := baseline.Save("before", stats.Snapshot{Stats: stats.Stats{Total: 4, Latency: stats.Percentiles{P50: 10, P95: 20, P99: 30, Max: 40},
		Endpoints: []stats.Endpoint{{Method: "GET", Route: "/health", Count: 4, P95Ms: 20, MaxMs: 40}}}, SavedAt: "2026-10-27T09:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save("billing-only", stats.Snapshot{Scope: &stats.Scope{Services: []string{"billing"}, Last: 5}, SavedAt: "2026-10-26T09:00:00Z"}, false); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(f.snapshotsDir(), "broken.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	if err := os.Chtimes(broken, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	golden(t, "baselines.json", send(h, "GET", "/api/v1/baselines", nil, ""), f, "")
	golden(t, "baseline-compare.json", send(h, "GET", "/api/v1/baselines/before/compare?service=billing", nil, ""), f, "")
	golden(t, "baseline-saved.json", scrubbed(send(h, "POST", "/api/v1/baselines", guard, `{"name":"after","services":["gateway"],"last":5}`)), f, "")
	golden(t, "baseline-conflict.json", send(h, "POST", "/api/v1/baselines", guard, `{"name":"after"}`), f, "")
	golden(t, "baseline-not-found.json", send(h, "GET", "/api/v1/baselines/nosuch/compare", nil, ""), f, "")
	golden(t, "baseline-unreadable.json", send(h, "GET", "/api/v1/baselines/broken/compare", nil, ""), f, "")
	golden(t, "baseline-invalid-name.json", send(h, "DELETE", "/api/v1/baselines/.hidden", guard, ""), f, "")
}
