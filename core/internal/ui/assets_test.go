package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// TestEmbeddedAssetsHoldTheShell: the binary embeds static/, whose index.html loads no inline
// script or style, which the CSP would block, and whose manifest gives the build its id.
func TestEmbeddedAssetsHoldTheShell(t *testing.T) {
	page, err := fs.ReadFile(Embedded(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(page), "<!doctype html>") || regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>[^<]|<style|\sstyle=|\son[a-z]+=`).Match(page) {
		t.Errorf("index.html must be an HTML page with no inline script, style or handler:\n%s", page)
	}
	if _, err := fs.ReadFile(Embedded(), "manifest.json"); err != nil {
		t.Fatal(err)
	}

	f := newFixture(t)
	f.opts.Assets = nil // the embedded copy
	rec := send(New(f.opts), "GET", "/", nil, "")
	if rec.Code != http.StatusOK || rec.Body.String() != string(page) {
		t.Fatalf("GET / = %d, %.60q; want the embedded index.html", rec.Code, rec.Body)
	}
}

// TestBuildIDNamesTheManifest is REQ-072's build id: the version, "+" and the first 12 hex
// characters of the SHA-256 of manifest.json, so two builds with one version are told apart.
func TestBuildIDNamesTheManifest(t *testing.T) {
	manifest := []byte(`{"app.js":"assets/app-3f2a9c1d.js"}`)
	sum := sha256.Sum256(manifest)
	if got, want := BuildID("0.3.0", fstest.MapFS{"manifest.json": {Data: manifest}}), "0.3.0+"+hex.EncodeToString(sum[:])[:12]; got != want {
		t.Errorf("BuildID = %q, want %q", got, want)
	}
	other := BuildID("0.3.0", fstest.MapFS{"manifest.json": {Data: []byte(`{"app.js":"assets/app-0000.js"}`)}})
	if other == BuildID("0.3.0", fstest.MapFS{"manifest.json": {Data: manifest}}) {
		t.Errorf("two manifests share build id %q", other)
	}
	if got := BuildID("0.3.0", fstest.MapFS{}); got != "0.3.0" {
		t.Errorf("without a manifest, BuildID = %q, want the version", got)
	}
	if got := BuildID("0.3.0", Embedded()); !regexp.MustCompile(`^0\.3\.0\+[0-9a-f]{12}$`).MatchString(got) {
		t.Errorf("embedded BuildID = %q", got)
	}
}

// TestShellAndAssetRoutes: the client routes get the shell, never cached; files under /assets/
// are immutable; anything else, a directory or a path out of the assets, is 404.
func TestShellAndAssetRoutes(t *testing.T) {
	h := New(newFixture(t).opts)
	for _, path := range []string{"/", "/requests/6928a80f", "/requests/6928a80f1c2b4e0d9a7f3b5c8e1d2a4f", "/load", "/compare/a/b", "/compare/6928a80f/9f3c27ab1c2b4e0d9a7f3b5c8e1d2a4f"} {
		rec := send(h, "GET", path, nil, "")
		if rec.Code != http.StatusOK || rec.Body.String() != "<!doctype html><title>rewynd test shell</title>\n" ||
			rec.Header().Get("Content-Type") != "text/html; charset=utf-8" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("GET %s = %d %q %v", path, rec.Code, rec.Body, rec.Header())
		}
	}
	for path, body := range map[string]string{"/assets/x": "asset x", "/assets/app-1234.js": "export {};\n", "/assets/dir/inner.css": "body{}\n"} {
		rec := send(h, "GET", path, nil, "")
		if rec.Code != http.StatusOK || rec.Body.String() != body || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Errorf("GET %s = %d %q %v", path, rec.Code, rec.Body, rec.Header())
		}
	}
	if ct := send(h, "GET", "/assets/app-1234.js", nil, "").Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("a script's Content-Type = %q", ct)
	}
	for _, path := range []string{
		"/index.html", "/manifest.json", "/assets/", "/assets/dir", "/assets/missing.js", "/assets/..%2fmanifest.json",
		"/assets/dir%2f..%2f..%2findex.html", "/requests/", "/requests/a/b", "/load/x", "/compare/a", "/compare/a/", "/compare/a/b/c",
		"/favicon.ico", "/api", "/nothing",
	} {
		if rec := send(h, "GET", path, nil, ""); rec.Code != http.StatusNotFound && rec.Code != http.StatusMovedPermanently {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		} else if strings.Contains(rec.Body.String(), "rewynd test shell") || strings.Contains(rec.Body.String(), `"test":true`) {
			t.Errorf("GET %s served a file: %s", path, rec.Body)
		}
	}
}

// TestAssetsIgnoreRangeRequests: an asset is always sent whole, never as ranges. A Range header
// listing many small ranges makes net/http's range serving burn CPU (GO-2026-6609, fixed only
// in Go 1.26.9 and 1.27.2), and hashed, immutable assets gain nothing from ranges.
func TestAssetsIgnoreRangeRequests(t *testing.T) {
	h := New(newFixture(t).opts)
	ranges := make([]string, 0, 2000)
	for i := range 2000 {
		ranges = append(ranges, fmt.Sprintf("%d-%d", i%10, i%10))
	}
	for _, header := range []http.Header{
		{"Range": {"bytes=" + strings.Join(ranges, ",")}},
		{"Range": {"bytes=0-3"}},
		{"Range": {"bytes=0-3"}, "If-Range": {`"x"`}},
	} {
		rec := send(h, "GET", "/assets/app-1234.js", header, "")
		if rec.Code != http.StatusOK || rec.Body.String() != "export {};\n" || rec.Header().Get("Content-Range") != "" || rec.Header().Get("Accept-Ranges") != "" {
			t.Errorf("Range %.40q: status %d, body %q, headers %v; want the whole asset with 200", header.Get("Range"), rec.Code, rec.Body, rec.Header())
		}
		if got := rec.Header().Get("Content-Length"); got != "11" {
			t.Errorf("Content-Length = %q, want 11", got)
		}
	}
	for path, ct := range map[string]string{"/assets/dir/inner.css": "text/css; charset=utf-8", "/assets/x": "application/octet-stream"} {
		if got := send(h, "GET", path, nil, "").Header().Get("Content-Type"); got != ct {
			t.Errorf("%s: Content-Type = %q, want %q", path, got, ct)
		}
	}
	if rec := send(h, "HEAD", "/assets/app-1234.js", nil, ""); rec.Code != http.StatusOK || rec.Header().Get("Content-Length") != "11" {
		t.Errorf("HEAD: %d %v", rec.Code, rec.Header())
	}
}
