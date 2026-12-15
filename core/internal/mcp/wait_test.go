package mcp

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/contracttest"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// wait_for_request on the shared wait (REWYND-034): has_error and slow (agent-loop REQ-107),
// lookback_seconds (REQ-103), the 300 s cap on timeout_seconds (NFR-108) and the descriptions of
// the new inputs (REQ-170 criterion 4).

// waitBuffer records reqs, one batch each in order, into a buffer of the test's own, after a
// clear, as the documented loop does, and serves it with `rewynd mcp`.
func waitBuffer(t *testing.T, reqs ...model.Request) (*store.Store, func(map[string]any) (map[string]any, string)) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Clear(); err != nil {
		t.Fatal(err)
	}
	for _, r := range reqs {
		if err := st.WriteBatch(store.Batch{Requests: []model.Request{r}}); err != nil {
			t.Fatal(err)
		}
	}
	cs := connect(t, db)
	return st, func(args map[string]any) (map[string]any, string) {
		t.Helper()
		res := call(t, cs, "wait_for_request", args)
		if res.IsError {
			return nil, text(res)
		}
		v, err := contracttest.Decode([]byte(text(res)))
		if err != nil {
			t.Fatal(err)
		}
		return contracttest.At(v, "request"), ""
	}
}

func waitReq(id, kind, method, path string, status int, errored bool, ms float64, startedAt int64) model.Request {
	return model.Request{ID: id, TraceID: id, Service: "api", Kind: kind, Method: method, Path: path, StatusCode: status,
		Error: errored, StartedAt: startedAt, EndedAt: startedAt + int64(ms*1e6), DurationMs: ms}
}

// TestWaitForRequestFilters is AC-7: has_error returns a failed job, which has no status code;
// slow returns a 600 ms request and not a 400 ms one; without either the wait returns the newest
// match, as before.
func TestWaitForRequestFilters(t *testing.T) {
	const (
		job     = "00b00000000000000000000000000001"
		slow600 = "51040000000000000000000000000600"
		fast400 = "fa570000000000000000000000000400"
		ok200   = "0c200000000000000000000000000001"
	)
	_, wait := waitBuffer(t,
		waitReq(job, model.KindJob, "process", "emails", 0, true, 30, 1_000),
		waitReq(slow600, model.KindHTTP, "GET", "/api/slow", 200, false, 600, 2_000),
		waitReq(fast400, model.KindHTTP, "GET", "/api/fast", 200, false, 400, 3_000),
		waitReq(ok200, model.KindHTTP, "GET", "/api/ok", 200, false, 5, 4_000),
	)
	for _, c := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"has_error", map[string]any{"has_error": true}, job},
		{"slow", map[string]any{"slow": true}, slow600},
		{"neither", map[string]any{}, ok200},
		{"both false", map[string]any{"has_error": false, "slow": false}, ok200},
		{"slow 2xx", map[string]any{"slow": true, "status": "2xx", "path": "/api/"}, slow600},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.args["timeout_seconds"] = 2
			got, errText := wait(c.args)
			if errText != "" || got["id"] != c.want {
				t.Errorf("wait_for_request %v = %v, %q; want %s", c.args, got["id"], errText, c.want)
			}
		})
	}
	t.Run("slow with nothing slow enough", func(t *testing.T) {
		_, errText := wait(map[string]any{"slow": true, "path": "/api/fast", "timeout_seconds": 1})
		if !strings.HasPrefix(errText, "timed out after 1s with no matching request") {
			t.Errorf("a 400 ms request matched slow: %q", errText)
		}
	})
}

// TestWaitForRequestLookback is AC-4 for lookback_seconds: 0 waits only for requests recorded
// after the call, even straight after a clear; a value outside 0 to 600 is refused before
// waiting.
func TestWaitForRequestLookback(t *testing.T) {
	const before, after = "bef0e000000000000000000000000001", "af7e0000000000000000000000000002"
	st, wait := waitBuffer(t, waitReq(before, model.KindHTTP, "POST", "/api/orders", 500, true, 5, 1_000))
	if _, errText := wait(map[string]any{"status": "5xx", "lookback_seconds": 0, "timeout_seconds": 1}); !strings.HasPrefix(errText,
		"timed out after 1s with no matching request; the newest match was recorded ") || !strings.Contains(errText, "bef0e000 POST /api/orders 500") {
		t.Errorf("lookback_seconds 0 returned a request recorded before the call, or the wrong error: %q", errText)
	}
	if got, errText := wait(map[string]any{"status": "5xx", "lookback_seconds": 600, "timeout_seconds": 1}); got["id"] != before {
		t.Errorf("lookback_seconds 600 = %v, %q; want %s", got["id"], errText, before)
	}
	go func() {
		time.Sleep(time.Second)
		if err := st.WriteBatch(store.Batch{Requests: []model.Request{waitReq(after, model.KindHTTP, "POST", "/api/orders", 500, true, 5, 500)}}); err != nil {
			t.Error(err)
		}
	}()
	if got, errText := wait(map[string]any{"status": "5xx", "lookback_seconds": 0, "timeout_seconds": 10}); got["id"] != after {
		t.Errorf("lookback_seconds 0 = %v, %q; want the request recorded after the call, %s", got["id"], errText, after)
	}
	for _, n := range []any{-1, 601, 1 << 40, -1 << 62} {
		start := time.Now()
		if _, errText := wait(map[string]any{"lookback_seconds": n, "timeout_seconds": 30}); errText != "lookback must be between 0s and 10m" {
			t.Errorf("lookback_seconds %v: %q", n, errText)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("lookback_seconds %v waited %v before refusing", n, took)
		}
	}
}

// TestWaitTimeout is AC-8 (NFR-108): timeout_seconds above 300 is treated as 300, and 0 or less
// keeps the default of 10.
func TestWaitTimeout(t *testing.T) {
	for in, want := range map[int]time.Duration{
		-5: 10 * time.Second, 0: 10 * time.Second, 1: time.Second, 10: 10 * time.Second,
		300: 300 * time.Second, 301: 300 * time.Second, 1 << 40: 300 * time.Second,
	} {
		if got := waitTimeout(in); got != want {
			t.Errorf("waitTimeout(%d) = %v, want %v", in, got, want)
		}
	}
}

// TestWaitForRequestDescribesItsInputs is AC-8 (REQ-170 criterion 4): every input of
// wait_for_request has a jsonschema description, the new ones state their bounds and are plain
// optional types, and the tool description names every input and the 300 s cap.
func TestWaitForRequestDescribesItsInputs(t *testing.T) {
	_, db := contracttest.Seed(t)
	cs := connect(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if tool.Name != "wait_for_request" {
			continue
		}
		props := tool.InputSchema.(map[string]any)["properties"].(map[string]any)
		for name, bounds := range map[string]string{
			"status": "", "path": "", "timeout_seconds": "", "has_error": "", "slow": "500 ms", "lookback_seconds": "0 to 600",
		} {
			p, ok := props[name].(map[string]any)
			if !ok {
				t.Errorf("input %s is missing", name)
				continue
			}
			if d, _ := p["description"].(string); d == "" || !strings.Contains(d, bounds) {
				t.Errorf("input %s description %q; want one stating %q", name, d, bounds)
			}
			if !strings.Contains(tool.Description, name) {
				t.Errorf("the tool description does not name %s", name)
			}
		}
		// Plain types, as every other input has: some clients refuse a union such as ["null", "integer"].
		for name, typ := range map[string]string{"has_error": "boolean", "slow": "boolean", "lookback_seconds": "integer"} {
			if p, _ := props[name].(map[string]any); p["type"] != typ {
				t.Errorf("input %s has type %v, want %s", name, p["type"], typ)
			}
		}
		if !strings.Contains(tool.Description, "above 300 are treated as 300") {
			t.Errorf("the tool description does not state the 300 s cap: %q", tool.Description)
		}
		return
	}
	t.Fatal("no wait_for_request tool")
}
