package ui

import (
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/ratelog"
)

// The kinds of refusal the dashboard reports on the core's stderr, at most one line a minute
// each, with the fixed reason each line gives (Technical Design §11).
const (
	refusedHost     = "host"
	refusedOrigin   = "origin"
	refusedCSRF     = "csrf"
	refusedTooLarge = "too-large"
)

var refusalReasons = map[string]string{
	refusedHost:     "the Host header was not an address of this dashboard (DNS rebinding)",
	refusedOrigin:   "another site's page, or a preflight, reached the dashboard API",
	refusedCSRF:     "a state-changing request came without the dashboard's origin, token or JSON body",
	refusedTooLarge: "a state-changing request's body was over 4 KiB",
}

// newRefusalLog's lines name the kind, the count and the kind's reason, never anything from the
// request.
func newRefusalLog(w io.Writer) *ratelog.Log {
	return ratelog.New(w, func(kind string, n int) string {
		return fmt.Sprintf("rewynd: dashboard refused %d %s [%s]: %s", n, ratelog.Requests(n), kind, refusalReasons[kind])
	})
}

// newPanicLog's lines name the route pattern and the panic's type, keyed together.
func newPanicLog(w io.Writer) *ratelog.Log {
	return ratelog.New(w, func(routeAndType string, n int) string {
		noun := "panics"
		if n == 1 {
			noun = "panic"
		}
		return fmt.Sprintf("rewynd: dashboard recovered %d %s in %s", n, noun, routeAndType)
	})
}

// ErrorLog is the error log of the dashboard's http.Server: each message the server reports,
// such as an accept error, reaches w at most once a minute, with a count, and only its first
// line. The recoverer keeps panics, whose values can hold recorded content, out of it.
func ErrorLog(w io.Writer) *log.Logger {
	messages := ratelog.New(w, func(msg string, n int) string {
		if n == 1 {
			return "rewynd: dashboard server: " + msg
		}
		return fmt.Sprintf("rewynd: dashboard server: %s (%d times)", msg, n)
	})
	return log.New(lineWriter(messages.Add), "", 0)
}

// lineWriter passes the first line of each log message to its func.
type lineWriter func(string)

func (f lineWriter) Write(p []byte) (int, error) {
	msg, _, _ := strings.Cut(string(p), "\n")
	f(msg)
	return len(p), nil
}
