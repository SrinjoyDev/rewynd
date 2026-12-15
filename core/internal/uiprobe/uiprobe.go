// Package uiprobe finds the dashboard, so the CLI and the MCP server can point to it (Technical
// Design §5.8, TD-18). It asks GET /api/v1/meta where the dashboard is configured, REWYND_UI_ADDR
// or the default, and only a rewynd dashboard's answer counts.
package uiprobe

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
)

// Timeout is what each attempt to reach the dashboard is given (Technical Design §5.2 step 2).
const Timeout = 300 * time.Millisecond

// cacheFor is how long URL keeps an answer, so an MCP session calling a tool in a loop asks the
// dashboard at most once every 5 s (§5.8).
const cacheFor = 5 * time.Second

// Client asks the dashboard itself and nothing else: no proxy, no redirect followed, and Timeout
// for each attempt.
func Client() *http.Client {
	return &http.Client{
		Timeout:       Timeout,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Meta returns the dashboard URL GET http://<addr>/api/v1/meta reports, or "" unless the answer
// is a 200 from rewynd itself, so another program on the port is never taken for the dashboard:
// JSON whose product is rewynd and whose ui_url is a dashboard's root on a loopback address, so
// the answer can never send the browser anywhere else.
func Meta(client *http.Client, addr string) string {
	res, err := client.Get("http://" + addr + "/api/v1/meta")
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	var meta struct {
		Product string `json:"product"`
		UIURL   string `json:"ui_url"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&meta); err != nil || meta.Product != "rewynd" {
		return ""
	}
	u, err := url.Parse(meta.UIURL)
	if err != nil || meta.UIURL != "http://"+u.Host+"/" {
		return ""
	}
	if _, _, err := config.ParseUIAddr(u.Host); err != nil {
		return ""
	}
	return meta.UIURL
}

// Addr is where the dashboard is configured, REWYND_UI_ADDR or else the default, as host:port
// with localhost as 127.0.0.1. It is "" when the dashboard is off or the address is not a
// loopback one, as no core serves a dashboard there.
func Addr() string {
	raw := config.UIAddr()
	if raw == config.UIOff {
		return ""
	}
	host, port, err := config.ParseUIAddr(raw)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// Cache answers URL from one attempt at the dashboard's meta every cacheFor, per address: the
// answer, the dashboard's URL or "", is kept that long, and callers at the same moment share one
// attempt. The zero Cache is ready to use.
type Cache struct {
	now func() time.Time // the clock; nil is time.Now

	mu   sync.Mutex
	addr string    // the address the answer is for
	url  string    // the answer
	at   time.Time // when it was asked for
}

// URL returns the dashboard's base URL, such as http://127.0.0.1:4319/, when its meta answers
// as rewynd's within Timeout, and "" when the dashboard is off or does not answer.
func (c *Cache) URL() string {
	addr := Addr()
	if addr == "" {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	if t := now(); addr != c.addr || t.Sub(c.at) >= cacheFor {
		c.addr, c.url, c.at = addr, Meta(Client(), addr), t
	}
	return c.url
}

// shared is the process's Cache, behind URL.
var shared Cache

// URL returns the dashboard's base URL, or "" when the dashboard is off or does not answer, from
// one attempt at its meta every 5 s for the whole process (see Cache).
func URL() string { return shared.URL() }

// ShortIDer gives a request's short id, the shortest prefix of its id of at least 8 characters
// that no other recorded id shares; *store.Store is one.
type ShortIDer interface {
	ShortID(id string) (string, error)
}

// RequestURL is the dashboard page of request id, <base>requests/<short id>, where base is what
// URL returned; "" when base is. The link names the request by its short id, as the dashboard's
// list does, or by its full id, which the dashboard resolves too, when ids cannot say.
func RequestURL(base string, ids ShortIDer, id string) string {
	if base == "" {
		return ""
	}
	if short, err := ids.ShortID(id); err == nil && short != "" {
		id = short
	}
	return base + "requests/" + url.PathEscape(id)
}
