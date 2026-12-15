// Package waitfor is the one implementation of "wait for the request I just triggered" that
// `rewynd watch` and the MCP tool wait_for_request share, so the two cannot drift (agent-loop
// REQ-101 to REQ-105, D-101, D-103). A wait returns the newest request matching its filters
// among the candidates, the requests the core first recorded after a baseline, once their trace
// has settled; when none comes in time, its error says what it missed.
package waitfor

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
	"github.com/SrinjoyDev/rewynd/core/internal/svcscope"
)

const (
	// defaultLookback is the baseline when nothing else sets one: a request triggered shortly
	// before the wait is still a candidate (D-101 rule 3).
	defaultLookback = 30 * time.Second
	// clearWindow is how recent a clear must be to be the baseline (D-101 rule 2).
	clearWindow = 10 * time.Minute
	// MaxLookback bounds an explicit lookback (REQ-103 criterion 3, NFR-108).
	MaxLookback = 10 * time.Minute

	// A found request settles once nothing new has been stored for it for settleQuiet, and at
	// most settleMax after it was recorded or found (D-103).
	settleQuiet = 500 * time.Millisecond
	settleMax   = 2 * time.Second

	// pollEvery is how often a wait reads the store.
	pollEvery = 150 * time.Millisecond
)

// ErrLookback refuses a lookback outside 0 to MaxLookback (REQ-103 criterion 3).
var ErrLookback = errors.New("lookback must be between 0s and 10m")

// CheckLookback refuses a lookback outside 0 to MaxLookback, so a caller can refuse it before it
// opens anything.
func CheckLookback(d time.Duration) error {
	if d < 0 || d > MaxLookback {
		return ErrLookback
	}
	return nil
}

// ErrSinceAndLookback refuses a cursor and a lookback in one wait, since each sets its baseline
// (REQ-102 criterion 6). A caller refuses the two together before it opens anything, telling an
// explicit lookback of 0 from none.
var ErrSinceAndLookback = errors.New("use either --since or --lookback, not both")

// Since is the position of cursor c, for a wait on the recording whose head is h (REQ-102
// criterion 5, NFR-108). A cursor that does not parse, or names a position this recording has not
// reached and so never issued, is refused with "invalid cursor: <c>"; a cursor of another
// recording database with store.ErrForeignCursor.
func Since(h store.Head, c string) (int64, error) {
	seq, err := store.ParseCursor(c, h.DBID)
	if err == nil && seq > h.IngestSeq {
		err = store.ErrInvalidCursor
	}
	if errors.Is(err, store.ErrInvalidCursor) {
		return 0, fmt.Errorf("%w: %s", store.ErrInvalidCursor, shown(c))
	}
	return seq, err
}

// shown is a caller's value as an error repeats it: control characters escaped, so the error
// stays on one line, and cut at 100 characters.
func shown(s string) string {
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100]) + "..."
	}
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}

// Clock is a wait's time source. Tests inject one; nil is the system clock.
type Clock interface {
	Now() time.Time
	// After delivers once d has passed.
	After(d time.Duration) <-chan time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time                         { return time.Now() }
func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Options are one wait's filters, baseline and timeout.
type Options struct {
	// Filter selects the matching requests. Limit, Before, ChangedSince, RecordedAfterSeq and
	// RecordedAfter are the wait's own, and any value set there is ignored.
	Filter store.ListOptions
	// SinceSeq, when set, is the baseline: only requests first recorded after this ingest_seq
	// are candidates (a cursor, D-101 rule 1).
	SinceSeq *int64
	// Lookback, when set and SinceSeq is not, puts the baseline that long before the wait
	// started, instead of the last clear or 30 s (REQ-103). It must be 0 to MaxLookback.
	Lookback *time.Duration
	// Timeout bounds the whole wait, settling included. At 0 or less the wait reads once.
	Timeout time.Duration
	Clock   Clock
}

// Result is where the returned request stands in the recording order.
type Result struct {
	// CursorSeq is the ingest_seq that first recorded the returned request, so a wait from it
	// returns the next matching request (REQ-102 criterion 2). It is 0 for a request an older
	// core recorded.
	CursorSeq int64
}

// Wait blocks until a request matching o.Filter is first recorded after the baseline, then
// returns the newest such request by start time, in full, once its trace has settled. It
// returns a "timed out after" error naming what it missed when none comes within o.Timeout,
// ErrLookback for a lookback out of range, and ctx's error when ctx ends first.
//
// The baseline is, in order (D-101): o.SinceSeq; o.Lookback before the wait started; the last
// clear, when it was at most 10 minutes before the wait started; 30 s before the wait started.
// "Recorded" is the core's own order and clock, so late spans or a replaced root never make a
// request recorded before the baseline a candidate (REQ-101 criterion 6).
func Wait(ctx context.Context, st *store.Store, o Options) (*model.Request, Result, error) {
	if o.Lookback != nil {
		if err := CheckLookback(*o.Lookback); err != nil {
			return nil, Result{}, err
		}
	}
	clock := o.Clock
	if clock == nil {
		clock = systemClock{}
	}
	w := &waiter{st: st, clock: clock, filter: o.Filter, timeout: o.Timeout, start: clock.Now()}
	w.deadline = w.start.Add(o.Timeout)
	if err := w.setBaseline(o); err != nil {
		return nil, Result{}, err
	}
	return w.run(ctx)
}

type waiter struct {
	st              *store.Store
	clock           Clock
	filter          store.ListOptions
	timeout         time.Duration
	start, deadline time.Time
	baseSeq         *int64 // a cursor baseline: candidates have recorded_seq > *baseSeq
	baseAt          int64  // otherwise: candidates have recorded_at > baseAt (unix ns)
}

func (w *waiter) setBaseline(o Options) error {
	switch {
	case o.SinceSeq != nil:
		w.baseSeq = o.SinceSeq
		return nil
	case o.Lookback != nil:
		w.baseAt = w.start.Add(-*o.Lookback).UnixNano()
		return nil
	}
	w.baseAt = w.start.Add(-defaultLookback).UnixNano()
	at, err := w.st.LastClearAt()
	if err != nil {
		return err
	}
	if at != nil && w.start.Sub(time.Unix(0, *at)) <= clearWindow {
		w.baseAt = *at
	}
	return nil
}

// candidates narrows f to the requests first recorded after the baseline. The store filters
// inside the query, before its limit, so a candidate is never hidden behind newer requests that
// are not (REQ-101 criterion 8).
func (w *waiter) candidates(f store.ListOptions) store.ListOptions {
	f.RecordedAfterSeq, f.RecordedAfter = 0, 0
	switch {
	case w.baseSeq == nil:
		f.RecordedAfter = max(w.baseAt, 1)
	case *w.baseSeq > 0:
		f.RecordedAfterSeq = *w.baseSeq
	default:
		// Position 0 is before everything this core recorded, but RecordedAfterSeq 0 means no
		// filter: every recorded row has a recorded_at, and a row an older core wrote has none.
		f.RecordedAfter = 1
	}
	return f
}

// isCandidate reports whether a listed request was first recorded after the baseline.
func (w *waiter) isCandidate(it store.Item) bool {
	if w.baseSeq != nil {
		return it.RecordedSeq > *w.baseSeq
	}
	return it.RecordedAt > w.baseAt
}

// newest is the newest request matching f, by start time, or nil.
func (w *waiter) newest(f store.ListOptions) (*store.Item, error) {
	f.Limit, f.Before = 1, nil
	items, _, err := w.st.ListPage(store.PageOptions{ListOptions: f})
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return &items[0], nil
}

// testHookFound, when set by a test, is called as a wait finds its candidate.
var testHookFound func()

// run polls until a candidate is found and settled, or the wait times out. The first read takes
// every candidate; each later one only the requests changed since the head read before the
// previous one, through the updated_seq index, so an idle wait stays cheap at any buffer size.
// A request no batch has touched since a read that did not find it still does not match.
func (w *waiter) run(ctx context.Context) (*model.Request, Result, error) {
	var changedSince int64
	for {
		head, err := w.st.Head()
		if err != nil {
			return nil, Result{}, err
		}
		f := w.candidates(w.filter)
		f.ChangedSince = changedSince
		it, err := w.newest(f)
		if err != nil {
			return nil, Result{}, err
		}
		changedSince = head.IngestSeq
		if it != nil {
			if testHookFound != nil {
				testHookFound()
			}
			req, err := w.settle(ctx, *it)
			if err != nil {
				return nil, Result{}, err
			}
			if req != nil {
				return req, Result{CursorSeq: it.RecordedSeq}, nil
			}
			changedSince = 0 // it was cleared or pruned while settling: read every candidate again
		}
		now := w.clock.Now()
		if !now.Before(w.deadline) {
			return nil, Result{}, w.timedOut()
		}
		select {
		case <-ctx.Done():
			return nil, Result{}, ctx.Err()
		case <-w.clock.After(min(pollEvery, w.deadline.Sub(now))):
		}
	}
}

// settle waits until nothing new has been stored for the found request for settleQuiet, or
// settleMax after it was recorded or found, or the deadline, whichever comes first, then reads
// it in full (D-103, REQ-105). A request no batch has touched since the one that first recorded
// it has been quiet since then, so one recorded long before the wait returns at once. It
// returns nil, nil when the request is gone (cleared or pruned) before it settled.
func (w *waiter) settle(ctx context.Context, it store.Item) (*model.Request, error) {
	found := w.clock.Now()
	quietFrom, matchAt := found, found
	if it.RecordedAt > 0 {
		recorded := time.Unix(0, it.RecordedAt)
		if recorded.Before(found) {
			matchAt = recorded
			if it.UpdatedSeq == it.RecordedSeq {
				quietFrom = recorded
			}
		}
	}
	seq := it.UpdatedSeq
	for {
		cur, err := w.st.UpdatedSeq(it.Request.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		now := w.clock.Now()
		if cur != seq {
			seq, quietFrom = cur, now
		}
		end := minTime(quietFrom.Add(settleQuiet), matchAt.Add(settleMax), w.deadline)
		if !now.Before(end) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-w.clock.After(min(pollEvery, end.Sub(now))):
		}
	}
	return w.st.GetRequest(it.Request.ID)
}

func minTime(t time.Time, more ...time.Time) time.Time {
	for _, u := range more {
		if u.Before(t) {
			t = u
		}
	}
	return t
}

// timedOut is the timeout error of REQ-104: today's text, then what the agent should know, in
// this order: the newest match recorded before the baseline; that nothing is recorded at all; or
// that nothing from the scoped services is recorded. It names no recorded content beyond a
// request's method, path, status and short id, and the services seen.
func (w *waiter) timedOut() error {
	return errors.New("timed out after " + w.timeout.String() + " with no matching request" + w.missed())
}

// missed says why nothing matched, or "" when the store cannot tell or nothing applies.
func (w *waiter) missed() string {
	if it, err := w.newest(w.filter); err == nil && it != nil && !w.isCandidate(*it) {
		at := it.RecordedAt
		if at == 0 {
			at = it.Request.StartedAt // an older core recorded no time; the start is the nearest
		}
		r := it.Request
		return fmt.Sprintf("; the newest match was recorded %s before you started waiting: %s %s %s %s. "+
			"If that is the one you meant, read it with get_request %s (CLI: rewynd show %s), or trigger the endpoint again.",
			age(w.start.Sub(time.Unix(0, at))), it.ShortID, oneLine(r.Method), oneLine(r.Path), status(r), it.ShortID, it.ShortID)
	}
	if n, err := w.st.Count(); err == nil && n == 0 {
		return "; nothing is recorded at all. Is the app running under rewynd run / rewynd-run?"
	}
	scope := w.filter.InvolvesServices
	if len(scope) == 0 {
		return ""
	}
	seen, err := w.st.Services()
	if err != nil {
		return ""
	}
	names := make([]string, 0, len(seen))
	for _, s := range seen {
		for _, want := range scope {
			if s.Name == want {
				return ""
			}
		}
		names = append(names, oneLine(s.Name))
	}
	return "; nothing from " + svcscope.Describe(scope) + " is recorded. Services seen: " + servicesSeen(names) + "."
}

// maxServicesSeen bounds the services a timeout lists.
const maxServicesSeen = 20

func servicesSeen(names []string) string {
	switch {
	case len(names) == 0:
		return "none"
	case len(names) > maxServicesSeen:
		return strings.Join(names[:maxServicesSeen], ", ") + fmt.Sprintf(" and %d more", len(names)-maxServicesSeen)
	}
	return strings.Join(names, ", ")
}

// age is how long ago, to the second, or to the millisecond under a second.
func age(d time.Duration) string {
	switch {
	case d < 0:
		d = 0
	case d >= time.Second:
		return d.Round(time.Second).String()
	}
	return d.Round(time.Millisecond).String()
}

// status is a request's status as the CLI lists it: the HTTP code, or ok or fail for a job.
func status(r model.Request) string {
	if r.Kind == model.KindJob {
		if r.Error {
			return "fail"
		}
		return "ok"
	}
	return strconv.Itoa(r.StatusCode)
}

// oneLine keeps recorded text to one short line of an error: whitespace runs become one space,
// and text longer than 100 characters is cut.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 100 {
		return string(r[:100]) + "..."
	}
	return s
}
