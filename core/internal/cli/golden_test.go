package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The JSON CLI contract (dashboard REQ-060, agent-loop REQ-170): every --json output and every
// flag is compared with the goldens in testdata/golden, recorded at today's behaviour.

var update = flag.Bool("update", false, "rewrite testdata/golden from today's output (refused when CI is set)")

func golden() contracttest.Golden {
	return contracttest.Golden{Dir: filepath.Join("testdata", "golden"), Update: *update}
}

// cliHelperVar makes the re-executed test binary act as the rewynd binary.
const cliHelperVar = "REWYND_CONTRACTTEST_CLI"

func TestMain(m *testing.M) {
	if os.Getenv(cliHelperVar) == "1" {
		// Exactly what cmd/rewynd's main does.
		if err := Execute("0.0.0-contracttest"); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fixture is a seeded buffer and a data directory of the test's own.
type fixture struct {
	st       *store.Store
	db, home string
}

func newFixture(t *testing.T) fixture {
	st, db := contracttest.Seed(t)
	return fixture{st: st, db: db, home: t.TempDir()}
}

type result struct {
	stdout, stderr []byte
	exit           int
}

// run runs `rewynd <args>` against the fixture in its own process.
func (f fixture) run(t *testing.T, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := contracttest.Command(ctx, t, cliHelperVar, f.home, f.db, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	r := result{}
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState == nil {
			t.Fatalf("rewynd %s: %v", strings.Join(args, " "), err)
		}
		r.exit = cmd.ProcessState.ExitCode()
	}
	r.stdout, r.stderr = out.Bytes(), errb.Bytes()
	return r
}

// json runs a --json command, requires it to succeed with nothing on stderr (agents may merge
// the two streams) and to print one value indented as printJSON does, and decodes it.
func (f fixture) json(t *testing.T, args ...string) any {
	t.Helper()
	r := f.run(t, args...)
	if r.exit != 0 || len(r.stderr) > 0 {
		t.Fatalf("rewynd %s: exit %d, stderr %q", strings.Join(args, " "), r.exit, r.stderr)
	}
	var compact, indented bytes.Buffer
	if err := json.Compact(&compact, r.stdout); err != nil {
		t.Fatalf("rewynd %s: not JSON: %v\n%s", strings.Join(args, " "), err, r.stdout)
	}
	if err := json.Indent(&indented, compact.Bytes(), "", "  "); err != nil {
		t.Fatal(err)
	}
	indented.WriteByte('\n')
	if !bytes.Equal(indented.Bytes(), r.stdout) {
		t.Errorf("rewynd %s: output is not two-space indented JSON", strings.Join(args, " "))
	}
	v, err := contracttest.Decode(r.stdout)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestGoldenCLIJSON(t *testing.T) {
	g := golden()
	f := newFixture(t) // read-only cases share one buffer

	t.Run("watch", func(t *testing.T) {
		// A matching request is already recorded, so the wait returns at once.
		g.Check(t, "cli/watch", "watch", f.json(t, "watch", "--json", "--status", "5xx", "--timeout", "5s"))
	})
	t.Run("watch-timeout", func(t *testing.T) {
		// Agents match on this prefix (agent-loop REQ-101 criterion 9, REQ-104 criterion 1).
		r := f.run(t, "watch", "--json", "--path", "/no-such-path", "--timeout", "0s")
		if r.exit == 0 || len(r.stdout) > 0 || !strings.HasPrefix(string(r.stderr), "error: timed out after 0s with no matching request") {
			t.Errorf("exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
		}
	})
	t.Run("ls", func(t *testing.T) {
		g.Check(t, "cli/ls", "ls", f.json(t, "ls", "--json"))
	})
	for _, req := range contracttest.Seeded {
		t.Run("show/"+req.Name, func(t *testing.T) {
			g.Check(t, "cli/show", "show."+req.Name, f.json(t, "show", req.ID[:8], "--json"))
		})
		t.Run("diagnose/"+req.Name, func(t *testing.T) {
			g.Check(t, "cli/diagnose", "diagnose."+req.Name, f.json(t, "diagnose", req.ID[:8], "--json"))
		})
	}
	t.Run("stats", func(t *testing.T) {
		g.Check(t, "cli/stats", "stats", f.json(t, "stats", "--json"))
	})
	t.Run("last-error", func(t *testing.T) {
		g.Check(t, "cli/last-error", "last-error", f.json(t, "last-error", "--json"))
	})
	t.Run("status", func(t *testing.T) {
		// `running` reports whether anything accepts connections on the fixed OTLP address, which
		// no test controls: the value must match what the test sees there, and only its type is
		// pinned in the golden.
		before := dialOK(config.DefaultOTLPAddr)
		v := f.json(t, "status", "--json")
		after := dialOK(config.DefaultOTLPAddr)
		obj, _ := v.(map[string]any)
		running, ok := obj["running"].(bool)
		if !ok {
			t.Fatalf("status --json: running is not a boolean: %v", obj["running"])
		}
		if running != before && running != after {
			t.Errorf("status --json: running = %v, but %s answered %v", running, config.DefaultOTLPAddr, before)
		}
		obj["running"] = "<boolean: a core accepts connections on " + config.DefaultOTLPAddr + ">"
		g.Check(t, "cli/status", "status", v)
	})

	t.Run("clear", func(t *testing.T) {
		// A buffer of its own, since clear empties it. The cursor is the recording position, which
		// is random per database: it must be the head's before the clear, and the golden pins its
		// type (agent-loop REQ-102).
		f := newFixture(t)
		h, err := f.st.Head()
		if err != nil {
			t.Fatal(err)
		}
		v := f.json(t, "clear", "--json")
		obj, _ := v.(map[string]any)
		if obj["cursor"] != h.Cursor {
			t.Errorf("clear --json: cursor %v, want the position before the clear, %s", obj["cursor"], h.Cursor)
		}
		obj["cursor"] = "<string: the recording position at the clear, rc1.<db_id>.<ingest_seq>>"
		g.Check(t, "cli/clear", "clear", v)
	})

	t.Run("stats-baseline", func(t *testing.T) {
		f := newFixture(t)
		if r := f.run(t, "stats", "--save", "before"); r.exit != 0 {
			t.Fatalf("stats --save: exit %d, stderr %q", r.exit, r.stderr)
		}
		b, err := os.ReadFile(filepath.Join(f.home, "snapshots", "before.json"))
		if err != nil {
			t.Fatal(err)
		}
		snap, err := contracttest.Decode(b)
		if err != nil {
			t.Fatal(err)
		}
		g.Check(t, "cli/stats-snapshot", "stats-snapshot", snap)

		contracttest.Record(t, f.st).Probe(0, "POST", "/api/probe", 201) // one new endpoint since the baseline
		g.Check(t, "cli/stats-baseline", "stats-baseline", f.json(t, "stats", "--baseline", "before", "--json"))
	})

	t.Run("tail", func(t *testing.T) {
		g.Check(t, "cli/tail", "tail", tailArrivals(t, newFixture(t)))
	})
}

// tailSyncPath marks the requests that only synchronise with a running `tail`.
const tailSyncPath = "/__contracttest/tail-sync"

// tailArrivals runs `tail --json`, records one request while it runs, and returns the JSON lines
// tail printed for it. tail prints only requests it has not listed before, so the probe is
// recorded only after tail has printed a sync request: by then it has listed the seeded buffer
// and is polling. tail runs until stopped, so the test stops it.
func tailArrivals(t *testing.T, f fixture) []any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := contracttest.Command(ctx, t, cliHelperVar, f.home, f.db, "tail", "--json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	next := func(wait time.Duration) (map[string]any, bool) {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("tail exited; stderr %q", stderr.String())
			}
			v, err := contracttest.Decode([]byte(l))
			if err != nil {
				t.Fatalf("tail printed a line that is not one JSON value: %q", l)
			}
			obj, _ := v.(map[string]any)
			return obj, true
		case <-time.After(wait):
			return nil, false
		}
	}

	rec := contracttest.Record(t, f.st)
	for n := 1; ; n++ {
		if n > 40 {
			t.Fatal("tail printed none of the sync requests")
		}
		rec.Probe(n, "GET", tailSyncPath, 200)
		if _, ok := next(500 * time.Millisecond); ok {
			break
		}
	}
	rec.Probe(0, "POST", "/api/probe", 201)
	var got []any
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		// After the probe arrives, keep reading for a few polls, so a duplicate line shows up.
		wait := 10 * time.Second
		if len(got) > 0 {
			wait = 700 * time.Millisecond
		}
		obj, ok := next(wait)
		if !ok {
			break
		}
		if obj["path"] != tailSyncPath {
			got = append(got, obj)
		}
	}
	if len(got) == 0 {
		t.Fatal("tail did not print the request recorded while it ran")
	}
	return got
}

func TestGoldenCLIFlags(t *testing.T) {
	golden().Check(t, "cli/flags", "flags", flagsDoc(t, newRoot("0.0.0-contracttest")))
}

// flagsDoc describes every command and its flags as the golden pins them: name, type, default
// and shorthand. Usage text is not a contract.
func flagsDoc(t *testing.T, root *cobra.Command) any {
	t.Helper()
	doc := map[string]any{}
	for _, c := range root.Commands() {
		flags := map[string]any{}
		c.Flags().VisitAll(func(f *pflag.Flag) {
			flags[f.Name] = map[string]any{"type": f.Value.Type(), "default": f.DefValue, "shorthand": f.Shorthand}
		})
		doc[c.Name()] = flags
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	v, err := contracttest.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestGoldenCLIDetectsContractChanges changes real outputs the way a careless later card could,
// and proves the comparison with the committed goldens catches each change (dashboard REQ-060
// criteria 1 and 2) while letting every listed addition through.
func TestGoldenCLIDetectsContractChanges(t *testing.T) {
	at := contracttest.At
	g := golden()
	show := newFixture(t).json(t, "show", contracttest.Seeded[4].ID[:8], "--json") // orders-update
	flags := flagsDoc(t, newRoot("0.0.0-contracttest"))
	setFlag := func(v any, cmd, flag string) {
		at(v, cmd)[flag] = map[string]any{"type": "string", "default": "", "shorthand": ""}
	}

	cases := []struct {
		name, surface, golden string
		base                  any
		edit                  func(v any)
		ok                    bool
	}{
		{"show unchanged", "cli/show", "show.orders-update", show, func(any) {}, true},
		{"show drops a field", "cli/show", "show.orders-update", show, func(v any) { delete(at(v, "queries", 0), "statement") }, false},
		{"show renames a field", "cli/show", "show.orders-update", show, func(v any) {
			m := at(v)
			m["duration"] = m["duration_ms"]
			delete(m, "duration_ms")
		}, false},
		{"show retypes a field", "cli/show", "show.orders-update", show, func(v any) { at(v)["status_code"] = "200" }, false},
		{"show changes a value", "cli/show", "show.orders-update", show, func(v any) { at(v, "logs", 0)["level"] = "warn" }, false},
		{"show loses a span", "cli/show", "show.orders-update", show, func(v any) { at(v)["spans"] = at(v)["spans"].([]any)[1:] }, false},
		{"show adds an unlisted field", "cli/show", "show.orders-update", show, func(v any) { at(v)["cursor"] = "rc1.x.1" }, false},
		{"show adds Query.params (REQ-040)", "cli/show", "show.orders-update", show, func(v any) {
			at(v, "queries", 0)["params"] = []any{map[string]any{"key": "0", "value": "42"}}
		}, true},
		{"show adds dashboard_url, which only MCP wrappers may carry (REQ-055)", "cli/show", "show.orders-update", show,
			func(v any) { at(v)["dashboard_url"] = "http://127.0.0.1:4319/requests/c0ffee01" }, false},

		{"flags unchanged", "cli/flags", "flags", flags, func(any) {}, true},
		{"a flag renamed", "cli/flags", "flags", flags, func(v any) {
			m := at(v, "ls")
			m["slow-threshold"] = m["slow-ms"]
			delete(m, "slow-ms")
		}, false},
		{"a flag default changed", "cli/flags", "flags", flags, func(v any) { at(v, "watch", "timeout")["default"] = "30s" }, false},
		{"a flag retyped", "cli/flags", "flags", flags, func(v any) { at(v, "ls", "last")["type"] = "string" }, false},
		{"a shorthand changed", "cli/flags", "flags", flags, func(v any) { at(v, "export", "out")["shorthand"] = "f" }, false},
		{"a command removed", "cli/flags", "flags", flags, func(v any) { delete(at(v), "last-error") }, false},
		{"ls --service (REQ-110)", "cli/flags", "flags", flags, func(v any) { setFlag(v, "ls", "service") }, true},
		{"watch --since (REQ-102)", "cli/flags", "flags", flags, func(v any) { setFlag(v, "watch", "since") }, true},
		{"ls --since, listed only for watch", "cli/flags", "flags", flags, func(v any) { setFlag(v, "ls", "since") }, false},
		{"rewynd ui (REQ-002)", "cli/flags", "flags", flags, func(v any) { at(v)["ui"] = map[string]any{} }, true},
		{"an unlisted command", "cli/flags", "flags", flags, func(v any) { at(v)["purge"] = map[string]any{} }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := contracttest.Clone(c.base)
			c.edit(got)
			diffs, err := g.Diff(c.surface, c.golden, got)
			if err != nil {
				t.Fatal(err)
			}
			if c.ok && len(diffs) > 0 {
				t.Errorf("want accepted, got %v", diffs)
			}
			if !c.ok && len(diffs) == 0 {
				t.Error("the golden comparison missed the change")
			}
		})
	}
}
