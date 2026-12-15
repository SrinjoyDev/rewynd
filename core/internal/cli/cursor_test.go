package cli

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
)

// The recording cursor on the CLI (agent-loop REQ-102, REWYND-035): status --json and clear --json
// print it, and watch --since waits from it, each through the real command in its own process.

var cursorFormat = regexp.MustCompile(`^rc1\.[0-9a-f]{16}\.(0|[1-9][0-9]*)$`)

// statusCursor is the cursor `rewynd status --json` prints.
func statusCursor(t *testing.T, f fixture) string {
	t.Helper()
	c, ok := contracttest.At(f.json(t, "status", "--json"))["cursor"].(string)
	if !ok {
		t.Fatal("status --json has no string cursor")
	}
	return c
}

// TestStatusAndClearCursor is AC-1: status --json carries the recording position as a string
// cursor; clear --json prints {"cleared": true, "cursor": …} on stdout and nothing on stderr, the
// cursor being the position the clear was made at; clear without --json behaves as before.
func TestStatusAndClearCursor(t *testing.T) {
	f, _ := serviceFixture(t)
	recordReq(t, f, 1, "GET", "/api/a", 200)
	h, err := f.st.Head()
	if err != nil {
		t.Fatal(err)
	}
	if c := statusCursor(t, f); c != h.Cursor || !cursorFormat.MatchString(c) {
		t.Errorf("status --json cursor = %q, want the head's %q", c, h.Cursor)
	}

	r := f.run(t, "clear", "--json")
	if want := "{\n  \"cleared\": true,\n  \"cursor\": \"" + h.Cursor + "\"\n}\n"; r.exit != 0 || string(r.stdout) != want || len(r.stderr) > 0 {
		t.Errorf("clear --json: exit %d, stdout %q, stderr %q; want stdout %q", r.exit, r.stdout, r.stderr, want)
	}
	if n, _ := f.st.Count(); n != 0 {
		t.Errorf("clear --json left %d requests", n)
	}
	// A clear moves no position, so status still prints the same cursor.
	if c := statusCursor(t, f); c != h.Cursor {
		t.Errorf("status --json after the clear = %q, want %q", c, h.Cursor)
	}

	recordReq(t, f, 2, "GET", "/api/b", 200)
	if r := f.run(t, "clear"); r.exit != 0 || len(r.stdout) > 0 || string(r.stderr) != "cleared\n" {
		t.Errorf("clear: exit %d, stdout %q, stderr %q; want only \"cleared\" on stderr", r.exit, r.stdout, r.stderr)
	}
	if n, _ := f.st.Count(); n != 0 {
		t.Errorf("clear left %d requests", n)
	}
}

// TestWatchSince is AC-3 and AC-6: with the cursor status --json printed after B was recorded and
// before A, watch --since returns A, although B is the newer by start time and watch without it
// returns B; and watch --json still prints the bare request, exactly as show does, with no cursor.
func TestWatchSince(t *testing.T) {
	f, _ := serviceFixture(t)
	recordReq(t, f, 2, "POST", "/api/b", 500)
	c := statusCursor(t, f)
	recordReq(t, f, 1, "POST", "/api/a", 500)

	got := f.json(t, "watch", "--since", c, "--status", "5xx", "--json", "--timeout", "5s")
	if ids := idsOf(t, got); !slices.Equal(ids, []string{waitID(1)}) {
		t.Fatalf("watch --since = %v, want %s", ids, waitID(1))
	}
	if _, ok := contracttest.At(got)["cursor"]; ok {
		t.Error("watch --json printed a cursor")
	}
	if d := contracttest.Diff("", f.json(t, "show", waitID(1), "--json"), got); len(d) > 0 {
		t.Errorf("watch --since --json is not the request show --json prints: %v", d)
	}
	if ids := idsOf(t, f.json(t, "watch", "--status", "5xx", "--json", "--timeout", "5s")); !slices.Equal(ids, []string{waitID(2)}) {
		t.Errorf("watch without --since = %v, want %s", ids, waitID(2))
	}
}

// TestWatchSinceAfterAClear is AC-4: a cursor status --json printed before a clear, and the one
// clear --json printed, each return the first request recorded after the clear.
func TestWatchSinceAfterAClear(t *testing.T) {
	f, _ := serviceFixture(t)
	recordReq(t, f, 1, "GET", "/api/before", 500)
	before := statusCursor(t, f)
	if r := f.run(t, "clear"); r.exit != 0 {
		t.Fatalf("clear: exit %d, stderr %q", r.exit, r.stderr)
	}
	recordReq(t, f, 2, "GET", "/api/after", 500)
	if ids := idsOf(t, f.json(t, "watch", "--since", before, "--json", "--timeout", "5s")); !slices.Equal(ids, []string{waitID(2)}) {
		t.Errorf("watch --since <cursor before the clear> = %v, want %s", ids, waitID(2))
	}

	c, _ := contracttest.At(f.json(t, "clear", "--json"))["cursor"].(string)
	recordReq(t, f, 3, "GET", "/api/after-json", 500)
	if ids := idsOf(t, f.json(t, "watch", "--since", c, "--json", "--timeout", "5s")); !slices.Equal(ids, []string{waitID(3)}) {
		t.Errorf("watch --since <clear --json cursor> = %v, want %s", ids, waitID(3))
	}
}

// TestWatchSinceRefusals is AC-5: a malformed cursor, a cursor of another recording database,
// and --since with --lookback (0s included) are each refused with one line and a non-zero exit,
// before watch waits.
func TestWatchSinceRefusals(t *testing.T) {
	f, _ := serviceFixture(t)
	recordReq(t, f, 1, "GET", "/api/x", 500)
	c := statusCursor(t, f)
	other, _ := serviceFixture(t)
	foreign := statusCursor(t, other)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--since", "nope"}, "invalid cursor: nope"},
		{[]string{"--since", ""}, "invalid cursor: "},
		{[]string{"--since", c + "0"}, "invalid cursor: " + c + "0"}, // a position not reached yet
		{[]string{"--since", foreign}, "cursor belongs to a different recording database"},
		{[]string{"--since", c, "--lookback", "5s"}, "use either --since or --lookback, not both"},
		{[]string{"--since", c, "--lookback", "0s"}, "use either --since or --lookback, not both"},
		{[]string{"--lookback", "1m", "--since", "nope"}, "use either --since or --lookback, not both"},
	} {
		start := time.Now()
		r := f.run(t, append([]string{"watch", "--json", "--timeout", "30s"}, tc.args...)...)
		if r.exit == 0 || len(r.stdout) > 0 || string(r.stderr) != "error: "+tc.want+"\n" {
			t.Errorf("watch %q: exit %d, stdout %q, stderr %q; want %q", tc.args, r.exit, r.stdout, r.stderr, "error: "+tc.want)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("watch %q waited %v before refusing", tc.args, took)
		}
	}
}
