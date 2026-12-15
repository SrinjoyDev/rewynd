package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The MCP contract (dashboard REQ-060, agent-loop REQ-170): the structured output of every tool,
// and every tool's name, stated inputs and schemas, as an agent receives them over stdio, are
// compared with the goldens in testdata/golden, recorded at today's behaviour.

var update = flag.Bool("update", false, "rewrite testdata/golden from today's output (refused when CI is set)")

func golden() contracttest.Golden {
	return contracttest.Golden{Dir: filepath.Join("testdata", "golden"), Update: *update}
}

// mcpHelperVar makes the re-executed test binary act as `rewynd mcp`.
const mcpHelperVar = "REWYND_CONTRACTTEST_MCP"

func TestMain(m *testing.M) {
	if os.Getenv(mcpHelperVar) == "1" {
		if err := serveStdio(); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// serveStdio does what `rewynd mcp` does: open the configured store and serve it over stdio.
func serveStdio() error {
	if err := os.MkdirAll(config.DataDir(), 0o755); err != nil {
		return err
	}
	st, err := store.Open(config.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	return RunStdio(context.Background(), st, "0.0.0-contracttest", nil)
}

// connect starts `rewynd mcp` on db in its own process and opens a client session to it.
func connect(t *testing.T, db string) *sdk.ClientSession {
	t.Helper()
	cmd := contracttest.Command(context.Background(), t, mcpHelperVar, t.TempDir(), db)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "contracttest", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect to rewynd mcp: %v; stderr %q", err, stderr.String())
	}
	t.Cleanup(func() {
		if err := cs.Close(); err != nil {
			t.Logf("rewynd mcp: %v; stderr %q", err, stderr.String())
		}
	})
	return cs
}

// call calls a tool and returns its result, failing the test on a protocol error.
func call(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res
}

// output calls a tool that must succeed and returns its structured output, decoded from the JSON
// text the server sends with it. The two must agree.
func output(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any) any {
	t.Helper()
	res := call(t, cs, tool, args)
	if res.IsError {
		t.Fatalf("%s: tool error %s", tool, text(res))
	}
	v, err := contracttest.Decode([]byte(text(res)))
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	structured, err := contracttest.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if d := contracttest.Diff("", v, structured); len(d) > 0 {
		t.Errorf("%s: structured content differs from its text content: %v", tool, d)
	}
	return v
}

func text(res *sdk.CallToolResult) string {
	if len(res.Content) != 1 {
		return fmt.Sprintf("<%d content blocks>", len(res.Content))
	}
	tc, ok := res.Content[0].(*sdk.TextContent)
	if !ok {
		return fmt.Sprintf("<%T>", res.Content[0])
	}
	return tc.Text
}

func TestGoldenMCPOutputs(t *testing.T) {
	g := golden()
	st, db := contracttest.Seed(t)
	cs := connect(t, db)

	t.Run("wait_for_request", func(t *testing.T) {
		// A matching request is already recorded, so the wait returns at once.
		g.Check(t, "mcp/wait_for_request", "wait_for_request",
			output(t, cs, "wait_for_request", map[string]any{"status": "5xx", "timeout_seconds": 5}))
	})
	t.Run("wait_for_request-timeout", func(t *testing.T) {
		// Agents match on this prefix (agent-loop REQ-101 criterion 9, REQ-104 criterion 1).
		res := call(t, cs, "wait_for_request", map[string]any{"path": "/no-such-path", "timeout_seconds": 1})
		if !res.IsError || !strings.HasPrefix(text(res), "timed out after 1s with no matching request") {
			t.Errorf("want a tool error starting %q, got error=%v %q", "timed out after", res.IsError, text(res))
		}
	})
	t.Run("get_stats", func(t *testing.T) {
		g.Check(t, "mcp/get_stats", "get_stats", output(t, cs, "get_stats", nil))
	})
	t.Run("get_load_stats", func(t *testing.T) {
		g.Check(t, "mcp/get_load_stats", "get_load_stats", output(t, cs, "get_load_stats", nil))
	})
	t.Run("list_requests", func(t *testing.T) {
		g.Check(t, "mcp/list_requests", "list_requests", output(t, cs, "list_requests", nil))
	})
	for _, req := range contracttest.Seeded {
		t.Run("get_request/"+req.Name, func(t *testing.T) {
			g.Check(t, "mcp/get_request", "get_request."+req.Name,
				output(t, cs, "get_request", map[string]any{"id": req.ID[:8]}))
		})
		t.Run("diagnose/"+req.Name, func(t *testing.T) {
			g.Check(t, "mcp/diagnose", "diagnose."+req.Name,
				output(t, cs, "diagnose", map[string]any{"id": req.ID[:8]}))
		})
	}
	t.Run("get_last_error", func(t *testing.T) {
		g.Check(t, "mcp/get_last_error", "get_last_error", output(t, cs, "get_last_error", nil))
	})
	t.Run("clear", func(t *testing.T) { // last: it empties the buffer
		g.Check(t, "mcp/clear", "clear", output(t, cs, "clear", nil))
		if n, err := st.Count(); err != nil || n != 0 {
			t.Errorf("after clear the buffer holds %d requests (%v)", n, err)
		}
	})
}

func TestGoldenMCPTools(t *testing.T) {
	_, db := contracttest.Seed(t)
	golden().Check(t, contracttest.ToolsSurface, "tools", toolsDoc(t, connect(t, db)))
}

// toolsDoc describes every tool as the golden pins it: its input and output schemas, and the
// inputs its description states (the schema's properties it names). The description's wording
// is not a contract; the inputs it tells an agent about are.
func toolsDoc(t *testing.T, cs *sdk.ClientSession) any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{}
	for _, tool := range res.Tools {
		doc[tool.Name] = map[string]any{
			"input_schema":  tool.InputSchema,
			"output_schema": tool.OutputSchema,
			"stated_inputs": statedInputs(tool.Description, tool.InputSchema),
		}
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

// statedInputs lists the input properties a tool description names as whole words.
func statedInputs(description string, schema any) []string {
	props := map[string]any{}
	if m, ok := schema.(map[string]any); ok {
		props, _ = m["properties"].(map[string]any)
	}
	stated := []string{}
	for p := range props {
		if regexp.MustCompile(`\b` + regexp.QuoteMeta(p) + `\b`).MatchString(description) {
			stated = append(stated, p)
		}
	}
	sort.Strings(stated)
	return stated
}

// TestGoldenMCPDetectsContractChanges changes real outputs and the real tools document the way a
// careless later card could, and proves the comparison with the committed goldens catches each
// change (dashboard REQ-060 criteria 1 and 3) while letting every listed addition through.
func TestGoldenMCPDetectsContractChanges(t *testing.T) {
	g := golden()
	_, db := contracttest.Seed(t)
	cs := connect(t, db)
	req := output(t, cs, "get_request", map[string]any{"id": contracttest.Seeded[4].ID[:8]}) // orders-update
	tools := toolsDoc(t, cs)
	at := contracttest.At
	input := func(v any, tool string) map[string]any { return at(v, tool, "input_schema") }
	setInput := func(v any, tool, name string) {
		in := input(v, tool)
		if in["properties"] == nil {
			in["properties"] = map[string]any{}
		}
		in["properties"].(map[string]any)[name] = map[string]any{"type": "string", "description": "added"}
	}

	cases := []struct {
		name, surface, golden string
		base                  any
		edit                  func(v any)
		ok                    bool
	}{
		{"get_request unchanged", "mcp/get_request", "get_request.orders-update", req, func(any) {}, true},
		{"get_request drops a field", "mcp/get_request", "get_request.orders-update", req,
			func(v any) { delete(at(v, "request", "outbound", 0), "url") }, false},
		{"get_request renames the wrapper", "mcp/get_request", "get_request.orders-update", req, func(v any) {
			m := at(v)
			m["trace"] = m["request"]
			delete(m, "request")
		}, false},
		{"get_request changes a value", "mcp/get_request", "get_request.orders-update", req,
			func(v any) { at(v, "request", "spans", 0)["status"] = "error" }, false},
		{"get_request adds dashboard_url on the wrapper (REQ-055)", "mcp/get_request", "get_request.orders-update", req,
			func(v any) { at(v)["dashboard_url"] = "http://127.0.0.1:4319/requests/c0ffee01" }, true},
		{"get_request adds dashboard_url inside request", "mcp/get_request", "get_request.orders-update", req,
			func(v any) { at(v, "request")["dashboard_url"] = "http://127.0.0.1:4319/requests/c0ffee01" }, false},
		{"get_request adds a cursor, listed only for other tools", "mcp/get_request", "get_request.orders-update", req,
			func(v any) { at(v)["cursor"] = "rc1.x.1" }, false},

		{"tools unchanged", contracttest.ToolsSurface, "tools", tools, func(any) {}, true},
		{"a tool renamed", contracttest.ToolsSurface, "tools", tools, func(v any) {
			m := at(v)
			m["get_overview"] = m["get_stats"]
			delete(m, "get_stats")
		}, false},
		{"an input renamed", contracttest.ToolsSurface, "tools", tools, func(v any) {
			p := input(v, "wait_for_request")["properties"].(map[string]any)
			p["timeout"] = p["timeout_seconds"]
			delete(p, "timeout_seconds")
		}, false},
		{"an input retyped", contracttest.ToolsSurface, "tools", tools, func(v any) {
			at(v, "wait_for_request", "input_schema", "properties", "timeout_seconds")["type"] = "string"
		}, false},
		{"a stated input dropped from the description", contracttest.ToolsSurface, "tools", tools,
			func(v any) { at(v, "wait_for_request")["stated_inputs"] = []any{"path", "status"} }, false},
		{"wait_for_request gains since (REQ-102)", contracttest.ToolsSurface, "tools", tools, func(v any) {
			setInput(v, "wait_for_request", "since")
			at(v, "wait_for_request")["stated_inputs"] = []any{"path", "since", "status", "timeout_seconds"}
		}, true},
		{"since made required", contracttest.ToolsSurface, "tools", tools, func(v any) {
			setInput(v, "wait_for_request", "since")
			input(v, "wait_for_request")["required"] = []any{"since"}
		}, false},
		{"get_stats gains its first input, service (REQ-111)", contracttest.ToolsSurface, "tools", tools,
			func(v any) { setInput(v, "get_stats", "service") }, true},
		{"get_request gains an unlisted input", contracttest.ToolsSurface, "tools", tools,
			func(v any) { setInput(v, "get_request", "service") }, false},
		{"get_stats output gains cursor (REQ-102)", contracttest.ToolsSurface, "tools", tools, func(v any) {
			o := at(v, "get_stats", "output_schema")
			o["properties"].(map[string]any)["cursor"] = map[string]any{"type": "string"}
			o["required"] = append(o["required"].([]any), "cursor")
		}, true},
		{"get_request output gains cursor", contracttest.ToolsSurface, "tools", tools, func(v any) {
			at(v, "get_request", "output_schema", "properties")["cursor"] = map[string]any{"type": "string"}
		}, false},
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
