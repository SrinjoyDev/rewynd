package ingest

import (
	"fmt"
	"math"
	"regexp"
	"testing"
)

// TestNewIDIsRandomAndNeverLegacy pins the id format: the prefix and 32 hex chars, unique, and
// always longer than the largest counter id an older core could have written (log_<uint64>).
func TestNewIDIsRandomAndNeverLegacy(t *testing.T) {
	seen := map[string]bool{}
	for _, prefix := range []string{"log", "exc"} {
		format := regexp.MustCompile(`^` + prefix + `_[0-9a-f]{32}$`)
		legacyMax := fmt.Sprintf("%s_%d", prefix, uint64(math.MaxUint64))
		for range 1000 {
			id := newID(prefix)
			if !format.MatchString(id) || len(id) <= len(legacyMax) {
				t.Fatalf("newID(%q) = %q, want %s_ and 32 hex chars", prefix, id, prefix)
			}
			if seen[id] {
				t.Fatalf("duplicate id %q", id)
			}
			seen[id] = true
		}
	}
}
