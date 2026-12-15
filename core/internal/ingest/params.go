package ingest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// A database span reports its bound values in one of three OpenTelemetry forms. Ingest folds the
// one that wins into the canonical attribute rewynd.db.params and drops every raw form, so each
// value is stored once, in one place (dashboard REQ-040, Technical Design §5.4 and TD-10).
const (
	paramsAttr       = "rewynd.db.params"
	queryParamPrefix = "db.query.parameter."  // stable: one attribute per parameter
	pgValuesAttr     = "db.postgresql.values" // instrumentation-pg: an array, or one string
	stmtParamsAttr   = "db.statement.parameters"

	maxParamChars = 256 // characters kept of each value
	maxParams     = 100 // parameters kept per query
)

type rawParam struct {
	key   string
	value any
}

// takeParams removes every parameter attribute from a query span's attributes and returns its
// parameters, nil when it has none. The first form that carries a value wins:
// db.query.parameter.<key> (positional keys in numeric order, then names), then
// db.postgresql.values (an array splits by index; a string is one "values" entry), then
// db.statement.parameters (one "values" entry).
func takeParams(attrs map[string]any) []model.QueryParam {
	pg, stmt := attrs[pgValuesAttr], attrs[stmtParamsAttr]
	delete(attrs, pgValuesAttr)
	delete(attrs, stmtParamsAttr)
	delete(attrs, paramsAttr) // only ingest writes the canonical attribute

	var raw []rawParam
	for k, v := range attrs {
		if key, ok := strings.CutPrefix(k, queryParamPrefix); ok {
			raw = append(raw, rawParam{key, v})
			delete(attrs, k)
		}
	}
	slices.SortFunc(raw, func(a, b rawParam) int { return compareParamKeys(a.key, b.key) })
	if len(raw) == 0 {
		if values, ok := pg.([]any); ok {
			for i, v := range values {
				raw = append(raw, rawParam{strconv.Itoa(i), v})
			}
		} else if pg != nil {
			raw = append(raw, rawParam{"values", pg})
		}
	}
	if len(raw) == 0 && stmt != nil {
		raw = append(raw, rawParam{"values", stmt})
	}
	if len(raw) == 0 {
		return nil
	}

	kept := raw[:min(len(raw), maxParams)]
	params := make([]model.QueryParam, 0, len(kept)+1)
	for _, p := range kept {
		params = append(params, model.QueryParam{Key: p.key, Value: truncateParam(paramString(p.value))})
	}
	if more := len(raw) - len(kept); more > 0 {
		params = append(params, model.QueryParam{Key: "…", Value: fmt.Sprintf("+%d more", more)})
	}
	return params
}

// compareParamKeys orders positional keys numerically ("2" before "10", with no limit on their
// length), then named keys by name.
func compareParamKeys(a, b string) int {
	da, db := isDigits(a), isDigits(b)
	switch {
	case da && !db:
		return -1
	case db && !da:
		return 1
	case da:
		na, nb := strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if c := len(na) - len(nb); c != 0 {
			return c
		}
		if c := strings.Compare(na, nb); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// paramString renders a value the way every attribute is read (fmt.Sprint); an empty OTLP value
// is a SQL NULL, written "null" as instrumentation-pg writes it.
func paramString(v any) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprint(v)
}

// truncateParam keeps the first maxParamChars characters of a value and marks the cut.
func truncateParam(s string) string {
	n := 0
	for i := range s {
		if n == maxParamChars {
			return s[:i] + "…[truncated]"
		}
		n++
	}
	return s
}
