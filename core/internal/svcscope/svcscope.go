// Package svcscope reads a service scope: the comma list of service names that narrows rewynd's
// reads to the apps an agent is working on (`--service` on ls, watch, tail and last-error, and
// the MCP tools' service input; agent-loop REQ-110, REQ-111). A name is an OpenTelemetry
// service.name, which the store matches exactly and case-sensitively, as a bound parameter.
package svcscope

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// The bounds of agent-loop REQ-110 criterion 7 (NFR-108).
const (
	MaxNames   = 20
	MaxNameLen = 128 // characters, after trimming
)

// ErrInvalid is wrapped by every error Parse returns; its text is the refusal REQ-110 names.
var ErrInvalid = errors.New("invalid --service")

// Parse splits raw on commas and trims the spaces around each name. It refuses an empty item
// (as in "", "a,,b" or "a,"), more than MaxNames names and a name longer than MaxNameLen
// characters, with a one-line error that wraps ErrInvalid and never repeats the input. "*" is
// an ordinary name here; only the MCP tools give it a meaning.
func Parse(raw string) ([]string, error) {
	if n := strings.Count(raw, ",") + 1; n > MaxNames {
		return nil, fmt.Errorf("%w: %d names, at most %d", ErrInvalid, n, MaxNames)
	}
	items := strings.Split(raw, ",")
	names := make([]string, len(items))
	for i, item := range items {
		name := strings.TrimSpace(item)
		switch n := utf8.RuneCountInString(name); {
		case n == 0:
			return nil, fmt.Errorf("%w: name %d is empty", ErrInvalid, i+1)
		case n > MaxNameLen:
			return nil, fmt.Errorf("%w: name %d is %d characters, at most %d", ErrInvalid, i+1, n, MaxNameLen)
		}
		names[i] = name
	}
	return names, nil
}

// Describe names a scope in a message, as in `no 5xx requests recorded for service "billing"`:
// `service "billing"` for one name, `services "gateway", "billing"` for several.
func Describe(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	if len(names) == 1 {
		return "service " + quoted[0]
	}
	return "services " + strings.Join(quoted, ", ")
}
