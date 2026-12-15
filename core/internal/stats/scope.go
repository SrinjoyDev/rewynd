package stats

import "slices"

// ScopeOf is the scope of a summary over the flows of these entry services (nil for all of them)
// and the last N (0 or less for the whole buffer), or nil for the whole buffer and every service.
// It is what `rewynd stats` reports and a saved baseline records, and what the dashboard's load
// view computes the same way (dashboard REQ-032, agent-loop REQ-112).
func ScopeOf(services []string, last int) *Scope {
	if services == nil && last <= 0 {
		return nil
	}
	return &Scope{Services: services, Last: max(last, 0)}
}

// SameScope reports whether two scopes cover the same flows: the same services, in any order,
// and the same window. A nil scope is the whole buffer and every service, as a baseline saved
// without one is (dashboard REQ-037 criterion 4).
func SameScope(a, b *Scope) bool {
	var sa, sb Scope
	if a != nil {
		sa = *a
	}
	if b != nil {
		sb = *b
	}
	set := func(names []string) []string {
		s := slices.Clone(names)
		slices.Sort(s)
		return slices.Compact(s)
	}
	return sa.Last == sb.Last && slices.Equal(set(sa.Services), set(sb.Services))
}
