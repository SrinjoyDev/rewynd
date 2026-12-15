// Package mcp exposes rewynd's recording to coding agents as MCP tools over stdio. The tools
// mirror the CLI and read the same store, so an agent gets the same correlated traces a human does.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/diag"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/stats"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
	"github.com/SrinjoyDev/rewynd/core/internal/svcscope"
	"github.com/SrinjoyDev/rewynd/core/internal/uiprobe"
	"github.com/SrinjoyDev/rewynd/core/internal/waitfor"
)

// instructions are sent to the client on connect. They teach an agent the whole debugging
// loop once, so it reaches for rewynd instead of adding print statements or guessing.
const instructions = `rewynd is a local flight recorder for the backend you are working on. It has already
captured the HTTP requests and background jobs this app ran during development — and, correlated
to each one, the SQL with params where your driver reports them, outbound calls, log lines, and
exceptions that request caused. Read what actually happened instead of speculating, re-running
blindly, or adding console.log.

The debugging loop you should run:
  1. get_stats          what is recorded, what is broken, which services, and the cursor
  2. clear              wipe the buffer so the next request is the only thing recorded
                        (or skip it and keep the cursor from get_stats: see below)
  3. (trigger)          you or the user hits the endpoint — a curl, a test, a UI click
  4. wait_for_request   block until that request lands; it returns the full correlated trace
  5. diagnose / get_request   read the failing SQL with params where your driver reports them,
                        the exception and stack, any N+1 or duplicate outbound call
  6. fix the code, then repeat from step 2 to confirm the request is now green

What wait_for_request returns:
- wait_for_request returns the newest matching request recorded since your last clear (if it
  was in the last 10 minutes) or in the 30 seconds before you called it. It never returns an
  older request; when it times out, its error names the newest older match it skipped.
- To wait without clearing, take the cursor from get_stats or list_requests before you trigger,
  and pass it as since. clear wipes the recording for every app and anyone watching it; a cursor
  wipes nothing. Each wait returns a cursor too: pass it as since to wait for the next request.
- lookback_seconds (0 to 600) sets the window for one call instead; it cannot be combined with
  since.
- For something that happened earlier, use get_last_error or list_requests instead.

Services:
- This server may be scoped to one service; responses then carry a scope field. If get_stats
  lists several services and you are working on one of them, pass service with every call.
  Pass service "*" to see everything.

How to work with it well:
- To find failures fast, list_requests with status:"5xx" or has_error:true, or call
  get_last_error for the most recent 5xx in full. A failed background job has no status code;
  has_error:true finds it.
- Anywhere an id is asked for, the first 8 characters of the request id are enough.
- Detections (N+1, slow query, slow request, duplicate outbound call) and diagnose are
  deterministic — computed from the real recorded trace, not inferred. Trust them over guesses.
  If diagnose returns no problems, that request is clean; look elsewhere rather than inventing
  a cause.
- When you report a finding to the user, include the dashboard_url so they can see the trace.
- Everything is local to this machine and read-only. Calling these tools is free and has no
  side effects (except clear, which only wipes rewynd's own buffer — never your data).`

// RunStdio serves the tools over stdio. defaultScope is the server's default service scope,
// `rewynd mcp --service` or else REWYND_SERVICE as svcscope.Parse read it, which every scoped tool
// applies when a call passes no service of its own (agent-loop REQ-113); nil for none.
func RunStdio(ctx context.Context, st *store.Store, version string, defaultScope []string) error {
	return newServer(st, version, defaultScope).Run(ctx, &sdk.StdioTransport{})
}

func newServer(st *store.Store, version string, defaultScope []string) *sdk.Server {
	s := sdk.NewServer(
		&sdk.Implementation{Name: "rewynd", Version: version},
		&sdk.ServerOptions{Instructions: instructions},
	)
	h := &handlers{st: st, defaultScope: defaultScope}

	sdk.AddTool(s, &sdk.Tool{Name: "get_stats",
		Description: "Get an at-a-glance overview of everything rewynd has recorded: total requests, " +
			"how many are 2xx/3xx vs 4xx vs 5xx, how many threw an exception or have an N+1, and a " +
			"short list of the broken/flagged requests (id, method, path, status, what's wrong) newest " +
			"first, and the services recorded, each with its request count, most recently active first. " +
			"Call this first to orient yourself, then jump straight to diagnose or get_request on the ids " +
			"it surfaces. With service, every count covers only the requests that ran in those services; " +
			"the services list still covers everything recorded."}, h.getStats)
	sdk.AddTool(s, &sdk.Tool{Name: "get_load_stats",
		Description: "Get a load/performance summary over the recorded window: throughput (req/s), latency " +
			"percentiles (p50/p95/p99/max), error rate, and a per-endpoint breakdown ranked worst-first " +
			"(error rate, p95, count, N+1 flag). Use this to answer \"how is it performing\", \"which endpoint " +
			"is slow or erroring\", or to compare before/after a change. With service, it covers only the requests " +
			"those services served (their entry service), so a gateway -> billing request counts toward gateway only."}, h.getLoadStats)
	sdk.AddTool(s, &sdk.Tool{Name: "list_requests",
		Description: "List recorded backend requests, newest first, each with method, path, status, " +
			"duration, and per-request counts (queries / outbound / logs / exceptions). Filter to narrow " +
			"in: status (\"2xx\"|\"4xx\"|\"5xx\"), path substring, slow (only slow requests), has_error " +
			"(only requests that errored), service (only requests that ran in these services), and last " +
			"(limit to the most recent N). Returns summaries only — " +
			"call get_request for one request's full trace."}, h.listRequests)
	sdk.AddTool(s, &sdk.Tool{Name: "get_request",
		Description: "Get the complete correlated trace for one request id (full or first-8-chars prefix): " +
			"the request and response headers and request body where they were recorded, the timed span " +
			"waterfall, every SQL statement with its duration and its params where your driver reports them, " +
			"outbound HTTP calls, the correlated log lines, the exception with its stack, and any detections. " +
			"This is the ground truth for what the endpoint actually did."}, h.getRequest)
	sdk.AddTool(s, &sdk.Tool{Name: "wait_for_request",
		Description: "Block until a request matching the filters is recorded, then return its full trace once its " +
			"logs and late spans have arrived, with a cursor. Use this right after triggering an endpoint so you " +
			"capture exactly that request without polling: clear, trigger the endpoint, then wait_for_request with " +
			"the path or status:\"5xx\" you expect. It returns the newest match recorded since your last clear, if " +
			"that was in the last 10 minutes, or else in the 30 seconds before you called it; it never returns an " +
			"older request. Inputs, all optional: status (\"2xx\"|\"4xx\"|\"5xx\"); path (substring); has_error " +
			"(any error, including a failed background job); slow (500 ms or more); service (only requests that " +
			"ran in these services, \"*\" for all); since (a cursor from get_stats, list_requests, clear or an " +
			"earlier wait_for_request: only requests recorded after it count, so you can wait without clearing " +
			"anyone's recording; pass the cursor this returns to wait for the next one); lookback_seconds (0 to " +
			"600, replaces the default window for this call; since and lookback_seconds cannot be combined); " +
			"timeout_seconds (defaults to 10; values above 300 are treated as 300). Errors if nothing matches in " +
			"time, naming the newest older match it skipped."}, h.waitForRequest)
	sdk.AddTool(s, &sdk.Tool{Name: "diagnose",
		Description: "Summarize what is wrong with one request id as a short, ordered list of problems — " +
			"N+1 queries, exceptions (type + message + first stack frame), and slow queries — each with a " +
			"concrete fix suggestion. Deterministic, computed from the recorded trace. Use it to get the " +
			"\"what's broken and why\" in one call before reading the full request. Empty list means clean."}, h.diagnose)
	sdk.AddTool(s, &sdk.Tool{Name: "get_last_error",
		Description: "Return the most recent 5xx request in full (same shape as get_request); with service, the " +
			"most recent one that ran in those services. The fastest " +
			"way to answer \"the endpoint just 500'd — what happened?\": it surfaces the failing SQL, the " +
			"exception and stack, and any detections without you needing an id."}, h.getLastError)
	sdk.AddTool(s, &sdk.Tool{Name: "clear",
		Description: "Wipe rewynd's recording buffer for a clean slate before triggering a test, so the next " +
			"request is unambiguous. Affects only rewynd's own buffer — never your database or app state. " +
			"Standard first step of the debugging loop."}, h.clear)

	return s
}

type handlers struct {
	st           *store.Store
	defaultScope []string      // the server's default service scope; nil for none
	dashboard    uiprobe.Cache // finds the dashboard at most once every 5 s for dashboard_url
}

// dashboardURL is request id's page on the dashboard, or "" when no dashboard answers (REQ-055).
func (h *handlers) dashboardURL(id string) string {
	return uiprobe.RequestURL(h.dashboard.URL(), h.st, id)
}

// serviceInput is the service scope a call may pass, with the meaning and bounds of the CLI's
// --service (agent-loop REQ-110, REQ-111). list_requests and wait_for_request embed it, and
// get_last_error and get_stats take it alone.
type serviceInput struct {
	Service string `json:"service,omitempty" jsonschema:"only requests whose entry service or any span ran in one of these services: a comma list of 1 to 20 exact, case-sensitive names of 1 to 128 characters each; \"*\" means every service. When omitted, the server's default scope (rewynd mcp --service or REWYND_SERVICE) applies, if it has one, and \"*\" overrides it. A scoped response carries scope."`
}

// scopeOutput is the scope field of an output a service scope filtered (agent-loop REQ-111
// criterion 4): the services, and whether they came from the call's own service input or from
// the server's default, so a default never hides data silently (REQ-171).
type scopeOutput struct {
	Services []string `json:"services" jsonschema:"the services the output was filtered to"`
	From     string   `json:"from" jsonschema:"input when the call's service set the scope, server-default when the server's default scope did"`
}

// scopeOutput.From values.
const (
	fromInput   = "input"
	fromDefault = "server-default"
)

// everyService is the service name that means every service, overriding the server's default
// (REQ-111). A list that names it with others means every service too, as names combine with OR.
const everyService = "*"

// scope is the service scope of a call: its own service input when it passed one, refused by
// svcscope.Parse's bounds, else the server's default. It is nil when neither applies or a name is
// "*".
func (h *handlers) scope(req *sdk.CallToolRequest, in serviceInput) (*scopeOutput, error) {
	names, from := h.defaultScope, fromDefault
	// Read as sent, as since is, so an empty service is refused rather than ignored.
	if given(req, "service") {
		var err error
		if names, err = svcscope.Parse(in.Service); err != nil {
			return nil, err
		}
		from = fromInput
	}
	if len(names) == 0 || slices.Contains(names, everyService) {
		return nil, nil
	}
	return &scopeOutput{Services: names, From: from}, nil
}

// services is the store filter of a scope: nil, every service, for no scope.
func (s *scopeOutput) services() []string {
	if s == nil {
		return nil
	}
	return s.Services
}

// fromDefault reports whether the server's default, not the caller, set the scope.
func (s *scopeOutput) fromDefault() bool { return s != nil && s.From == fromDefault }

// defaultHint ends an error of a call the server's default scoped, which the caller did not ask
// for (REQ-171).
const defaultHint = `pass service "*" for every service`

type listInput struct {
	Status   string `json:"status,omitempty" jsonschema:"filter by class: 2xx, 4xx, or 5xx"`
	Path     string `json:"path,omitempty" jsonschema:"filter by path substring"`
	Slow     bool   `json:"slow,omitempty" jsonschema:"only slow requests"`
	HasError bool   `json:"has_error,omitempty" jsonschema:"only requests with an error"`
	Last     int    `json:"last,omitempty" jsonschema:"limit to the last N"`
	serviceInput
}
type listOutput struct {
	Requests []model.Request `json:"requests"`
	// Cursor is the recording position at the call, for wait_for_request's since (agent-loop
	// REQ-102).
	Cursor string       `json:"cursor"`
	Scope  *scopeOutput `json:"scope,omitempty"`
}

func (h *handlers) listRequests(_ context.Context, req *sdk.CallToolRequest, in listInput) (*sdk.CallToolResult, listOutput, error) {
	scope, err := h.scope(req, in.serviceInput)
	if err != nil {
		return nil, listOutput{}, err
	}
	// Read before the list, so no request is both missing from the list and behind the cursor.
	head, err := h.st.Head()
	if err != nil {
		return nil, listOutput{}, err
	}
	reqs, err := h.st.ListRequests(store.ListOptions{
		StatusClass: in.Status, PathLike: in.Path, Slow: in.Slow, HasError: in.HasError, Limit: in.Last,
		InvolvesServices: scope.services(),
	})
	return nil, listOutput{Requests: reqs, Cursor: head.Cursor, Scope: scope}, err
}

type idInput struct {
	ID string `json:"id" jsonschema:"the request id (full or unambiguous prefix)"`
}
type requestOutput struct {
	Request      *model.Request `json:"request"`
	DashboardURL string         `json:"dashboard_url,omitempty" jsonschema:"the request's page on the rewynd dashboard, present while the dashboard runs"`
}

func (h *handlers) getRequest(_ context.Context, _ *sdk.CallToolRequest, in idInput) (*sdk.CallToolResult, requestOutput, error) {
	r, err := h.st.GetRequest(in.ID)
	if err != nil {
		return nil, requestOutput{}, err
	}
	return nil, requestOutput{Request: r, DashboardURL: h.dashboardURL(r.ID)}, nil
}

type waitInput struct {
	Status          string `json:"status,omitempty" jsonschema:"filter by class: 2xx, 4xx, or 5xx"`
	Path            string `json:"path,omitempty" jsonschema:"filter by path substring"`
	HasError        bool   `json:"has_error,omitempty" jsonschema:"only requests with an error, including a failed background job, which has no status code (default false)"`
	Slow            bool   `json:"slow,omitempty" jsonschema:"only slow requests, taking 500 ms or more (default false)"`
	Since           string `json:"since,omitempty" jsonschema:"a cursor from get_stats, list_requests, clear or an earlier wait_for_request on this recording; only requests recorded after it are returned, replacing the default window; not with lookback_seconds"`
	LookbackSeconds int    `json:"lookback_seconds,omitempty" jsonschema:"how many seconds before this call a match may have been recorded, 0 to 600; replaces the default window (since your last clear within 10 minutes, else 30 seconds); 0 waits only for requests recorded after the call"`
	TimeoutSeconds  int    `json:"timeout_seconds,omitempty" jsonschema:"how long to wait (default 10)"`
	serviceInput
}

type waitOutput struct {
	Request *model.Request `json:"request"`
	// Cursor is the returned request's recording position: a wait from it returns the next
	// matching request (agent-loop REQ-102).
	Cursor       string       `json:"cursor"`
	Scope        *scopeOutput `json:"scope,omitempty"`
	DashboardURL string       `json:"dashboard_url,omitempty" jsonschema:"the request's page on the rewynd dashboard, present while the dashboard runs"`
}

// The wait's timeout: 10 s by default and at most 300 s, so a call cannot hold the server for
// longer (NFR-108).
const (
	defaultWaitTimeout = 10 * time.Second
	maxWaitTimeout     = 300 * time.Second
)

// waitTimeout is timeout_seconds as a duration: 0 or less is the default, more than 300 is 300.
func waitTimeout(seconds int) time.Duration {
	switch {
	case seconds <= 0:
		return defaultWaitTimeout
	case seconds > int(maxWaitTimeout/time.Second):
		return maxWaitTimeout
	}
	return time.Duration(seconds) * time.Second
}

func (h *handlers) waitForRequest(ctx context.Context, req *sdk.CallToolRequest, in waitInput) (*sdk.CallToolResult, waitOutput, error) {
	scope, err := h.scope(req, in.serviceInput)
	if err != nil {
		return nil, waitOutput{}, err
	}
	o := waitfor.Options{
		Filter: store.ListOptions{StatusClass: in.Status, PathLike: in.Path, HasError: in.HasError, Slow: in.Slow,
			InvolvesServices: scope.services()},
		Timeout: waitTimeout(in.TimeoutSeconds),
	}
	// lookback_seconds 0 is a value (only requests recorded after the call), unlike no value, so
	// it is read from the arguments as sent; the input stays a plain integer in the schema. since
	// is read the same way, so an empty cursor is refused rather than ignored.
	hasSince, hasLookback := given(req, "since"), given(req, "lookback_seconds")
	if hasSince && hasLookback {
		return nil, waitOutput{}, waitfor.ErrSinceAndLookback
	}
	if hasLookback {
		// Range-checked as seconds first, so a huge value cannot overflow the duration.
		if n := in.LookbackSeconds; n < 0 || n > int(waitfor.MaxLookback/time.Second) {
			return nil, waitOutput{}, waitfor.ErrLookback
		}
		lookback := time.Duration(in.LookbackSeconds) * time.Second
		o.Lookback = &lookback
	}
	// The head names the recording database, which since must belong to and the returned cursor
	// carries.
	head, err := h.st.Head()
	if err != nil {
		return nil, waitOutput{}, err
	}
	if hasSince {
		seq, err := waitfor.Since(head, in.Since)
		if err != nil {
			return nil, waitOutput{}, err
		}
		o.SinceSeq = &seq
	}
	full, res, err := waitfor.Wait(ctx, h.st, o)
	if err != nil {
		// A timeout names a scope only when nothing from it is recorded (REQ-104), so one the
		// caller did not ask for says so here.
		if scope.fromDefault() && strings.HasPrefix(err.Error(), "timed out after") {
			err = fmt.Errorf("%w (this server's default scope: %s; %s)", err, svcscope.Describe(scope.Services), defaultHint)
		}
		return nil, waitOutput{}, err
	}
	return nil, waitOutput{Request: full, Cursor: store.FormatCursor(head.DBID, res.CursorSeq), Scope: scope,
		DashboardURL: h.dashboardURL(full.ID)}, nil
}

// given reports whether a call passed the argument name.
func given(req *sdk.CallToolRequest, name string) bool {
	if req == nil || req.Params == nil {
		return false
	}
	var args map[string]json.RawMessage
	return json.Unmarshal(req.Params.Arguments, &args) == nil && args[name] != nil
}

type diagOutput struct {
	RequestID    string         `json:"request_id"`
	StatusCode   int            `json:"status_code"`
	Problems     []diag.Problem `json:"problems"`
	DashboardURL string         `json:"dashboard_url,omitempty" jsonschema:"the request's page on the rewynd dashboard, present while the dashboard runs"`
}

func (h *handlers) diagnose(_ context.Context, _ *sdk.CallToolRequest, in idInput) (*sdk.CallToolResult, diagOutput, error) {
	r, err := h.st.GetRequest(in.ID)
	if err != nil {
		return nil, diagOutput{}, err
	}
	return nil, diagOutput{RequestID: r.ID, StatusCode: r.StatusCode, Problems: diag.Diagnose(r), DashboardURL: h.dashboardURL(r.ID)}, nil
}

type emptyInput struct{}

// lastErrorOutput is get_request's shape plus the scope, which get_request never carries.
type lastErrorOutput struct {
	Request      *model.Request `json:"request"`
	Scope        *scopeOutput   `json:"scope,omitempty"`
	DashboardURL string         `json:"dashboard_url,omitempty" jsonschema:"the request's page on the rewynd dashboard, present while the dashboard runs"`
}

func (h *handlers) getLastError(_ context.Context, req *sdk.CallToolRequest, in serviceInput) (*sdk.CallToolResult, lastErrorOutput, error) {
	scope, err := h.scope(req, in)
	if err != nil {
		return nil, lastErrorOutput{}, err
	}
	reqs, err := h.st.ListRequests(store.ListOptions{StatusClass: "5xx", Limit: 1, InvolvesServices: scope.services()})
	if err != nil {
		return nil, lastErrorOutput{}, err
	}
	if len(reqs) == 0 {
		switch {
		case scope.fromDefault():
			return nil, lastErrorOutput{}, fmt.Errorf("no 5xx requests recorded for %s (this server's default scope; %s)", svcscope.Describe(scope.Services), defaultHint)
		case scope != nil:
			// The CLI's last-error --service text.
			return nil, lastErrorOutput{}, fmt.Errorf("no 5xx requests recorded for %s", svcscope.Describe(scope.Services))
		}
		return nil, lastErrorOutput{}, fmt.Errorf("no 5xx requests recorded")
	}
	full, err := h.st.GetRequest(reqs[0].ID)
	if err != nil {
		return nil, lastErrorOutput{}, err
	}
	return nil, lastErrorOutput{Request: full, Scope: scope, DashboardURL: h.dashboardURL(full.ID)}, nil
}

type clearOutput struct {
	Cleared bool `json:"cleared"`
	// Cursor is the recording position at the clear, for wait_for_request's since (agent-loop
	// REQ-102).
	Cursor string `json:"cursor"`
}

func (h *handlers) clear(_ context.Context, _ *sdk.CallToolRequest, _ emptyInput) (*sdk.CallToolResult, clearOutput, error) {
	// Read before the clear, so a request recorded after the clear is never behind the cursor:
	// everything up to it is cleared.
	head, err := h.st.Head()
	if err != nil {
		return nil, clearOutput{}, err
	}
	if err := h.st.Clear(); err != nil {
		return nil, clearOutput{}, err
	}
	return nil, clearOutput{Cleared: true, Cursor: head.Cursor}, nil
}

// loadStatsInput is get_load_stats' service scope. Unlike the other tools' any-span scope, it is
// the entry service, as `rewynd stats --service` is, because endpoint figures belong to the
// service that served the endpoint (agent-loop REQ-112, D-106).
type loadStatsInput struct {
	Service string `json:"service,omitempty" jsonschema:"only requests whose entry service, the service that served the endpoint, is one of these, so a gateway -> billing request counts toward gateway only: a comma list of 1 to 20 exact, case-sensitive names of 1 to 128 characters each; \"*\" means every service. When omitted, the server's default scope (rewynd mcp --service or REWYND_SERVICE) applies, if it has one, and \"*\" overrides it. A scoped response carries scope."`
}

// loadStatsOutput is the load summary, plus the scope when one applied. Stats is embedded, so an
// unscoped output is exactly the summary it was before. The scope is every tool's scopeOutput:
// stats.Scope's services (get_load_stats takes no last N) and from, so a server default never
// narrows the figures silently (REQ-171).
type loadStatsOutput struct {
	stats.Stats
	Scope *scopeOutput `json:"scope,omitempty"`
}

func (h *handlers) getLoadStats(_ context.Context, req *sdk.CallToolRequest, in loadStatsInput) (*sdk.CallToolResult, loadStatsOutput, error) {
	// The one resolver, so the server's default and "*" apply here as on every scoped tool.
	scope, err := h.scope(req, serviceInput{Service: in.Service})
	if err != nil {
		return nil, loadStatsOutput{}, err
	}
	reqs, err := h.st.ListRequests(store.ListOptions{Limit: config.MaxRequests(), EntryServices: scope.services()})
	if err != nil {
		return nil, loadStatsOutput{}, err
	}
	return nil, loadStatsOutput{Stats: stats.Compute(reqs), Scope: scope}, nil
}

// problemRef is a one-line pointer to a broken or flagged request in the stats overview.
type problemRef struct {
	ID         string  `json:"id"`
	Method     string  `json:"method"`
	Path       string  `json:"path"`
	StatusCode int     `json:"status_code"`
	DurationMs float64 `json:"duration_ms"`
	Issue      string  `json:"issue"`
}

type statsOutput struct {
	Total         int          `json:"total"`
	OK            int          `json:"ok_2xx_3xx"`
	ClientErrors  int          `json:"client_errors_4xx"`
	ServerErrors  int          `json:"server_errors_5xx"`
	FailedJobs    int          `json:"failed_jobs"`
	WithException int          `json:"with_exception"`
	WithNPlusOne  int          `json:"with_n_plus_one"`
	Slow          int          `json:"slow"`
	Problems      []problemRef `json:"problems"`
	Hint          string       `json:"hint"`
	// Cursor is the recording position at the call, for wait_for_request's since (agent-loop
	// REQ-102).
	Cursor string `json:"cursor"`
	// Services lists every service recorded, scoped or not, so an agent can choose its scope
	// (REQ-114).
	Services []serviceRef `json:"services" jsonschema:"every service recorded, scoped or not, with the requests that ran in it, most recently active first"`
	Scope    *scopeOutput `json:"scope,omitempty"`
}

// serviceRef is one service recorded and the number of requests that ran in it, the entry
// service or any span.
type serviceRef struct {
	Name     string `json:"name"`
	Requests int    `json:"requests"`
}

// slowRequestMs mirrors detect.DefaultSlowRequestMs for the stats summary.
const slowRequestMs = 1000

func (h *handlers) getStats(_ context.Context, req *sdk.CallToolRequest, in serviceInput) (*sdk.CallToolResult, statsOutput, error) {
	scope, err := h.scope(req, in)
	if err != nil {
		return nil, statsOutput{}, err
	}
	// The head's count is the authoritative total, and its cursor is read before the breakdown,
	// so no request is both missing from it and behind the cursor.
	head, err := h.st.Head()
	if err != nil {
		return nil, statsOutput{}, err
	}
	// Sample the whole ring buffer for the breakdown, or the scope's part of it.
	reqs, err := h.st.ListRequests(store.ListOptions{Limit: config.MaxRequests(), InvolvesServices: scope.services()})
	if err != nil {
		return nil, statsOutput{}, err
	}
	svcs, err := h.st.ServicesNewestFirst()
	if err != nil {
		return nil, statsOutput{}, err
	}
	out := statsOutput{Total: head.Count, Cursor: head.Cursor, Services: make([]serviceRef, len(svcs)), Scope: scope}
	if scope != nil {
		// Unscoped, the total stays every request in the buffer (REQ-111 criterion 3).
		out.Total = len(reqs)
	}
	for i, s := range svcs {
		out.Services[i] = serviceRef{Name: s.Name, Requests: s.Requests}
	}
	for i := range reqs {
		r := &reqs[i]
		switch {
		case r.Kind == model.KindJob:
			if r.Error {
				out.FailedJobs++
			} else {
				out.OK++
			}
		case r.StatusCode >= 500:
			out.ServerErrors++
		case r.StatusCode >= 400:
			out.ClientErrors++
		case r.StatusCode >= 200:
			out.OK++
		}
		hasExc := r.Counts.Exceptions > 0
		hasNPlusOne := false
		for _, d := range r.Detections {
			if d.Type == model.DetectNPlusOne {
				hasNPlusOne = true
			}
		}
		isSlow := r.DurationMs >= slowRequestMs
		if hasExc {
			out.WithException++
		}
		if hasNPlusOne {
			out.WithNPlusOne++
		}
		if isSlow {
			out.Slow++
		}
		if issue := issueLabel(r, hasExc, hasNPlusOne, isSlow); issue != "" && len(out.Problems) < 25 {
			out.Problems = append(out.Problems, problemRef{
				ID: short(r.ID), Method: r.Method, Path: r.Path,
				StatusCode: r.StatusCode, DurationMs: r.DurationMs, Issue: issue,
			})
		}
	}
	out.Hint = statsHint(out)
	return nil, out, nil
}

// issueLabel names what's wrong with a request for the stats list, or "" if it looks clean.
func issueLabel(r *model.Request, hasExc, hasNPlusOne, isSlow bool) string {
	switch {
	case r.Kind == model.KindJob && r.Error:
		return "job failed"
	case r.StatusCode >= 500 && hasExc:
		return fmt.Sprintf("%d + exception", r.StatusCode)
	case r.StatusCode >= 500:
		return fmt.Sprintf("%d server error", r.StatusCode)
	case hasExc:
		return "exception"
	case hasNPlusOne:
		return fmt.Sprintf("N+1 (%d queries)", r.Counts.Queries)
	case isSlow:
		return fmt.Sprintf("slow %.0fms", r.DurationMs)
	default:
		return ""
	}
}

func statsHint(o statsOutput) string {
	var hint string
	switch {
	case o.Total == 0 && o.Scope != nil && len(o.Services) > 0:
		hint = "Nothing recorded for " + svcscope.Describe(o.Scope.Services) + "; services lists what is recorded. " +
			"Pass service \"*\" to see every service."
	case o.Total == 0:
		hint = "Nothing recorded yet. Run the app under `rewynd run <cmd>`, trigger an endpoint, then call wait_for_request."
	case o.ServerErrors > 0:
		hint = "There are server errors. Call get_last_error, or diagnose the 5xx ids listed in problems."
	case o.FailedJobs > 0:
		hint = "A background job/consumer failed. Diagnose the 'job failed' ids listed in problems."
	case len(o.Problems) > 0:
		hint = "No 5xx, but some requests are flagged (N+1 / slow / exception). Call diagnose on the problem ids."
	default:
		hint = "Everything recorded looks clean. If you expect a failure, clear and re-trigger the endpoint."
	}
	if o.Scope == nil && len(o.Services) > 1 {
		hint += " Several services are recorded; pass service to focus on yours." // REQ-114 criterion 4
	}
	return hint
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
