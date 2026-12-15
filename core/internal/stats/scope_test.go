package stats

import "testing"

// TestScopeOf: a run over the whole buffer and every service has no scope; any service list or
// last N gives one, with a negative N read as the whole buffer.
func TestScopeOf(t *testing.T) {
	if s := ScopeOf(nil, 0); s != nil {
		t.Errorf("ScopeOf(nil, 0) = %+v, want nil", s)
	}
	if s := ScopeOf(nil, -3); s != nil {
		t.Errorf("ScopeOf(nil, -3) = %+v, want nil", s)
	}
	if s := ScopeOf(nil, 100); s == nil || s.Last != 100 || s.Services != nil {
		t.Errorf("ScopeOf(nil, 100) = %+v", s)
	}
	if s := ScopeOf([]string{"billing"}, -1); s == nil || s.Last != 0 || len(s.Services) != 1 {
		t.Errorf("ScopeOf([billing], -1) = %+v", s)
	}
}

// TestSameScope is dashboard REQ-037 criterion 4's rule: services compared as a set, the same
// last N, and no scope meaning the whole buffer and every service.
func TestSameScope(t *testing.T) {
	cases := []struct {
		a, b *Scope
		same bool
	}{
		{nil, nil, true},
		{nil, &Scope{}, true},
		{&Scope{Services: []string{"a", "b"}}, &Scope{Services: []string{"b", "a", "a"}}, true},
		{&Scope{Services: []string{"a"}, Last: 5}, &Scope{Services: []string{"a"}, Last: 5}, true},
		{nil, &Scope{Last: 100}, false},
		{nil, &Scope{Services: []string{"a"}}, false},
		{&Scope{Services: []string{"a"}}, &Scope{Services: []string{"a", "b"}}, false},
		{&Scope{Services: []string{"a"}, Last: 5}, &Scope{Services: []string{"a"}, Last: 6}, false},
	}
	for _, c := range cases {
		if got := SameScope(c.a, c.b); got != c.same {
			t.Errorf("SameScope(%+v, %+v) = %v, want %v", c.a, c.b, got, c.same)
		}
		if got := SameScope(c.b, c.a); got != c.same {
			t.Errorf("SameScope(%+v, %+v) = %v, want %v", c.b, c.a, got, c.same)
		}
	}
}
