package ui

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The requests seedRequests records, at fixed times with fixed ids, so the goldens are stable.
const (
	idUsers  = "aaaa0000000000000000000000000001" // GET /api/users 200 in api: five identical queries (N+1)
	idOrders = "bbbb0000000000000000000000000002" // POST /api/orders 500 in gateway, which called billing
	idJob    = "cccc0000000000000000000000000003" // a job in worker
	idHealth = "dddd0000000000000000000000000004" // GET /health 200 in gateway
	seedBase = int64(1_761_600_000_000_000_000)
	msNs     = int64(1_000_000)
)

// seedRequests records four requests, one second apart, in one batch.
func seedRequests(t *testing.T, st *store.Store) {
	t.Helper()
	span := func(req, id, parent, svc, name string, typ model.SpanType, start, ms int64, attrs map[string]any) model.Span {
		if attrs == nil {
			attrs = map[string]any{}
		}
		attrs["service.name"] = svc
		status := "ok"
		if attrs["error"] == true {
			delete(attrs, "error")
			status = "error"
		}
		return model.Span{SpanID: id, ParentSpanID: parent, RequestID: req, TraceID: req, Name: name, Type: typ,
			StartedAt: start, EndedAt: start + ms*msNs, DurationMs: float64(ms), Status: status, Attributes: attrs}
	}
	var b store.Batch
	t0 := seedBase
	b.Requests = append(b.Requests, model.Request{ID: idUsers, TraceID: idUsers, Service: "api", Kind: model.KindHTTP,
		Method: "GET", Path: "/api/users", Route: "/api/users", StatusCode: 200, StartedAt: t0, EndedAt: t0 + 40*msNs, DurationMs: 40})
	b.Spans = append(b.Spans, span(idUsers, "a000000000000001", "", "api", "GET /api/users", model.SpanHTTPServer, t0, 40, nil))
	for i := int64(1); i <= 5; i++ {
		b.Spans = append(b.Spans, span(idUsers, fmt.Sprintf("a00000000000001%d", i), "a000000000000001", "api", "SELECT posts",
			model.SpanDBQuery, t0+i*msNs, 3, map[string]any{"db.system": "postgresql",
				"db.statement": "SELECT * FROM posts WHERE user_id = $1", "db.statement.norm": "SELECT * FROM posts WHERE user_id = ?",
				"rewynd.db.params": []any{map[string]any{"key": "0", "value": fmt.Sprint(i)}}}))
	}

	t0 += 1000 * msNs
	b.Requests = append(b.Requests, model.Request{ID: idOrders, TraceID: idOrders, Service: "gateway", Kind: model.KindHTTP,
		Method: "POST", Path: "/api/orders", Route: "/api/orders", StatusCode: 500, Error: true, StartedAt: t0, EndedAt: t0 + 95*msNs, DurationMs: 95,
		Request: &model.HTTPPayload{Headers: map[string]string{"authorization": "[redacted]", "content-type": "application/json"}, Body: `{"item":42}`}})
	b.Spans = append(b.Spans,
		span(idOrders, "b000000000000001", "", "gateway", "POST /api/orders", model.SpanHTTPServer, t0, 95, nil),
		span(idOrders, "b000000000000002", "b000000000000001", "gateway", "POST billing", model.SpanHTTPClient, t0+10*msNs, 60,
			map[string]any{"http.method": "POST", "http.url": "http://billing.internal/charge", "http.status_code": 502, "error": true}),
		span(idOrders, "b000000000000003", "b000000000000002", "billing", "INSERT charges", model.SpanDBQuery, t0+20*msNs, 30,
			map[string]any{"db.system": "postgresql", "db.statement": "INSERT INTO charges (order_id) VALUES ($1)",
				"db.statement.norm": "INSERT INTO charges (order_id) VALUES (?)", "error": true}))
	b.Logs = append(b.Logs, model.Log{ID: "log_b1", RequestID: idOrders, TraceID: idOrders, SpanID: "b000000000000001",
		At: t0 + 80*msNs, Level: "error", Message: "charge failed", Source: "pino", Attributes: map[string]any{"service.name": "gateway"}})
	b.Exceptions = append(b.Exceptions, model.Exception{ID: "exc_b1", RequestID: idOrders, SpanID: "b000000000000003",
		Type: "DatabaseError", Message: "null value in column \"amount\"", Stack: "DatabaseError: null value\n    at charge (billing.js:9:3)", At: t0 + 49*msNs})

	t0 += 1000 * msNs
	b.Requests = append(b.Requests, model.Request{ID: idJob, TraceID: idJob, Service: "worker", Kind: model.KindJob,
		Method: "process", Path: "email.send", StartedAt: t0, EndedAt: t0 + 12*msNs, DurationMs: 12})
	b.Spans = append(b.Spans, span(idJob, "c000000000000001", "", "worker", "email.send process", model.SpanConsumer, t0, 12, nil))

	t0 += 1000 * msNs
	b.Requests = append(b.Requests, model.Request{ID: idHealth, TraceID: idHealth, Service: "gateway", Kind: model.KindHTTP,
		Method: "GET", Path: "/health", StatusCode: 200, StartedAt: t0, EndedAt: t0 + 1*msNs, DurationMs: 1})
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
}

// writeRequests records n requests in one batch: GET /items/<i> 200 in api, ids in order,
// three to each start time so that the keyset order also breaks ties by id.
func writeRequests(t *testing.T, st *store.Store, first, n int, status int) {
	t.Helper()
	var b store.Batch
	for i := first; i < first+n; i++ {
		id := fmt.Sprintf("%08x%024x", 0xe0000000+i, i)
		start := seedBase + int64(i/3)*msNs
		b.Requests = append(b.Requests, model.Request{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP, Method: "GET",
			Path: fmt.Sprintf("/items/%d", i), StatusCode: status, StartedAt: start, EndedAt: start + msNs, DurationMs: 1})
	}
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
}

func getPage(t *testing.T, h http.Handler, query string) requestPage {
	t.Helper()
	return decodeJSON[requestPage](t, send(h, "GET", "/api/v1/requests?"+query, nil, ""), http.StatusOK)
}

func pageIDs(p requestPage) []string {
	ids := make([]string, len(p.Items))
	for i, it := range p.Items {
		ids[i] = it.Request.ID
	}
	return ids
}

// TestListIsTheRequestPage is AC-1: the list is the RequestPage of Technical Design §6.3, its rows
// in the list shape of `rewynd ls --json` with their short id and updated_seq, newest first.
func TestListIsTheRequestPage(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	empty := send(h, "GET", "/api/v1/requests", nil, "")
	if empty.Body.String() != `{"api_version":1,"items":[],"next_before":null}`+"\n" {
		t.Errorf("empty list = %s", empty.Body)
	}
	seedRequests(t, f.st)
	sh, _ := f.st.Head()
	golden(t, "requests.json", send(h, "GET", "/api/v1/requests", nil, ""), f, sh.DBID)
	golden(t, "requests-page.json", send(h, "GET", "/api/v1/requests?limit=2", nil, ""), f, sh.DBID)

	first := getPage(t, h, "limit=2")
	if got := pageIDs(first); !slices.Equal(got, []string{idHealth, idJob}) || first.NextBefore == nil {
		t.Fatalf("first page %v, next %v", got, first.NextBefore)
	}
	rest := getPage(t, h, "limit=2&before="+url.QueryEscape(*first.NextBefore))
	if got := pageIDs(rest); !slices.Equal(got, []string{idOrders, idUsers}) || rest.NextBefore != nil {
		t.Errorf("second page %v, next %v; want the last two and no next page", got, rest.NextBefore)
	}
	for _, it := range append(first.Items, rest.Items...) {
		if it.ShortID != it.Request.ID[:8] || it.UpdatedSeq != 1 || it.Request.SchemaVersion != model.SchemaVersion {
			t.Errorf("%s: short_id %q, updated_seq %d, schema_version %d", it.Request.ID, it.ShortID, it.UpdatedSeq, it.Request.SchemaVersion)
		}
	}
}

// TestListPagesTheWholeBuffer is AC-1: the limit defaults to 200 and goes up to 500, and
// next_before walks the whole buffer in (started_at, id) order, ties included, with no row
// twice and none missed.
func TestListPagesTheWholeBuffer(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	writeRequests(t, f.st, 0, 450, 200)
	all, err := f.st.ListRequests(store.ListOptions{Limit: 1000})
	if err != nil || len(all) != 450 {
		t.Fatalf("seeded %d (%v)", len(all), err)
	}
	want := make([]string, len(all))
	for i, r := range all {
		want[i] = r.ID
	}

	first := getPage(t, h, "")
	if len(first.Items) != defaultLimit || first.NextBefore == nil {
		t.Fatalf("with no limit: %d rows, next %v; want 200 and a next page", len(first.Items), first.NextBefore)
	}
	rest := getPage(t, h, "limit=500&before="+url.QueryEscape(*first.NextBefore))
	if got := append(pageIDs(first), pageIDs(rest)...); !slices.Equal(got, want) || rest.NextBefore != nil {
		t.Errorf("200 then the rest: %d rows, next %v; want every row once, in order", len(got), rest.NextBefore)
	}
	if p := getPage(t, h, "limit=500"); len(p.Items) != 450 || p.NextBefore != nil {
		t.Errorf("limit=500: %d rows, next %v", len(p.Items), p.NextBefore)
	}

	// One row at a time across ties: rows 447 to 449 share a start time.
	var got []string
	query := "limit=1"
	for i := 0; i < 7; i++ {
		p := getPage(t, h, query)
		if len(p.Items) != 1 || p.NextBefore == nil || len(*p.NextBefore) > maxBefore {
			t.Fatalf("step %d: %d rows, next %v", i, len(p.Items), p.NextBefore)
		}
		got = append(got, p.Items[0].Request.ID)
		query = "limit=1&before=" + url.QueryEscape(*p.NextBefore)
	}
	if !slices.Equal(got, want[:7]) {
		t.Errorf("limit=1 walk %v, want %v", got, want[:7])
	}
}

// TestListLastCapsTheMatches is REQ-013 criterion 7 over pages: last=N lists the N most recent
// matches across as many pages as the limit makes, and a token from another list is refused.
func TestListLastCapsTheMatches(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	writeRequests(t, f.st, 0, 450, 200)
	first := getPage(t, h, "last=150&limit=100")
	if len(first.Items) != 100 || first.NextBefore == nil || !strings.HasSuffix(*first.NextBefore, ".50") {
		t.Fatalf("first page %d rows, next %v", len(first.Items), first.NextBefore)
	}
	second := getPage(t, h, "last=150&limit=100&before="+url.QueryEscape(*first.NextBefore))
	whole := getPage(t, h, "limit=150")
	if got := append(pageIDs(first), pageIDs(second)...); !slices.Equal(got, pageIDs(whole)) || second.NextBefore != nil {
		t.Errorf("last=150 over two pages: %d rows, next %v; want the newest 150 and no more", len(got), second.NextBefore)
	}
	if p := getPage(t, h, "last=20"); len(p.Items) != 20 || p.NextBefore != nil {
		t.Errorf("last=20: %d rows, next %v", len(p.Items), p.NextBefore)
	}
	plain := getPage(t, h, "limit=100")
	for name, query := range map[string]string{
		"a capped token without last":    "before=" + url.QueryEscape(*first.NextBefore),
		"a capped token under a smaller": "last=10&before=" + url.QueryEscape(*first.NextBefore),
		"a plain token with last":        "last=150&before=" + url.QueryEscape(*plain.NextBefore),
	} {
		p := decodeProblem(t, send(h, "GET", "/api/v1/requests?"+query, nil, ""), http.StatusBadRequest, "invalid-parameter")
		if p["param"] != "before" {
			t.Errorf("%s: param %v", name, p["param"])
		}
	}
}

// TestListDelta is AC-1: with changed_since, the rows changed since then that match, the ids of
// changed rows that no longer match, and nothing for rows recorded since that never matched.
func TestListDelta(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	since, _ := f.st.Head()

	// GET /api/users turns into a 503 (an upsert of its root), GET /health gains a late log,
	// and two new requests arrive: one 2xx and one 5xx.
	write := func(b store.Batch) {
		if err := f.st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
	write(store.Batch{Requests: []model.Request{{ID: idUsers, TraceID: idUsers, Service: "api", Kind: model.KindHTTP, Method: "GET",
		Path: "/api/users", Route: "/api/users", StatusCode: 503, Error: true, StartedAt: seedBase, EndedAt: seedBase + 40*msNs, DurationMs: 40}}})
	write(store.Batch{Logs: []model.Log{{ID: "log_d1", RequestID: idHealth, TraceID: idHealth, At: seedBase + 3001*msNs, Level: "info", Message: "late"}}})
	const idNew, idNew500 = "eeee0000000000000000000000000005", "ffff0000000000000000000000000006"
	write(store.Batch{Requests: []model.Request{
		{ID: idNew, TraceID: idNew, Service: "api", Method: "GET", Path: "/new", StatusCode: 200, StartedAt: seedBase + 4000*msNs},
		{ID: idNew500, TraceID: idNew500, Service: "api", Method: "GET", Path: "/broken", StatusCode: 500, Error: true, StartedAt: seedBase + 5000*msNs},
	}})

	q := fmt.Sprintf("status=2xx&changed_since=%d", since.IngestSeq)
	golden(t, "requests-delta.json", send(h, "GET", "/api/v1/requests?"+q, nil, ""), f, since.DBID)
	d := getPage(t, h, q)
	if got := pageIDs(d); !slices.Equal(got, []string{idNew, idHealth}) || d.NextBefore != nil || d.Reset {
		t.Errorf("2xx delta items %v (next %v, reset %v); want the new 2xx and the health check that gained a log", got, d.NextBefore, d.Reset)
	}
	if d.UnmatchedIDs == nil || !slices.Equal(*d.UnmatchedIDs, []string{idUsers}) {
		t.Errorf("unmatched_ids %v; want only GET /api/users, which turned 503", d.UnmatchedIDs)
	}
	if d.Items[1].UpdatedSeq != since.IngestSeq+2 {
		t.Errorf("the health check's updated_seq is %d, want %d", d.Items[1].UpdatedSeq, since.IngestSeq+2)
	}

	all := getPage(t, h, fmt.Sprintf("changed_since=%d", since.IngestSeq))
	if got := pageIDs(all); !slices.Equal(got, []string{idNew500, idNew, idHealth, idUsers}) || all.UnmatchedIDs == nil || len(*all.UnmatchedIDs) != 0 {
		t.Errorf("unfiltered delta %v, unmatched %v", got, all.UnmatchedIDs)
	}
	now, _ := f.st.Head()
	if none := getPage(t, h, fmt.Sprintf("changed_since=%d", now.IngestSeq)); len(none.Items) != 0 || len(*none.UnmatchedIDs) != 0 {
		t.Errorf("a delta from the current head lists %v", pageIDs(none))
	}
	if every := getPage(t, h, "changed_since=0&kind=job"); !slices.Equal(pageIDs(every), []string{idJob}) {
		t.Errorf("changed_since=0 is every matching row: %v", pageIDs(every))
	}
	// last caps a delta as it caps the list: the newest last changed rows that match.
	if capped := getPage(t, h, fmt.Sprintf("changed_since=%d&last=1", since.IngestSeq)); !slices.Equal(pageIDs(capped), []string{idNew500}) {
		t.Errorf("last=1 delta %v", pageIDs(capped))
	}
}

// TestListDeltaResets is AC-1 and threat T11: more than 5,000 changed rows answer reset instead
// of rows, filtered or not; 5,000 still answer every row.
func TestListDeltaResets(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	since, _ := f.st.Head()
	writeRequests(t, f.st, 0, maxDelta, 200)
	if p := getPage(t, h, fmt.Sprintf("changed_since=%d", since.IngestSeq)); p.Reset || len(p.Items) != maxDelta {
		t.Fatalf("5,000 changed rows: reset %v, %d rows; want every row", p.Reset, len(p.Items))
	}
	writeRequests(t, f.st, maxDelta, 1, 200)
	for _, q := range []string{"", "&status=5xx", "&status=2xx"} {
		rec := send(h, "GET", fmt.Sprintf("/api/v1/requests?changed_since=%d%s", since.IngestSeq, q), nil, "")
		if rec.Body.String() != `{"api_version":1,"items":[],"next_before":null,"unmatched_ids":[],"reset":true}`+"\n" {
			t.Errorf("5,001 changed rows%s: %.200s; want reset and no rows", q, rec.Body)
		}
	}
}

// TestSearchTakesItsTextLiterally is AC-2 (threat T10): q is bound text, its LIKE wildcards
// escaped, so an injection attempt finds only a path holding that very text; a hex q also
// finds the request whose id starts with it.
func TestSearchTakesItsTextLiterally(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	const idInjection = "9999000000000000000000000000000a"
	if err := f.st.WriteBatch(store.Batch{Requests: []model.Request{
		{ID: idInjection, TraceID: idInjection, Method: "GET", Path: "/search/%' OR 1=1 --x", StatusCode: 200, StartedAt: seedBase - msNs},
		{ID: "9999000000000000000000000000000b", TraceID: "9999000000000000000000000000000b", Method: "GET", Path: "/search/x_y", StatusCode: 200, StartedAt: seedBase - 2*msNs},
	}}); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string][]string{
		"%' OR 1=1 --": {idInjection},
		"' OR '1'='1":  {},
		"%":            {idInjection},
		"_":            {"9999000000000000000000000000000b"},
		"/API/USERS":   {idUsers}, // case-insensitive, as --path
		"bbbb0000":     {idOrders},
	} {
		p := getPage(t, h, "q="+url.QueryEscape(q))
		if got := pageIDs(p); !slices.Equal(got, want) {
			t.Errorf("q=%q lists %v, want %v", q, got, want)
		}
	}
}

// TestServicesAndTheServiceFilter is AC-7 and NFR-009: /services lists every recorded service by
// name with its any-span request count; the filter matches a request any span of which ran in a
// chosen service, and takes only listed names.
func TestServicesAndTheServiceFilter(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	if rec := send(h, "GET", "/api/v1/services", nil, ""); rec.Body.String() != `{"api_version":1,"services":[]}`+"\n" {
		t.Errorf("no services: %s", rec.Body)
	}
	seedRequests(t, f.st)
	golden(t, "services.json", send(h, "GET", "/api/v1/services", nil, ""), f, "")
	var got servicesResponse
	_ = json.Unmarshal(send(h, "GET", "/api/v1/services", nil, "").Body.Bytes(), &got)
	want := []serviceCount{{"api", 1}, {"billing", 1}, {"gateway", 2}, {"worker", 1}}
	if !slices.Equal(got.Services, want) {
		t.Errorf("services %v, want %v", got.Services, want)
	}
	if p := getPage(t, h, "service=billing"); !slices.Equal(pageIDs(p), []string{idOrders}) {
		t.Errorf("service=billing lists %v; want the gateway request that called billing", pageIDs(p))
	}
	if p := getPage(t, h, "service=worker&service=api"); !slices.Equal(pageIDs(p), []string{idJob, idUsers}) {
		t.Errorf("service=worker&service=api lists %v", pageIDs(p))
	}
	for _, q := range []string{"service=nosuch", "service=api&service=nosuch", "service=Gateway"} {
		p := decodeProblem(t, send(h, "GET", "/api/v1/requests?"+q, nil, ""), http.StatusBadRequest, "invalid-parameter")
		if p["param"] != "service" {
			t.Errorf("%s: param %v", q, p["param"])
		}
	}
	decodeProblem(t, send(h, "GET", "/api/v1/services?x=1", nil, ""), http.StatusBadRequest, "invalid-parameter")
}

// TestEntryServiceFilter is REWYND-019 AC-8: entry_service lists the requests a service served
// (their entry service), not those any span of which ran in it, and with method and route it
// lists exactly one endpoint's requests (the load view's endpoint key: method, route or else
// path, and entry service). It takes one listed service, once, and counts as a filter in a delta.
func TestEntryServiceFilter(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	const (
		idGatewayUsers = "eeee0000000000000000000000000005" // GET /api/users served by gateway, which called api
		idAPIHealth    = "ffff0000000000000000000000000006" // GET /health served by api, with no route
	)
	long := strings.Repeat("é", maxService)
	t0 := seedBase + 5000*msNs
	if err := f.st.WriteBatch(store.Batch{
		Requests: []model.Request{
			{ID: idGatewayUsers, TraceID: idGatewayUsers, Service: "gateway", Kind: model.KindHTTP, Method: "GET", Path: "/api/users",
				Route: "/api/users", StatusCode: 200, StartedAt: t0, EndedAt: t0 + 30*msNs, DurationMs: 30},
			{ID: idAPIHealth, TraceID: idAPIHealth, Service: "api", Kind: model.KindHTTP, Method: "GET", Path: "/health",
				StatusCode: 200, StartedAt: t0 + msNs, EndedAt: t0 + 2*msNs, DurationMs: 1},
			{ID: "aaaa0000000000000000000000000007", TraceID: "aaaa0000000000000000000000000007", Service: long, Kind: model.KindHTTP,
				Method: "GET", Path: "/long", StatusCode: 200, StartedAt: seedBase - msNs},
		},
		Spans: []model.Span{
			{SpanID: "e000000000000001", RequestID: idGatewayUsers, TraceID: idGatewayUsers, Name: "GET /api/users", Type: model.SpanHTTPServer,
				StartedAt: t0, EndedAt: t0 + 30*msNs, DurationMs: 30, Attributes: map[string]any{"service.name": "gateway"}},
			{SpanID: "e000000000000002", ParentSpanID: "e000000000000001", RequestID: idGatewayUsers, TraceID: idGatewayUsers, Name: "GET /users",
				Type: model.SpanHTTPServer, StartedAt: t0 + 5*msNs, EndedAt: t0 + 25*msNs, DurationMs: 20, Attributes: map[string]any{"service.name": "api"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// endpoint is the load view's rule over the whole list: one method, route (else path) and entry service.
	all := getPage(t, h, "limit=500")
	endpoint := func(method, route, service string) []string {
		ids := []string{}
		for _, it := range all.Items {
			r := it.Request
			key := r.Route
			if key == "" {
				key = r.Path
			}
			if r.Method == method && key == route && r.Service == service {
				ids = append(ids, r.ID)
			}
		}
		return ids
	}
	for q, want := range map[string][]string{
		"entry_service=api":     {idAPIHealth, idUsers},
		"service=api":           {idAPIHealth, idGatewayUsers, idUsers}, // any span: gateway's request reached api
		"entry_service=billing": {},                                     // billing served nothing itself
		"method=GET&route=" + url.QueryEscape("/api/users"):                                   {idGatewayUsers, idUsers},
		"method=GET&route=" + url.QueryEscape("/api/users") + "&entry_service=api":            endpoint("GET", "/api/users", "api"),
		"method=GET&route=" + url.QueryEscape("/api/users") + "&entry_service=gateway":        endpoint("GET", "/api/users", "gateway"),
		"method=GET&route=" + url.QueryEscape("/health") + "&entry_service=gateway":           endpoint("GET", "/health", "gateway"),
		"method=GET&route=" + url.QueryEscape("/health") + "&entry_service=api&status=2xx":    {idAPIHealth},
		"entry_service=" + url.QueryEscape(long):                                              {"aaaa0000000000000000000000000007"},
		"entry_service=api&service=gateway":                                                   {}, // AND: no api-served request touched gateway
		"entry_service=gateway&service=api&method=GET&route=" + url.QueryEscape("/api/users"): {idGatewayUsers},
	} {
		if got := pageIDs(getPage(t, h, q)); !slices.Equal(got, want) {
			t.Errorf("%s lists %v, want %v", q, got, want)
		}
	}
	if got := endpoint("GET", "/api/users", "api"); !slices.Equal(got, []string{idUsers}) {
		t.Fatalf("the fixture's GET /api/users endpoint in api is %v", got)
	}
	if got := endpoint("GET", "/health", "gateway"); !slices.Equal(got, []string{idHealth}) {
		t.Fatalf("the fixture's GET /health endpoint in gateway is %v", got)
	}

	for _, q := range []string{
		"entry_service=nosuch",
		"entry_service=Gateway",
		"entry_service=",
		"entry_service=api&entry_service=api",
		"entry_service=api&entry_service=gateway",
		"entry_service=" + url.QueryEscape(long+"é"),
		"entry_service=a%0Ab",
		"entry_service=%ff",
	} {
		rec := send(h, "GET", "/api/v1/requests?"+q, nil, "")
		p := decodeProblem(t, rec, http.StatusBadRequest, "invalid-parameter")
		if p["param"] != "entry_service" {
			t.Errorf("%.60s: param %v, want entry_service", q, p["param"])
		}
		assertNoStack(t, q, rec.Body.String())
	}

	// In a delta, entry_service is a filter: a changed row another service served is unmatched.
	since, _ := f.st.Head()
	if err := f.st.WriteBatch(store.Batch{Logs: []model.Log{
		{ID: "log_e1", RequestID: idUsers, TraceID: idUsers, At: seedBase + 41*msNs, Level: "info", Message: "late"},
		{ID: "log_e2", RequestID: idGatewayUsers, TraceID: idGatewayUsers, At: t0 + 31*msNs, Level: "info", Message: "late"},
	}}); err != nil {
		t.Fatal(err)
	}
	d := getPage(t, h, fmt.Sprintf("changed_since=%d&entry_service=api", since.IngestSeq))
	if !slices.Equal(pageIDs(d), []string{idUsers}) || d.UnmatchedIDs == nil || !slices.Equal(*d.UnmatchedIDs, []string{idGatewayUsers}) {
		t.Errorf("entry_service=api delta: items %v, unmatched %v; want GET /api/users in api, and gateway's unmatched", pageIDs(d), d.UnmatchedIDs)
	}
}

// TestRequestDetail is AC-4: a full id or a unique prefix answers the detail with its ETag;
// If-None-Match with it answers 304; an unknown id is 404 not-found and a malformed one 400.
func TestRequestDetail(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	golden(t, "request.json", send(h, "GET", "/api/v1/requests/"+idOrders, nil, ""), f, "")

	rec := send(h, "GET", "/api/v1/requests/"+idOrders, nil, "")
	d := decodeJSON[requestDetail](t, rec, http.StatusOK)
	full, _ := f.st.GetRequest(idOrders)
	if d.ShortID != "bbbb0000" || d.UpdatedSeq != 1 || d.Request.ID != idOrders || len(d.Problems) == 0 ||
		mustJSON(t, d.Request) != mustJSON(t, full) || rec.Header().Get("ETag") != `"u1"` {
		t.Errorf("detail: short %q, seq %d, ETag %q, %d problems", d.ShortID, d.UpdatedSeq, rec.Header().Get("ETag"), len(d.Problems))
	}
	if p := decodeJSON[requestDetail](t, send(h, "GET", "/api/v1/requests/bbbb0000", nil, ""), http.StatusOK); p.Request.ID != idOrders {
		t.Errorf("the prefix bbbb0000 opened %s", p.Request.ID)
	}
	if p := decodeJSON[requestDetail](t, send(h, "GET", "/api/v1/requests/bbbb", nil, ""), http.StatusOK); p.Request.ID != idOrders {
		t.Errorf("the 4-character prefix bbbb opened %s", p.Request.ID)
	}

	for _, inm := range []string{`"u1"`, `W/"u1"`, `"u0", "u1"`, `*`} {
		for _, path := range []string{idOrders, "bbbb0000", idOrders + "?format=cli"} {
			rec := send(h, "GET", "/api/v1/requests/"+path, http.Header{"If-None-Match": {inm}}, "")
			if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("ETag") != `"u1"` {
				t.Errorf("%s with If-None-Match %s: %d, ETag %q, %d bytes; want 304", path, inm, rec.Code, rec.Header().Get("ETag"), rec.Body.Len())
			}
		}
	}
	if rec := send(h, "GET", "/api/v1/requests/"+idOrders, http.Header{"If-None-Match": {`"u0"`}}, ""); rec.Code != http.StatusOK {
		t.Errorf("a stale ETag: %d, want 200", rec.Code)
	}
	// Late data moves the ETag on: the version the page holds is no longer current (REQ-031).
	if err := f.st.WriteBatch(store.Batch{Logs: []model.Log{{ID: "log_b2", RequestID: idOrders, TraceID: idOrders, At: seedBase + 1099*msNs, Message: "late"}}}); err != nil {
		t.Fatal(err)
	}
	rec = send(h, "GET", "/api/v1/requests/"+idOrders, http.Header{"If-None-Match": {`"u1"`}}, "")
	if late := decodeJSON[requestDetail](t, rec, http.StatusOK); rec.Header().Get("ETag") != `"u2"` || late.UpdatedSeq != 2 || len(late.Request.Logs) != 2 {
		t.Errorf("after a late log: ETag %q, updated_seq %d, %d logs", rec.Header().Get("ETag"), late.UpdatedSeq, len(late.Request.Logs))
	}

	golden(t, "not-found.json", send(h, "GET", "/api/v1/requests/0123abcd", nil, ""), f, "")
	for _, path := range []string{"ffff0000", "ffff0000000000000000000000000001", "ffff0000/export"} {
		p := decodeProblem(t, send(h, "GET", "/api/v1/requests/"+path, nil, ""), http.StatusNotFound, "not-found")
		if p["id"] != strings.TrimSuffix(path, "/export") {
			t.Errorf("%s: id %v", path, p["id"])
		}
	}
	for _, path := range []string{"abc", "BBBB0000", "bbbb000g", strings.Repeat("a", 33), "bbbb%20000", "bbbb0000/export?x=1", idOrders + "?format=xml", idOrders + "?f=cli"} {
		decodeProblem(t, send(h, "GET", "/api/v1/requests/"+path, nil, ""), http.StatusBadRequest, "invalid-parameter")
	}
}

// TestNotModifiedReadsOnlyTheRequestRow is the performance checklist's 304 path: answering it
// reads the request's row by primary key and nothing the detail assembles, so it still answers
// when the spans, logs and exceptions cannot be read at all.
func TestNotModifiedReadsOnlyTheRequestRow(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	raw, err := sql.Open("sqlite", f.opts.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, table := range []string{"spans", "logs", "exceptions", "request_services"} {
		if _, err := raw.Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
	}
	if rec := send(h, "GET", "/api/v1/requests/"+idOrders, http.Header{"If-None-Match": {`"u1"`}}, ""); rec.Code != http.StatusNotModified {
		t.Errorf("304 path: %d %s", rec.Code, rec.Body)
	}
	decodeProblem(t, send(h, "GET", "/api/v1/requests/"+idOrders, nil, ""), http.StatusServiceUnavailable, "store-unavailable")
}

// TestAmbiguousIDListsItsCandidates is AC-4: a prefix several ids share answers 409
// ambiguous-id with at most 20 of them, newest first, each with its own short id.
func TestAmbiguousIDListsItsCandidates(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	var b store.Batch
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("abcd%02x%026x", i, i)
		b.Requests = append(b.Requests, model.Request{ID: id, TraceID: id, Method: "GET", Path: fmt.Sprintf("/a/%d", i),
			StatusCode: 200 + i, StartedAt: seedBase + int64(i)*msNs})
	}
	if err := f.st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	p := decodeProblem(t, send(h, "GET", "/api/v1/requests/abcd", nil, ""), http.StatusConflict, "ambiguous-id")
	cands, _ := p["candidates"].([]any)
	if len(cands) != maxCandidates {
		t.Fatalf("%d candidates, want %d", len(cands), maxCandidates)
	}
	for i, c := range cands {
		m := c.(map[string]any)
		n := 24 - i // newest first
		want := map[string]any{"short_id": fmt.Sprintf("abcd%02x%02x", n, 0), "method": "GET", "path": fmt.Sprintf("/a/%d", n),
			"status_code": float64(200 + n), "started_at": float64(seedBase + int64(n)*msNs)}
		if mustJSON(t, m) != mustJSON(t, want) {
			t.Errorf("candidate %d = %v, want %v", i, m, want)
		}
	}
	if p := decodeJSON[requestDetail](t, send(h, "GET", "/api/v1/requests/abcd05", nil, ""), http.StatusOK); p.ShortID != "abcd0500" {
		t.Errorf("abcd05 opened %s (short %s)", p.Request.ID, p.ShortID)
	}
	decodeProblem(t, send(h, "GET", "/api/v1/requests/abcd/export", nil, ""), http.StatusConflict, "ambiguous-id")

	small := newFixture(t)
	seedRequests(t, small.st)
	if err := small.st.WriteBatch(store.Batch{Requests: []model.Request{{ID: "bbbb0000ffff00000000000000000009", TraceID: "bbbb0000ffff00000000000000000009",
		Service: "api", Method: "DELETE", Path: "/api/orders/7", StatusCode: 204, StartedAt: seedBase + 9000*msNs}}}); err != nil {
		t.Fatal(err)
	}
	golden(t, "ambiguous-id.json", send(New(small.opts), "GET", "/api/v1/requests/bbbb0000", nil, ""), small, "")
}

// TestPreviousOfIsTheEndpointsPreviousRun is REWYND-003 AC-2 with requirements REQ-201.7: of three
// POST /api/orders runs in shop, previous_of the 10:00:09 one answers the 10:00:05 one, a 500 a
// status filter would hide, across the whole buffer and past the other endpoints' requests that
// started in between, in the list's page shape; the first run has none.
func TestPreviousOfIsTheEndpointsPreviousRun(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	ten := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC).UnixNano()
	req := func(id, service, kind, method, path, route string, start int64, status int) model.Request {
		return model.Request{ID: id, TraceID: id, Service: service, Kind: kind, Method: method, Path: path, Route: route,
			StatusCode: status, Error: status >= 500, StartedAt: start, EndedAt: start + 50*msNs, DurationMs: 50}
	}
	const (
		run1 = "e1000000000000000000000000000001" // 10:00:01, 500
		run5 = "e5000000000000000000000000000005" // 10:00:05, 500
		run9 = "e9000000000000000000000000000009" // 10:00:09, 201
	)
	sec := func(s float64) int64 { return ten + int64(s*1000)*msNs }
	b := store.Batch{Requests: []model.Request{
		req(run1, "shop", model.KindHTTP, "POST", "/api/orders", "/api/orders", sec(1), 500),
		req(run5, "shop", model.KindHTTP, "POST", "/api/orders", "/api/orders", sec(5), 500),
		req("f6000000000000000000000000000006", "api", model.KindHTTP, "POST", "/api/orders", "/api/orders", sec(6), 201),
		req("f7000000000000000000000000000007", "shop", model.KindHTTP, "GET", "/api/orders", "/api/orders", sec(7), 200),
		req("f8000000000000000000000000000008", "shop", model.KindJob, "POST", "/api/orders", "", sec(8), 0),
		req("f8500000000000000000000000000008", "shop", model.KindHTTP, "POST", "/api/orders", "/api/orders/:id", sec(8.5), 201),
		req(run9, "shop", model.KindHTTP, "POST", "/api/orders", "/api/orders", sec(9), 201),
	}}
	for i := range 300 { // more than a page of other requests between the runs
		id := fmt.Sprintf("c%031x", i)
		b.Requests = append(b.Requests, req(id, "api", model.KindHTTP, "GET", fmt.Sprintf("/items/%d", i), "", sec(5.1)+int64(i)*msNs, 200))
	}
	if err := f.st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}

	first := getPage(t, h, "previous_of="+run9+"&limit=1")
	if got := pageIDs(first); !slices.Equal(got, []string{run5}) || first.NextBefore == nil {
		t.Fatalf("previous_of the 10:00:09 run: %v, next %v; want the 10:00:05 run and a next page", got, first.NextBefore)
	}
	if it := first.Items[0]; it.ShortID != run5[:8] || it.UpdatedSeq != 1 || it.Request.StatusCode != 500 || it.Request.SchemaVersion != model.SchemaVersion {
		t.Errorf("the item: short_id %q, updated_seq %d, status %d, schema_version %d", it.ShortID, it.UpdatedSeq, it.Request.StatusCode, it.Request.SchemaVersion)
	}
	rest := getPage(t, h, "previous_of="+run9+"&limit=1&before="+url.QueryEscape(*first.NextBefore))
	if got := pageIDs(rest); !slices.Equal(got, []string{run1}) || rest.NextBefore != nil {
		t.Errorf("its next page: %v, next %v; want the 10:00:01 run and no more", got, rest.NextBefore)
	}
	for q, want := range map[string][]string{
		"previous_of=" + run9:                  {run5, run1},
		"previous_of=" + run9[:8] + "&limit=1": {run5}, // a unique prefix, as the detail's id
		"previous_of=" + run5:                  {run1},
	} {
		if got := pageIDs(getPage(t, h, q)); !slices.Equal(got, want) {
			t.Errorf("%s lists %v, want %v", q, got, want)
		}
	}
	if rec := send(h, "GET", "/api/v1/requests?previous_of="+run1+"&limit=1", nil, ""); rec.Code != http.StatusOK ||
		rec.Body.String() != `{"api_version":1,"items":[],"next_before":null}`+"\n" {
		t.Errorf("previous_of the first run: %d %s; want the page shape with no items", rec.Code, rec.Body)
	}
}

// TestPreviousOfTheEndpointRule is REWYND-003 AC-2's endpoint: the entry service (an empty one
// too), the kind (empty counts as http, and a job never pairs with an HTTP request), the method,
// and the route, or the path when there is no route; equal start times are ordered by id.
func TestPreviousOfTheEndpointRule(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	req := func(id, service, kind, method, path, route string, start int64) model.Request {
		return model.Request{ID: id, TraceID: id, Service: service, Kind: kind, Method: method, Path: path, Route: route,
			StatusCode: 200, StartedAt: seedBase + start*msNs, EndedAt: seedBase + start*msNs + msNs, DurationMs: 1}
	}
	if err := f.st.WriteBatch(store.Batch{Requests: []model.Request{
		req("a1000000000000000000000000000001", "api", model.KindHTTP, "GET", "/tie", "/tie", 1),
		req("a1000000000000000000000000000002", "api", model.KindHTTP, "GET", "/tie", "/tie", 1),
		req("b1000000000000000000000000000001", "api", model.KindHTTP, "GET", "/health", "", 1),
		req("b2000000000000000000000000000002", "api", model.KindHTTP, "GET", "/health", "/other", 2),
		req("b3000000000000000000000000000003", "api", model.KindHTTP, "GET", "/health", "", 3),
		req("b4000000000000000000000000000004", "api", model.KindHTTP, "GET", "/v2/health", "/health", 4),
		req("c1000000000000000000000000000001", "", model.KindHTTP, "GET", "/x", "", 1),
		req("c2000000000000000000000000000002", "api", model.KindHTTP, "GET", "/x", "", 2),
		req("c3000000000000000000000000000003", "", model.KindHTTP, "GET", "/x", "", 3),
		req("d1000000000000000000000000000001", "worker", model.KindJob, "process", "email.send", "", 1),
		req("d2000000000000000000000000000002", "worker", model.KindHTTP, "process", "email.send", "", 2),
		req("d3000000000000000000000000000003", "worker", model.KindJob, "process", "email.send", "", 3),
		req("e1000000000000000000000000000001", "api", "", "POST", "/k", "", 1),
		req("e2000000000000000000000000000002", "api", model.KindHTTP, "POST", "/k", "", 2),
		req("e3000000000000000000000000000003", "api", "", "POST", "/k", "", 3),
	}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, of string
		want     []string
	}{
		{"equal starts: the lower id is earlier", "a1000000000000000000000000000002", []string{"a1000000000000000000000000000001"}},
		{"equal starts: the higher id is not", "a1000000000000000000000000000001", []string{}},
		{"no route: the path, past another route", "b3000000000000000000000000000003", []string{"b1000000000000000000000000000001"}},
		{"a route pairs with the path of a request without one", "b4000000000000000000000000000004", []string{"b3000000000000000000000000000003", "b1000000000000000000000000000001"}},
		{"an empty service, past another service", "c3000000000000000000000000000003", []string{"c1000000000000000000000000000001"}},
		{"a job, past an HTTP request of its method and path", "d3000000000000000000000000000003", []string{"d1000000000000000000000000000001"}},
		{"an HTTP request never pairs with a job", "d2000000000000000000000000000002", []string{}},
		{"http after an empty kind", "e2000000000000000000000000000002", []string{"e1000000000000000000000000000001"}},
		{"an empty kind after http", "e3000000000000000000000000000003", []string{"e2000000000000000000000000000002", "e1000000000000000000000000000001"}},
	} {
		if got := pageIDs(getPage(t, h, "previous_of="+c.of)); !slices.Equal(got, c.want) {
			t.Errorf("%s: previous_of=%s lists %v, want %v", c.name, c.of[:8], got, c.want)
		}
	}
}

// TestPreviousOfWithBefore is REWYND-003 AC-3: with a before token, the older of the two positions
// applies, so no page lists the named request or anything newer than it, equal start times
// included; a page's own next_before walks on through the earlier runs.
func TestPreviousOfWithBefore(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	run := func(id string, start int64) model.Request {
		return model.Request{ID: id, TraceID: id, Service: "api", Kind: model.KindHTTP, Method: "GET", Path: "/r", Route: "/r",
			StatusCode: 200, StartedAt: seedBase + start*msNs, EndedAt: seedBase + start*msNs + msNs, DurationMs: 1}
	}
	const (
		r0, r1, r2 = "b0000000000000000000000000000000", "b1000000000000000000000000000001", "b2000000000000000000000000000002"
		m, x, n    = "b4000000000000000000000000000003", "b4000000000000000000000000000004", "b4000000000000000000000000000005" // one start
		newer      = "b5000000000000000000000000000006"
	)
	if err := f.st.WriteBatch(store.Batch{Requests: []model.Request{run(r0, 0), run(r1, 1), run(r2, 2), run(m, 4), run(x, 4), run(n, 4), run(newer, 5)}}); err != nil {
		t.Fatal(err)
	}
	at := func(start int64, id string) string {
		return url.QueryEscape(fmt.Sprintf("%d.%s", seedBase+start*msNs, id))
	}
	for _, c := range []struct {
		name, before string
		want         []string
	}{
		{"no token", "", []string{x, m, r2, r1, r0}},
		{"a token at a newer request", at(5, newer), []string{x, m, r2, r1, r0}},
		{"the furthest token", url.QueryEscape("9223372036854775807.ffff"), []string{x, m, r2, r1, r0}},
		{"a token at the named request", at(4, n), []string{x, m, r2, r1, r0}},
		{"a token at its start with a higher id", at(4, "b4000000000000000000000000000006"), []string{x, m, r2, r1, r0}},
		{"a token at its start with a lower id", at(4, x), []string{m, r2, r1, r0}},
		{"an older token", at(2, r2), []string{r1, r0}},
		{"a token older than every run", at(0, r0), []string{}},
	} {
		q := "previous_of=" + n
		if c.before != "" {
			q += "&before=" + c.before
		}
		if got := pageIDs(getPage(t, h, q)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	var walked []string
	q := "previous_of=" + n + "&limit=2"
	for range 5 {
		p := getPage(t, h, q)
		walked = append(walked, pageIDs(p)...)
		if p.NextBefore == nil {
			break
		}
		q = "previous_of=" + n + "&limit=2&before=" + url.QueryEscape(*p.NextBefore)
	}
	if !slices.Equal(walked, []string{x, m, r2, r1, r0}) {
		t.Errorf("paging by next_before walked %v", walked)
	}
}
