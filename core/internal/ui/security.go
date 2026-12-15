package ui

import (
	"bytes"
	"crypto/subtle"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
)

// csp is NFR-005's Content-Security-Policy plus Trusted Types for scripts (TD-08), which makes an
// accidental HTML sink throw in Chromium-based browsers instead of executing.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
	"connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; require-trusted-types-for 'script'"

// tokenHeader carries the per-process mutation token, which only GET /api/v1/meta returns.
const tokenHeader = "X-Rewynd-Token"

// maxMutationBody bounds the body of a state-changing request (NFR-004, NFR-009).
const maxMutationBody = 4 << 10

// allowedHosts are the Host values the dashboard answers (NFR-002): 127.0.0.1, localhost and
// [::1] on its port, and the address it is bound to. Any other Host is a DNS-rebinding attempt.
func allowedHosts(uiAddr string) map[string]bool {
	hosts := map[string]bool{strings.ToLower(uiAddr): true}
	if _, port, err := net.SplitHostPort(uiAddr); err == nil {
		for _, h := range []string{"127.0.0.1", "localhost", "[::1]"} {
			hosts[h+":"+port] = true
		}
	}
	return hosts
}

// hostGuard refuses any request whose Host, compared case-insensitively, is not one of the
// dashboard's own addresses, so a domain rebound to 127.0.0.1 can read nothing (threat T1).
func (s *server) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hosts[strings.ToLower(r.Host)] {
			s.refuse(w, refusedHost, slugForbidden, "the Host header is not an address of this dashboard")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// setSecurityHeaders sets the headers every dashboard response carries (NFR-005, threat T4). No
// response ever carries an Access-Control-Allow-* header (NFR-003).
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY") // for browsers that predate frame-ancestors
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// headers sets the security headers on every response, and no-store on the API's.
func (s *server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w.Header())
		if isAPI(r) {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func isAPI(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/api/") }

// apiGuard refuses, on /api/* only, any request another site's page could have made, and every
// preflight, granting none (threat T2). The shell and assets stay outside it on purpose: a deep
// link clicked in a chat app arrives as a cross-site navigation, and the shell holds no data.
func (s *server) apiGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPI(r) && (r.Method == http.MethodOptions || crossSite(r)) {
			s.refuse(w, refusedOrigin, slugForbidden, "the dashboard API answers only the dashboard's own pages")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// crossSite reports a request carrying an Origin other than the dashboard's own, or a
// Sec-Fetch-Site other than same-origin or none. same-site is refused: for an IP address every
// port is one site, so a page on http://localhost:3000 is same-site with the dashboard.
func crossSite(r *http.Request) bool {
	for _, o := range r.Header.Values("Origin") {
		if !sameOrigin(o, r) {
			return true
		}
	}
	for _, v := range r.Header.Values("Sec-Fetch-Site") {
		if v != "same-origin" && v != "none" {
			return true
		}
	}
	return false
}

// sameOrigin reports whether origin is the dashboard's origin as this request reached it: http
// and the Host that hostGuard allowed.
func sameOrigin(origin string, r *http.Request) bool {
	return strings.EqualFold(origin, "http://"+r.Host)
}

// mutationGuard lets a POST or DELETE through only from the dashboard's own page (threat T3): it
// must pass http.CrossOriginProtection, carry the dashboard's Origin and the per-process token,
// send JSON when it is a POST (which forces a CORS preflight on any cross-origin attempt), and
// have a body of at most maxMutationBody, which the guard reads so the handler never sees more.
func (s *server) mutationGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			next.ServeHTTP(w, r)
			return
		}
		if s.cop.Check(r) != nil || !sameOrigin(r.Header.Get("Origin"), r) ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get(tokenHeader)), []byte(s.token)) != 1 {
			s.refuse(w, refusedCSRF, slugForbidden, "a state-changing request needs the dashboard's origin and token")
			return
		}
		if r.Method == http.MethodPost && !isJSON(r.Header.Get("Content-Type")) {
			s.refuse(w, refusedCSRF, slugUnsupportedMediaType, "a state-changing request must send application/json")
			return
		}
		if r.ContentLength > maxMutationBody {
			s.refuse(w, refusedTooLarge, slugTooLarge, "a state-changing request's body is limited to 4 KiB")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxMutationBody+1))
		if err != nil {
			writeProblem(w, slugInvalidParameter, "the request body could not be read", map[string]any{"param": "body"})
			return
		}
		if len(body) > maxMutationBody {
			s.refuse(w, refusedTooLarge, slugTooLarge, "a state-changing request's body is limited to 4 KiB")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

func isJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && mt == "application/json"
}

// refuse answers a refused request with a Problem and counts it for the core's stderr.
func (s *server) refuse(w http.ResponseWriter, kind, slug, detail string) {
	s.refusals.Add(kind)
	writeProblem(w, slug, detail, nil)
}
