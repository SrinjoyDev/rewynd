package store

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// baseListIDs is ListRequests' query at d72bf91 (store.go:144-178), kept as the oracle that the
// new ListOptions fields, at their zero values, leave results as they were.
func baseListIDs(t *testing.T, st *Store, opts ListOptions) []string {
	t.Helper()
	where, args := []string{}, []any{}
	switch opts.StatusClass {
	case "2xx":
		where = append(where, "status_code>=200 AND status_code<300")
	case "4xx":
		where = append(where, "status_code>=400 AND status_code<500")
	case "5xx":
		where = append(where, "status_code>=500")
	}
	if opts.HasError {
		where = append(where, "error=1")
	}
	if opts.PathLike != "" {
		where = append(where, "path LIKE ?")
		args = append(args, "%"+opts.PathLike+"%")
	}
	if opts.Slow {
		ms := opts.SlowMs
		if ms <= 0 {
			ms = 500
		}
		where = append(where, "duration_ms>=?")
		args = append(args, ms)
	}
	q := "SELECT id FROM requests"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 200
	}
	rows, err := st.db.Query(q+" ORDER BY started_at DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

// mixedBatch has every status class, both kinds, slow and fast requests and awkward paths.
func mixedBatch() Batch {
	var b Batch
	paths := []string{"/api/users", "/api/orders", "/50%", "/5000", "/a_b", "/axb", `/back\slash`, "/a%' OR 1=1 --/x", "/health", "/API/Users"}
	statuses := []int{200, 201, 302, 304, 400, 404, 500, 503, 0}
	for i := 0; i < 45; i++ {
		id := fmt.Sprintf("%032x", 0x6928a80f00+i)
		r := request(id, []string{"gateway", "billing", ""}[i%3], int64(1000+i*7))
		r.Path = paths[i%len(paths)]
		r.StatusCode = statuses[i%len(statuses)]
		r.Error = r.StatusCode >= 500 || i%11 == 0
		r.DurationMs = float64((i * 37) % 1200)
		r.Method = []string{"GET", "POST"}[i%2]
		if i%4 == 0 {
			r.Route = "/api/users/:id"
		}
		if r.StatusCode == 0 {
			r.Kind, r.Method, r.Path = model.KindJob, "process", "orders-queue"
		}
		b.Requests = append(b.Requests, r)
	}
	return b
}

// TestZeroValueOptionsKeepResults is AC-8: with every new field left at zero, ListRequests
// returns what the d72bf91 query returns, for every option set the CLI, TUI and MCP build.
func TestZeroValueOptionsKeepResults(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(mixedBatch()); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, status := range []string{"", "2xx", "4xx", "5xx"} {
		for _, path := range []string{"", "api", "users", "%", "_"} {
			for _, hasErr := range []bool{false, true} {
				for _, slow := range []struct {
					on bool
					ms float64
				}{{false, 0}, {true, 0}, {true, 300}} {
					for _, limit := range []int{0, 1, 5, 500} {
						opts := ListOptions{StatusClass: status, PathLike: path, HasError: hasErr, Slow: slow.on, SlowMs: slow.ms, Limit: limit}
						got, err := st.ListRequests(opts)
						if err != nil {
							t.Fatal(err)
						}
						if want := baseListIDs(t, st, opts); !slices.Equal(ids(got), want) {
							t.Fatalf("%+v: got %v, want %v", opts, ids(got), want)
						}
						n++
					}
				}
			}
		}
	}
	t.Logf("%d option sets match the d72bf91 query", n)
}

func listIDs(t *testing.T, st *Store, opts ListOptions) []string {
	t.Helper()
	opts.Limit = 1000
	got, err := st.ListRequests(opts)
	if err != nil {
		t.Fatalf("%+v: %v", opts, err)
	}
	return ids(got)
}

// TestStatusClassAndKind: 3xx is 300 to 399; "http" also matches rows without a kind, which
// readers show as HTTP; "job" matches jobs.
func TestStatusClassAndKind(t *testing.T) {
	st := newTestStore(t)
	b := Batch{Requests: []model.Request{
		request("ok", "api", 1), request("moved", "api", 2), request("notmod", "api", 3), request("bad", "api", 4),
	}}
	b.Requests[1].StatusCode, b.Requests[2].StatusCode, b.Requests[3].StatusCode = 302, 399, 400
	job := request("job", "worker", 5)
	job.Kind, job.StatusCode = model.KindJob, 0
	b.Requests = append(b.Requests, job)
	if err := st.WriteBatch(b); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO requests (id,trace_id,kind,method,path,status_code,started_at,ended_at,duration_ms)
		VALUES ('nokind','nokind',NULL,'GET','/',200,6,7,1), ('emptykind','emptykind','','GET','/',200,7,8,1)`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		opts ListOptions
		want []string
	}{
		{ListOptions{StatusClass: "3xx"}, []string{"notmod", "moved"}},
		{ListOptions{Kind: "job"}, []string{"job"}},
		{ListOptions{Kind: "http"}, []string{"emptykind", "nokind", "bad", "notmod", "moved", "ok"}},
		{ListOptions{Kind: "other"}, []string{}},
	} {
		if got := listIDs(t, st, c.opts); !slices.Equal(got, c.want) {
			t.Errorf("%+v = %v, want %v", c.opts, got, c.want)
		}
	}
}

// TestServiceFilters is AC-8 with agent-loop REQ-110 criteria 1, 2 and 6: InvolvesServices
// matches a request whose entry service or any span ran in a named service; EntryServices
// matches the entry service only; an unknown name gives an empty result.
func TestServiceFilters(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(threeTraces()); err != nil {
		t.Fatal(err)
	}
	const gw, bl, both = "aaaa0000000000000000000000000001", "bbbb0000000000000000000000000002", "cccc0000000000000000000000000003"
	for _, c := range []struct {
		opts ListOptions
		want []string
	}{
		{ListOptions{InvolvesServices: []string{"billing"}}, []string{both, bl}},
		{ListOptions{InvolvesServices: []string{"gateway"}}, []string{both, gw}},
		{ListOptions{InvolvesServices: []string{"gateway", "billing"}}, []string{both, bl, gw}},
		{ListOptions{EntryServices: []string{"billing"}}, []string{bl}},
		{ListOptions{EntryServices: []string{"gateway"}}, []string{both, gw}},
		{ListOptions{InvolvesServices: []string{"billing"}, StatusClass: "5xx"}, []string{bl}},
		{ListOptions{InvolvesServices: []string{"nosuch"}}, []string{}},
		{ListOptions{InvolvesServices: []string{"billing' OR '1'='1"}}, []string{}},
	} {
		if got := listIDs(t, st, c.opts); !slices.Equal(got, c.want) {
			t.Errorf("%+v = %v, want %v", c.opts, got, c.want)
		}
	}
	tooMany := make([]string, idsPerStatement+1)
	if _, err := st.ListRequests(ListOptions{InvolvesServices: tooMany}); err == nil {
		t.Fatal("a filter with more names than one statement carries succeeded, want an error")
	}
}

// TestSearchEscapesLikeWildcards is AC-8 (Technical Design threat T10): search text is matched
// literally, so q=%' OR 1=1 -- finds only a path containing that text.
func TestSearchEscapesLikeWildcards(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(mixedBatch()); err != nil {
		t.Fatal(err)
	}
	pathsOf := func(opts ListOptions) []string {
		got, err := st.ListRequests(ListOptions{Search: opts.Search, StatusClass: opts.StatusClass, Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		out := []string{}
		for _, r := range got {
			if !seen[r.Path] {
				seen[r.Path] = true
				out = append(out, r.Path)
			}
		}
		slices.Sort(out)
		return out
	}
	for search, want := range map[string][]string{
		"%' OR 1=1 --": {"/a%' OR 1=1 --/x"},
		"50%":          {"/50%"},
		"%":            {"/50%", "/a%' OR 1=1 --/x"},
		"a_b":          {"/a_b"},
		"_":            {"/a_b"},
		`\`:            {`/back\slash`},
		`\s`:           {`/back\slash`},
		"api/users":    {"/API/Users", "/api/users"}, // case-insensitive, as --path is
		"nothing":      {},
	} {
		if got := pathsOf(ListOptions{Search: search}); !slices.Equal(got, want) {
			t.Errorf("Search %q matched %q, want %q", search, got, want)
		}
	}
	// --path keeps its LIKE behaviour (TD-21): "50%" there matches every path starting "/50".
	got, err := st.ListRequests(ListOptions{PathLike: "50%", Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	for _, r := range got {
		paths[r.Path] = true
	}
	if !paths["/5000"] || !paths["/50%"] {
		t.Fatalf("PathLike 50%% matched %v, want /50%% and /5000 as before", paths)
	}
}

// TestSearchMatchesIDPrefix: hexadecimal search text of 4 to 32 characters also finds the
// request whose id starts with it, and composes with the other filters.
func TestSearchMatchesIDPrefix(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(mixedBatch()); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%032x", 0x6928a80f00+12) // status 304
	for search, want := range map[string]int{
		id:                  1,  // a full trace id
		id[:31]:             16, // ids 0..15 share their first 31 hex digits
		"0000":              45, // every id starts with zeros
		strings.ToUpper(id): 0,  // ids are lower case; upper case is only a path search
		id[:3]:              5,  // "000" is too short for an id prefix: only the /5000 paths match
	} {
		got, err := st.ListRequests(ListOptions{Search: search, Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != want {
			t.Errorf("Search %q found %d requests, want %d", search, len(got), want)
		}
	}
	if got := listIDs(t, st, ListOptions{Search: id, StatusClass: "3xx"}); !slices.Equal(got, []string{id}) {
		t.Errorf("id search with the matching status class = %v", got)
	}
	if got := listIDs(t, st, ListOptions{Search: id, StatusClass: "2xx"}); len(got) != 0 {
		t.Errorf("id search with another status class = %v, want none", got)
	}
}

// TestMethodAndRoute: Route matches the route, or the path when a request has no route, which
// is how stats keys endpoints.
func TestMethodAndRoute(t *testing.T) {
	st := newTestStore(t)
	a, b, c := request("a", "api", 1), request("b", "api", 2), request("c", "api", 3)
	a.Route, a.Path = "/api/users/:id", "/api/users/1"
	b.Path, b.Method = "/api/users/:id", "POST" // no route: the path is its endpoint
	c.Route, c.Path = "/other", "/api/users/:id"
	if err := st.WriteBatch(Batch{Requests: []model.Request{a, b, c}}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		opts ListOptions
		want []string
	}{
		{ListOptions{Route: "/api/users/:id"}, []string{"b", "a"}},
		{ListOptions{Route: "/api/users/:id", Method: "GET"}, []string{"a"}},
		{ListOptions{Method: "POST"}, []string{"b"}},
		{ListOptions{Route: "/other"}, []string{"c"}},
	} {
		if got := listIDs(t, st, x.opts); !slices.Equal(got, x.want) {
			t.Errorf("%+v = %v, want %v", x.opts, got, x.want)
		}
	}
}

// TestEnrichmentAcrossChunkBoundaries is AC-1's equivalence: grouped counts and N+1 flags of
// 501 and 1,001 requests, enriched idsPerStatement ids at a time, equal one unchunked pass.
func TestEnrichmentAcrossChunkBoundaries(t *testing.T) {
	for _, n := range []int{idsPerStatement + 1, 2*idsPerStatement + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			st := newTestStore(t)
			var b Batch
			norm := "SELECT * FROM posts WHERE user_id=?"
			for i := 0; i < n; i++ {
				id := fmt.Sprintf("%032x", i)
				b.Requests = append(b.Requests, request(id, "api", int64(i)))
				for q := 0; q < i%7; q++ { // 5 and 6 identical statements make an N+1
					b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("q%d-%s", q, id), RequestID: id, TraceID: id,
						Type: model.SpanDBQuery, Attributes: map[string]any{"db.statement": norm, "db.statement.norm": norm}})
				}
				for o := 0; o < i%3; o++ {
					b.Spans = append(b.Spans, model.Span{SpanID: fmt.Sprintf("o%d-%s", o, id), RequestID: id, TraceID: id, Type: model.SpanHTTPClient})
				}
				for l := 0; l < i%4; l++ {
					b.Logs = append(b.Logs, model.Log{ID: fmt.Sprintf("l%d-%s", l, id), RequestID: id})
				}
				if i%5 == 0 {
					b.Exceptions = append(b.Exceptions, model.Exception{ID: "e" + id, RequestID: id})
				}
			}
			if err := st.WriteBatch(b); err != nil {
				t.Fatal(err)
			}
			chunked, err := st.ListRequests(ListOptions{Limit: n})
			if err != nil {
				t.Fatal(err)
			}
			whole, _, err := st.listRows(ListOptions{}, n)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.enrichSummariesBy(whole, n); err != nil { // one statement per query
				t.Fatal(err)
			}
			if !reflect.DeepEqual(chunked, whole) {
				t.Fatal("chunked enrichment differs from one unchunked pass")
			}
			var flagged int
			for _, r := range chunked {
				flagged += len(r.Detections)
			}
			if flagged == 0 || chunked[n-1].Counts != (model.Counts{Exceptions: 1}) || chunked[0].Counts.Logs != (n-1)%4 {
				t.Fatalf("fixture lost its shape: %d N+1 flags, first %+v", flagged, chunked[0].Counts)
			}
		})
	}
}

// TestEndpoint is REWYND-003's endpoint rule (design §7.3, D-202): EndpointOf reads a request's
// endpoint and position by its exact id, and the Endpoint filter lists the requests of that
// endpoint: the same entry service (none is the empty one), kind (none or empty is HTTP), method,
// and route, or path when there is no route. Its values are bound, never SQL.
func TestEndpoint(t *testing.T) {
	st := newTestStore(t)
	run := func(id, service, kind, method, path, route string, start int64) model.Request {
		r := request(id, service, start)
		r.Kind, r.Method, r.Path, r.Route = kind, method, path, route
		return r
	}
	if err := st.WriteBatch(Batch{Requests: []model.Request{
		run("h1", "shop", model.KindHTTP, "POST", "/api/orders", "/api/orders", 1),
		run("h2", "shop", model.KindHTTP, "POST", "/api/orders", "/api/orders", 2),
		run("othersvc", "api", model.KindHTTP, "POST", "/api/orders", "/api/orders", 3),
		run("othermethod", "shop", model.KindHTTP, "GET", "/api/orders", "/api/orders", 4),
		run("job", "shop", model.KindJob, "POST", "/api/orders", "", 5),
		run("noroute", "shop", model.KindHTTP, "POST", "/api/orders", "", 6),
		run("otherroute", "shop", model.KindHTTP, "POST", "/api/orders", "/api/orders/:id", 7),
		run("emptykind", "shop", "", "POST", "/api/orders", "/api/orders", 9),
		run("emptysvc", "", model.KindHTTP, "GET", "/x", "", 11),
		run("inject", "shop", model.KindHTTP, "POST", "/a", "' OR 1=1 --", 12),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO requests (id,trace_id,service,kind,method,path,route,status_code,started_at,ended_at,duration_ms)
		VALUES ('nullkind','nullkind','shop',NULL,'POST','/api/orders',NULL,200,8,9,1), ('nullsvc','nullsvc',NULL,'http','GET','/x',NULL,200,10,11,1)`); err != nil {
		t.Fatal(err)
	}
	orders := Endpoint{Service: "shop", Kind: model.KindHTTP, Method: "POST", Route: "/api/orders"}
	for id, want := range map[string]Endpoint{
		"h1":       orders,
		"noroute":  orders,
		"nullkind": orders,
		"job":      {Service: "shop", Kind: model.KindJob, Method: "POST", Route: "/api/orders"},
		"nullsvc":  {Kind: model.KindHTTP, Method: "GET", Route: "/x"},
	} {
		e, at, err := st.EndpointOf(id)
		if err != nil || e != want || at.ID != id {
			t.Errorf("EndpointOf(%s) = %+v at %+v, %v; want %+v", id, e, at, err, want)
		}
	}
	if _, at, _ := st.EndpointOf("noroute"); at != (Cursor{StartedAt: 6, ID: "noroute"}) {
		t.Errorf("EndpointOf(noroute) is at %+v, want its start 6", at)
	}
	for _, id := range []string{"nosuch", "h", "' OR 1=1 --"} {
		if _, _, err := st.EndpointOf(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("EndpointOf(%q): %v, want ErrNotFound: an exact id only", id, err)
		}
	}
	for _, c := range []struct {
		name string
		opts ListOptions
		want []string
	}{
		{"one endpoint, empty and missing kinds as HTTP, no route as the path", ListOptions{Endpoint: &orders}, []string{"emptykind", "nullkind", "noroute", "h2", "h1"}},
		{"before a position", ListOptions{Endpoint: &orders, Before: &Cursor{StartedAt: 6, ID: "noroute"}}, []string{"h2", "h1"}},
		{"a job never pairs with HTTP", ListOptions{Endpoint: &Endpoint{"shop", model.KindJob, "POST", "/api/orders"}}, []string{"job"}},
		{"no service", ListOptions{Endpoint: &Endpoint{"", model.KindHTTP, "GET", "/x"}}, []string{"emptysvc", "nullsvc"}},
		{"injected text is a value", ListOptions{Endpoint: &Endpoint{"shop", model.KindHTTP, "POST", "' OR 1=1 --"}}, []string{"inject"}},
		{"an injected service matches nothing", ListOptions{Endpoint: &Endpoint{"shop' OR '1'='1", model.KindHTTP, "POST", "/api/orders"}}, []string{}},
		{"an injected kind matches nothing", ListOptions{Endpoint: &Endpoint{"shop", "http' OR '1'='1", "POST", "/api/orders"}}, []string{}},
	} {
		if got := listIDs(t, st, c.opts); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestEndpointIsTheLoadViewsWithKind: over mixedBatch, every request's endpoint lists exactly the
// requests the load view groups with it (stats' service, method and route or else path), of its
// kind, newest first.
func TestEndpointIsTheLoadViewsWithKind(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(mixedBatch()); err != nil {
		t.Fatal(err)
	}
	all, err := st.ListRequests(ListOptions{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	key := func(r model.Request) Endpoint {
		route := r.Route
		if route == "" {
			route = r.Path
		}
		return Endpoint{r.Service, r.Kind, r.Method, route}
	}
	groups := map[Endpoint]int{}
	for _, r := range all {
		e, at, err := st.EndpointOf(r.ID)
		if err != nil || e != key(r) || at != (Cursor{StartedAt: r.StartedAt, ID: r.ID}) {
			t.Fatalf("EndpointOf(%s) = %+v at %+v, %v; want %+v at its start", r.ID, e, at, err, key(r))
		}
		want := []string{}
		for _, o := range all {
			if key(o) == e {
				want = append(want, o.ID)
			}
		}
		if got := listIDs(t, st, ListOptions{Endpoint: &e}); !slices.Equal(got, want) {
			t.Errorf("%+v lists %v, want %v", e, got, want)
		}
		groups[e]++
	}
	if len(groups) < 10 || len(groups) == len(all) {
		t.Fatalf("mixedBatch makes %d endpoints of %d requests; want several, some shared", len(groups), len(all))
	}
}

// TestEndpointPageReadsTheListOrderFromThePosition is threat T4's bound: a page of one endpoint
// before a position, previous_of's query, reads the list order's index from that position and
// stops at its limit, with no sort of the older rows, whatever the limit.
func TestEndpointPageReadsTheListOrderFromThePosition(t *testing.T) {
	st := newTestStore(t)
	o := ListOptions{Endpoint: &Endpoint{"shop", model.KindHTTP, "POST", "/api/orders"}, Before: &Cursor{StartedAt: 9, ID: "h9"}}
	where, args, err := o.filter()
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{1, 2, 201, 501} {
		rows, err := st.db.Query("EXPLAIN QUERY PLAN "+listQuery(where), append(args, limit)...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		if want := "SEARCH requests USING INDEX idx_requests_started_id ((started_at,id)<(?,?))"; !slices.Equal(plan, []string{want}) {
			t.Errorf("limit %d: plan %q, want only %q", limit, plan, want)
		}
	}
}
