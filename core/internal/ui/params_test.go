package ui

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestEveryParameterIsValidated is AC-2 (NFR-009, threats T10 and T11): each parameter of
// Technical Design §6.1 with a valid value, each boundary and invalid values. A valid value
// answers 200; an invalid one 400 invalid-parameter naming the parameter, with a one-line reason
// and no stack trace.
func TestEveryParameterIsValidated(t *testing.T) {
	f := newFixture(t)
	f.opts.Capacity = 1000
	h := New(f.opts)
	// Services api, billing, gateway and worker; ingest_seq 1.
	seedRequests(t, f.st)
	// Limits count characters, not bytes.
	long := func(n int) string { return strings.Repeat("é", n) }
	services := func(n int) string {
		return strings.Repeat("service=api&", n-1) + "service=api"
	}
	token := func(q string) string {
		p := getPage(t, h, q)
		if p.NextBefore == nil {
			t.Fatalf("%s: no next page", q)
		}
		return url.QueryEscape(*p.NextBefore)
	}

	for _, c := range []struct {
		param   string
		valid   []string
		invalid []string
	}{
		{"status", []string{"status=2xx", "status=3xx", "status=4xx", "status=5xx"},
			[]string{"status=", "status=1xx", "status=6xx", "status=2XX", "status=500", "status=2xx&status=5xx", "status=%00"}},
		{"error", []string{"error=1"},
			[]string{"error=", "error=0", "error=true", "error=01", "error=1&error=1"}},
		{"slow", []string{"slow=1", "slow=500", "slow=600000", "slow=0500"},
			[]string{"slow=", "slow=0", "slow=600001", "slow=-1", "slow=+5", "slow=1.5", "slow=1e3", "slow=%205", "slow=99999999999999999999"}},
		{"q", []string{"q=", "q=users", "q=" + url.QueryEscape("%' OR 1=1 --"), "q=" + url.QueryEscape(long(200)), "q=bbbb", "q=" + url.QueryEscape(strings.Repeat("a", 200))},
			[]string{"q=" + url.QueryEscape(long(201)), "q=" + strings.Repeat("a", 201), "q=a%0Ab", "q=%ff", "q=a&q=b"}},
		{"service", []string{"service=api", "service=billing&service=gateway", services(50), "service=api&service=api"},
			[]string{"service=", services(51), "service=" + url.QueryEscape(long(257)), "service=nosuch", "service=API", "service=a%0Ab"}},
		{"kind", []string{"kind=http", "kind=job"},
			[]string{"kind=", "kind=HTTP", "kind=jobs", "kind=http&kind=job"}},
		{"method", []string{"method=GET", "method=OPTIONS", "method=" + strings.Repeat("Z", 16), "method=process", "method=" + url.QueryEscape(long(64))},
			[]string{"method=", "method=" + url.QueryEscape(long(65)), "method=GET%0D%0AX", "method=GET&method=POST"}},
		{"route", []string{"route=", "route=" + url.QueryEscape("/api/users/:id"), "route=" + url.QueryEscape(long(512))},
			[]string{"route=" + url.QueryEscape(long(513)), "route=%ff", "route=a&route=b"}},
		{"last", []string{"last=1", "last=100", "last=1000"},
			[]string{"last=", "last=0", "last=1001", "last=-3", "last=x"}},
		{"limit", []string{"limit=1", "limit=200", "limit=500"},
			[]string{"limit=", "limit=0", "limit=501", "limit=100000", "limit=-1", "limit=1.0", "limit=1&limit=2"}},
		{"before", []string{"limit=1&before=" + token("limit=1"), "limit=1&before=1761600002000000000.cccc", "before=-5.ab"},
			[]string{"before=", "before=x", "before=1761600002000000000", "before=1761600002000000000.CCCC", "before=17616.cccc.0",
				"before=1.cccc.1", "before=" + strings.Repeat("1", 20) + ".cccc", "before=1." + strings.Repeat("a", 33),
				"before=99999999999999999999.aa", "before=1.aa&before=1.aa"}},
		{"changed_since", []string{"changed_since=0", "changed_since=1", "changed_since=1&status=2xx"},
			[]string{"changed_since=", "changed_since=2", "changed_since=-1", "changed_since=x", "changed_since=0&limit=10",
				"changed_since=0&before=1.aa", "changed_since=0&changed_since=0"}},
	} {
		for _, q := range c.valid {
			if rec := send(h, "GET", "/api/v1/requests?"+q, nil, ""); rec.Code != http.StatusOK {
				t.Errorf("%s: valid %q answered %d: %s", c.param, q, rec.Code, rec.Body)
			}
		}
		for _, q := range c.invalid {
			rec := send(h, "GET", "/api/v1/requests?"+q, nil, "")
			p := decodeProblem(t, rec, http.StatusBadRequest, "invalid-parameter")
			if p["param"] != c.param {
				t.Errorf("%s: invalid %.60q names param %v", c.param, q, p["param"])
			}
			assertNoStack(t, q, rec.Body.String())
		}
	}
}

// TestRefusedQueryStrings: a parameter the endpoint does not take, and a malformed query, are
// refused on every endpoint that reads one, naming the parameter only when its name is plain.
func TestRefusedQueryStrings(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	for _, c := range []struct{ target, param string }{
		{"/api/v1/requests?path=/a", "path"},
		{"/api/v1/requests?Status=2xx", "Status"},
		{"/api/v1/requests?" + url.QueryEscape("<script>") + "=1", "query"},
		{"/api/v1/requests?" + strings.Repeat("x", 40) + "=1", "query"},
		{"/api/v1/requests?q=%zz", "query"},
		{"/api/v1/requests?a=1;b=2", "query"},
		{"/api/v1/requests/" + idOrders + "?limit=1", "limit"},
		{"/api/v1/requests/" + idOrders + "?format=CLI", "format"},
		{"/api/v1/requests/" + idOrders + "/export?format=cli", "format"},
		{"/api/v1/services?service=api", "service"},
	} {
		rec := send(h, "GET", c.target, nil, "")
		p := decodeProblem(t, rec, http.StatusBadRequest, "invalid-parameter")
		if p["param"] != c.param {
			t.Errorf("%s: param %v, want %s", c.target, p["param"], c.param)
		}
		assertNoStack(t, c.target, rec.Body.String())
	}
	// The path id: 4 to 32 lowercase hex characters (§6.1), on the detail and the export alike.
	for _, id := range []string{"abc", "aaaa0000000000000000000000000001a", "AAAA0000", "aaa-", "aaaa%2F00", "%E2%80%AE" + "aaaa"} {
		for _, suffix := range []string{"", "/export"} {
			rec := send(h, "GET", "/api/v1/requests/"+id+suffix, nil, "")
			if p := decodeProblem(t, rec, http.StatusBadRequest, "invalid-parameter"); p["param"] != "id" {
				t.Errorf("%s%s: param %v", id, suffix, p["param"])
			}
		}
	}
	for _, id := range []string{"aaaa", "aaaa0000000000000000000000000001", "0123456789abcdef"} {
		if rec := send(h, "GET", "/api/v1/requests/"+id, nil, ""); rec.Code == http.StatusBadRequest {
			t.Errorf("the valid id %s was refused: %s", id, rec.Body)
		}
	}
	golden(t, "invalid-parameter.json", send(h, "GET", "/api/v1/requests?limit=100000", nil, ""), f, "")
}

// assertNoStack fails when a refusal carries what a stack trace or a Go error leaks.
func assertNoStack(t *testing.T, what, body string) {
	t.Helper()
	for _, leak := range []string{"goroutine", ".go:", "panic", "runtime.", "strconv.", "sql:", "SQL"} {
		if strings.Contains(body, leak) {
			t.Errorf("%.60s: the refusal carries %q: %s", what, leak, body)
		}
	}
}

func TestPageTokenRoundTrips(t *testing.T) {
	for _, tok := range []pageToken{
		{},
		{remaining: 50},
	} {
		tok.StartedAt, tok.ID = -9223372036854775808, strings.Repeat("f", 32)
		s := tok.String()
		got, perr := parsePageToken(s)
		if perr != nil || got != tok || len(s) > maxBefore {
			t.Errorf("%s (%d characters) parsed as %+v, %v", s, len(s), got, perr)
		}
	}
	if _, perr := parsePageToken(fmt.Sprintf("1.aa.%d", 1_000_000_000)); perr == nil {
		t.Error("a 10-digit remaining count was accepted")
	}
}

// TestPreviousOfIsValidated is REWYND-003 AC-4 and threat T3 (core side): previous_of takes 4 to
// 32 lowercase hex characters naming exactly one recorded request, with only limit and before
// beside it. Anything else answers 400 invalid-parameter naming previous_of with one of its three
// reasons, never repeating the value, so no value reaches SQL but as a bound parameter of an id
// that passed the pattern; the route's own refusals of limit and before are unchanged.
func TestPreviousOfIsValidated(t *testing.T) {
	f := newFixture(t)
	h := New(f.opts)
	seedRequests(t, f.st)
	const twin = "dddd0000ffff0000000000000000000e" // shares dddd0000 with GET /health
	if err := f.st.WriteBatch(store.Batch{Requests: []model.Request{{ID: twin, TraceID: twin, Service: "gateway", Kind: model.KindHTTP,
		Method: "GET", Path: "/health", StatusCode: 200, StartedAt: seedBase - msNs}}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"previous_of=" + idHealth, "previous_of=" + idHealth[:9], "previous_of=bbbb", "previous_of=" + twin,
		"previous_of=" + idHealth + "&limit=1", "limit=500&previous_of=" + idHealth, "previous_of=" + idHealth + "&before=1.aa",
		"before=" + url.QueryEscape("9223372036854775807.ffff") + "&limit=1&previous_of=" + idHealth,
	} {
		if rec := send(h, "GET", "/api/v1/requests?"+q, nil, ""); rec.Code != http.StatusOK {
			t.Errorf("valid %q answered %d: %s", q, rec.Code, rec.Body)
		}
	}
	const (
		pattern = "previous_of must be 4 to 32 lowercase hexadecimal characters"
		one     = "previous_of must name one recorded request"
		filters = "previous_of cannot be combined with filters"
	)
	for q, reason := range map[string]string{
		"previous_of=" + url.QueryEscape("' OR 1=1"):           pattern,
		"previous_of=" + url.QueryEscape("' OR 1=1 --"):        pattern,
		"previous_of=" + strings.Repeat("ab", 32):              pattern, // 64 hex characters
		"previous_of=" + strings.ToUpper(idHealth):             pattern,
		"previous_of=DDDD0000":                                 pattern,
		"previous_of=":                                         pattern,
		"previous_of=ddd":                                      pattern,
		"previous_of=" + idHealth + "0":                        pattern, // 33 characters
		"previous_of=dddd%00":                                  pattern,
		"previous_of=dddd%2F..":                                pattern,
		"previous_of=0123abcd":                                 one, // no request
		"previous_of=ffff0000000000000000000000000001":         one,
		"previous_of=dddd":                                     one, // two requests
		"previous_of=dddd0000":                                 one,
		"previous_of=" + idHealth + "&previous_of=" + idHealth: "previous_of may be given only once",
	} {
		rec := send(h, "GET", "/api/v1/requests?"+q, nil, "")
		p := decodeProblem(t, rec, http.StatusBadRequest, "invalid-parameter")
		if p["param"] != "previous_of" || p["detail"] != reason {
			t.Errorf("%.60q: param %v, detail %q; want previous_of, %q", q, p["param"], p["detail"], reason)
		}
		if strings.Contains(rec.Body.String(), "OR 1=1") || strings.Contains(rec.Body.String(), "DDDD") {
			t.Errorf("%.60q: the refusal repeats the value: %s", q, rec.Body)
		}
		assertNoStack(t, q, rec.Body.String())
	}
	for _, filter := range []string{"status=5xx", "error=1", "slow=1", "q=health", "q=", "service=gateway", "entry_service=gateway",
		"kind=http", "method=GET", "route=" + url.QueryEscape("/health"), "route=", "last=1", "changed_since=0"} {
		for _, q := range []string{"previous_of=" + idHealth + "&" + filter, filter + "&limit=1&previous_of=" + idHealth} {
			rec := send(h, "GET", "/api/v1/requests?"+q, nil, "")
			if p := decodeProblem(t, rec, http.StatusBadRequest, "invalid-parameter"); p["param"] != "previous_of" || p["detail"] != filters {
				t.Errorf("%s: param %v, detail %q; want previous_of, %q", q, p["param"], p["detail"], filters)
			}
		}
	}
	for q, param := range map[string]string{
		"previous_of=" + idHealth + "&limit=0":        "limit",
		"previous_of=" + idHealth + "&before=x":       "before",
		"previous_of=" + idHealth + "&before=1.aa.5":  "before", // a token of a list capped by last
		"previous_of=" + idHealth + "&path=%2Fhealth": "path",
	} {
		if p := decodeProblem(t, send(h, "GET", "/api/v1/requests?"+q, nil, ""), http.StatusBadRequest, "invalid-parameter"); p["param"] != param {
			t.Errorf("%s: param %v, want %s", q, p["param"], param)
		}
	}
}
