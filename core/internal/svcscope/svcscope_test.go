package svcscope

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestParse is agent-loop REQ-110 criterion 7: a comma list of at most 20 names, each 1 to 128
// characters after trimming spaces.
func TestParse(t *testing.T) {
	names := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = "svc" + strings.Repeat("x", i)
		}
		return strings.Join(parts, ",")
	}
	cases := []struct {
		raw  string
		want []string
	}{
		{"billing", []string{"billing"}},
		{"gateway,billing", []string{"gateway", "billing"}},
		{" gateway , billing\t", []string{"gateway", "billing"}},
		{"Billing", []string{"Billing"}}, // case is kept: names match case-sensitively
		{"my service", []string{"my service"}},
		{"*", []string{"*"}}, // not special outside MCP
		{"billing' OR '1'='1", []string{"billing' OR '1'='1"}},
		{"a,a", []string{"a", "a"}},
		{strings.Repeat("s", 128), []string{strings.Repeat("s", 128)}},
		{strings.Repeat("é", 128), []string{strings.Repeat("é", 128)}}, // characters, not bytes
		{"  " + strings.Repeat("s", 128) + "  ", []string{strings.Repeat("s", 128)}},
		{names(20), strings.Split(names(20), ",")},
	}
	for _, c := range cases {
		got, err := Parse(c.raw)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("Parse(%q) = %q, %v; want %q", c.raw, got, err, c.want)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	cases := []struct{ raw, msg string }{
		{"", "invalid --service: name 1 is empty"},
		{"   ", "invalid --service: name 1 is empty"},
		{"a,,b", "invalid --service: name 2 is empty"},
		{"a, ,b", "invalid --service: name 2 is empty"},
		{"a,", "invalid --service: name 2 is empty"},
		{",a", "invalid --service: name 1 is empty"},
		{strings.Repeat("a,", 20) + "a", "invalid --service: 21 names, at most 20"},
		{strings.Repeat(",", 100000), "invalid --service: 100001 names, at most 20"},
		{strings.Repeat("s", 129), "invalid --service: name 1 is 129 characters, at most 128"},
		{"ok," + strings.Repeat("é", 129), "invalid --service: name 2 is 129 characters, at most 128"},
	}
	for _, c := range cases {
		got, err := Parse(c.raw)
		if got != nil || err == nil || err.Error() != c.msg || !errors.Is(err, ErrInvalid) {
			t.Errorf("Parse(%.40q) = %q, %v; want the error %q", c.raw, got, err, c.msg)
		}
	}
}

func TestDescribe(t *testing.T) {
	cases := []struct {
		names []string
		want  string
	}{
		{[]string{"billing"}, `service "billing"`},
		{[]string{"gateway", "billing"}, `services "gateway", "billing"`},
		{[]string{"a\nb"}, `service "a\nb"`}, // quoted, so a message stays on one line
	}
	for _, c := range cases {
		if got := Describe(c.names); got != c.want {
			t.Errorf("Describe(%q) = %s, want %s", c.names, got, c.want)
		}
	}
}
