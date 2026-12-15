package cli

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// `rewynd watch` on the shared wait (REWYND-034): --lookback (agent-loop REQ-103), the timeout
// message (REQ-104) and parity with the MCP tool wait_for_request (REQ-101 criterion 10).

// TestWatchLookback is AC-4: --lookback replaces the clear rule for one watch, and a value
// outside 0s to 10m is refused with one line before anything waits.
func TestWatchLookback(t *testing.T) {
	t.Run("0s straight after a clear", func(t *testing.T) {
		f, _ := serviceFixture(t)
		if r := f.run(t, "clear"); r.exit != 0 {
			t.Fatalf("clear: exit %d, stderr %q", r.exit, r.stderr)
		}
		recordReq(t, f, 1, "POST", "/api/orders", 500)
		r := f.run(t, "watch", "--status", "5xx", "--lookback", "0s", "--json", "--timeout", "1s")
		if r.exit == 0 || !strings.HasPrefix(string(r.stderr), "error: timed out after 1s with no matching request; the newest match was recorded ") {
			t.Fatalf("watch --lookback 0s returned a request recorded before it started: exit %d, stdout %s, stderr %q", r.exit, r.stdout, r.stderr)
		}
		if got := idsOf(t, f.json(t, "watch", "--status", "5xx", "--json", "--timeout", "1s")); !slices.Equal(got, []string{waitID(1)}) {
			t.Errorf("watch after the clear = %v, want %s", got, waitID(1))
		}
	})
	t.Run("2m returns a match recorded 90s earlier", func(t *testing.T) {
		f, short := oldMatchFixture(t, 90*time.Second)
		if r := f.run(t, "watch", "--status", "5xx", "--json", "--timeout", "1s"); r.exit == 0 ||
			!strings.Contains(string(r.stderr), "the newest match was recorded 1m3") || !strings.Contains(string(r.stderr), short+" POST /api/old 500") {
			t.Fatalf("watch without --lookback: exit %d, stderr %q; want the 30s window to skip it", r.exit, r.stderr)
		}
		v := f.json(t, "watch", "--status", "5xx", "--lookback", "2m", "--json", "--timeout", "1s")
		if got := contracttest.At(v)["path"]; got != "/api/old" {
			t.Errorf("watch --lookback 2m returned %v, want /api/old", got)
		}
	})
	t.Run("out of range", func(t *testing.T) {
		f, _ := oldMatchFixture(t, time.Second)
		for _, v := range []string{"-1s", "-1ns", "10m1s", "1h"} {
			start := time.Now()
			r := f.run(t, "watch", "--lookback", v, "--json", "--timeout", "30s")
			if r.exit == 0 || len(r.stdout) > 0 || string(r.stderr) != "error: lookback must be between 0s and 10m\n" {
				t.Errorf("--lookback %s: exit %d, stdout %q, stderr %q", v, r.exit, r.stdout, r.stderr)
			}
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("--lookback %s waited %v before refusing", v, took)
			}
		}
		for _, v := range []string{"0s", "10m"} {
			if r := f.run(t, "watch", "--status", "5xx", "--lookback", v, "--json", "--timeout", "0s"); strings.Contains(string(r.stderr), "lookback") {
				t.Errorf("--lookback %s refused: %q", v, r.stderr)
			}
		}
	})
}

// TestWatchServiceTimeout is AC-5 for watch --service: when no request in the buffer touched the
// scoped service, the timeout names the services seen.
func TestWatchServiceTimeout(t *testing.T) {
	f, _ := threeTraces(t)
	r := f.run(t, "watch", "--service", "Billing", "--json", "--timeout", "0s")
	want := "error: timed out after 0s with no matching request; nothing from service \"Billing\" is recorded. Services seen: billing, gateway.\n"
	if r.exit == 0 || len(r.stdout) > 0 || string(r.stderr) != want {
		t.Errorf("exit %d, stdout %q, stderr %q; want %q", r.exit, r.stdout, r.stderr, want)
	}
}

// TestWatchAndWaitForRequestAgree is AC-8 (REQ-101 criterion 10): `rewynd watch` and the MCP
// tool wait_for_request, run by the same binary on the same buffer, return the same request and
// time out with the same message.
func TestWatchAndWaitForRequestAgree(t *testing.T) {
	f, _ := oldMatchFixture(t, 2*time.Minute)
	recordReq(t, f, 2, "GET", "/api/new", 404)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var stderr bytes.Buffer
	cmd := contracttest.Command(ctx, t, cliHelperVar, f.home, f.db, "mcp")
	cmd.Stderr = &stderr
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "parity", Version: "1"}, nil).Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("rewynd mcp: %v; stderr %q", err, stderr.String())
	}
	defer cs.Close()
	tool := func(args map[string]any) (string, bool) {
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "wait_for_request", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*sdk.TextContent).Text, res.IsError
	}

	// The same old 5xx is skipped, with the same words.
	r := f.run(t, "watch", "--status", "5xx", "--json", "--timeout", "1s")
	msg, isErr := tool(map[string]any{"status": "5xx", "timeout_seconds": 1})
	cliMsg := strings.TrimSuffix(strings.TrimPrefix(string(r.stderr), "error: "), "\n")
	age := regexp.MustCompile(`recorded 2m[0-9]s before`)
	if r.exit == 0 || !isErr || age.ReplaceAllString(cliMsg, "AGE") != age.ReplaceAllString(msg, "AGE") || !strings.Contains(msg, "/api/old") {
		t.Errorf("watch: exit %d, %q\nwait_for_request: error=%v, %q\nwant the same timeout", r.exit, cliMsg, isErr, msg)
	}
	// The same new 4xx is returned.
	cli := f.json(t, "watch", "--status", "4xx", "--json", "--timeout", "5s")
	msg, isErr = tool(map[string]any{"status": "4xx", "timeout_seconds": 5})
	mcpOut, err := contracttest.Decode([]byte(msg))
	if err != nil || isErr {
		t.Fatalf("wait_for_request: error=%v, %v, %q", isErr, err, msg)
	}
	if d := contracttest.Diff("", cli, contracttest.At(mcpOut)["request"]); len(d) > 0 || contracttest.At(cli)["path"] != "/api/new" {
		t.Errorf("watch and wait_for_request returned different requests: %v", d)
	}
}

// waitID is the request id recordReq gives request n.
func waitID(n int) string { return fmt.Sprintf("0a17%028d", n) }

// recordReq records a one-span HTTP request n of service api, as the core records it, now.
func recordReq(t *testing.T, f fixture, n int, method, path string, status int) {
	t.Helper()
	id := waitID(n)
	if err := f.st.WriteBatch(store.Batch{Requests: []model.Request{{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP, Method: method,
		Path: path, StatusCode: status, Error: status >= 500, StartedAt: int64(n) * 1_000, EndedAt: int64(n)*1_000 + 500, DurationMs: 1}}}); err != nil {
		t.Fatal(err)
	}
}
