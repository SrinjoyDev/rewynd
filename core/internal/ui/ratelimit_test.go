package ui

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// TestRecovererAnswers500WithoutRecordedData is AC-9 (threat T15): a panicking handler gets a 500
// Problem with no recorded data, and the core's stderr one line naming the route and the panic's
// type, never its value; a second panic on the route within the minute is counted, not logged.
func TestRecovererAnswers500WithoutRecordedData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		h := withRoutes(f.opts, func(_ *server, mux *http.ServeMux) {
			mux.HandleFunc("GET /api/v1/test-panic", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", `"u7"`) // set before the panic, so it must not survive it
				panic(errors.New("recorded secret: Authorization: Bearer panic-secret"))
			})
		})
		for range 3 {
			rec := send(h, "GET", "/api/v1/test-panic", nil, "")
			p := decodeProblem(t, rec, http.StatusInternalServerError, "internal")
			if strings.Contains(rec.Body.String(), "panic-secret") || rec.Header().Get("ETag") != "" {
				t.Fatalf("the 500 carries what the handler had: %v %v", p, rec.Header())
			}
		}
		want := "rewynd: dashboard recovered 1 panic in GET /api/v1/test-panic: *errors.errorString"
		if got := f.stderr.lines(); len(got) != 1 || got[0] != want {
			t.Fatalf("stderr after three panics within a minute = %q, want exactly %q", got, want)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := f.stderr.lines(); len(got) != 2 || got[1] != "rewynd: dashboard recovered 2 panics in GET /api/v1/test-panic: *errors.errorString" {
			t.Fatalf("a minute later, stderr = %q, want the two counted panics reported", got)
		}
		if strings.Contains(f.stderr.String(), "secret") {
			t.Fatalf("stderr carries the panic's value: %s", f.stderr)
		}
	})
}

// TestRecovererEndsAResponseThatHadBegun: a panic after the handler started writing cannot become
// a 500, so the connection is ended instead of sending a response that looks complete; the server
// stays up and the value is still never logged.
func TestRecovererEndsAResponseThatHadBegun(t *testing.T) {
	f := newFixture(t)
	h := withRoutes(f.opts, func(_ *server, mux *http.ServeMux) {
		mux.HandleFunc("GET /api/v1/test-half", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"partial":`))
			panic("half-written secret")
		})
	})
	errLog := &syncBuffer{}
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = ErrorLog(errLog)
	srv.Start()
	defer srv.Close()
	get := func(path string) (*http.Response, error) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.Host = testUIAddr
		return http.DefaultClient.Do(req)
	}
	res, err := get("/api/v1/test-half")
	if err == nil {
		_, err = io.ReadAll(res.Body)
		res.Body.Close()
	}
	if err == nil {
		t.Fatalf("a half-written response was delivered as complete")
	}
	if res, err := get("/api/v1/head"); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("after the panic, head: %v %v", res, err)
	}
	if want := "rewynd: dashboard recovered 1 panic in GET /api/v1/test-half: string"; f.stderr.String() != want+"\n" {
		t.Errorf("stderr = %q, want %q", f.stderr, want)
	}
	if strings.Contains(f.stderr.String()+errLog.String(), "secret") {
		t.Errorf("a log carries the panic's value: %q %q", f.stderr, errLog)
	}
}

// TestRefusalsAreReportedOncePerMinutePerKind is AC-10: refusals reach the core's stderr as at
// most one line per minute per kind (host, origin, csrf, too-large), with the count since the
// kind's last line, and never a header, body or URL.
func TestRefusalsAreReportedOncePerMinutePerKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		s := newServer(f.opts)
		h := s.handler(s.routes())
		const secret = "hdr-secret"
		refuse := func(kind string, n int) {
			t.Helper()
			for range n {
				target := "/api/v1/head?q=url-secret"
				header := http.Header{"Authorization": {"Bearer " + secret}, "Cookie": {"c=" + secret}}
				method, body, want := "GET", "", http.StatusForbidden
				switch kind {
				case "host":
					header["Host"] = []string{"rebound-secret.example:4319"}
				case "origin":
					header["Origin"] = []string{"https://origin-secret.example"}
				case "csrf":
					method, body = "POST", `{"body":"body-secret"}`
					header["Origin"] = []string{"http://127.0.0.1:4319"}
					header["Content-Type"] = []string{"application/json"}
				case "too-large":
					method, body, want = "POST", `{"body":"body-secret`+strings.Repeat(" ", 5000)+`"}`, http.StatusRequestEntityTooLarge
					header["Origin"] = []string{"http://127.0.0.1:4319"}
					header["Content-Type"] = []string{"application/json"}
					header["X-Rewynd-Token"] = []string{s.token}
				}
				if rec := send(h, method, target, header, body); rec.Code != want {
					t.Fatalf("%s refusal: status %d, want %d", kind, rec.Code, want)
				}
			}
		}
		expect := func(when string, want map[string][]int) {
			t.Helper()
			got := map[string][]int{}
			for _, line := range f.stderr.lines() {
				var n int
				if _, err := fmt.Sscanf(line, "rewynd: dashboard refused %d request", &n); err != nil {
					t.Fatalf("not a refusal line: %q", line)
				}
				kind := line[strings.Index(line, "[")+1 : strings.Index(line, "]")]
				got[kind] = append(got[kind], n)
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("%s: counts per kind = %v, want %v; stderr:\n%s", when, got, want, f.stderr)
			}
		}

		refuse("host", 4)
		refuse("origin", 3)
		refuse("csrf", 2)
		refuse("too-large", 1)
		expect("the first refusal of each kind is reported at once",
			map[string][]int{"host": {1}, "origin": {1}, "csrf": {1}, "too-large": {1}})

		time.Sleep(30 * time.Second)
		refuse("host", 2)
		refuse("too-large", 2)
		expect("refusals within the minute are only counted",
			map[string][]int{"host": {1}, "origin": {1}, "csrf": {1}, "too-large": {1}})

		time.Sleep(30*time.Second + time.Millisecond)
		synctest.Wait()
		expect("a minute after its last line, each kind reports what it counted",
			map[string][]int{"host": {1, 5}, "origin": {1, 2}, "csrf": {1, 1}, "too-large": {1, 2}})

		time.Sleep(3 * time.Minute)
		synctest.Wait()
		refuse("origin", 1)
		expect("the first refusal after a quiet minute is reported at once",
			map[string][]int{"host": {1, 5}, "origin": {1, 2, 1}, "csrf": {1, 1}, "too-large": {1, 2}})

		for _, line := range f.stderr.lines() {
			for _, leak := range []string{"secret", "/api/", "Bearer", "127.0.0.1", s.token} {
				if strings.Contains(line, leak) {
					t.Errorf("refusal line %q carries request content %q", line, leak)
				}
			}
		}
	})
}

// TestErrorLogIsRateLimited: the dashboard server's own messages reach stderr at most once a
// minute each, first line only, with a count.
func TestErrorLogIsRateLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &syncBuffer{}
		l := ErrorLog(w)
		for range 50 {
			l.Printf("http: Accept error: accept tcp 127.0.0.1:4319: too many open files; retrying in 5ms\nmore detail")
		}
		want := "rewynd: dashboard server: http: Accept error: accept tcp 127.0.0.1:4319: too many open files; retrying in 5ms"
		if got := w.lines(); len(got) != 1 || got[0] != want {
			t.Fatalf("after 50 messages, %q; want only %q", got, want)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := w.lines(); len(got) != 2 || got[1] != want+" (49 times)" {
			t.Fatalf("a minute later, %q; want the 49 counted", got)
		}
	})
}
