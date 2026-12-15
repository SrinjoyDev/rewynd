package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
)

// `rewynd mcp --service` and REWYND_SERVICE (agent-loop REQ-113 criteria 1, 2 and 5; REWYND-037
// AC-4), and the MCP service input against the CLI's --service on one recording (REQ-111
// criteria 1 and 2; AC-2), through the real commands in their own processes. The tool-by-tool
// scope tests are in internal/mcp.

// mcpSession starts `rewynd mcp <args>` on the fixture with env added, and opens a client
// session to it.
func (f fixture) mcpSession(t *testing.T, env []string, args ...string) *sdk.ClientSession {
	t.Helper()
	cmd := contracttest.Command(context.Background(), t, cliHelperVar, f.home, f.db, append([]string{"mcp"}, args...)...)
	cmd.Env = append(cmd.Env, env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "cli-test", Version: "1"}, nil).Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect to rewynd mcp %s: %v; stderr %q", strings.Join(args, " "), err, stderr.String())
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// callTool calls a tool and returns its decoded output, or its error text when it failed.
func callTool(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	text := res.Content[0].(*sdk.TextContent).Text
	if res.IsError {
		return nil, text
	}
	v, err := contracttest.Decode([]byte(text))
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return v.(map[string]any), ""
}

// scopeText is an output's scope as "<from> <name>,<name>", or "" when it carries none.
func scopeText(out map[string]any) string {
	s, ok := out["scope"].(map[string]any)
	if !ok {
		return ""
	}
	names := []string{}
	for _, n := range s["services"].([]any) {
		names = append(names, n.(string))
	}
	return fmt.Sprint(s["from"]) + " " + strings.Join(names, ",")
}

// TestMCPServiceMatchesCLI is AC-2: on the three traces, list_requests and get_last_error with
// service return exactly what `rewynd ls --service` and `rewynd last-error --service` print.
func TestMCPServiceMatchesCLI(t *testing.T) {
	f, rec := threeTraces(t)
	recordGatewayFail(rec)
	cs := f.mcpSession(t, nil)
	for _, c := range []struct {
		service string
		ls      []string
		last    string
	}{
		{"billing", []string{checkout, charge}, checkout},
		{"gateway", []string{gwFail, checkout, health}, gwFail},
		{"gateway,billing", []string{gwFail, checkout, charge, health}, gwFail},
	} {
		t.Run(c.service, func(t *testing.T) {
			ls := f.json(t, "ls", "--service", c.service, "--json")
			out, errText := callTool(t, cs, "list_requests", map[string]any{"service": c.service})
			if d := contracttest.Diff("", ls, out["requests"]); errText != "" || len(d) > 0 {
				t.Errorf("list_requests service %s differs from ls --service (%q): %v", c.service, errText, d)
			}
			if got := idsOf(t, ls); !slices.Equal(got, c.ls) {
				t.Errorf("ls --service %s = %v, want %v", c.service, got, c.ls)
			}
			last := f.json(t, "last-error", "--service", c.service, "--json")
			out, errText = callTool(t, cs, "get_last_error", map[string]any{"service": c.service})
			if d := contracttest.Diff("", last, out["request"]); errText != "" || len(d) > 0 {
				t.Errorf("get_last_error service %s differs from last-error --service (%q): %v", c.service, errText, d)
			}
			if got := idsOf(t, last); !slices.Equal(got, []string{c.last}) {
				t.Errorf("last-error --service %s = %v, want %s", c.service, got, c.last)
			}
		})
	}
}

// TestMCPDefaultScope is AC-4 and REQ-113 criteria 1 and 2: the default comes from the call's
// service, then --service, then REWYND_SERVICE, then none, one subtest per step, and "*"
// overrides a default. get_last_error shows each: gateway's 503 is the newest 5xx, and billing's
// newest is checkout.
func TestMCPDefaultScope(t *testing.T) {
	f, rec := threeTraces(t)
	recordGatewayFail(rec)
	for _, c := range []struct {
		name  string
		env   []string
		args  []string // after mcp
		input map[string]any
		want  string
		scope string
	}{
		{"the call's service over the flag and the variable", []string{"REWYND_SERVICE=gateway"}, []string{"--service", "gateway"},
			map[string]any{"service": "billing"}, checkout, "input billing"},
		{"the flag over the variable", []string{"REWYND_SERVICE=gateway"}, []string{"--service", "billing"}, nil, checkout, "server-default billing"},
		{"the variable", []string{"REWYND_SERVICE=billing"}, nil, nil, checkout, "server-default billing"},
		{"none", nil, nil, nil, gwFail, ""},

		{"the flag, so an invalid variable is not read", []string{"REWYND_SERVICE=billing,,gateway"}, []string{"--service", "billing"}, nil, checkout, "server-default billing"},
		{"a list", nil, []string{"--service=gateway, billing"}, nil, gwFail, "server-default gateway,billing"},
		{"service * over the flag", nil, []string{"--service", "billing"}, map[string]any{"service": "*"}, gwFail, ""},
		{"service * over the variable", []string{"REWYND_SERVICE=billing"}, nil, map[string]any{"service": "*"}, gwFail, ""},
		{"--service * over the variable", []string{"REWYND_SERVICE=billing"}, []string{"--service", "*"}, nil, gwFail, ""},
		{"an empty variable is unset", []string{"REWYND_SERVICE="}, nil, nil, gwFail, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, errText := callTool(t, f.mcpSession(t, c.env, c.args...), "get_last_error", c.input)
			if errText != "" {
				t.Fatalf("get_last_error: %q", errText)
			}
			if got := idsOf(t, out["request"]); !slices.Equal(got, []string{c.want}) || scopeText(out) != c.scope {
				t.Errorf("get_last_error %v = %v, scope %q; want %s, scope %q", c.input, got, scopeText(out), c.want, c.scope)
			}
		})
	}

	// Every scoped tool applies the default and says so (REQ-171 criterion 1).
	t.Run("every scoped tool", func(t *testing.T) {
		cs := f.mcpSession(t, nil, "--service", "billing")
		for _, c := range []struct {
			tool string
			args map[string]any
			want []string
		}{
			{"list_requests", nil, []string{checkout, charge}},
			{"wait_for_request", map[string]any{"status": "5xx", "timeout_seconds": 5}, []string{checkout}},
			{"get_last_error", nil, []string{checkout}},
		} {
			out, errText := callTool(t, cs, c.tool, c.args)
			v := out["request"]
			if c.tool == "list_requests" {
				v = out["requests"]
			}
			if got := idsOf(t, v); errText != "" || !slices.Equal(got, c.want) || scopeText(out) != "server-default billing" {
				t.Errorf("%s = %v (%q), scope %q; want %v from the server's default", c.tool, got, errText, scopeText(out), c.want)
			}
		}
		out, errText := callTool(t, cs, "get_stats", nil)
		if errText != "" || fmt.Sprint(out["total"]) != "2" || scopeText(out) != "server-default billing" {
			t.Errorf("get_stats total %v (%q), scope %q; want billing's 2 from the server's default", out["total"], errText, scopeText(out))
		}
		// get_load_stats scopes by entry service (REWYND-038): checkout entered at gateway, so
		// billing served only its POST /charge.
		out, errText = callTool(t, cs, "get_load_stats", nil)
		if errText != "" || fmt.Sprint(out["total"]) != "1" || scopeText(out) != "server-default billing" {
			t.Errorf("get_load_stats total %v (%q), scope %q; want billing's 1 from the server's default", out["total"], errText, scopeText(out))
		}
	})
}

// withoutScope is a decoded summary without its scope field.
func withoutScope(v any) any {
	c := contracttest.At(contracttest.Clone(v))
	delete(c, "scope")
	return c
}

// TestMCPLoadStatsMatchesCLI is REWYND-038 AC-3: on gateway and billing both serving GET /health,
// get_load_stats with service returns exactly the figures `rewynd stats --service` prints, by
// entry service; it applies `rewynd mcp --service` and REWYND_SERVICE the same way, with scope
// from "server-default", and "*" lifts them; unscoped, it equals `rewynd stats --json`.
func TestMCPLoadStatsMatchesCLI(t *testing.T) {
	f := healthFixture(t)
	cs := f.mcpSession(t, nil)
	for _, service := range []string{"", "billing", "gateway", "gateway,billing", "Billing"} {
		t.Run(service, func(t *testing.T) {
			args, input := []string{"stats", "--json"}, map[string]any(nil)
			if service != "" {
				args, input = []string{"stats", "--service", service, "--json"}, map[string]any{"service": service}
			}
			cli := f.json(t, args...)
			out, errText := callTool(t, cs, "get_load_stats", input)
			if d := contracttest.Diff("", withoutScope(cli), withoutScope(out)); errText != "" || len(d) > 0 {
				t.Errorf("get_load_stats %v differs from rewynd %s (%q): %v", input, strings.Join(args, " "), errText, d)
			}
			want := ""
			if service != "" {
				want = "input " + service
				if got := scopeJSON(t, cli); got != fmt.Sprintf(`{"services":["%s"]}`, strings.ReplaceAll(service, ",", `","`)) {
					t.Errorf("rewynd %s scope = %s", strings.Join(args, " "), got)
				}
			}
			if got := scopeText(out); got != want {
				t.Errorf("get_load_stats %v scope %q, want %q", input, got, want)
			}
		})
	}

	billing := withoutScope(f.json(t, "stats", "--service", "billing", "--json"))
	every := f.json(t, "stats", "--json")
	for _, c := range []struct {
		name  string
		env   []string
		args  []string // after mcp
		input map[string]any
		want  any
		scope string
	}{
		{"the flag", nil, []string{"--service", "billing"}, nil, billing, "server-default billing"},
		{"the variable", []string{"REWYND_SERVICE=billing"}, nil, nil, billing, "server-default billing"},
		{"service * over the flag", nil, []string{"--service", "billing"}, map[string]any{"service": "*"}, every, ""},
		{"service * over the variable", []string{"REWYND_SERVICE=billing"}, nil, map[string]any{"service": "*"}, every, ""},
		{"the call's service over the flag", nil, []string{"--service", "gateway"}, map[string]any{"service": "billing"}, billing, "input billing"},
	} {
		t.Run("default/"+c.name, func(t *testing.T) {
			out, errText := callTool(t, f.mcpSession(t, c.env, c.args...), "get_load_stats", c.input)
			if d := contracttest.Diff("", c.want, withoutScope(out)); errText != "" || len(d) > 0 {
				t.Errorf("get_load_stats %v (%q): %v", c.input, errText, d)
			}
			if got := scopeText(out); got != c.scope {
				t.Errorf("get_load_stats %v scope %q, want %q", c.input, got, c.scope)
			}
		})
	}
}

// mcpInitialize is the first message an MCP client sends; a server that serves answers it.
const mcpInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"cli-test","version":"1"}}}` + "\n"

// TestMCPInvalidDefault is AC-4 and REQ-113 criterion 5: an invalid --service, or REWYND_SERVICE
// when no --service is given, makes `rewynd mcp` exit non-zero with the reason in one line on
// stderr, before it opens the recording or answers a client.
func TestMCPInvalidDefault(t *testing.T) {
	names21 := strings.TrimSuffix(strings.Repeat("svc,", 21), ",")
	for _, c := range []struct {
		name string
		env  []string
		args []string
		want string // stderr; "" for a server that serves
	}{
		{"--service with an empty item", nil, []string{"--service", "billing,,gateway"}, "error: invalid --service: name 2 is empty\n"},
		{"--service empty", nil, []string{"--service", ""}, "error: invalid --service: name 1 is empty\n"},
		{"--service with a trailing comma", nil, []string{"--service=billing,"}, "error: invalid --service: name 2 is empty\n"},
		{"--service with 21 names", nil, []string{"--service", names21}, "error: invalid --service: 21 names, at most 20\n"},
		{"--service with 129 characters", nil, []string{"--service", strings.Repeat("s", 129)}, "error: invalid --service: name 1 is 129 characters, at most 128\n"},
		{"--service invalid over a valid variable", []string{"REWYND_SERVICE=billing"}, []string{"--service", "billing,,gateway"}, "error: invalid --service: name 2 is empty\n"},
		{"REWYND_SERVICE with an empty item", []string{"REWYND_SERVICE=billing,,gateway"}, nil, "error: REWYND_SERVICE: invalid --service: name 2 is empty\n"},
		{"REWYND_SERVICE of spaces", []string{"REWYND_SERVICE=  "}, nil, "error: REWYND_SERVICE: invalid --service: name 1 is empty\n"},
		{"REWYND_SERVICE with 21 names", []string{"REWYND_SERVICE=" + names21}, nil, "error: REWYND_SERVICE: invalid --service: 21 names, at most 20\n"},
		// The control: a valid default serves, so the checks below can tell the two apart.
		{"a valid default serves", []string{"REWYND_SERVICE=billing"}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "rewynd.sqlite")
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			cmd := contracttest.Command(ctx, t, cliHelperVar, t.TempDir(), db, append([]string{"mcp"}, c.args...)...)
			cmd.Env = append(cmd.Env, c.env...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(stdin, mcpInitialize) // fails once the server has exited
			// The first line the server prints, or "" when it exits without printing one.
			answer := make(chan string, 1)
			go func() {
				sc := bufio.NewScanner(stdout)
				sc.Scan()
				answer <- sc.Text()
			}()
			var first string
			select {
			case first = <-answer:
			case <-ctx.Done():
			}
			stdin.Close() // a serving server stops at the end of its input
			err = cmd.Wait()
			_, statErr := os.Stat(db)
			if c.want == "" {
				if !strings.Contains(first, `"result"`) || statErr != nil {
					t.Fatalf("a valid default printed %q, stderr %q, database %v; want an answer to initialize", first, stderr.String(), statErr)
				}
				return
			}
			if err == nil || cmd.ProcessState.ExitCode() == 0 {
				t.Errorf("rewynd mcp exited 0 (%v); want non-zero", err)
			}
			if stderr.String() != c.want || first != "" {
				t.Errorf("stdout %q, stderr %q; want nothing served and stderr %q", first, stderr.String(), c.want)
			}
			if !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("the recording %s was opened (%v); want it untouched", db, statErr)
			}
		})
	}
}
