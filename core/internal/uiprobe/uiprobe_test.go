package uiprobe

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDashboard serves h on a free loopback port, as a dashboard, or another program holding the
// dashboard's port, would, and returns its address.
func fakeDashboard(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// rewyndMeta answers GET /api/v1/meta as the dashboard does, its ui_url naming its own address.
func rewyndMeta(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/meta" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"api_version":1,"product":"rewynd","version":"test","ui_url":"http://%s/"}`, r.Host)
}

// counting serves h as fakeDashboard does and counts the requests it receives.
func counting(t *testing.T, h http.HandlerFunc) (addr string, asked func() int) {
	t.Helper()
	var n atomic.Int64
	addr = fakeDashboard(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	})
	return addr, func() int { return int(n.Load()) }
}

// unusedAddr is a loopback address nothing listens on.
func unusedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// TestProbeMetaAcceptsOnlyTheDashboard (moved from cli with the probe, REWYND-016): the probe takes
// only a 200 whose JSON names the product rewynd and whose ui_url is a dashboard's root on a
// loopback address, follows no redirect and gives each attempt 300 ms, so another program on the
// port can neither pass for the dashboard nor send the browser anywhere else.
func TestProbeMetaAcceptsOnlyTheDashboard(t *testing.T) {
	meta := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	withURL := func(u string) http.HandlerFunc {
		b, _ := json.Marshal(map[string]any{"product": "rewynd", "ui_url": u})
		return meta(http.StatusOK, string(b))
	}
	real := fakeDashboard(t, rewyndMeta)
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc
		want   string // "" for refused; "self" for the fake's own root URL
	}{
		{"the dashboard", rewyndMeta, "self"},
		{"the dashboard on localhost", withURL("http://localhost:4319/"), "http://localhost:4319/"},
		{"the dashboard on [::1]", withURL("http://[::1]:4319/"), "http://[::1]:4319/"},
		{"another product", meta(http.StatusOK, `{"product":"other","ui_url":"http://127.0.0.1:4319/"}`), ""},
		{"no product", meta(http.StatusOK, `{"ui_url":"http://127.0.0.1:4319/"}`), ""},
		{"not JSON", meta(http.StatusOK, "<!doctype html>"), ""},
		{"not found", meta(http.StatusNotFound, `{"product":"rewynd","ui_url":"http://127.0.0.1:4319/"}`), ""},
		{"unavailable", meta(http.StatusServiceUnavailable, `{"product":"rewynd","ui_url":"http://127.0.0.1:4319/"}`), ""},
		{"a redirect to the dashboard", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+real+"/api/v1/meta", http.StatusFound)
		}, ""},
		{"ui_url off the loopback interface", withURL("http://192.168.1.20:4319/"), ""},
		{"ui_url on every interface", withURL("http://0.0.0.0:4319/"), ""},
		{"ui_url on a host name", withURL("http://evil.example:4319/"), ""},
		{"ui_url over https", withURL("https://127.0.0.1:4319/"), ""},
		{"ui_url with a path", withURL("http://127.0.0.1:4319/requests/6928a80f"), ""},
		{"ui_url with a query", withURL("http://127.0.0.1:4319/?x=1"), ""},
		{"ui_url with credentials", withURL("http://user:pw@127.0.0.1:4319/"), ""},
		{"ui_url as a script", withURL("javascript:alert(1)"), ""},
		{"ui_url as a file", withURL("file:///etc/passwd"), ""},
		{"no ui_url", withURL(""), ""},
		{"a slow answer", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
			rewyndMeta(w, r)
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := fakeDashboard(t, tc.answer)
			if tc.want == "self" {
				tc.want = "http://" + addr + "/"
			}
			start := time.Now()
			if got := Meta(Client(), addr); got != tc.want {
				t.Errorf("Meta = %q, want %q", got, tc.want)
			}
			if took := time.Since(start); took > time.Second {
				t.Errorf("one probe took %v; each attempt has %v", took, Timeout)
			}
		})
	}
}

// TestAddr: the dashboard is looked for where REWYND_UI_ADDR, or else the default, puts it, and
// nowhere when it is off or not a loopback address, as no core serves one there.
func TestAddr(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"", "127.0.0.1:4319"},
		{"127.0.0.1:5999", "127.0.0.1:5999"},
		{"localhost:5999", "127.0.0.1:5999"},
		{"[::1]:5999", "[::1]:5999"},
		{"off", ""},
		{"0.0.0.0:4319", ""},
		{":4319", ""},
		{"192.168.1.20:4319", ""},
		{"evil.example:4319", ""},
		{"127.0.0.1", ""},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("REWYND_UI_ADDR", tc.env)
			if got := Addr(); got != tc.want {
				t.Errorf("Addr() with REWYND_UI_ADDR=%q = %q, want %q", tc.env, got, tc.want)
			}
		})
	}
}

// clock is a fake time a Cache reads.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newCache(c *clock) *Cache           { return &Cache{now: c.now} }
func calls(c *Cache, n int) (urls []string) {
	for range n {
		urls = append(urls, c.URL())
	}
	return urls
}

// TestURLAsksOnceEvery5s is AC-4's bound (Technical Design §5.8): URL asks the dashboard once and
// keeps its answer, the URL or "", for 5 s, so repeated calls ask at most once every 5 s; a new
// address is asked at once.
func TestURLAsksOnceEvery5s(t *testing.T) {
	t.Run("a dashboard that answers", func(t *testing.T) {
		addr, asked := counting(t, rewyndMeta)
		t.Setenv("REWYND_UI_ADDR", addr)
		clk := &clock{t: time.Unix(1_000, 0)}
		c := newCache(clk)
		want := "http://" + addr + "/"
		for _, u := range calls(c, 20) {
			if u != want {
				t.Fatalf("URL() = %q, want %q", u, want)
			}
		}
		clk.advance(5*time.Second - time.Nanosecond)
		calls(c, 20)
		if n := asked(); n != 1 {
			t.Errorf("40 calls within 5 s asked the dashboard %d times, want once", n)
		}
		clk.advance(time.Nanosecond)
		if u := c.URL(); u != want || asked() != 2 {
			t.Errorf("after 5 s: URL() = %q after %d asks; want %q from a second ask", u, asked(), want)
		}
	})
	t.Run("a program that is not the dashboard", func(t *testing.T) {
		addr, asked := counting(t, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "<!doctype html><title>another dev server</title>")
		})
		t.Setenv("REWYND_UI_ADDR", addr)
		clk := &clock{t: time.Unix(1_000, 0)}
		c := newCache(clk)
		for _, u := range calls(c, 20) {
			if u != "" {
				t.Fatalf("URL() = %q, want \"\"", u)
			}
		}
		clk.advance(4 * time.Second)
		calls(c, 20)
		if n := asked(); n != 1 {
			t.Errorf("40 calls within 5 s asked %d times, want once: a refusal is kept as long as an answer", n)
		}
		clk.advance(time.Second)
		if c.URL(); asked() != 2 {
			t.Errorf("after 5 s, asked %d times in all, want 2", asked())
		}
	})
	t.Run("a new address", func(t *testing.T) {
		first, askedFirst := counting(t, rewyndMeta)
		second, askedSecond := counting(t, rewyndMeta)
		c := newCache(&clock{t: time.Unix(1_000, 0)})
		t.Setenv("REWYND_UI_ADDR", first)
		if u := c.URL(); u != "http://"+first+"/" {
			t.Fatalf("URL() = %q at %s", u, first)
		}
		t.Setenv("REWYND_UI_ADDR", second)
		if u := c.URL(); u != "http://"+second+"/" || askedFirst() != 1 || askedSecond() != 1 {
			t.Errorf("URL() = %q after the address moved (asked %d and %d times); want the new dashboard, asked once each",
				u, askedFirst(), askedSecond())
		}
	})
	t.Run("off", func(t *testing.T) {
		t.Setenv("REWYND_UI_ADDR", "off")
		if u := newCache(&clock{t: time.Unix(1_000, 0)}).URL(); u != "" {
			t.Errorf("URL() with the dashboard off = %q, want \"\"", u)
		}
	})
	t.Run("nothing listening", func(t *testing.T) {
		t.Setenv("REWYND_UI_ADDR", unusedAddr(t))
		if u := newCache(&clock{t: time.Unix(1_000, 0)}).URL(); u != "" {
			t.Errorf("URL() with nothing listening = %q, want \"\"", u)
		}
	})
}

// TestURLSharesOneAsk: callers at the same moment wait for one ask rather than each asking.
func TestURLSharesOneAsk(t *testing.T) {
	addr, asked := counting(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		rewyndMeta(w, r)
	})
	t.Setenv("REWYND_UI_ADDR", addr)
	c := new(Cache) // the real clock
	var wg sync.WaitGroup
	urls := make([]string, 32)
	for i := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			urls[i] = c.URL()
		}()
	}
	wg.Wait()
	for _, u := range urls {
		if u != "http://"+addr+"/" {
			t.Fatalf("a caller got %q", u)
		}
	}
	if n := asked(); n != 1 {
		t.Errorf("32 callers at once asked the dashboard %d times, want once", n)
	}
}

// TestURLNeverStallsALoop is the card's performance item: a dashboard port that accepts but never
// answers costs one 300 ms attempt, and every call in the next 5 s answers at once, so an MCP
// loop never stalls on it.
func TestURLNeverStallsALoop(t *testing.T) {
	addr, asked := counting(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	t.Setenv("REWYND_UI_ADDR", addr)
	c := new(Cache)
	start := time.Now()
	if u := c.URL(); u != "" {
		t.Fatalf("URL() = %q from a port that never answers", u)
	}
	first := time.Since(start)
	start = time.Now()
	calls(c, 100)
	rest := time.Since(start)
	if first > time.Second || rest > 100*time.Millisecond || asked() != 1 {
		t.Errorf("first call %v, the next 100 %v, %d asks; want one attempt of about %v and the rest at once", first, rest, asked(), Timeout)
	}
	t.Logf("first call %v, the next 100 calls %v", first, rest)
}

// shortIDs is a ShortIDer that answers from a map, or fails.
type shortIDs map[string]string

func (s shortIDs) ShortID(id string) (string, error) {
	if s == nil {
		return "", errors.New("database is locked")
	}
	return s[id], nil
}

// TestRequestURL: the link is the dashboard's base, requests/ and the request's short id; the
// full id, which the dashboard resolves as well, when the short id cannot be had; nothing when
// there is no dashboard.
func TestRequestURL(t *testing.T) {
	const base, id = "http://127.0.0.1:4319/", "abcdef0123aa0000000000000000000a"
	for _, tc := range []struct {
		name, base string
		ids        ShortIDer
		want       string
	}{
		{"short id", base, shortIDs{id: "abcdef0123a"}, base + "requests/abcdef0123a"},
		{"another address", "http://[::1]:5999/", shortIDs{id: "abcdef0123a"}, "http://[::1]:5999/requests/abcdef0123a"},
		{"the store fails", base, shortIDs(nil), base + "requests/" + id},
		{"no short id", base, shortIDs{}, base + "requests/" + id},
		{"no dashboard", "", shortIDs{id: "abcdef0123a"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RequestURL(tc.base, tc.ids, id); got != tc.want {
				t.Errorf("RequestURL(%q, …, %s) = %q, want %q", tc.base, id, got, tc.want)
			}
		})
	}
}
