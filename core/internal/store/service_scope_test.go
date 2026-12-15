package store

// The regression of agent-loop REQ-110 criteria 1 and 2 (REWYND-036 AC-1) uses the store's
// public API only, so it also runs on d72bf91: there ListOptions has no service option at all,
// and nothing a caller can pass excludes the gateway-only trace.

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

const (
	gatewayOnly = "aaaa0000000000000000000000000001"
	billingOnly = "bbbb0000000000000000000000000002"
	gwToBilling = "cccc0000000000000000000000000003"
)

// seedThreeTraces records the shape of examples/distributed: a trace served only by gateway, one
// served only by billing, and one entering at gateway whose call to billing ran there too.
func seedThreeTraces(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "rewynd.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	req := func(id, svc, method, path string, status int, at int64) model.Request {
		return model.Request{ID: id, TraceID: id, Service: svc, Kind: model.KindHTTP, Method: method, Path: path,
			StatusCode: status, Error: status >= 500, StartedAt: at, EndedAt: at + 1_000_000, DurationMs: 1}
	}
	span := func(id, rid, svc string, typ model.SpanType) model.Span {
		return model.Span{SpanID: id, RequestID: rid, TraceID: rid, Type: typ, Attributes: map[string]any{"service.name": svc}}
	}
	b := Batch{
		Requests: []model.Request{
			req(gatewayOnly, "gateway", "GET", "/health", 200, 1_000_000_000),
			req(billingOnly, "billing", "POST", "/charge", 500, 2_000_000_000),
			req(gwToBilling, "gateway", "POST", "/checkout", 502, 3_000_000_000),
		},
		Spans: []model.Span{
			span("a-srv", gatewayOnly, "gateway", model.SpanHTTPServer),
			span("b-srv", billingOnly, "billing", model.SpanHTTPServer),
			span("c-srv", gwToBilling, "gateway", model.SpanHTTPServer),
			span("c-cli", gwToBilling, "gateway", model.SpanHTTPClient),
			span("c-bil", gwToBilling, "billing", model.SpanHTTPServer),
		},
	}
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestServiceScopeRegression(t *testing.T) {
	st := seedThreeTraces(t)
	cases := []struct {
		name string
		opts ListOptions
		want []string // newest first
	}{
		{"unscoped", ListOptions{}, []string{gwToBilling, billingOnly, gatewayOnly}},
		// Criterion 1: billing's own trace and the gateway trace that called billing, never the
		// gateway-only one.
		{"billing", ListOptions{InvolvesServices: []string{"billing"}}, []string{gwToBilling, billingOnly}},
		// Criterion 2.
		{"gateway", ListOptions{InvolvesServices: []string{"gateway"}}, []string{gwToBilling, gatewayOnly}},
		{"gateway or billing", ListOptions{InvolvesServices: []string{"gateway", "billing"}}, []string{gwToBilling, billingOnly, gatewayOnly}},
		// AND with the other filters.
		{"billing and 5xx", ListOptions{InvolvesServices: []string{"billing"}, StatusClass: "5xx"}, []string{gwToBilling, billingOnly}},
		{"gateway and 2xx", ListOptions{InvolvesServices: []string{"gateway"}, StatusClass: "2xx"}, []string{gatewayOnly}},
		{"billing and path", ListOptions{InvolvesServices: []string{"billing"}, PathLike: "charge"}, []string{billingOnly}},
		{"billing, last 1", ListOptions{InvolvesServices: []string{"billing"}, Limit: 1}, []string{gwToBilling}},
		// Exact and case-sensitive (criterion 6), and a name is data, never SQL (criterion 9).
		{"unknown name", ListOptions{InvolvesServices: []string{"orders"}}, []string{}},
		{"other case", ListOptions{InvolvesServices: []string{"Billing"}}, []string{}},
		{"prefix", ListOptions{InvolvesServices: []string{"bill"}}, []string{}},
		{"injection", ListOptions{InvolvesServices: []string{"billing' OR '1'='1"}}, []string{}},
		{"injection, closing the list", ListOptions{InvolvesServices: []string{"x') OR 1=1 --"}}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reqs, err := st.ListRequests(c.opts)
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, r := range reqs {
				got = append(got, r.ID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("ListRequests(%+v) = %v, want %v", c.opts, got, c.want)
			}
		})
	}
}

// TestStatus2xxPlan pins the plan behind NFR-102 (REWYND-036 AC-6). A 2xx filter, with or
// without a service scope, reads the list order through idx_requests_started_id and stops at the
// limit, instead of sorting every 2xx row. The 4xx and 5xx clauses are unchanged and leave
// SQLite free to use idx_requests_status for those rare classes.
func TestStatus2xxPlan(t *testing.T) {
	st := seedThreeTraces(t)
	plan := func(o ListOptions) string {
		where, args, err := o.filter()
		if err != nil {
			t.Fatal(err)
		}
		// listRows' query, with watch's limit.
		rows, err := st.db.Query("EXPLAIN QUERY PLAN "+listQuery(where), append(args, 50)...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var steps []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			steps = append(steps, detail)
		}
		return strings.Join(steps, "; ")
	}
	for _, o := range []ListOptions{
		{StatusClass: "2xx"},
		{StatusClass: "2xx", InvolvesServices: []string{"billing"}},
		{StatusClass: "2xx", InvolvesServices: []string{"gateway", "billing"}, PathLike: "check"},
	} {
		p := plan(o)
		if !strings.Contains(p, "SCAN requests USING INDEX idx_requests_started_id") || strings.Contains(p, "idx_requests_status") || strings.Contains(p, "TEMP B-TREE") {
			t.Errorf("plan for status %s, services %q is %q; want a scan of idx_requests_started_id with no sort", o.StatusClass, o.InvolvesServices, p)
		}
	}
}

// TestServicesNewestFirst is the order of agent-loop REQ-114 (REWYND-037 AC-5): each named
// service with its requests, any span counted, by the start of its newest request, then by name,
// in one statement that reads request_services through its index and each request by its id.
func TestServicesNewestFirst(t *testing.T) {
	st := seedThreeTraces(t)
	// Both services' newest request is the gateway -> billing trace, so the name decides.
	if got, err := st.ServicesNewestFirst(); err != nil || !slices.Equal(got, []ServiceCount{{"billing", 2}, {"gateway", 2}}) {
		t.Errorf("ServicesNewestFirst = %v, %v; want billing then gateway, 2 each", got, err)
	}
	newer := model.Request{ID: "dddd0000000000000000000000000004", TraceID: "dddd0000000000000000000000000004", Service: "gateway",
		Kind: model.KindHTTP, Method: "GET", Path: "/gw-fail", StatusCode: 503, Error: true, StartedAt: 4_000_000_000}
	if err := st.WriteBatch(Batch{Requests: []model.Request{newer}}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.ServicesNewestFirst(); err != nil || !slices.Equal(got, []ServiceCount{{"gateway", 3}, {"billing", 2}}) {
		t.Errorf("ServicesNewestFirst after a newer gateway request = %v, %v; want gateway then billing", got, err)
	}
	if got, err := st.Services(); err != nil || !slices.Equal(got, []ServiceCount{{"billing", 2}, {"gateway", 3}}) {
		t.Errorf("Services = %v, %v; want them still by name", got, err)
	}

	rows, err := st.db.Query("EXPLAIN QUERY PLAN " + servicesQuery(servicesNewestFirst))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, detail)
	}
	// The only sort is of the grouped rows, one per service.
	p := strings.Join(steps, "; ")
	if !strings.Contains(p, "SCAN rs USING COVERING INDEX idx_request_services_service") || !strings.Contains(p, "SEARCH r USING INDEX sqlite_autoindex_requests_1 (id=?)") ||
		strings.Contains(p, "SCAN r ") || strings.HasSuffix(p, "SCAN r") {
		t.Errorf("plan %q; want request_services read through its index and each request by its id", p)
	}
}

// TestServicesNewestFirstEmpty is REQ-114 criterion 2's empty buffer: an empty list, not nil.
func TestServicesNewestFirstEmpty(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "rewynd.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got, err := st.ServicesNewestFirst(); err != nil || got == nil || len(got) != 0 {
		t.Errorf("ServicesNewestFirst of an empty buffer = %#v, %v; want an empty list", got, err)
	}
}

// TestServicesPresent is the dashboard's service filter check (REWYND-013, NFR-009): of the names
// asked about, exactly those Services lists, each found through request_services' index; an
// empty name and a service left only on rows whose request is gone are not present.
func TestServicesPresent(t *testing.T) {
	st := seedThreeTraces(t)
	names := []string{"billing", "gateway", "nosuch", "", "Billing", "billing"}
	if got, err := st.ServicesPresent(names); err != nil || !maps.Equal(got, map[string]bool{"billing": true, "gateway": true}) {
		t.Errorf("ServicesPresent(%q) = %v, %v; want billing and gateway", names, got, err)
	}
	listed, _ := st.Services()
	for _, c := range listed {
		if got, _ := st.ServicesPresent([]string{c.Name}); !got[c.Name] {
			t.Errorf("Services lists %s, ServicesPresent does not", c.Name)
		}
	}
	// A v0.2.1 client's clear leaves request_services rows that match no request.
	if _, err := st.db.Exec("DELETE FROM requests WHERE service = 'gateway' AND id NOT IN (SELECT request_id FROM request_services WHERE service = 'billing')"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec("INSERT INTO request_services (request_id, service) VALUES ('gone', 'orphaned')"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.ServicesPresent([]string{"orphaned", "billing"}); err != nil || !maps.Equal(got, map[string]bool{"billing": true}) {
		t.Errorf("with an orphaned row: %v, %v; want only billing", got, err)
	}
	if got, err := st.ServicesPresent(nil); err != nil || len(got) != 0 {
		t.Errorf("no names: %v, %v", got, err)
	}

	rows, err := st.db.Query("EXPLAIN QUERY PLAN "+servicesPresentQuery(2), "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, detail)
	}
	if p := strings.Join(steps, "; "); !strings.Contains(p, "SEARCH rs USING COVERING INDEX idx_request_services_service (service=?)") ||
		!strings.Contains(p, "SEARCH r USING COVERING INDEX sqlite_autoindex_requests_1 (id=?)") {
		t.Errorf("plan %q; want each name searched in request_services' index and each request by its id", p)
	}
}
