package ui

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestHostGuardRefusesEveryOtherHost is AC-4 and threat T1 at the guard: a Host that is not one
// of the dashboard's own addresses, as a domain rebound to 127.0.0.1 sends, gets 403 with no data.
func TestHostGuardRefusesEveryOtherHost(t *testing.T) {
	for _, tc := range []struct {
		uiAddr  string
		allowed []string
		refused []string
	}{
		{
			uiAddr:  "127.0.0.1:4319",
			allowed: []string{"127.0.0.1:4319", "localhost:4319", "LOCALHOST:4319", "[::1]:4319"},
			refused: []string{
				"attacker.example:4319", "attacker.example", "127.0.0.1.nip.io:4319", "localhost.:4319",
				"127.0.0.1:4320", "localhost:3000", "127.0.0.1", "localhost", "[::1]", "0.0.0.0:4319",
				"127.0.0.2:4319", "192.168.1.20:4319", "",
			},
		},
		{
			// Bound elsewhere, the dashboard also answers its own address, and only on its port.
			uiAddr:  "127.0.0.2:5999",
			allowed: []string{"127.0.0.2:5999", "127.0.0.1:5999", "localhost:5999", "[::1]:5999"},
			refused: []string{"127.0.0.2:4319", "127.0.0.1:4319", "attacker.example:5999"},
		},
	} {
		f := newFixture(t)
		f.opts.UIAddr = tc.uiAddr
		h := newServer(f.opts).hostGuard(ok)
		for _, host := range tc.allowed {
			if rec := send(h, "GET", "/api/v1/head", http.Header{"Host": {host}}, ""); rec.Code != http.StatusOK {
				t.Errorf("bound to %s, Host %q: status %d, want 200", tc.uiAddr, host, rec.Code)
			}
		}
		for _, host := range tc.refused {
			rec := send(h, "GET", "/api/v1/head", http.Header{"Host": {host}}, "")
			if rec.Code != http.StatusForbidden {
				t.Errorf("bound to %s, Host %q: status %d, want 403", tc.uiAddr, host, rec.Code)
				continue
			}
			decodeProblem(t, rec, http.StatusForbidden, "forbidden")
		}
	}
}

// TestHostGuardCoversPagesAssetsAndAPI is AC-4 through the whole handler: hostGuard runs before
// routing, so the shell, an asset and the API all refuse a foreign Host and serve the dashboard's.
func TestHostGuardCoversPagesAssetsAndAPI(t *testing.T) {
	h := New(newFixture(t).opts)
	for _, path := range []string{"/", "/api/v1/head", "/assets/x", "/api/v1/meta", "/requests/6928a80f", "/load"} {
		rec := send(h, "GET", path, http.Header{"Host": {"attacker.example:4319"}}, "")
		decodeProblem(t, rec, http.StatusForbidden, "forbidden")
		if strings.Contains(rec.Body.String(), "rewynd test shell") || strings.Contains(rec.Body.String(), "db_id") {
			t.Errorf("%s: the refusal carries dashboard data: %s", path, rec.Body)
		}
		for _, host := range []string{"localhost:4319", "127.0.0.1:4319", "[::1]:4319"} {
			if rec := send(h, "GET", path, http.Header{"Host": {host}}, ""); rec.Code != http.StatusOK {
				t.Errorf("%s with Host %q: status %d, want 200; body %s", path, host, rec.Code, rec.Body)
			}
		}
	}
}

// TestAPIGuardRefusesOtherSites is AC-5 and threat T2 at the guard: on /api/*, an Origin other
// than the dashboard's, a same-site or cross-site fetch, and every preflight get 403.
func TestAPIGuardRefusesOtherSites(t *testing.T) {
	h := newServer(newFixture(t).opts).apiGuard(ok)
	refused := []struct {
		name   string
		method string
		header http.Header
	}{
		{"another site's origin", "GET", http.Header{"Origin": {"https://attacker.example"}}},
		{"a page on another local port", "GET", http.Header{"Origin": {"http://localhost:3000"}}},
		{"another port of 127.0.0.1", "GET", http.Header{"Origin": {"http://127.0.0.1:3000"}}},
		{"https on the dashboard's address", "GET", http.Header{"Origin": {"https://127.0.0.1:4319"}}},
		{"a look-alike origin", "GET", http.Header{"Origin": {"http://127.0.0.1:4319.attacker.example"}}},
		{"an opaque origin", "GET", http.Header{"Origin": {"null"}}},
		{"an empty origin", "GET", http.Header{"Origin": {""}}},
		{"a same-site fetch", "GET", http.Header{"Sec-Fetch-Site": {"same-site"}}},
		{"a cross-site fetch", "GET", http.Header{"Sec-Fetch-Site": {"cross-site"}}},
		{"same-site with the dashboard's origin", "GET", http.Header{"Origin": {"http://127.0.0.1:4319"}, "Sec-Fetch-Site": {"same-site"}}},
		{"a preflight", "OPTIONS", http.Header{"Origin": {"https://attacker.example"}, "Access-Control-Request-Method": {"POST"}}},
		{"a bare OPTIONS", "OPTIONS", nil},
	}
	for _, tc := range refused {
		rec := send(h, tc.method, "/api/v1/head", tc.header, "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", tc.name, rec.Code)
			continue
		}
		decodeProblem(t, rec, http.StatusForbidden, "forbidden")
	}
	allowed := []struct {
		name   string
		path   string
		header http.Header
	}{
		{"a client that is not a browser", "/api/v1/head", nil},
		{"the dashboard's own fetch", "/api/v1/head", http.Header{"Origin": {"http://127.0.0.1:4319"}, "Sec-Fetch-Site": {"same-origin"}}},
		{"the address bar", "/api/v1/meta", http.Header{"Sec-Fetch-Site": {"none"}}},
		{"the dashboard opened as localhost", "/api/v1/head", http.Header{"Host": {"localhost:4319"}, "Origin": {"http://localhost:4319"}, "Sec-Fetch-Site": {"same-origin"}}},
		// The shell holds no data, and a deep link clicked in a chat app is a cross-site navigation.
		{"a cross-site navigation to the shell", "/requests/6928a80f", http.Header{"Sec-Fetch-Site": {"cross-site"}, "Origin": {"https://chat.example"}}},
		{"an asset", "/assets/x", http.Header{"Sec-Fetch-Site": {"cross-site"}}},
	}
	for _, tc := range allowed {
		if rec := send(h, "GET", tc.path, tc.header, ""); rec.Code != http.StatusOK {
			t.Errorf("%s: status %d, want 200", tc.name, rec.Code)
		}
	}
}

// TestNoResponseGrantsCrossOriginAccess is AC-5 (NFR-003) through the whole handler: no answer,
// to any method, origin or path, carries an Access-Control-Allow-* header, and OPTIONS is 403.
func TestNoResponseGrantsCrossOriginAccess(t *testing.T) {
	h := New(newFixture(t).opts)
	for _, path := range []string{"/", "/api/v1/meta", "/api/v1/head", "/assets/x", "/api/v1/nothing"} {
		for _, method := range []string{"GET", "HEAD", "OPTIONS", "POST", "DELETE", "PUT"} {
			for _, origin := range []string{"", "https://attacker.example", "http://localhost:3000", "http://127.0.0.1:4319"} {
				header := http.Header{"Access-Control-Request-Method": {"POST"}, "Access-Control-Request-Headers": {"x-rewynd-token"}}
				if origin != "" {
					header["Origin"] = []string{origin}
				}
				rec := send(h, method, path, header, "")
				for k := range rec.Header() {
					if strings.HasPrefix(strings.ToLower(k), "access-control-") {
						t.Errorf("%s %s from %q: response carries %s", method, path, origin, k)
					}
				}
				if method == "OPTIONS" && strings.HasPrefix(path, "/api/") && rec.Code != http.StatusForbidden {
					t.Errorf("OPTIONS %s from %q: status %d, want 403", path, origin, rec.Code)
				}
			}
		}
	}
}

// TestComparisonSitsBehindTheGuards is REWYND-003 AC-5 and threat T2 (NFR-210.1): the comparison
// page and previous_of sit behind the existing middleware in its existing order. A foreign Host
// gets 403 on both; the API refuses another local page's Origin, a same-site fetch and a
// preflight; the page answers the shell with exactly the headers /requests/{id} carries, CSP,
// frame-ancestors 'none' and X-Frame-Options DENY included, also to a link clicked in another
// site; and no answer grants cross-origin access.
func TestComparisonSitsBehindTheGuards(t *testing.T) {
	f := newFixture(t)
	seedRequests(t, f.st)
	h := New(f.opts)
	previous := "/api/v1/requests?previous_of=" + idHealth + "&limit=1"
	noCORS := func(what string, rec *httptest.ResponseRecorder) {
		for k := range rec.Header() {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("%s: the answer carries %s", what, k)
			}
		}
	}
	for _, path := range []string{"/compare/a/b", previous} {
		rec := send(h, "GET", path, http.Header{"Host": {"evil.example"}}, "")
		decodeProblem(t, rec, http.StatusForbidden, "forbidden")
		if body := rec.Body.String(); strings.Contains(body, "rewynd test shell") || strings.Contains(body, "items") {
			t.Errorf("%s with Host evil.example: the refusal carries dashboard data: %s", path, body)
		}
		noCORS(path+" with Host evil.example", rec)
	}
	for name, tc := range map[string]struct {
		method string
		header http.Header
	}{
		"a page on another local port": {"GET", http.Header{"Origin": {"http://localhost:3000"}}},
		"a same-site fetch":            {"GET", http.Header{"Sec-Fetch-Site": {"same-site"}}},
		"a cross-site fetch":           {"GET", http.Header{"Sec-Fetch-Site": {"cross-site"}, "Origin": {"https://attacker.example"}}},
		"a preflight":                  {"OPTIONS", http.Header{"Origin": {"http://localhost:3000"}, "Access-Control-Request-Method": {"GET"}}},
	} {
		rec := send(h, tc.method, previous, tc.header, "")
		decodeProblem(t, rec, http.StatusForbidden, "forbidden")
		noCORS(name, rec)
	}
	own := send(h, "GET", previous, http.Header{"Origin": {"http://127.0.0.1:4319"}, "Sec-Fetch-Site": {"same-origin"}}, "")
	if own.Code != http.StatusOK || own.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(own.Body.String(), `{"api_version":1,"items":`) {
		t.Errorf("the dashboard's own previous_of: %d %v %s", own.Code, own.Header(), own.Body)
	}
	noCORS("the dashboard's own previous_of", own)

	for name, header := range map[string]http.Header{
		"the address bar":                   nil,
		"a link clicked in another site":    {"Sec-Fetch-Site": {"cross-site"}, "Origin": {"https://chat.example"}},
		"the dashboard opened as localhost": {"Host": {"localhost:4319"}},
	} {
		page, detail := send(h, "GET", "/compare/a/b", header, ""), send(h, "GET", "/requests/"+idHealth[:8], header, "")
		if page.Code != http.StatusOK || page.Body.String() != "<!doctype html><title>rewynd test shell</title>\n" {
			t.Errorf("%s: GET /compare/a/b = %d %q, want 200 and the shell", name, page.Code, page.Body)
		}
		if !maps.EqualFunc(page.Header(), detail.Header(), slices.Equal) {
			t.Errorf("%s: GET /compare/a/b headers %v, want those of /requests/{id}: %v", name, page.Header(), detail.Header())
		}
		if got := page.Header().Get("Content-Security-Policy"); got != csp || !strings.Contains(got, "frame-ancestors 'none'") {
			t.Errorf("%s: CSP %q", name, got)
		}
		if got := page.Header().Values("X-Frame-Options"); len(got) != 1 || got[0] != "DENY" {
			t.Errorf("%s: X-Frame-Options %q, want DENY", name, got)
		}
		noCORS(name, page)
	}
}

// TestMutationGuardRefusesForgedRequests is AC-6 and threat T3 at the guard: a cross-origin form
// post, a no-cors fetch, and a same-origin request without the token get 403; a text/plain body
// 415; a body over 4 KiB 413; the dashboard's own request goes through.
func TestMutationGuardRefusesForgedRequests(t *testing.T) {
	s := newServer(newFixture(t).opts)
	h := s.mutationGuard(ok)
	own := func(extra http.Header) http.Header {
		hd := http.Header{
			"Origin":         {"http://127.0.0.1:4319"},
			"Sec-Fetch-Site": {"same-origin"},
			"Content-Type":   {"application/json"},
			"X-Rewynd-Token": {s.token},
		}
		for k, v := range extra {
			if v == nil {
				delete(hd, k)
			} else {
				hd[k] = v
			}
		}
		return hd
	}
	big := `{"pad":"` + strings.Repeat("x", 4<<10) + `"}`
	for _, tc := range []struct {
		name   string
		method string
		header http.Header
		body   string
		status int
		slug   string
	}{
		{"a cross-origin form post", "POST", http.Header{
			"Origin": {"https://attacker.example"}, "Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-Mode": {"navigate"},
			"Content-Type": {"application/x-www-form-urlencoded"},
		}, "a=1", 403, "forbidden"},
		{"a no-cors fetch from another local port", "POST", http.Header{
			"Origin": {"http://localhost:3000"}, "Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"no-cors"},
			"Content-Type": {"text/plain;charset=UTF-8"},
		}, "{}", 403, "forbidden"},
		{"a same-origin request without the token", "POST", own(http.Header{"X-Rewynd-Token": nil}), "{}", 403, "forbidden"},
		{"a same-origin request with a wrong token", "POST", own(http.Header{"X-Rewynd-Token": {strings.Repeat("0", 64)}}), "{}", 403, "forbidden"},
		{"the token's prefix", "POST", own(http.Header{"X-Rewynd-Token": {s.token[:32]}}), "{}", 403, "forbidden"},
		{"the token without an Origin", "POST", own(http.Header{"Origin": nil, "Sec-Fetch-Site": nil}), "{}", 403, "forbidden"},
		{"the token from another origin", "POST", own(http.Header{"Origin": {"http://localhost:3000"}, "Sec-Fetch-Site": nil}), "{}", 403, "forbidden"},
		{"the token, but cross-site", "POST", own(http.Header{"Sec-Fetch-Site": {"cross-site"}}), "{}", 403, "forbidden"},
		{"a delete without the token", "DELETE", own(http.Header{"X-Rewynd-Token": nil, "Content-Type": nil}), "", 403, "forbidden"},
		{"a text/plain body", "POST", own(http.Header{"Content-Type": {"text/plain"}}), "{}", 415, "unsupported-media-type"},
		{"a form body", "POST", own(http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}), "a=1", 415, "unsupported-media-type"},
		{"no content type", "POST", own(http.Header{"Content-Type": nil}), "{}", 415, "unsupported-media-type"},
		{"a body over 4 KiB", "POST", own(nil), big, 413, "too-large"},
	} {
		rec := send(h, tc.method, "/api/v1/test", tc.header, tc.body)
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.status)
			continue
		}
		decodeProblem(t, rec, tc.status, tc.slug)
	}

	// A body over 4 KiB sent without a declared length is refused too, and the handler never runs.
	req := ownRequest(t, s, strings.NewReader(big))
	req.ContentLength = -1
	rec := serve(h, req)
	decodeProblem(t, rec, 413, "too-large")

	for _, tc := range []struct {
		name   string
		method string
		header http.Header
		body   string
	}{
		{"the dashboard's own request", "POST", own(nil), `{"name":"before"}`},
		{"JSON with a charset", "POST", own(http.Header{"Content-Type": {"application/json; charset=utf-8"}}), "{}"},
		{"a body of exactly 4 KiB", "POST", own(nil), `"` + strings.Repeat("x", 4<<10-2) + `"`},
		{"the dashboard's own delete", "DELETE", own(http.Header{"Content-Type": nil}), ""},
		{"a GET needs no token", "GET", nil, ""},
	} {
		rec := send(h, tc.method, "/api/v1/test", tc.header, tc.body)
		if rec.Code != http.StatusOK || rec.Body.String() != "ok:"+tc.body {
			t.Errorf("%s: status %d, body %.40q; want 200 and the body passed on", tc.name, rec.Code, rec.Body)
		}
	}
}

// TestMutationGuardBehindTheDashboard is AC-6 through the whole handler, with a test POST route:
// the dashboard's own request, with the token its page reads from meta, is the only one accepted.
func TestMutationGuardBehindTheDashboard(t *testing.T) {
	cleared := 0
	h := withRoutes(newFixture(t).opts, func(_ *server, mux *http.ServeMux) {
		mux.HandleFunc("POST /api/v1/test-clear", func(w http.ResponseWriter, _ *http.Request) {
			cleared++
			writeJSON(w, map[string]any{"api_version": 1, "cleared": true})
		})
	})
	var meta struct{ Token string }
	if err := json.Unmarshal(send(h, "GET", "/api/v1/meta", nil, "").Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	own := http.Header{
		"Origin": {"http://127.0.0.1:4319"}, "Sec-Fetch-Site": {"same-origin"},
		"Content-Type": {"application/json"}, "X-Rewynd-Token": {meta.Token},
	}
	for _, tc := range []struct {
		name   string
		header http.Header
		body   string
		status int
	}{
		{"a cross-origin form post", http.Header{"Origin": {"https://attacker.example"}, "Sec-Fetch-Site": {"cross-site"}, "Content-Type": {"application/x-www-form-urlencoded"}}, "a=1", 403},
		{"a no-cors fetch", http.Header{"Origin": {"http://localhost:3000"}, "Sec-Fetch-Site": {"same-site"}, "Sec-Fetch-Mode": {"no-cors"}, "Content-Type": {"text/plain"}}, "{}", 403},
		{"a same-origin request without the token", http.Header{"Origin": {"http://127.0.0.1:4319"}, "Sec-Fetch-Site": {"same-origin"}, "Content-Type": {"application/json"}}, "{}", 403},
		{"a text/plain body", with(own, "Content-Type", "text/plain"), "{}", 415},
		{"a body over 4 KiB", own, `"` + strings.Repeat("x", 4<<10) + `"`, 413},
	} {
		if rec := send(h, "POST", "/api/v1/test-clear", tc.header, tc.body); rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.status)
		}
	}
	if cleared != 0 {
		t.Fatalf("a refused request reached the handler %d times", cleared)
	}
	if rec := send(h, "POST", "/api/v1/test-clear", own, "{}"); rec.Code != http.StatusOK || cleared != 1 {
		t.Fatalf("the dashboard's own request: status %d, handled %d times; want 200 once", rec.Code, cleared)
	}
	// A GET never changes state: the route answers POST only.
	if rec := send(h, "GET", "/api/v1/test-clear", nil, ""); rec.Code != http.StatusMethodNotAllowed || cleared != 1 {
		t.Fatalf("GET: status %d, handled %d times; want 405 and no change", rec.Code, cleared)
	}
}

// TestTokenIsPerProcessAndOnlyInMeta is AC-6 and threat T14: every dashboard gets its own 64-hex
// token, and no response but GET /api/v1/meta's body carries it, in a header or a body.
func TestTokenIsPerProcessAndOnlyInMeta(t *testing.T) {
	f := newFixture(t)
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	first, second := newServer(f.opts), newServer(f.opts)
	if !hex64.MatchString(first.token) || !hex64.MatchString(second.token) || first.token == second.token {
		t.Fatalf("tokens %q and %q: want two different 64-hex tokens", first.token, second.token)
	}

	s := newServer(f.opts)
	mux := s.routes()
	h := s.handler(mux)
	rec := send(h, "GET", "/api/v1/meta", nil, "")
	if !strings.Contains(rec.Body.String(), `"token":"`+s.token+`"`) {
		t.Fatalf("meta does not return the token: %s", rec.Body)
	}
	for _, r := range []struct {
		method, path string
		header       http.Header
	}{
		{"GET", "/", nil}, {"GET", "/load", nil}, {"GET", "/requests/abcd", nil}, {"GET", "/assets/x", nil},
		{"GET", "/api/v1/head", nil}, {"GET", "/api/v1/nothing", nil}, {"GET", "/assets/missing", nil},
		{"GET", "/api/v1/head", http.Header{"Host": {"attacker.example:4319"}}},
		{"GET", "/api/v1/meta", http.Header{"Origin": {"https://attacker.example"}}},
		{"OPTIONS", "/api/v1/meta", nil},
		{"POST", "/api/v1/meta", http.Header{"Origin": {"http://127.0.0.1:4319"}, "Content-Type": {"application/json"}}},
	} {
		rec := send(h, r.method, r.path, r.header, "")
		if strings.Contains(rec.Body.String(), s.token) {
			t.Errorf("%s %s %v: the body carries the token", r.method, r.path, r.header)
		}
		for k, v := range rec.Header() {
			if strings.Contains(strings.Join(v, " "), s.token) {
				t.Errorf("%s %s: header %s carries the token", r.method, r.path, k)
			}
		}
	}
	if strings.Contains(f.stderr.String(), s.token) {
		t.Errorf("the core's stderr carries the token: %s", f.stderr)
	}
}

// TestEveryResponseCarriesTheSecurityHeaders is AC-7: the shell, assets, API answers, refusals,
// errors, a recovered panic and a store failure all carry NFR-005's CSP with Trusted Types and
// the other headers, and every API answer is no-store.
func TestEveryResponseCarriesTheSecurityHeaders(t *testing.T) {
	f := newFixture(t)
	h := withRoutes(f.opts, func(s *server, mux *http.ServeMux) {
		mux.HandleFunc("GET /api/v1/test-panic", func(http.ResponseWriter, *http.Request) { panic("boom") })
		mux.HandleFunc("POST /api/v1/test-post", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]int{"api_version": 1}) })
	})
	broken := newFixture(t)
	broken.st.Close()
	unavailable := New(broken.opts)

	var token struct{ Token string }
	_ = json.Unmarshal(send(h, "GET", "/api/v1/meta", nil, "").Body.Bytes(), &token)
	own := http.Header{"Origin": {"http://127.0.0.1:4319"}, "Content-Type": {"application/json"}, "X-Rewynd-Token": {token.Token}}

	want := map[string]string{
		"Content-Security-Policy":      "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; require-trusted-types-for 'script'",
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
		"X-Frame-Options":              "DENY",
		"Cross-Origin-Opener-Policy":   "same-origin",
		"Cross-Origin-Resource-Policy": "same-origin",
	}
	for _, tc := range []struct {
		name   string
		h      http.Handler
		method string
		path   string
		header http.Header
		body   string
		status int
	}{
		{"the shell", h, "GET", "/", nil, "", 200},
		{"a deep link", h, "GET", "/requests/6928a80f", nil, "", 200},
		{"the load view", h, "GET", "/load", nil, "", 200},
		{"an asset", h, "GET", "/assets/app-1234.js", nil, "", 200},
		{"a missing asset", h, "GET", "/assets/nope.js", nil, "", 404},
		{"an unknown page", h, "GET", "/nothing", nil, "", 404},
		{"meta", h, "GET", "/api/v1/meta", nil, "", 200},
		{"head", h, "GET", "/api/v1/head", nil, "", 200},
		{"HEAD of head", h, "HEAD", "/api/v1/head", nil, "", 200},
		{"an unknown API path", h, "GET", "/api/v1/nothing", nil, "", 404},
		{"a wrong method", h, "PUT", "/api/v1/head", nil, "", 405},
		{"a foreign Host", h, "GET", "/api/v1/head", http.Header{"Host": {"attacker.example:4319"}}, "", 403},
		{"a foreign Host on the shell", h, "GET", "/", http.Header{"Host": {"attacker.example:4319"}}, "", 403},
		{"a foreign Origin", h, "GET", "/api/v1/head", http.Header{"Origin": {"https://attacker.example"}}, "", 403},
		{"a preflight", h, "OPTIONS", "/api/v1/head", nil, "", 403},
		{"a forged post", h, "POST", "/api/v1/test-post", http.Header{"Origin": {"http://127.0.0.1:4319"}, "Content-Type": {"application/json"}}, "{}", 403},
		{"a text/plain post", h, "POST", "/api/v1/test-post", with(own, "Content-Type", "text/plain"), "{}", 415},
		{"a post too large", h, "POST", "/api/v1/test-post", own, strings.Repeat(" ", 5000), 413},
		{"the dashboard's own post", h, "POST", "/api/v1/test-post", own, "{}", 200},
		{"a recovered panic", h, "GET", "/api/v1/test-panic", nil, "", 500},
		{"an unreadable store, head", unavailable, "GET", "/api/v1/head", nil, "", 503},
		{"an unreadable store, meta", unavailable, "GET", "/api/v1/meta", nil, "", 503},
	} {
		rec := send(tc.h, tc.method, tc.path, tc.header, tc.body)
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.status)
		}
		for k, v := range want {
			if got := rec.Header().Values(k); len(got) != 1 || got[0] != v {
				t.Errorf("%s: %s = %q, want %q", tc.name, k, got, v)
			}
		}
		if strings.HasPrefix(tc.path, "/api/") || tc.path == "/" || tc.path == "/load" || strings.HasPrefix(tc.path, "/requests/") {
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s: Cache-Control = %q, want no-store", tc.name, got)
			}
		}
	}
}

// ownRequest is the dashboard's own POST to the test route, with body.
func ownRequest(t *testing.T, s *server, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequest("POST", "http://"+testUIAddr+"/api/v1/test", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "http://127.0.0.1:4319")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Rewynd-Token", s.token)
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// with is header with one value replaced.
func with(header http.Header, key, value string) http.Header {
	out := header.Clone()
	out.Set(key, value)
	return out
}
