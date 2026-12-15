package waitfor_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
	"github.com/SrinjoyDev/rewynd/core/internal/waitfor"
)

// Settling (REQ-105, D-103), AC-6. These run on the real clock, because what they prove is how
// long a wait takes: once nothing new has been stored for the match for 500 ms, or 2 s after the
// match, or at the timeout, whichever comes first.

type waited struct {
	req      *model.Request
	err      error
	returned time.Time
}

// startWait runs a wait for any 5xx recorded after a clear in the background.
func startWait(t *testing.T, st *store.Store, timeout time.Duration) <-chan waited {
	t.Helper()
	clearBuffer(t, st)
	done := make(chan waited, 1)
	go func() {
		r, _, err := waitfor.Wait(context.Background(), st, waitfor.Options{Filter: fiveXX, Timeout: timeout})
		done <- waited{r, err, time.Now()}
	}()
	return done
}

// recordAt records b and returns when the store had committed it.
func recordAt(t *testing.T, st *store.Store, b store.Batch) time.Time {
	t.Helper()
	record(t, st, b)
	return time.Now()
}

func logFor(n int, i int) store.Batch {
	return store.Batch{Logs: []model.Log{{ID: fmt.Sprintf("log-%d-%d", n, i), RequestID: id(n), TraceID: id(n), Message: fmt.Sprintf("line %d", i)}}}
}

func rootOf(n int) store.Batch {
	return store.Batch{Requests: []model.Request{httpReq(n, "api", "POST", "/api/orders", 500, 1_000)}}
}

// TestALateLogIsIncluded: a log stored 400 ms after the root is in the returned request.
func TestALateLogIsIncluded(t *testing.T) {
	st, _ := newStore(t)
	done := startWait(t, st, 10*time.Second)
	recordAt(t, st, rootOf(1))
	time.Sleep(400 * time.Millisecond)
	logged := recordAt(t, st, logFor(1, 1))
	w := <-done
	wantRequest(t, w.req, w.err, id(1))
	if len(w.req.Logs) != 1 {
		t.Fatalf("returned %d logs, want the one stored 400ms after the root", len(w.req.Logs))
	}
	if quiet := w.returned.Sub(logged); quiet < 400*time.Millisecond {
		t.Errorf("returned %v after the log; want about 500ms of quiet after it", quiet)
	}
}

// TestAQuietMatchReturnsWithin600ms: a match nothing more is stored for returns within 600 ms of
// being recorded, after its 500 ms of quiet.
func TestAQuietMatchReturnsWithin600ms(t *testing.T) {
	st, _ := newStore(t)
	done := startWait(t, st, 10*time.Second)
	time.Sleep(200 * time.Millisecond) // the wait is polling
	committed := recordAt(t, st, rootOf(1))
	w := <-done
	wantRequest(t, w.req, w.err, id(1))
	if took := w.returned.Sub(committed); took > 600*time.Millisecond || took < 400*time.Millisecond {
		t.Errorf("returned %v after the match was recorded; want its 500ms of quiet, within 600ms", took)
	}
}

// TestSettlingStops2sAfterTheMatch: a match that keeps gaining logs is returned 2 s after it
// was recorded, with the logs stored by then.
func TestSettlingStops2sAfterTheMatch(t *testing.T) {
	st, _ := newStore(t)
	done := startWait(t, st, 10*time.Second)
	committed := recordAt(t, st, rootOf(1))
	stop := make(chan struct{})
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(150 * time.Millisecond):
				if err := st.WriteBatch(logFor(1, i)); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()
	w := <-done
	close(stop)
	wantRequest(t, w.req, w.err, id(1))
	if took := w.returned.Sub(committed); took < 1900*time.Millisecond || took > 2400*time.Millisecond {
		t.Errorf("returned %v after the match; want 2s", took)
	}
	if len(w.req.Logs) < 5 {
		t.Errorf("returned %d logs; want those stored in the 2s", len(w.req.Logs))
	}
}

// TestSettlingNeverPassesTheTimeout: a match recorded 300 ms before a 1 s wait ends is returned
// at the timeout, not after its 500 ms of quiet.
func TestSettlingNeverPassesTheTimeout(t *testing.T) {
	st, _ := newStore(t)
	started := time.Now()
	done := startWait(t, st, time.Second)
	time.Sleep(700 * time.Millisecond)
	recordAt(t, st, rootOf(1))
	w := <-done
	wantRequest(t, w.req, w.err, id(1))
	if took := w.returned.Sub(started); took > 1150*time.Millisecond {
		t.Errorf("a 1s wait returned after %v", took)
	}
}
