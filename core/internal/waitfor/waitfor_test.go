package waitfor_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
	"github.com/SrinjoyDev/rewynd/core/internal/waitfor"
)

// The agent loop's wait (agent-loop REQ-101 to REQ-105, D-101, D-103). Every test but the
// settling ones runs the wait on an injected clock; the settling ones measure real time, since
// what they prove is how long a wait takes.

var fiveXX = store.ListOptions{StatusClass: "5xx"}

// wait runs a wait for filter on clock with timeout and returns what it returned.
func wait(t *testing.T, st *store.Store, clock waitfor.Clock, filter store.ListOptions, timeout time.Duration, opts ...func(*waitfor.Options)) (*model.Request, waitfor.Result, error) {
	t.Helper()
	o := waitfor.Options{Filter: filter, Timeout: timeout, Clock: clock}
	for _, f := range opts {
		f(&o)
	}
	return waitfor.Wait(context.Background(), st, o)
}

func lookback(d time.Duration) func(*waitfor.Options) {
	return func(o *waitfor.Options) { o.Lookback = &d }
}

func since(seq int64) func(*waitfor.Options) {
	return func(o *waitfor.Options) { o.SinceSeq = &seq }
}

// wantRequest fails unless the wait returned the request with id.
func wantRequest(t *testing.T, got *model.Request, err error, id string) {
	t.Helper()
	if err != nil {
		t.Fatalf("wait: %v; want request %s", err, id)
	}
	if got == nil || got.ID != id {
		t.Fatalf("wait returned %v; want request %s", got, id)
	}
}

// wantJustMissed fails unless the wait timed out naming a match recorded under a second before
// it started: the real time between recording it and starting the wait, to the millisecond.
func wantJustMissed(t *testing.T, got *model.Request, err error, timeout, short, method, path, status string) {
	t.Helper()
	pattern := "^" + strings.Replace(regexp.QuoteMeta(missedMessage(timeout, "AGE", short, method, path, status)), "AGE", `(0s|[1-9][0-9]{0,2}ms)`, 1) + "$"
	if got != nil || err == nil || !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Fatalf("wait = %v, %v; want the error matching %s", got, err, pattern)
	}
}

// wantError fails unless the wait returned no request and exactly the error text want.
func wantError(t *testing.T, got *model.Request, err error, want string) {
	t.Helper()
	if got != nil {
		t.Fatalf("wait returned %s %s; want the error %q", got.Method, got.Path, want)
	}
	if err == nil || err.Error() != want {
		t.Fatalf("wait error\n got: %v\nwant: %s", err, want)
	}
}

// TestOldMatchIsNotReturned is AC-1, the regression: a 5xx recorded 2 minutes before the wait,
// with no clear, is not a candidate. The wait times out after its 1 s and names the request it
// skipped; before this change it returned that request at once.
func TestOldMatchIsNotReturned(t *testing.T) {
	st, _ := newStore(t)
	recordReqs(t, st, httpReq(1, "api", "POST", "/api/old", 500, 1_000))
	clock := newClock(2 * time.Minute)
	got, _, err := wait(t, st, clock, fiveXX, time.Second)
	wantError(t, got, err, missedMessage("1s", "2m0s", "00000001", "POST", "/api/old", "500"))
	if clock.elapsed() < time.Second {
		t.Errorf("the wait gave up after %v of its 1s", clock.elapsed())
	}
}

// TestDocumentedLoop is AC-2 on the injected clock: after a clear, a slow agent's request
// recorded 45 s before the wait is returned at once, and one recorded 3 s after the wait started
// is returned within 300 ms of being recorded.
func TestDocumentedLoop(t *testing.T) {
	t.Run("slow agent", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(9, "api", "GET", "/api/before-clear", 500, 1_000))
		clearBuffer(t, st)
		recordReqs(t, st, httpReq(1, "api", "POST", "/api/orders", 500, 2_000))
		clock := newClock(45 * time.Second)
		got, res, err := wait(t, st, clock, fiveXX, 10*time.Second)
		wantRequest(t, got, err, id(1))
		if clock.elapsed() != 0 {
			t.Errorf("the wait slept %v; want it to return at once", clock.elapsed())
		}
		if h, _ := st.Head(); res.CursorSeq != h.IngestSeq {
			t.Errorf("CursorSeq = %d, want %d, the batch that recorded it", res.CursorSeq, h.IngestSeq)
		}
	})
	t.Run("request lands after the wait started", func(t *testing.T) {
		st, _ := newStore(t)
		clearBuffer(t, st)
		clock := newClock(0)
		clock.at(3*time.Second, func() { recordReqs(t, st, httpReq(1, "api", "POST", "/api/orders", 500, 2_000)) })
		got, _, err := wait(t, st, clock, fiveXX, 10*time.Second)
		wantRequest(t, got, err, id(1))
		if after := clock.elapsed() - 3*time.Second; after > 300*time.Millisecond {
			t.Errorf("returned %v after the request was recorded; want at most 300ms", after)
		}
	})
}

// TestBaselineWithoutAClear is AC-3: with no clear in the last 10 minutes the baseline is 30 s
// before the wait; a clear 11 minutes old is not a baseline, one 9 minutes old is.
func TestBaselineWithoutAClear(t *testing.T) {
	t.Run("recorded 20s before", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/x", 500, 1_000))
		got, _, err := wait(t, st, newClock(20*time.Second), fiveXX, time.Second)
		wantRequest(t, got, err, id(1))
	})
	t.Run("recorded 40s before", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/x", 500, 1_000))
		got, _, err := wait(t, st, newClock(40*time.Second), fiveXX, time.Second)
		wantError(t, got, err, missedMessage("1s", "40s", "00000001", "GET", "/api/x", "500"))
	})
	for _, c := range []struct {
		name     string
		clearAge time.Duration
		want     bool
	}{
		{"clear 11 minutes old", 11 * time.Minute, false},
		{"clear 9 minutes old", 9 * time.Minute, true},
	} {
		t.Run(c.name+", match 5 minutes old", func(t *testing.T) {
			st, path := newStore(t)
			clearBuffer(t, st)
			recordReqs(t, st, httpReq(1, "api", "GET", "/api/x", 500, 1_000))
			// The match is recorded 5 minutes before the wait, the clear clearAge before it.
			backdateClear(t, path, c.clearAge-5*time.Minute)
			got, _, err := wait(t, st, newClock(5*time.Minute), fiveXX, time.Second)
			if c.want {
				wantRequest(t, got, err, id(1))
			} else {
				wantError(t, got, err, missedMessage("1s", "5m0s", "00000001", "GET", "/api/x", "500"))
			}
		})
	}
}

// TestLateDataDoesNotMakeAnOldRequestNew is AC-3: a request first recorded before the baseline
// stays excluded when, during the wait, a late batch adds spans and a log to it and an earlier-
// starting root from another service replaces its root, turning it into a 5xx.
func TestLateDataDoesNotMakeAnOldRequestNew(t *testing.T) {
	st, _ := newStore(t)
	recordReqs(t, st, httpReq(1, "billing", "POST", "/charge", 200, 1_000_000_000))
	clock := newClock(2 * time.Minute)
	clock.at(time.Second, func() {
		gateway := httpReq(1, "gateway", "POST", "/checkout", 502, 1_000_000_000-5_000_000)
		record(t, st, store.Batch{
			Requests: []model.Request{gateway},
			Spans:    []model.Span{{SpanID: "late0001", RequestID: id(1), TraceID: id(1), Type: model.SpanDBQuery}},
			Logs:     []model.Log{{ID: "late-log", RequestID: id(1), TraceID: id(1), Message: "late"}},
		})
	})
	got, _, err := wait(t, st, clock, fiveXX, 3*time.Second)
	wantError(t, got, err, missedMessage("3s", "2m0s", "00000001", "POST", "/checkout", "502"))
	if r, err := st.GetRequest(id(1)); err != nil || r.StatusCode != 502 || len(r.Logs) != 1 {
		t.Fatalf("the late batch did not update the request: %+v, %v", r, err)
	}
}

// TestNewestCandidateByStartTime is AC-3: among candidates, the newest by start time wins, not
// the one recorded last.
func TestNewestCandidateByStartTime(t *testing.T) {
	st, _ := newStore(t)
	clearBuffer(t, st)
	recordReqs(t, st, httpReq(2, "api", "GET", "/api/later-start", 500, 2_000))
	recordReqs(t, st, httpReq(1, "api", "GET", "/api/earlier-start", 500, 1_000))
	got, _, err := wait(t, st, newClock(time.Second), fiveXX, time.Second)
	wantRequest(t, got, err, id(2))
}

// TestCandidatesAreFilteredBeforeTheLimit is AC-3 (REQ-101 criterion 8): a candidate that
// started before 60 newer matches recorded before the baseline is still returned, so the store
// filters before its limit. Before this change the wait took the newest of 50 matches.
func TestCandidatesAreFilteredBeforeTheLimit(t *testing.T) {
	for _, baseline := range []string{"lookback", "cursor"} {
		t.Run(baseline, func(t *testing.T) {
			st, path := newStore(t)
			var old []model.Request
			var oldIDs []string
			for i := 0; i < 60; i++ {
				old = append(old, httpReq(100+i, "api", "GET", fmt.Sprintf("/api/old/%d", i), 500, int64(10_000+i)))
				oldIDs = append(oldIDs, id(100+i))
			}
			recordReqs(t, st, old...)
			h, err := st.Head()
			if err != nil {
				t.Fatal(err)
			}
			recordReqs(t, st, httpReq(1, "api", "GET", "/api/new", 500, 1))
			var opts []func(*waitfor.Options)
			if baseline == "cursor" {
				opts = append(opts, since(h.IngestSeq))
			} else {
				backdate(t, path, 2*time.Minute, oldIDs...)
			}
			got, _, err := wait(t, st, newClock(time.Second), fiveXX, time.Second, opts...)
			wantRequest(t, got, err, id(1))
		})
	}
}

// TestLookback is AC-4: an explicit lookback replaces the clear rule for one wait, and a value
// outside 0s to 10m is refused before anything is read.
func TestLookback(t *testing.T) {
	t.Run("0s straight after a clear", func(t *testing.T) {
		st, _ := newStore(t)
		clearBuffer(t, st)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/before", 500, 2_000)) // after the clear, before the wait
		clock := newClock(0)
		clock.at(time.Second, func() { recordReqs(t, st, httpReq(2, "api", "GET", "/api/after", 500, 1_000)) })
		got, _, err := wait(t, st, clock, fiveXX, 5*time.Second, lookback(0))
		wantRequest(t, got, err, id(2))
	})
	t.Run("0s with nothing after the wait started", func(t *testing.T) {
		st, _ := newStore(t)
		clearBuffer(t, st)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/before", 500, 2_000))
		got, _, err := wait(t, st, newClock(0), fiveXX, time.Second, lookback(0))
		wantJustMissed(t, got, err, "1s", "00000001", "GET", "/api/before", "500")
	})
	t.Run("2m returns a match recorded 90s earlier", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/x", 500, 1_000))
		got, _, err := wait(t, st, newClock(90*time.Second), fiveXX, time.Second, lookback(2*time.Minute))
		wantRequest(t, got, err, id(1))
		got, _, err = wait(t, st, newClock(90*time.Second), fiveXX, time.Second)
		wantError(t, got, err, missedMessage("1s", "1m30s", "00000001", "GET", "/api/x", "500"))
	})
	t.Run("out of range", func(t *testing.T) {
		for _, d := range []time.Duration{-time.Nanosecond, -time.Second, waitfor.MaxLookback + time.Nanosecond, time.Hour} {
			// A nil store: the refusal must come before anything is read.
			got, _, err := waitfor.Wait(context.Background(), nil, waitfor.Options{Lookback: &d, Timeout: time.Hour})
			if got != nil || !errors.Is(err, waitfor.ErrLookback) || err.Error() != "lookback must be between 0s and 10m" {
				t.Errorf("lookback %v: %v, %v; want the refusal", d, got, err)
			}
			if err := waitfor.CheckLookback(d); !errors.Is(err, waitfor.ErrLookback) {
				t.Errorf("CheckLookback(%v) = %v", d, err)
			}
		}
		for _, d := range []time.Duration{0, time.Second, waitfor.MaxLookback} {
			if err := waitfor.CheckLookback(d); err != nil {
				t.Errorf("CheckLookback(%v) = %v; want accepted", d, err)
			}
		}
	})
}

// TestTimeoutMessages is AC-5: each branch of REQ-104's message, with no recorded content beyond
// the skipped request's method, path, status and short id, and the services seen.
func TestTimeoutMessages(t *testing.T) {
	const prefix = "timed out after 1s with no matching request"
	t.Run("nothing matches", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/ok", 200, 1_000))
		got, _, err := wait(t, st, newClock(0), store.ListOptions{PathLike: "/no-such-path"}, time.Second)
		wantError(t, got, err, prefix)
	})
	t.Run("empty buffer", func(t *testing.T) {
		st, _ := newStore(t)
		got, _, err := wait(t, st, newClock(0), fiveXX, time.Second)
		wantError(t, got, err, prefix+"; nothing is recorded at all. Is the app running under rewynd run / rewynd-run?")
	})
	t.Run("empty buffer with a scope", func(t *testing.T) {
		st, _ := newStore(t)
		got, _, err := wait(t, st, newClock(0), store.ListOptions{InvolvesServices: []string{"billing"}}, time.Second)
		wantError(t, got, err, prefix+"; nothing is recorded at all. Is the app running under rewynd run / rewynd-run?")
	})
	t.Run("a scoped service has nothing", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "gateway", "GET", "/health", 200, 1_000), httpReq(2, "billing", "POST", "/charge", 500, 2_000))
		got, _, err := wait(t, st, newClock(0), store.ListOptions{InvolvesServices: []string{"ghost"}}, time.Second)
		wantError(t, got, err, prefix+`; nothing from service "ghost" is recorded. Services seen: billing, gateway.`)
		got, _, err = wait(t, st, newClock(0), store.ListOptions{InvolvesServices: []string{"ghost", "Billing"}}, time.Second)
		wantError(t, got, err, prefix+`; nothing from services "ghost", "Billing" is recorded. Services seen: billing, gateway.`)
	})
	t.Run("a scoped service with requests, none matching", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "billing", "GET", "/health", 200, 1_000))
		got, _, err := wait(t, st, newClock(0), store.ListOptions{StatusClass: "5xx", InvolvesServices: []string{"ghost", "billing"}}, time.Second)
		wantError(t, got, err, prefix)
	})
	t.Run("a match before the baseline comes first", func(t *testing.T) {
		st, _ := newStore(t)
		recordReqs(t, st, httpReq(1, "billing", "POST", "/charge", 500, 1_000))
		got, _, err := wait(t, st, newClock(time.Minute), store.ListOptions{StatusClass: "5xx", InvolvesServices: []string{"billing"}}, time.Second)
		wantError(t, got, err, missedMessage("1s", "1m0s", "00000001", "POST", "/charge", "500"))
	})
	t.Run("a failed job", func(t *testing.T) {
		st, _ := newStore(t)
		job := model.Request{ID: id(1), TraceID: id(1), Service: "worker", Kind: model.KindJob, Method: "process",
			Path: "emails", Error: true, StartedAt: 1_000, EndedAt: 2_000, DurationMs: 1}
		recordReqs(t, st, job)
		got, _, err := wait(t, st, newClock(time.Minute), store.ListOptions{HasError: true}, time.Second)
		wantError(t, got, err, missedMessage("1s", "1m0s", "00000001", "process", "emails", "fail"))
	})
	t.Run("short ids stay unique", func(t *testing.T) {
		st, _ := newStore(t)
		a := httpReq(1, "api", "GET", "/api/a", 500, 2_000)
		b := httpReq(2, "api", "GET", "/api/b", 500, 1_000)
		a.ID, b.ID = "abcdef0123"+strings.Repeat("0", 22), "abcdef0199"+strings.Repeat("0", 22)
		a.TraceID, b.TraceID = a.ID, b.ID
		recordReqs(t, st, a, b)
		got, _, err := wait(t, st, newClock(time.Minute), fiveXX, time.Second)
		wantError(t, got, err, missedMessage("1s", "1m0s", "abcdef012", "GET", "/api/a", "500"))
	})
	t.Run("a request an older core recorded", func(t *testing.T) {
		st, path := newStore(t)
		started := time.Now().Add(-3 * time.Minute).UnixNano()
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/x", 500, started))
		exec(t, path, "UPDATE requests SET recorded_seq = NULL, recorded_at = NULL, updated_seq = NULL")
		got, _, err := wait(t, st, newClock(0), fiveXX, time.Second)
		wantError(t, got, err, missedMessage("1s", "3m0s", "00000001", "GET", "/api/x", "500"))
	})
	t.Run("many services seen", func(t *testing.T) {
		st, _ := newStore(t)
		var reqs []model.Request
		for i := 0; i < 23; i++ {
			reqs = append(reqs, httpReq(i+1, fmt.Sprintf("svc%02d", i), "GET", "/", 200, int64(i)))
		}
		recordReqs(t, st, reqs...)
		got, _, err := wait(t, st, newClock(0), store.ListOptions{InvolvesServices: []string{"ghost"}}, time.Second)
		var names []string
		for i := 0; i < 20; i++ {
			names = append(names, fmt.Sprintf("svc%02d", i))
		}
		wantError(t, got, err, prefix+`; nothing from service "ghost" is recorded. Services seen: `+strings.Join(names, ", ")+" and 3 more.")
	})
	t.Run("no recorded content", func(t *testing.T) {
		st, _ := newStore(t)
		const secret = "SECRET-SENTINEL"
		r := httpReq(1, "api", "POST", "/api/pay", 500, 1_000)
		r.Route = "/api/" + secret
		r.Request = &model.HTTPPayload{Headers: map[string]string{"authorization": secret}, Body: `{"card":"` + secret + `"}`}
		r.Response = &model.HTTPPayload{Body: secret}
		record(t, st, store.Batch{
			Requests: []model.Request{r},
			Spans: []model.Span{{SpanID: "q0000001", RequestID: id(1), TraceID: id(1), Type: model.SpanDBQuery, Name: secret,
				Attributes: map[string]any{"db.statement": "SELECT '" + secret + "'", "service.name": "api"}}},
			Logs:       []model.Log{{ID: "log1", RequestID: id(1), TraceID: id(1), Message: secret}},
			Exceptions: []model.Exception{{ID: "exc1", RequestID: id(1), Type: secret, Message: secret, Stack: secret}},
		})
		got, _, err := wait(t, st, newClock(time.Minute), fiveXX, time.Second)
		wantError(t, got, err, missedMessage("1s", "1m0s", "00000001", "POST", "/api/pay", "500"))
	})
	t.Run("recorded text stays on one line", func(t *testing.T) {
		st, _ := newStore(t)
		long := "/api/" + strings.Repeat("é", 120)
		recordReqs(t, st, httpReq(1, "api", "GET", "/api/a\nb", 500, 2_000), httpReq(2, "api", "GET", long, 404, 1_000))
		got, _, err := wait(t, st, newClock(time.Minute), fiveXX, time.Second)
		wantError(t, got, err, missedMessage("1s", "1m0s", "00000001", "GET", "/api/a b", "500"))
		got, _, err = wait(t, st, newClock(time.Minute), store.ListOptions{StatusClass: "4xx"}, time.Second)
		wantError(t, got, err, missedMessage("1s", "1m0s", "00000002", "GET", string([]rune(long)[:100])+"...", "404"))
	})
}

// TestSinceCursor: a cursor baseline (D-101 rule 1, which the cursor card parses) wins over a
// lookback, a returned request's CursorSeq is its position, and a wait from it returns the next
// match only. Position 0 still excludes a request an older core recorded.
func TestSinceCursor(t *testing.T) {
	st, path := newStore(t)
	recordReqs(t, st, httpReq(1, "api", "GET", "/api/a", 500, 3_000))
	h, err := st.Head()
	if err != nil {
		t.Fatal(err)
	}
	recordReqs(t, st, httpReq(2, "api", "GET", "/api/b", 500, 1_000))
	recordReqs(t, st, httpReq(3, "api", "GET", "/api/c", 200, 2_000))
	got, res, err := wait(t, st, newClock(0), fiveXX, time.Second, since(h.IngestSeq), lookback(time.Hour/6))
	wantRequest(t, got, err, id(2))
	if res.CursorSeq != h.IngestSeq+1 {
		t.Errorf("CursorSeq = %d, want %d", res.CursorSeq, h.IngestSeq+1)
	}
	got, _, err = wait(t, st, newClock(0), fiveXX, time.Second, since(res.CursorSeq))
	wantJustMissed(t, got, err, "1s", "00000001", "GET", "/api/a", "500")

	got, _, err = wait(t, st, newClock(0), fiveXX, time.Second, since(0))
	wantRequest(t, got, err, id(1))
	exec(t, path, "UPDATE requests SET recorded_seq = NULL, recorded_at = NULL, updated_seq = NULL WHERE id IN (?, ?)", id(1), id(2))
	got, _, err = wait(t, st, newClock(0), fiveXX, time.Second, since(0))
	if got != nil || err == nil || !strings.HasPrefix(err.Error(), "timed out after 1s") {
		t.Fatalf("since 0 returned %v, %v; want a timeout: an older core's rows have no position", got, err)
	}
}

// TestMatchGoneWhileSettling: a match cleared before it settles is not returned; the wait goes
// on and returns the next candidate.
func TestMatchGoneWhileSettling(t *testing.T) {
	st, _ := newStore(t)
	clearBuffer(t, st)
	recordReqs(t, st, httpReq(1, "api", "GET", "/api/first", 500, 1_000))
	// A second batch touches it, so it has not been quiet since it was recorded and settles.
	record(t, st, store.Batch{Logs: []model.Log{{ID: "log1", RequestID: id(1), TraceID: id(1)}}})
	clock := newClock(0)
	clock.at(100*time.Millisecond, func() { clearBuffer(t, st) })
	clock.at(time.Second, func() { recordReqs(t, st, httpReq(2, "api", "GET", "/api/second", 500, 500)) })
	got, _, err := wait(t, st, clock, fiveXX, 5*time.Second)
	wantRequest(t, got, err, id(2))
}

// TestCanceled: a wait ends with its context's error.
func TestCanceled(t *testing.T) {
	st, _ := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, _, err := waitfor.Wait(ctx, st, waitfor.Options{Filter: fiveXX, Timeout: time.Hour, Clock: newClock(0)})
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("wait = %v, %v; want context.Canceled", got, err)
	}
}

// TestZeroTimeoutReadsOnce: at a timeout of 0 the wait reads once, as `watch --timeout 0s` did.
func TestZeroTimeoutReadsOnce(t *testing.T) {
	st, _ := newStore(t)
	clearBuffer(t, st)
	recordReqs(t, st, httpReq(1, "api", "GET", "/api/x", 500, 1_000))
	clock := newClock(0)
	got, _, err := wait(t, st, clock, fiveXX, 0)
	wantRequest(t, got, err, id(1))
	got, _, err = wait(t, st, clock, store.ListOptions{PathLike: "/none"}, 0)
	wantError(t, got, err, "timed out after 0s with no matching request")
	if clock.elapsed() != 0 {
		t.Errorf("a 0s wait slept %v", clock.elapsed())
	}
}
