package perftest

import (
	"fmt"
	"testing"
	"time"
)

// Replay is a metric whose sample times are given, for the guard's own tests: its warm-up samples
// take perAttempt[0], and every sample of attempt k takes perAttempt[k-1] (the last value once
// they run out).
func Replay(key string, budget time.Duration, samples int, perAttempt ...time.Duration) Metric {
	calls := 0
	return Metric{Key: key, Budget: budget, Samples: samples, Run: func() (time.Duration, error) {
		attempt := max(0, calls-Warmup) / samples
		calls++
		return perAttempt[min(attempt, len(perAttempt)-1)], nil
	}}
}

// Capture runs fn with a testing.TB that records its errors instead of failing t, and stops fn at
// its first Fatal. It returns the errors, the fatal one last.
func Capture(t testing.TB, fn func(tb testing.TB)) (errs []string, fatal bool) {
	t.Helper()
	c := &capture{TB: t}
	func() {
		defer func() {
			if r := recover(); r != nil && r != errFatal {
				panic(r)
			}
		}()
		fn(c)
	}()
	return c.errs, c.fatal
}

var errFatal = new(int)

type capture struct {
	testing.TB
	errs  []string
	fatal bool
}

func (c *capture) Errorf(format string, args ...any) {
	c.errs = append(c.errs, fmt.Sprintf(format, args...))
}
func (c *capture) Error(args ...any) { c.errs = append(c.errs, fmt.Sprint(args...)) }
func (c *capture) Fatalf(format string, args ...any) {
	c.Errorf(format, args...)
	c.fatal = true
	panic(errFatal)
}
func (c *capture) Fatal(args ...any) {
	c.Error(args...)
	c.fatal = true
	panic(errFatal)
}
