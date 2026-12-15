package ui

import (
	"errors"
	"slices"
	"sync"
)

// statsCacheSize bounds the load figures the dashboard keeps in memory (TD-15).
const statsCacheSize = 8

// statsKey is one load computation: the scope it covers and the state of the buffer it was asked
// for. Because the key holds the data version, a cached answer is never older than the head its
// request read: any write, clear or prune changes the version, and the next request recomputes.
type statsKey struct {
	services string // the scope's entry services, sorted, de-duplicated and joined by "\x00"; "" for all
	last     int    // the last N flows; 0 for the whole buffer
	version  dataVersion
}

// dataVersion is the head's (ingest_seq, clear_epoch, count). Every batch raises ingest_seq and
// every clear raises clear_epoch; a prune changes neither, but lowers the count.
type dataVersion struct {
	seq, epoch int64
	count      int
}

// before reports whether v is an older state of the buffer than o.
func (v dataVersion) before(o dataVersion) bool {
	if v.epoch != o.epoch {
		return v.epoch < o.epoch
	}
	if v.seq != o.seq {
		return v.seq < o.seq
	}
	return v.count > o.count
}

// errStatsAbandoned is what the requests waiting on a computation get when it panicked; the
// panic itself goes on to the recoverer of the request that ran it.
var errStatsAbandoned = errors.New("the load computation did not finish")

// statsCache keeps the last statsCacheSize load computations. Concurrent requests for one key
// wait for a single computation, so several tabs never multiply its cost (TD-15). A failed
// computation is not kept, and a successful one drops the entries of older buffer states, which
// no new request can ask for again.
type statsCache struct {
	mu      sync.Mutex
	size    int
	entries map[statsKey]*statsEntry
	lru     []statsKey // least recently used first
}

type statsEntry struct {
	done chan struct{} // closed when res or err is set
	res  *statsResult
	err  error
}

func newStatsCache(size int) *statsCache {
	return &statsCache{size: size, entries: map[statsKey]*statsEntry{}}
}

// get returns the result for key, running compute when no entry holds it or is computing it.
func (c *statsCache) get(key statsKey, compute func() (*statsResult, error)) (*statsResult, error) {
	c.mu.Lock()
	if e, ok := c.entries[key]; ok {
		c.touch(key)
		c.mu.Unlock()
		<-e.done
		return e.res, e.err
	}
	e := &statsEntry{done: make(chan struct{})}
	c.entries[key] = e
	c.lru = append(c.lru, key)
	for len(c.lru) > c.size {
		delete(c.entries, c.lru[0])
		c.lru = c.lru[1:]
	}
	c.mu.Unlock()

	c.run(key, e, compute)
	return e.res, e.err
}

// run computes e and releases its waiters, even when compute panics.
func (c *statsCache) run(key statsKey, e *statsEntry, compute func() (*statsResult, error)) {
	finished := false
	defer func() {
		if !finished {
			e.res, e.err = nil, errStatsAbandoned
		}
		c.mu.Lock()
		if e.err != nil {
			c.remove(key, e)
		} else {
			c.dropOlderThan(key.version)
		}
		c.mu.Unlock()
		close(e.done)
	}()
	e.res, e.err = compute()
	finished = true
}

// touch marks key the most recently used. c.mu is held.
func (c *statsCache) touch(key statsKey) {
	if i := slices.Index(c.lru, key); i >= 0 {
		c.lru = append(slices.Delete(c.lru, i, i+1), key)
	}
}

// remove forgets key if e still holds it. c.mu is held.
func (c *statsCache) remove(key statsKey, e *statsEntry) {
	if c.entries[key] != e {
		return
	}
	delete(c.entries, key)
	c.lru = slices.DeleteFunc(c.lru, func(k statsKey) bool { return k == key })
}

// dropOlderThan forgets the finished entries of buffer states older than v. c.mu is held.
func (c *statsCache) dropOlderThan(v dataVersion) {
	c.lru = slices.DeleteFunc(c.lru, func(k statsKey) bool {
		if !k.version.before(v) {
			return false
		}
		select {
		case <-c.entries[k].done:
			delete(c.entries, k)
			return true
		default: // still computing: its own requests are waiting for it
			return false
		}
	})
}
