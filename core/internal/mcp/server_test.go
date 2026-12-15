package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

func TestIssueLabel(t *testing.T) {
	cases := []struct {
		name             string
		r                model.Request
		exc, nplus, slow bool
		want             string
	}{
		{"clean", model.Request{StatusCode: 200, DurationMs: 12}, false, false, false, ""},
		{"5xx+exc", model.Request{StatusCode: 500}, true, false, false, "500 + exception"},
		{"5xx only", model.Request{StatusCode: 503}, false, false, false, "503 server error"},
		{"exc on 200", model.Request{StatusCode: 200}, true, false, false, "exception"},
		{"n+1", model.Request{StatusCode: 200, Counts: model.Counts{Queries: 12}}, false, true, false, "N+1 (12 queries)"},
		{"slow", model.Request{StatusCode: 200, DurationMs: 1400}, false, false, true, "slow 1400ms"},
	}
	for _, c := range cases {
		if got := issueLabel(&c.r, c.exc, c.nplus, c.slow); got != c.want {
			t.Errorf("%s: issueLabel = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestStatsHint(t *testing.T) {
	if h := statsHint(statsOutput{Total: 0}); !strings.Contains(h, "Nothing recorded") {
		t.Errorf("empty hint = %q", h)
	}
	if h := statsHint(statsOutput{Total: 5, ServerErrors: 2}); !strings.Contains(h, "server errors") {
		t.Errorf("5xx hint = %q", h)
	}
	if h := statsHint(statsOutput{Total: 5, Problems: []problemRef{{}}}); !strings.Contains(h, "flagged") {
		t.Errorf("flagged hint = %q", h)
	}
	if h := statsHint(statsOutput{Total: 5}); !strings.Contains(h, "clean") {
		t.Errorf("clean hint = %q", h)
	}
}

func TestShortID(t *testing.T) {
	if got := short("abcdef0123456789"); got != "abcdef01" {
		t.Errorf("short = %q", got)
	}
	if got := short("abc"); got != "abc" {
		t.Errorf("short of short id = %q", got)
	}
}

// The recording cursor on the MCP tools (agent-loop REQ-102, REWYND-035): clear, get_stats and
// list_requests return the position at the call, wait_for_request the position of the request it
// returned, and wait_for_request's since waits from a cursor, through `rewynd mcp` in its own
// process.

// cursorBuffer is an empty recording of the test's own.
func cursorBuffer(t *testing.T) (*store.Store, string) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, db
}

// tools calls a tool of cs and returns its decoded output, or its error text when it failed.
func tools(t *testing.T, cs *sdk.ClientSession) func(tool string, args map[string]any) (map[string]any, string) {
	return func(tool string, args map[string]any) (map[string]any, string) {
		t.Helper()
		res := call(t, cs, tool, args)
		if res.IsError {
			return nil, text(res)
		}
		v, err := contracttest.Decode([]byte(text(res)))
		if err != nil {
			t.Fatal(err)
		}
		return contracttest.At(v), ""
	}
}

// recordFailure records a 5xx request for path that started at startedAt, as the core does, now.
func recordFailure(t *testing.T, st *store.Store, id, path string, startedAt int64) {
	t.Helper()
	if err := st.WriteBatch(store.Batch{Requests: []model.Request{waitReq(id, model.KindHTTP, "POST", path, 500, true, 5, startedAt)}}); err != nil {
		t.Fatal(err)
	}
}

func headOf(t *testing.T, st *store.Store) store.Head {
	t.Helper()
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestCursorOutputs is AC-2 for clear, get_stats and list_requests: each returns the recording
// position at the call; it moves as requests are recorded, and a clear moves no position.
func TestCursorOutputs(t *testing.T) {
	st, db := cursorBuffer(t)
	tool := tools(t, connect(t, db))
	recordFailure(t, st, "c0a00000000000000000000000000001", "/api/a", 1_000)
	h := headOf(t, st)
	for _, name := range []string{"get_stats", "list_requests"} {
		if out, errText := tool(name, nil); out["cursor"] != h.Cursor {
			t.Errorf("%s cursor = %v (%q), want %s", name, out["cursor"], errText, h.Cursor)
		}
	}
	recordFailure(t, st, "c0a00000000000000000000000000002", "/api/b", 2_000)
	h = headOf(t, st)
	if out, _ := tool("list_requests", nil); out["cursor"] != h.Cursor {
		t.Errorf("list_requests cursor = %v after a new request, want %s", out["cursor"], h.Cursor)
	}
	if out, errText := tool("clear", nil); out["cleared"] != true || out["cursor"] != h.Cursor {
		t.Errorf("clear = %v (%q), want cleared with cursor %s", out, errText, h.Cursor)
	}
	if n, _ := st.Count(); n != 0 {
		t.Errorf("clear left %d requests", n)
	}
	if out, _ := tool("get_stats", nil); out["cursor"] != h.Cursor {
		t.Errorf("get_stats cursor after a clear = %v, want %s", out["cursor"], h.Cursor)
	}
}

// TestWaitForRequestSince is AC-2 and AC-3: with the cursor get_stats returned after B was
// recorded and before A, a wait from it returns A, although B is the newer by start time and the
// default window returns B; the cursor it returns is A's position, and a second wait from that
// returns the next match, C, and then nothing more.
func TestWaitForRequestSince(t *testing.T) {
	const a, b, c = "a0000000000000000000000000000001", "b0000000000000000000000000000002", "c0000000000000000000000000000003"
	st, db := cursorBuffer(t)
	tool := tools(t, connect(t, db))
	recordFailure(t, st, b, "/api/b", 2_000)
	stats, _ := tool("get_stats", nil)
	recordFailure(t, st, a, "/api/a", 1_000)
	afterA := headOf(t, st).Cursor

	out, errText := tool("wait_for_request", map[string]any{"since": stats["cursor"], "status": "5xx", "timeout_seconds": 5})
	if errText != "" || contracttest.At(out, "request")["id"] != a || out["cursor"] != afterA {
		t.Fatalf("wait_for_request since get_stats' cursor = %v, %q; want %s with cursor %s", out, errText, a, afterA)
	}
	recordFailure(t, st, c, "/api/c", 500)
	next, errText := tool("wait_for_request", map[string]any{"since": out["cursor"], "status": "5xx", "timeout_seconds": 5})
	if errText != "" || contracttest.At(next, "request")["id"] != c || next["cursor"] != headOf(t, st).Cursor {
		t.Fatalf("wait_for_request since A's cursor = %v, %q; want %s", next, errText, c)
	}
	if _, errText := tool("wait_for_request", map[string]any{"since": next["cursor"], "status": "5xx", "timeout_seconds": 1}); !strings.HasPrefix(errText,
		"timed out after 1s with no matching request") {
		t.Errorf("wait_for_request since C's cursor: %q; want a timeout, nothing being recorded after C", errText)
	}
	if out, errText := tool("wait_for_request", map[string]any{"status": "5xx", "timeout_seconds": 5}); contracttest.At(out, "request")["id"] != b {
		t.Errorf("wait_for_request without since = %v, %q; want %s", out, errText, b)
	}
}

// TestWaitForRequestSinceAcrossServersAndAClear is AC-4: a cursor one `rewynd mcp` returned, taken
// before a clear, is valid in another `rewynd mcp` process on the same recording, and a wait from
// it returns the first request recorded after the clear.
func TestWaitForRequestSinceAcrossServersAndAClear(t *testing.T) {
	const after = "af000000000000000000000000000001"
	st, db := cursorBuffer(t)
	recordFailure(t, st, "bef00000000000000000000000000001", "/api/before", 2_000)
	stats, _ := tools(t, connect(t, db))("get_stats", nil)

	tool := tools(t, connect(t, db))
	if out, errText := tool("clear", nil); out["cleared"] != true {
		t.Fatalf("clear: %q", errText)
	}
	recordFailure(t, st, after, "/api/after", 1_000)
	out, errText := tool("wait_for_request", map[string]any{"since": stats["cursor"], "timeout_seconds": 5})
	if errText != "" || contracttest.At(out, "request")["id"] != after {
		t.Errorf("wait_for_request since a cursor from before the clear = %v, %q; want %s", out, errText, after)
	}
}

// TestWaitForRequestSinceRefusals is AC-5: a malformed cursor, a cursor of another recording
// database, and since with lookback_seconds (0 included) are each a tool error, before waiting.
func TestWaitForRequestSinceRefusals(t *testing.T) {
	st, db := cursorBuffer(t)
	recordFailure(t, st, "0e000000000000000000000000000001", "/api/x", 1_000)
	c := headOf(t, st).Cursor
	other, _ := cursorBuffer(t)
	foreign := headOf(t, other).Cursor
	tool := tools(t, connect(t, db))

	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"since": "nope"}, "invalid cursor: nope"},
		{map[string]any{"since": ""}, "invalid cursor: "},
		{map[string]any{"since": c + "0"}, "invalid cursor: " + c + "0"}, // a position not reached yet
		{map[string]any{"since": foreign}, "cursor belongs to a different recording database"},
		{map[string]any{"since": c, "lookback_seconds": 5}, "use either --since or --lookback, not both"},
		{map[string]any{"since": c, "lookback_seconds": 0}, "use either --since or --lookback, not both"},
		{map[string]any{"since": "nope", "lookback_seconds": 601}, "use either --since or --lookback, not both"},
		// Not a string: the input schema refuses it.
		{map[string]any{"since": nil}, ""},
		{map[string]any{"since": 5}, ""},
	} {
		tc.args["timeout_seconds"] = 30
		start := time.Now()
		out, errText := tool("wait_for_request", tc.args)
		if out != nil || errText == "" || (tc.want != "" && errText != tc.want) {
			t.Errorf("wait_for_request %v = %v, %q; want the tool error %q", tc.args, out, errText, tc.want)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("wait_for_request %v waited %v before refusing", tc.args, took)
		}
	}
}

// TestWaitForRequestDescribesSince is REQ-170 criterion 4 for since: an optional string input
// whose description states what it takes, named in the tool description with where cursors come
// from.
func TestWaitForRequestDescribesSince(t *testing.T) {
	_, db := cursorBuffer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := connect(t, db).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if tool.Name != "wait_for_request" {
			continue
		}
		schema := tool.InputSchema.(map[string]any)
		since, _ := schema["properties"].(map[string]any)["since"].(map[string]any)
		if d, _ := since["description"].(string); since["type"] != "string" || !strings.Contains(d, "cursor") || !strings.Contains(d, "lookback_seconds") {
			t.Errorf("since input = %v; want a string described as a cursor, not with lookback_seconds", since)
		}
		if required, _ := schema["required"].([]any); slices.Contains(required, any("since")) {
			t.Error("since is required")
		}
		for _, word := range []string{"since", "get_stats", "list_requests", "clear"} {
			if !strings.Contains(tool.Description, word) {
				t.Errorf("the tool description does not name %s", word)
			}
		}
		return
	}
	t.Fatal("no wait_for_request tool")
}

// The texts that teach an agent the loop, as `rewynd mcp` sends them (agent-loop REQ-108,
// REQ-113 criterion 4; dashboard REQ-048 criterion 2; REWYND-051).

// toolNames are the eight tools, whose names no text change may alter (REQ-108 criterion 4).
var toolNames = []string{"clear", "diagnose", "get_last_error", "get_load_stats", "get_request", "get_stats", "list_requests", "wait_for_request"}

// oneSpace folds every run of white space into one space, so a sentence matches however the
// text wraps it.
func oneSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// TestInstructionsTeachTheLoop is AC-1 and AC-7 of REWYND-051 and AC-5 of REWYND-016: the
// instructions an agent receives on connect carry the wait, cursor and service-scope sentences of
// REQ-108 criterion 1 and REQ-113 criterion 4, REQ-048's parameter wording and REQ-055 criterion
// 4's dashboard_url sentence, and name only tools, inputs and outputs that exist.
func TestInstructionsTeachTheLoop(t *testing.T) {
	_, db := cursorBuffer(t)
	cs := connect(t, db)
	got := oneSpace(cs.InitializeResult().Instructions)
	for _, want := range []string{
		"wait_for_request returns the newest matching request recorded since your last clear (if it was in the last 10 minutes) or in the 30 seconds before you called it.",
		"To wait without clearing, take the cursor from get_stats or list_requests before you trigger, and pass it as since.",
		"For something that happened earlier, use get_last_error or list_requests instead.",
		"This server may be scoped to one service; responses then carry a scope field. If get_stats lists several services and you are working on one of them, pass service with every call. Pass service \"*\" to see everything.",
		"SQL with params where your driver reports them",
		"lookback_seconds (0 to 600)",
		"duplicate outbound call",
		"When you report a finding to the user, include the dashboard_url so they can see the trace.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the instructions do not say %q", want)
		}
	}
	if strings.Contains(got, "SQL+params") || strings.Contains(got, "(with params)") {
		t.Error("the instructions still promise params for every driver")
	}

	// Every snake_case word is a tool or one of its inputs or outputs, so a renamed tool or field
	// cannot leave the instructions teaching one that no longer exists.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	var names []string
	for _, tool := range res.Tools {
		known[tool.Name] = true
		names = append(names, tool.Name)
		for _, schema := range []any{tool.InputSchema, tool.OutputSchema} {
			props, _ := schema.(map[string]any)["properties"].(map[string]any)
			for p := range props {
				known[p] = true
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, toolNames) {
		t.Errorf("tools = %v, want %v", names, toolNames)
	}
	for _, w := range regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b`).FindAllString(got, -1) {
		if !known[w] {
			t.Errorf("the instructions name %s, which is no tool, input or output", w)
		}
	}
}

// TestWaitForRequestDescriptionListsEveryInput is AC-1 of REWYND-051 (REQ-108 criterion 2): the
// wait_for_request description names each of its eight inputs, and its input schema has no other.
func TestWaitForRequestDescriptionListsEveryInput(t *testing.T) {
	_, db := cursorBuffer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := connect(t, db).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	inputs := []string{"has_error", "lookback_seconds", "path", "service", "since", "slow", "status", "timeout_seconds"}
	for _, tool := range res.Tools {
		if tool.Name != "wait_for_request" {
			continue
		}
		props, _ := tool.InputSchema.(map[string]any)["properties"].(map[string]any)
		if got := slices.Sorted(maps.Keys(props)); !slices.Equal(got, inputs) {
			t.Errorf("wait_for_request inputs = %v, want %v", got, inputs)
		}
		if got := statedInputs(tool.Description, tool.InputSchema); !slices.Equal(got, inputs) {
			t.Errorf("the description names %v, want all of %v: %q", got, inputs, tool.Description)
		}
		return
	}
	t.Fatal("no wait_for_request tool")
}

// The service scope of list_requests, wait_for_request, get_last_error and get_stats, the
// server's default scope, and get_stats' services (agent-loop REQ-111, REQ-113, REQ-114,
// REQ-171; REWYND-037). The tools run in this process here, over an in-memory transport, so a
// test can give the server a default scope; cli/mcp_service_test.go drives `rewynd mcp
// --service` and REWYND_SERVICE end to end.

// The three traces of REQ-110 criterion 1, and a newer gateway-only 5xx.
const (
	health   = "aaaa0000000000000000000000000001" // gateway only, 200
	charge   = "bbbb0000000000000000000000000002" // billing only, 500
	checkout = "cccc0000000000000000000000000003" // enters at gateway (502), and its call ran in billing
	gwFail   = "dddd0000000000000000000000000004" // gateway only, 503, the newest
)

// svcReq is a 20 ms HTTP request of service that started n seconds after the epoch.
func svcReq(id, service, method, path string, status int, n int64) model.Request {
	return model.Request{ID: id, TraceID: id, Service: service, Kind: model.KindHTTP, Method: method, Path: path,
		StatusCode: status, Error: status >= 500, StartedAt: n * 1e9, EndedAt: n*1e9 + 2e7, DurationMs: 20}
}

func gwFailReq() model.Request { return svcReq(gwFail, "gateway", "GET", "/gw-fail", 503, 4) }

// threeTraces records the three traces, oldest first, then more, each in a batch of its own.
func threeTraces(t *testing.T, more ...model.Request) *store.Store {
	t.Helper()
	st, _ := cursorBuffer(t)
	billingSpan := model.Span{SpanID: "c-bil", RequestID: checkout, TraceID: checkout, Type: model.SpanHTTPServer,
		Attributes: map[string]any{"service.name": "billing"}}
	batches := []store.Batch{
		{Requests: []model.Request{svcReq(health, "gateway", "GET", "/health", 200, 1)}},
		{Requests: []model.Request{svcReq(charge, "billing", "POST", "/charge", 500, 2)}},
		{Requests: []model.Request{svcReq(checkout, "gateway", "POST", "/checkout", 502, 3)}, Spans: []model.Span{billingSpan}},
	}
	for _, r := range more {
		batches = append(batches, store.Batch{Requests: []model.Request{r}})
	}
	for _, b := range batches {
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// serve runs the tools in this process on st, with the server's default scope, and returns a
// caller of them (see tools).
func serve(t *testing.T, st *store.Store, defaultScope ...string) func(tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	return tools(t, session(t, newServer(st, "0.0.0-test", defaultScope)))
}

// session connects a client to s in this process, over an in-memory transport.
func session(t *testing.T, s *sdk.Server) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	clientEnd, serverEnd := sdk.NewInMemoryTransports()
	ss, err := s.Connect(ctx, serverEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cs.Close()
		ss.Wait()
		cancel()
	})
	return cs
}

// seen is what a tool's output holds: the request ids of list_requests, wait_for_request and
// get_last_error, and the problem ids (short) of get_stats.
func seen(t *testing.T, out map[string]any) []string {
	t.Helper()
	ids := []string{}
	if r, ok := out["request"].(map[string]any); ok {
		return append(ids, r["id"].(string))
	}
	list, _ := out["requests"].([]any)
	if p, ok := out["problems"].([]any); ok {
		list = p
	}
	for _, r := range list {
		ids = append(ids, r.(map[string]any)["id"].(string))
	}
	return ids
}

// scopeOf is out's scope as "<from> <name>,<name>", or "" when it carries none.
func scopeOf(t *testing.T, out map[string]any) string {
	t.Helper()
	v, has := out["scope"]
	if !has {
		return ""
	}
	s, ok := v.(map[string]any)
	if !ok || len(s) != 2 {
		t.Fatalf("scope is %v; want {services, from}", v)
	}
	names := []string{}
	for _, n := range s["services"].([]any) {
		names = append(names, n.(string))
	}
	return fmt.Sprint(s["from"]) + " " + strings.Join(names, ",")
}

func num(v any) int {
	n, _ := strconv.Atoi(fmt.Sprint(v))
	return n
}

// withTimeout gives wait_for_request a timeout that a test failing to find a match cannot hide.
func withTimeout(tool string, args map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range args {
		out[k] = v
	}
	if tool == "wait_for_request" && out["timeout_seconds"] == nil {
		out["timeout_seconds"] = 5
	}
	return out
}

// TestServiceInput is AC-1 and AC-2: each tool's service input scopes it as --service scopes the
// CLI (any span, exact names, OR between names, AND with the other filters), "*" means every
// service, and an output a scope filtered carries scope from "input" (AC-3).
func TestServiceInput(t *testing.T) {
	tool := serve(t, threeTraces(t, gwFailReq()))
	all := []string{gwFail, checkout, charge, health}
	cases := []struct {
		tool  string
		args  map[string]any
		want  []string
		scope string
	}{
		{"list_requests", nil, all, ""},
		{"list_requests", map[string]any{"service": "billing"}, []string{checkout, charge}, "input billing"},
		{"list_requests", map[string]any{"service": "gateway"}, []string{gwFail, checkout, health}, "input gateway"},
		{"list_requests", map[string]any{"service": " billing , gateway "}, all, "input billing,gateway"},
		{"list_requests", map[string]any{"service": "*"}, all, ""},
		{"list_requests", map[string]any{"service": "billing,*"}, all, ""},
		{"list_requests", map[string]any{"service": "billing", "status": "5xx", "last": 1}, []string{checkout}, "input billing"},
		{"list_requests", map[string]any{"service": "billing", "path": "charge"}, []string{charge}, "input billing"},
		{"list_requests", map[string]any{"service": "Billing"}, []string{}, "input Billing"},
		{"list_requests", map[string]any{"service": "bill"}, []string{}, "input bill"},
		{"list_requests", map[string]any{"service": "billing' OR '1'='1"}, []string{}, "input billing' OR '1'='1"},
		{"get_last_error", nil, []string{gwFail}, ""},
		// checkout entered at gateway, but its call ran in billing.
		{"get_last_error", map[string]any{"service": "billing"}, []string{checkout}, "input billing"},
		{"get_last_error", map[string]any{"service": "gateway"}, []string{gwFail}, "input gateway"},
		{"get_last_error", map[string]any{"service": "*"}, []string{gwFail}, ""},
		{"wait_for_request", map[string]any{"status": "5xx"}, []string{gwFail}, ""},
		{"wait_for_request", map[string]any{"status": "5xx", "service": "billing"}, []string{checkout}, "input billing"},
		{"wait_for_request", map[string]any{"path": "/charge", "service": "billing"}, []string{charge}, "input billing"},
		{"wait_for_request", map[string]any{"status": "5xx", "service": "*"}, []string{gwFail}, ""},
		{"get_stats", nil, []string{"dddd0000", "cccc0000", "bbbb0000"}, ""},
		{"get_stats", map[string]any{"service": "billing"}, []string{"cccc0000", "bbbb0000"}, "input billing"},
		{"get_stats", map[string]any{"service": "*"}, []string{"dddd0000", "cccc0000", "bbbb0000"}, ""},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.tool, c.args), func(t *testing.T) {
			out, errText := tool(c.tool, withTimeout(c.tool, c.args))
			if errText != "" {
				t.Fatalf("tool error %q", errText)
			}
			if got := seen(t, out); !slices.Equal(got, c.want) {
				t.Errorf("%s %v = %v, want %v", c.tool, c.args, got, c.want)
			}
			if got := scopeOf(t, out); got != c.scope {
				t.Errorf("%s %v scope = %q, want %q", c.tool, c.args, got, c.scope)
			}
		})
	}
}

// TestServiceInputBounds is AC-1's bounds, the --service ones (REQ-110 criterion 7, NFR-108):
// every tool refuses a bad service before it reads or waits, with svcscope's one-line error,
// whether or not the server has a default; it never falls back to the default.
func TestServiceInputBounds(t *testing.T) {
	st := threeTraces(t)
	servers := map[string]func(string, map[string]any) (map[string]any, string){
		"no default": serve(t, st), "default billing": serve(t, st, "billing"),
	}
	bad := []struct {
		value any
		want  string // "" for the input schema's refusal
	}{
		{"billing,,gateway", "invalid --service: name 2 is empty"},
		{"", "invalid --service: name 1 is empty"},
		{"billing,", "invalid --service: name 2 is empty"},
		{" , billing", "invalid --service: name 1 is empty"},
		{strings.TrimSuffix(strings.Repeat("svc,", 21), ","), "invalid --service: 21 names, at most 20"},
		{strings.Repeat("s", 129), "invalid --service: name 1 is 129 characters, at most 128"},
		{5, ""},
		{nil, ""},
		{[]any{"billing"}, ""},
	}
	for server, tool := range servers {
		for _, name := range []string{"list_requests", "wait_for_request", "get_last_error", "get_stats", "get_load_stats"} {
			for _, b := range bad {
				t.Run(fmt.Sprint(server, "/", name, "/", b.value), func(t *testing.T) {
					start := time.Now()
					args := map[string]any{"service": b.value}
					if name == "wait_for_request" {
						args["timeout_seconds"] = 30
					}
					out, errText := tool(name, args)
					if out != nil || errText == "" || (b.want != "" && errText != b.want) {
						t.Errorf("%s service %q = %v, %q; want the tool error %q", name, b.value, out, errText, b.want)
					}
					if took := time.Since(start); took > 10*time.Second {
						t.Errorf("%s waited %v before refusing", name, took)
					}
				})
			}
		}
	}
	t.Run("20 names of 128 characters are accepted", func(t *testing.T) {
		names := make([]string, 20)
		for i := range names {
			names[i] = fmt.Sprintf("%03d%s", i, strings.Repeat("s", 125))
		}
		names[19] = "billing"
		out, errText := servers["no default"]("list_requests", map[string]any{"service": strings.Join(names, ",")})
		if got := seen(t, out); errText != "" || !slices.Equal(got, []string{checkout, charge}) || scopeOf(t, out) != "input "+strings.Join(names, ",") {
			t.Errorf("list_requests = %v, %q, scope %q; want billing's two", got, errText, scopeOf(t, out))
		}
	})
}

// TestServerDefaultScope is AC-3, one subtest per tool: with the server's default scope, a call
// that passes no service is filtered to it and carries scope from "server-default"; without a
// default, or with service "*", the same call is unfiltered and carries no scope; and the call's
// own service wins over the default, carrying scope from "input".
func TestServerDefaultScope(t *testing.T) {
	st := threeTraces(t, gwFailReq())
	plain, scoped := serve(t, st), serve(t, st, "billing")
	for _, c := range []struct {
		tool                    string
		args                    map[string]any
		every, billing, gateway []string
	}{
		{"list_requests", nil, []string{gwFail, checkout, charge, health}, []string{checkout, charge}, []string{gwFail, checkout, health}},
		{"get_last_error", nil, []string{gwFail}, []string{checkout}, []string{gwFail}},
		{"wait_for_request", map[string]any{"status": "5xx"}, []string{gwFail}, []string{checkout}, []string{gwFail}},
		{"get_stats", nil, []string{"dddd0000", "cccc0000", "bbbb0000"}, []string{"cccc0000", "bbbb0000"}, []string{"dddd0000", "cccc0000"}},
	} {
		t.Run(c.tool, func(t *testing.T) {
			with := func(k string, v any) map[string]any {
				args := withTimeout(c.tool, c.args)
				args[k] = v
				return args
			}
			for _, call := range []struct {
				name   string
				server func(string, map[string]any) (map[string]any, string)
				args   map[string]any
				want   []string
				scope  string
			}{
				{"no default", plain, withTimeout(c.tool, c.args), c.every, ""},
				{"default", scoped, withTimeout(c.tool, c.args), c.billing, "server-default billing"},
				{"default, service *", scoped, with("service", "*"), c.every, ""},
				{"default, service gateway", scoped, with("service", "gateway"), c.gateway, "input gateway"},
			} {
				out, errText := call.server(c.tool, call.args)
				if errText != "" {
					t.Fatalf("%s: tool error %q", call.name, errText)
				}
				if got := seen(t, out); !slices.Equal(got, call.want) {
					t.Errorf("%s: %s = %v, want %v", call.name, c.tool, got, call.want)
				}
				if got := scopeOf(t, out); got != call.scope {
					t.Errorf("%s: %s scope = %q, want %q", call.name, c.tool, got, call.scope)
				}
			}
		})
	}
}

// TestGetLastErrorServiceNone is AC-2's error: no 5xx in the scope is the CLI's last-error
// --service text, and, when the server's default set the scope, it says so and how to lift it.
func TestGetLastErrorServiceNone(t *testing.T) {
	st, _ := cursorBuffer(t)
	for _, r := range []model.Request{gwFailReq(), svcReq("ba1a0000000000000000000000000005", "billing", "GET", "/balance", 200, 5)} {
		if err := st.WriteBatch(store.Batch{Requests: []model.Request{r}}); err != nil {
			t.Fatal(err)
		}
	}
	plain, scoped := serve(t, st), serve(t, st, "billing")
	for _, c := range []struct {
		name   string
		server func(string, map[string]any) (map[string]any, string)
		args   map[string]any
		want   string
	}{
		{"input", plain, map[string]any{"service": "billing"}, `no 5xx requests recorded for service "billing"`},
		{"input, a name nothing carries", plain, map[string]any{"service": "orders"}, `no 5xx requests recorded for service "orders"`},
		{"input, two names", plain, map[string]any{"service": "billing,orders"}, `no 5xx requests recorded for services "billing", "orders"`},
		{"default", scoped, nil, `no 5xx requests recorded for service "billing" (this server's default scope; pass service "*" for every service)`},
		{"default, own input", scoped, map[string]any{"service": "billing"}, `no 5xx requests recorded for service "billing"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if out, errText := c.server("get_last_error", c.args); out != nil || errText != c.want {
				t.Errorf("get_last_error %v = %v, %q; want the tool error %q", c.args, out, errText, c.want)
			}
		})
	}
	for _, c := range []struct {
		name   string
		server func(string, map[string]any) (map[string]any, string)
		args   map[string]any
	}{{"unscoped", plain, nil}, {"default, service *", scoped, map[string]any{"service": "*"}}} {
		if out, errText := c.server("get_last_error", c.args); !slices.Equal(seen(t, out), []string{gwFail}) || scopeOf(t, out) != "" {
			t.Errorf("%s: get_last_error = %v, %q; want gateway's 5xx with no scope", c.name, out, errText)
		}
	}
}

// TestWaitForRequestDefaultScopeTimeout: a wait the server's default scoped says so when it
// times out, after REQ-104's text; one the caller scoped itself keeps that text alone.
func TestWaitForRequestDefaultScopeTimeout(t *testing.T) {
	st := threeTraces(t, gwFailReq())
	args := func(more ...any) map[string]any {
		a := map[string]any{"path": "/gw-fail", "timeout_seconds": 1}
		for i := 0; i < len(more); i += 2 {
			a[more[i].(string)] = more[i+1]
		}
		return a
	}
	for _, c := range []struct {
		name   string
		server func(string, map[string]any) (map[string]any, string)
		args   map[string]any
		want   string
	}{
		{"default", serve(t, st, "billing"), args(),
			`timed out after 1s with no matching request (this server's default scope: service "billing"; pass service "*" for every service)`},
		{"input", serve(t, st), args("service", "billing"), "timed out after 1s with no matching request"},
		{"default naming nothing recorded", serve(t, st, "orders"), args(),
			`timed out after 1s with no matching request; nothing from service "orders" is recorded. Services seen: billing, gateway. ` +
				`(this server's default scope: service "orders"; pass service "*" for every service)`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if out, errText := c.server("wait_for_request", c.args); out != nil || errText != c.want {
				t.Errorf("wait_for_request %v = %v, %q; want the tool error %q", c.args, out, errText, c.want)
			}
		})
	}
}

// statsCounts are get_stats' counts, in a fixed order.
func statsCounts(out map[string]any) [8]int {
	var c [8]int
	for i, k := range []string{"total", "ok_2xx_3xx", "client_errors_4xx", "server_errors_5xx", "failed_jobs", "with_exception", "with_n_plus_one", "slow"} {
		c[i] = num(out[k])
	}
	return c
}

// TestGetStatsScopedCounts is AC-2 for get_stats: with service, every count and the problems
// cover only the requests that ran in those services, and unscoped, total is every request.
func TestGetStatsScopedCounts(t *testing.T) {
	t.Run("three traces", func(t *testing.T) {
		st := threeTraces(t)
		for _, c := range []struct {
			name string
			call func() (map[string]any, string)
			want [8]int // total, ok, 4xx, 5xx, failed jobs, exception, N+1, slow
		}{
			{"unscoped", func() (map[string]any, string) { return serve(t, st)("get_stats", nil) }, [8]int{3, 1, 0, 2}},
			{"input", func() (map[string]any, string) {
				return serve(t, st)("get_stats", map[string]any{"service": "billing"})
			}, [8]int{2, 0, 0, 2}},
			{"default", func() (map[string]any, string) { return serve(t, st, "billing")("get_stats", nil) }, [8]int{2, 0, 0, 2}},
			{"gateway", func() (map[string]any, string) {
				return serve(t, st)("get_stats", map[string]any{"service": "gateway"})
			}, [8]int{2, 1, 0, 1}},
		} {
			out, errText := c.call()
			if got := statsCounts(out); errText != "" || got != c.want {
				t.Errorf("%s: get_stats counts = %v (%q), want %v", c.name, got, errText, c.want)
			}
		}
	})

	// The contract seed holds every kind of count: api's 5xx, exception and N+1; worker's
	// failed job; orders' slow request and 4xx, whose trace also ran in inventory.
	t.Run("contract seed", func(t *testing.T) {
		st, _ := contracttest.Seed(t)
		tool := serve(t, st)
		unscoped, _ := tool("get_stats", nil)
		var sum [8]int
		for _, c := range []struct {
			service  string
			want     [8]int
			problems []string
		}{
			{"api", [8]int{3, 1, 0, 2, 0, 1, 1, 0}, []string{"c8c9cacb", "32333435", "0a0b0c0d"}},
			{"worker", [8]int{1, 0, 0, 0, 1, 1, 0, 0}, []string{"2c2d2e2f"}},
			{"orders", [8]int{2, 1, 1, 0, 0, 0, 0, 1}, []string{"c0ffee01"}},
			{"inventory", [8]int{1, 1, 0, 0, 0, 0, 0, 1}, []string{"c0ffee01"}},
			{"worker,inventory", [8]int{2, 1, 0, 0, 1, 1, 0, 1}, []string{"c0ffee01", "2c2d2e2f"}},
		} {
			out, errText := tool("get_stats", map[string]any{"service": c.service})
			got := statsCounts(out)
			if errText != "" || got != c.want || !slices.Equal(seen(t, out), c.problems) {
				t.Errorf("get_stats service %s = %v, problems %v (%q); want %v, %v", c.service, got, seen(t, out), errText, c.want, c.problems)
			}
			if c.service == "api" || c.service == "worker" || c.service == "orders" { // every request's entry service, once
				for i := range sum {
					sum[i] += got[i]
				}
			}
		}
		if want := statsCounts(unscoped); sum != want || want[0] != 6 {
			t.Errorf("the entry services' counts add up to %v; the unscoped counts are %v, total 6", sum, want)
		}
	})
}

// servicesOf is get_stats' services as "name:requests".
func servicesOf(t *testing.T, out map[string]any) []string {
	t.Helper()
	list, ok := out["services"].([]any)
	if !ok {
		t.Fatalf("services is %#v; want an array", out["services"])
	}
	got := []string{}
	for _, s := range list {
		m := s.(map[string]any)
		got = append(got, fmt.Sprintf("%s:%v", m["name"], m["requests"]))
	}
	return got
}

// TestGetStatsServices is AC-5: services lists each service recorded with its requests, any span
// counted, by the start of its newest request (then by name), over the whole buffer even when a
// scope applies, and is an empty array for an empty buffer. With several services and no scope,
// the hint adds its sentence; with one service, or a scope, it does not.
func TestGetStatsServices(t *testing.T) {
	const several = " Several services are recorded; pass service to focus on yours."
	empty, _ := cursorBuffer(t)
	one, _ := cursorBuffer(t)
	if err := one.WriteBatch(store.Batch{Requests: []model.Request{svcReq(health, "api", "GET", "/health", 200, 1)}}); err != nil {
		t.Fatal(err)
	}
	three := threeTraces(t)
	four := threeTraces(t, gwFailReq())
	for _, c := range []struct {
		name     string
		out      func() (map[string]any, string)
		services []string
		hint     string
	}{
		// REQ-114 criterion 1: both services' newest request is the gateway -> billing trace.
		{"three traces", func() (map[string]any, string) { return serve(t, three)("get_stats", nil) }, []string{"billing:2", "gateway:2"},
			"There are server errors. Call get_last_error, or diagnose the 5xx ids listed in problems." + several},
		{"a newer gateway request", func() (map[string]any, string) { return serve(t, four)("get_stats", nil) }, []string{"gateway:3", "billing:2"},
			"There are server errors. Call get_last_error, or diagnose the 5xx ids listed in problems." + several},
		{"scoped by input", func() (map[string]any, string) {
			return serve(t, four)("get_stats", map[string]any{"service": "billing"})
		},
			[]string{"gateway:3", "billing:2"}, "There are server errors. Call get_last_error, or diagnose the 5xx ids listed in problems."},
		{"scoped by the default", func() (map[string]any, string) { return serve(t, four, "billing")("get_stats", nil) },
			[]string{"gateway:3", "billing:2"}, "There are server errors. Call get_last_error, or diagnose the 5xx ids listed in problems."},
		{"default overridden by *", func() (map[string]any, string) {
			return serve(t, four, "billing")("get_stats", map[string]any{"service": "*"})
		},
			[]string{"gateway:3", "billing:2"}, "There are server errors. Call get_last_error, or diagnose the 5xx ids listed in problems." + several},
		{"scoped to a service nothing ran in", func() (map[string]any, string) {
			return serve(t, four)("get_stats", map[string]any{"service": "orders"})
		},
			[]string{"gateway:3", "billing:2"}, `Nothing recorded for service "orders"; services lists what is recorded. Pass service "*" to see every service.`},
		{"one service", func() (map[string]any, string) { return serve(t, one)("get_stats", nil) }, []string{"api:1"},
			"Everything recorded looks clean. If you expect a failure, clear and re-trigger the endpoint."},
		{"empty buffer", func() (map[string]any, string) { return serve(t, empty)("get_stats", nil) }, []string{},
			"Nothing recorded yet. Run the app under `rewynd run <cmd>`, trigger an endpoint, then call wait_for_request."},
		{"empty buffer, scoped", func() (map[string]any, string) {
			return serve(t, empty)("get_stats", map[string]any{"service": "billing"})
		}, []string{},
			"Nothing recorded yet. Run the app under `rewynd run <cmd>`, trigger an endpoint, then call wait_for_request."},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, errText := c.out()
			if errText != "" {
				t.Fatalf("tool error %q", errText)
			}
			if got := servicesOf(t, out); !slices.Equal(got, c.services) {
				t.Errorf("services = %v, want %v", got, c.services)
			}
			if out["hint"] != c.hint {
				t.Errorf("hint = %q, want %q", out["hint"], c.hint)
			}
		})
	}
}

// TestServiceInputDescribed is AC-1's schema and AC-6's descriptions: each scoped tool's service
// input is one optional string whose description states its meaning and bounds, the tool's
// description names it, get_last_error, get_stats and get_load_stats take it alone, and each
// scoped tool's output schema declares scope. get_load_stats' meaning is the entry service alone
// (REWYND-038, agent-loop REQ-112).
func TestServiceInputDescribed(t *testing.T) {
	_, db := cursorBuffer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := connect(t, db).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	const anySpan, entry = "entry service or any span", "entry service, the service that served the endpoint"
	scoped := map[string]string{"list_requests": anySpan, "wait_for_request": anySpan, "get_last_error": anySpan, "get_stats": anySpan,
		"get_load_stats": entry}
	for _, tool := range res.Tools {
		in := tool.InputSchema.(map[string]any)
		props, _ := in["properties"].(map[string]any)
		outProps, _ := tool.OutputSchema.(map[string]any)["properties"].(map[string]any)
		meaning, ok := scoped[tool.Name]
		if !ok {
			if props["service"] != nil || outProps["scope"] != nil {
				t.Errorf("%s gained a service input or a scope output", tool.Name)
			}
			continue
		}
		delete(scoped, tool.Name)
		svc, _ := props["service"].(map[string]any)
		d, _ := svc["description"].(string)
		if svc["type"] != "string" {
			t.Errorf("%s service input = %v; want a string", tool.Name, svc)
		}
		for _, want := range []string{meaning, "comma list", "1 to 20", "1 to 128 characters", "case-sensitive", `"*" means every service`, "rewynd mcp --service or REWYND_SERVICE", "scope"} {
			if !strings.Contains(d, want) {
				t.Errorf("%s service description %q does not say %q", tool.Name, d, want)
			}
		}
		if required, _ := in["required"].([]any); slices.Contains(required, any("service")) {
			t.Errorf("%s service is required", tool.Name)
		}
		if meaning == entry && strings.Contains(d, "any span") {
			t.Errorf("%s service description %q says any span; its scope is the entry service", tool.Name, d)
		}
		if (tool.Name == "get_last_error" || tool.Name == "get_stats" || tool.Name == "get_load_stats") && len(props) != 1 {
			t.Errorf("%s input properties = %v; want service alone", tool.Name, props)
		}
		if !regexp.MustCompile(`\bservice\b`).MatchString(tool.Description) {
			t.Errorf("%s description does not name service: %q", tool.Name, tool.Description)
		}
		if outProps["scope"] == nil {
			t.Errorf("%s output schema has no scope", tool.Name)
		}
	}
	if len(scoped) > 0 {
		t.Errorf("no tools %v", scoped)
	}
}

// get_load_stats' entry-service scope (agent-loop REQ-112, REQ-113 criterion 3; REWYND-038). Here
// billing also serves GET /health, slower than gateway's, so the figures show whose GET /health a
// summary counted.

const billingHealth = "eeee0000000000000000000000000005" // billing only, GET /health, 50 ms, the newest

func billingHealthReq() model.Request {
	r := svcReq(billingHealth, "billing", "GET", "/health", 200, 5)
	r.EndedAt, r.DurationMs = r.StartedAt+5e7, 50
	return r
}

// loadEndpoints is a load summary's endpoints, worst first, as "METHOD route xcount p95 N".
func loadEndpoints(out map[string]any) []string {
	list, _ := out["endpoints"].([]any)
	got := []string{}
	for _, e := range list {
		m := e.(map[string]any)
		got = append(got, fmt.Sprintf("%v %v x%v p95 %v", m["method"], m["route"], m["count"], m["p95_ms"]))
	}
	return got
}

// TestGetLoadStatsService is AC-1 and AC-3 through MCP: get_load_stats' service is an
// entry-service scope, so billing's GET /health is counted apart from gateway's and the gateway
// -> billing trace counts toward gateway only. The server's default applies the same way, with
// scope from "server-default", the call's own service wins over it, and "*" means every service.
// The same service on get_stats is its any-span scope, which counts that trace for billing too.
func TestGetLoadStatsService(t *testing.T) {
	st := threeTraces(t, gwFailReq(), billingHealthReq())
	plain, scoped := serve(t, st), serve(t, st, "billing")
	all := []string{"GET /gw-fail x1 p95 20", "POST /checkout x1 p95 20", "POST /charge x1 p95 20", "GET /health x2 p95 50"}
	billing := []string{"POST /charge x1 p95 20", "GET /health x1 p95 50"}
	gateway := []string{"GET /gw-fail x1 p95 20", "POST /checkout x1 p95 20", "GET /health x1 p95 20"}
	for _, c := range []struct {
		name      string
		server    func(string, map[string]any) (map[string]any, string)
		args      map[string]any
		total     string
		endpoints []string
		scope     string
	}{
		{"unscoped", plain, nil, "5", all, ""},
		{"billing", plain, map[string]any{"service": "billing"}, "2", billing, "input billing"},
		{"gateway", plain, map[string]any{"service": "gateway"}, "3", gateway, "input gateway"},
		{"both", plain, map[string]any{"service": " gateway , billing "}, "5", all, "input gateway,billing"},
		{"*", plain, map[string]any{"service": "*"}, "5", all, ""},
		{"billing and *", plain, map[string]any{"service": "billing,*"}, "5", all, ""},
		{"other case", plain, map[string]any{"service": "Billing"}, "0", []string{}, "input Billing"},
		{"injection", plain, map[string]any{"service": "billing' OR '1'='1"}, "0", []string{}, "input billing' OR '1'='1"},
		{"default", scoped, nil, "2", billing, "server-default billing"},
		{"default, service *", scoped, map[string]any{"service": "*"}, "5", all, ""},
		{"default, service gateway", scoped, map[string]any{"service": "gateway"}, "3", gateway, "input gateway"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, errText := c.server("get_load_stats", c.args)
			if errText != "" {
				t.Fatalf("tool error %q", errText)
			}
			if got := fmt.Sprint(out["total"]); got != c.total {
				t.Errorf("total = %s, want %s", got, c.total)
			}
			if got := loadEndpoints(out); !slices.Equal(got, c.endpoints) {
				t.Errorf("endpoints = %v, want %v", got, c.endpoints)
			}
			if got := scopeOf(t, out); got != c.scope {
				t.Errorf("scope = %q, want %q", got, c.scope)
			}
		})
	}
	t.Run("get_stats counts the trace for billing too", func(t *testing.T) {
		out, errText := plain("get_stats", map[string]any{"service": "billing"})
		if got := fmt.Sprint(out["total"]); errText != "" || got != "3" {
			t.Errorf("get_stats service billing total = %s (%q), want 3: charge, checkout and billing's GET /health", got, errText)
		}
	})
}

// loadStatsBefore is get_load_stats as it was before it took a service: no input, and the
// summary as its whole output.
func loadStatsBefore(st *store.Store) func(context.Context, *sdk.CallToolRequest, emptyInput) (*sdk.CallToolResult, stats.Stats, error) {
	return func(context.Context, *sdk.CallToolRequest, emptyInput) (*sdk.CallToolResult, stats.Stats, error) {
		reqs, err := st.ListRequests(store.ListOptions{Limit: config.MaxRequests()})
		if err != nil {
			return nil, stats.Stats{}, err
		}
		return nil, stats.Compute(reqs), nil
	}
}

// TestGetLoadStatsUnscopedUnchanged is AC-4 through MCP: unscoped, get_load_stats answers byte for
// byte what the tool answered before it took a service, for the same buffer, in its text and its
// structured content. The reference is a copy of that tool served beside it. The same holds under
// a server default that the call lifts with "*". Its output schema is the old one plus the
// optional scope.
func TestGetLoadStatsUnscopedUnchanged(t *testing.T) {
	seed, _ := contracttest.Seed(t)
	for name, st := range map[string]*store.Store{"contract seed": seed, "gateway and billing": threeTraces(t, gwFailReq(), billingHealthReq())} {
		for _, c := range []struct {
			name         string
			defaultScope []string
			args         map[string]any
		}{
			{"no default", nil, nil},
			{"default lifted by *", []string{"billing"}, map[string]any{"service": "*"}},
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				s := newServer(st, "0.0.0-test", c.defaultScope)
				sdk.AddTool(s, &sdk.Tool{Name: "load_stats_before"}, loadStatsBefore(st))
				cs := session(t, s)
				got, want := call(t, cs, "get_load_stats", c.args), call(t, cs, "load_stats_before", nil)
				if got.IsError || want.IsError || text(got) != text(want) {
					t.Errorf("get_load_stats text:\n%s\nwant:\n%s", text(got), text(want))
				}
				g, err := json.Marshal(got.StructuredContent)
				if err != nil {
					t.Fatal(err)
				}
				w, err := json.Marshal(want.StructuredContent)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(g, w) {
					t.Errorf("get_load_stats structured content:\n%s\nwant:\n%s", g, w)
				}
				if total := fmt.Sprint(contracttest.At(got.StructuredContent)["total"]); total == "0" {
					t.Errorf("the buffer is empty; the comparison proves nothing")
				}
			})
		}
	}

	t.Run("output schema", func(t *testing.T) {
		s := newServer(seed, "0.0.0-test", nil)
		sdk.AddTool(s, &sdk.Tool{Name: "load_stats_before"}, loadStatsBefore(seed))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		res, err := session(t, s).ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		schemas := map[string]map[string]any{}
		for _, tool := range res.Tools {
			schemas[tool.Name] = tool.OutputSchema.(map[string]any)
		}
		now := contracttest.At(contracttest.Clone(schemas["get_load_stats"]))
		props := now["properties"].(map[string]any)
		if props["scope"] == nil {
			t.Fatal("get_load_stats' output schema declares no scope")
		}
		if required, _ := now["required"].([]any); slices.Contains(required, any("scope")) {
			t.Error("scope is required; it must be present only when a scope applied")
		}
		delete(props, "scope")
		g, _ := json.Marshal(now)
		w, _ := json.Marshal(schemas["load_stats_before"])
		if !bytes.Equal(g, w) {
			t.Errorf("get_load_stats' output schema without scope:\n%s\nwant the old one:\n%s", g, w)
		}
	})
}

// The dashboard_url of get_request, wait_for_request, get_last_error and diagnose (dashboard
// REQ-055 criteria 3 and 4, Technical Design §5.8, REWYND-016 AC-4): the request's page on the
// dashboard, on the output wrapper and never inside request, when the dashboard answers, and no
// field at all when it does not; one server asks the dashboard at most once every 5 s.

// linkTools are the tools that return one request, each with arguments that return failing.
var linkTools = []struct {
	name string
	args map[string]any
}{
	{"get_request", map[string]any{"id": failing}},
	{"wait_for_request", map[string]any{"status": "5xx", "timeout_seconds": 5}},
	{"get_last_error", nil},
	{"diagnose", map[string]any{"id": failing[:11]}},
}

// failing's id shares 10 characters with sibling's, so its short id, which the link names it by,
// is 11 characters long.
const (
	failing = "abcdef0123aa0000000000000000000a"
	sibling = "abcdef0123bb0000000000000000000b"
)

// linkBuffer holds failing, the only 5xx, and sibling, both recorded now.
func linkBuffer(t *testing.T) *store.Store {
	t.Helper()
	st, _ := cursorBuffer(t)
	now := time.Now().UnixNano()
	recordFailure(t, st, failing, "/api/orders", now-1e9)
	if err := st.WriteBatch(store.Batch{Requests: []model.Request{waitReq(sibling, model.KindHTTP, "GET", "/api/orders", 200, false, 5, now-2e9)}}); err != nil {
		t.Fatal(err)
	}
	return st
}

// dashboard serves h on a free loopback port as the dashboard's address, sets REWYND_UI_ADDR to
// it for the test, and returns the address and how many requests it has received.
func dashboard(t *testing.T, h http.HandlerFunc) (addr string, asked func() int) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	addr = strings.TrimPrefix(srv.URL, "http://")
	t.Setenv("REWYND_UI_ADDR", addr)
	return addr, func() int { return int(n.Load()) }
}

// rewyndMeta answers as the dashboard's GET /api/v1/meta does, its ui_url naming its own address.
func rewyndMeta(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, `{"api_version":1,"product":"rewynd","ui_url":"http://%s/"}`, r.Host)
}

// TestDashboardURLOnTheRequestTools: with the dashboard answering, each of the four tools carries
// dashboard_url, <dashboard>/requests/<short id>, beside request and never inside it, and the
// server asked the dashboard once for all of their calls.
func TestDashboardURLOnTheRequestTools(t *testing.T) {
	addr, asked := dashboard(t, rewyndMeta)
	tool := serve(t, linkBuffer(t))
	want := "http://" + addr + "/requests/abcdef0123a"
	for round := range 3 {
		for _, lt := range linkTools {
			out, errText := tool(lt.name, lt.args)
			if errText != "" {
				t.Fatalf("%s: %s", lt.name, errText)
			}
			if out["dashboard_url"] != want {
				t.Errorf("%s dashboard_url = %v, want %s", lt.name, out["dashboard_url"], want)
			}
			if req, ok := out["request"].(map[string]any); ok {
				if _, inside := req["dashboard_url"]; inside || req["id"] != failing {
					t.Errorf("%s request = %v, want %s with no dashboard_url inside", lt.name, req, failing)
				}
			} else if out["request_id"] != failing {
				t.Errorf("%s = %v, want the diagnosis of %s", lt.name, out, failing)
			}
		}
		if n := asked(); n != 1 {
			t.Errorf("after %d rounds of the four tools the dashboard was asked %d times, want once", round+1, n)
		}
	}
}

// TestDashboardURLOmittedWithoutTheDashboard: with the dashboard off, unreachable, another
// program, or a port that never answers, the four tools carry no dashboard_url, and a server asks
// at most once for all of their calls, so a loop never waits on an absent dashboard.
func TestDashboardURLOmittedWithoutTheDashboard(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc // nil: REWYND_UI_ADDR is uiAddr
		uiAddr string
	}{
		{name: "REWYND_UI_ADDR=off", uiAddr: "off"},
		{name: "REWYND_UI_ADDR off the loopback interface", uiAddr: "0.0.0.0:4319"},
		{name: "nothing answers", uiAddr: "127.0.0.1:1"},
		{name: "another program holds the port", answer: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "<!doctype html><title>another dev server</title>")
		}},
		{name: "another product answers meta", answer: func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"product":"grafana","ui_url":"http://%s/"}`, r.Host)
		}},
		{name: "a port that never answers", answer: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := func() int { return 0 }
			if tc.answer != nil {
				_, asked = dashboard(t, tc.answer)
			} else {
				t.Setenv("REWYND_UI_ADDR", tc.uiAddr)
			}
			tool := serve(t, linkBuffer(t))
			start := time.Now()
			for range 3 {
				for _, lt := range linkTools {
					out, errText := tool(lt.name, lt.args)
					if errText != "" {
						t.Fatalf("%s: %s", lt.name, errText)
					}
					if _, ok := out["dashboard_url"]; ok {
						t.Errorf("%s carries dashboard_url %v", lt.name, out["dashboard_url"])
					}
				}
			}
			took := time.Since(start)
			if n := asked(); n > 1 || took > 3*time.Second {
				t.Errorf("12 calls took %v and asked the dashboard %d times; want at most one 300 ms attempt", took, n)
			}
		})
	}
}
