// Package ratelog writes a recurring line to the core's stderr at most once a minute per key,
// with a count, so a burst of refused requests or failures is neither flooded nor lost. The
// OTLP/HTTP receiver and the dashboard report their refusals through it (Technical Design §11).
package ratelog

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// Every is the most often one key is reported.
const Every = time.Minute

// Log reports occurrences per key. The first occurrence of a key is reported at once; later
// ones within Every are counted and reported together when the window ends. What a line says is
// the caller's line function, given the key and the count since that key's last line; it must
// never carry anything from a request: a header, body or URL can hold recorded content or a
// secret (threat T15).
type Log struct {
	w    io.Writer
	line func(key string, n int) string
	mu   sync.Mutex
	keys map[string]*count
}

type count struct {
	n         int       // occurrences since the key's last line
	last      time.Time // when the key's last line was written
	scheduled bool      // a line is due when the window ends
}

// New writes each line, followed by a newline, to w.
func New(w io.Writer, line func(key string, n int) string) *Log {
	return &Log{w: w, line: line, keys: map[string]*count{}}
}

// Add counts one occurrence of key.
func (l *Log) Add(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.keys[key]
	if c == nil {
		c = &count{}
		l.keys[key] = c
	}
	c.n++
	if c.scheduled {
		return
	}
	if wait := Every - time.Since(c.last); wait > 0 {
		c.scheduled = true
		time.AfterFunc(wait, func() { l.flush(key) })
		return
	}
	l.write(key, c)
}

func (l *Log) flush(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.keys[key]
	c.scheduled = false
	l.write(key, c)
}

func (l *Log) write(key string, c *count) {
	fmt.Fprintln(l.w, l.line(key, c.n))
	c.n = 0
	c.last = time.Now()
}

// Requests is "request" for one and "requests" for any other count.
func Requests(n int) string {
	if n == 1 {
		return "request"
	}
	return "requests"
}
