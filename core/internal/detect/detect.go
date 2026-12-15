// Package detect holds rewynd's deterministic per-request detectors. They run over one
// request's correlated data only, so a detection is as trustworthy as the correlation.
package detect

import (
	"cmp"
	"fmt"
	"slices"
	"sort"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// DefaultNPlusOneThreshold is the minimum count of identical normalized statements within
// one request before we call it an N+1. Conservative on purpose: never fire on a single query.
const DefaultNPlusOneThreshold = 5

// NPlusOne flags groups of identical normalized statements inside one request.
func NPlusOne(reqID string, queries []model.Query, threshold int) []model.Detection {
	if threshold <= 0 {
		threshold = DefaultNPlusOneThreshold
	}
	type group struct {
		count int
		total float64
	}
	groups := map[string]*group{}
	order := []string{}
	for _, q := range queries {
		key := q.StatementNormalized
		if key == "" {
			key = q.Statement
		}
		if key == "" {
			continue
		}
		g, ok := groups[key]
		if !ok {
			g = &group{}
			groups[key] = g
			order = append(order, key)
		}
		g.count++
		g.total += q.DurationMs
	}

	var out []model.Detection
	for _, key := range order {
		g := groups[key]
		if g.count < threshold {
			continue
		}
		out = append(out, model.Detection{
			RequestID: reqID,
			Type:      model.DetectNPlusOne,
			Severity:  "high",
			Title:     fmt.Sprintf("N+1 query — %d identical statements", g.count),
			Summary: fmt.Sprintf(
				"%d runs of %q totalling %.1fms in one request — likely a loop issuing one query per row.",
				g.count, truncate(key, 80), g.total,
			),
			Evidence: map[string]any{
				"statement_normalized": key,
				"count":                g.count,
				"total_ms":             g.total,
			},
			Suggestion: "Batch into a single query (WHERE id IN (...)) or use a join / eager-load.",
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Evidence["count"].(int) > out[j].Evidence["count"].(int)
	})
	return out
}

// A repeated write can charge a card twice or create two orders, so two identical POST or PATCH
// calls are enough; a repeated read is waste rather than harm, so other methods need three.
const (
	duplicateWriteThreshold = 2
	duplicateReadThreshold  = 3
)

// DuplicateOutbound flags identical outbound calls repeated within one request. Calls are
// identical when they share service, method (missing counts as GET) and the full URL as
// recorded, query string included; a call with no URL is never grouped, since nothing shows it
// repeats another. When failed attempts (status 400 or above, or error) come before a success,
// the summary counts them as likely retries.
func DuplicateOutbound(r *model.Request) []model.Detection {
	type group struct {
		method, url      string
		severity         string
		count, threshold int
		calls            []*model.Outbound
	}
	type key struct{ service, method, url string }
	byKey := make(map[key]*group, len(r.Outbound))
	var groups []*group // first-seen order
	member := make([]*group, len(r.Outbound))
	for i := range r.Outbound {
		o := &r.Outbound[i]
		if o.URL == "" {
			continue
		}
		method := o.Method
		if method == "" {
			method = "GET"
		}
		k := key{o.Service, method, o.URL}
		g := byKey[k]
		if g == nil {
			g = &group{method: method, url: o.URL, severity: "warn", threshold: duplicateReadThreshold}
			if method == "POST" || method == "PATCH" {
				g.severity, g.threshold = "high", duplicateWriteThreshold
			}
			byKey[k] = g
			groups = append(groups, g)
		}
		g.count++
		member[i] = g
	}
	// Collect only the groups that fire, in one more pass, so the cost stays linear in the calls.
	for i, g := range member {
		if g != nil && g.count >= g.threshold {
			g.calls = append(g.calls, &r.Outbound[i])
		}
	}

	var out []model.Detection
	for _, g := range groups {
		if g.calls == nil {
			continue
		}
		calls := g.calls
		slices.SortStableFunc(calls, func(a, b *model.Outbound) int { return cmp.Compare(a.StartedAt, b.StartedAt) })
		statuses := make([]int, len(calls))
		var total float64
		retried, failed := 0, 0
		for i, o := range calls {
			statuses[i] = o.StatusCode
			total += o.DurationMs
			if o.Error || o.StatusCode >= 400 {
				failed++
			} else {
				retried = failed // every failure so far came before this success
			}
		}
		summary := fmt.Sprintf("%d identical calls to %s %s totalling %.1fms in one request", len(calls), g.method, g.url, total)
		if retried > 0 {
			summary += fmt.Sprintf(", including %d failed attempts — likely retries", retried)
		}
		out = append(out, model.Detection{
			RequestID: r.ID,
			Type:      model.DetectDuplicateCall,
			Severity:  g.severity,
			Title:     fmt.Sprintf("Duplicate outbound call — %s %s ×%d", g.method, g.url, len(calls)),
			Summary:   summary + ".",
			Evidence: map[string]any{
				"method":   g.method,
				"url":      g.url,
				"count":    len(calls),
				"statuses": statuses,
				"total_ms": total,
			},
			Suggestion: fmt.Sprintf("The same call ran %d times in one request. If that is not intended, remove the repeat or cache the result; for writes, check for double submission and send an idempotency key.", len(calls)),
		})
	}
	// Writes first: a doubled write is the costly bug; otherwise keep the calls' order.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Severity == "high" && out[j].Severity != "high" })
	return out
}

const (
	DefaultSlowQueryMs   = 100
	DefaultSlowRequestMs = 1000
)

// SlowQueries flags individual queries over the threshold.
func SlowQueries(reqID string, queries []model.Query, thresholdMs float64) []model.Detection {
	if thresholdMs <= 0 {
		thresholdMs = DefaultSlowQueryMs
	}
	var out []model.Detection
	for _, q := range queries {
		if q.DurationMs < thresholdMs {
			continue
		}
		out = append(out, model.Detection{
			RequestID: reqID, Type: model.DetectSlowQuery, Severity: "warn",
			Title:      fmt.Sprintf("Slow query — %.0fms", q.DurationMs),
			Summary:    fmt.Sprintf("%.0fms: %s", q.DurationMs, truncate(q.Statement, 80)),
			Evidence:   map[string]any{"duration_ms": q.DurationMs, "statement": q.Statement},
			Suggestion: "Add an index, narrow the result set, or cache.",
		})
	}
	return out
}

// SlowRequest flags the request itself when it exceeds the threshold.
func SlowRequest(reqID string, durationMs, thresholdMs float64) []model.Detection {
	if thresholdMs <= 0 {
		thresholdMs = DefaultSlowRequestMs
	}
	if durationMs < thresholdMs {
		return nil
	}
	return []model.Detection{{
		RequestID: reqID, Type: model.DetectSlowRequest, Severity: "warn",
		Title:    fmt.Sprintf("Slow request — %.0fms", durationMs),
		Summary:  fmt.Sprintf("This request took %.0fms end to end.", durationMs),
		Evidence: map[string]any{"duration_ms": durationMs},
	}}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
