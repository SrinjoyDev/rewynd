package ui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
)

// static is the dashboard's built shell and assets, committed to the repository so `go install`
// users get a working dashboard without Node (TD-07). The frontend build writes index.html,
// assets/app-<hash>.js and .css, and manifest.json; until it does, static/ holds a placeholder shell.
//
//go:embed static
var static embed.FS

// Embedded is the shell and assets built into the binary.
func Embedded() fs.FS {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // static is a fixed, valid directory name
	}
	return sub
}

// BuildID tells two dashboards apart even when their versions match, so an open page notices a
// rebuilt core (REQ-072): the version, "+", and the first 12 hex characters of the SHA-256 of the
// assets' manifest.json. Without a manifest it is the version alone.
func BuildID(version string, assets fs.FS) string {
	manifest, err := fs.ReadFile(assets, "manifest.json")
	if err != nil {
		return version
	}
	sum := sha256.Sum256(manifest)
	return version + "+" + hex.EncodeToString(sum[:])[:12]
}

// shell answers the client routes with index.html, never cached, so a new binary's page always
// loads. It holds no recorded data.
func (s *server) shell(w http.ResponseWriter, _ *http.Request) {
	page, err := fs.ReadFile(s.assets, "index.html")
	if err != nil {
		writeProblem(w, slugNotFound, "the dashboard's index.html is missing from its assets", nil)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(page)
}

// asset serves one file under assets/, whole. Its name changes with its content, so it is cached
// as immutable and needs neither conditional nor range requests; it is written straight from the
// file rather than through http.ServeContent, whose range handling a Range header of many small
// ranges can make burn CPU (GO-2026-6609, unfixed in Go 1.25). A directory or a missing file is
// not found; fs.FS refuses ".." and other invalid names, so nothing outside the assets is
// reachable.
func (s *server) asset(w http.ResponseWriter, r *http.Request) {
	name := "assets/" + r.PathValue("file")
	f, err := s.assets.Open(name)
	if err != nil {
		writeProblem(w, slugNotFound, "no such dashboard asset", nil)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		writeProblem(w, slugNotFound, "no such dashboard asset", nil)
		return
	}
	contentType := mime.TypeByExtension(path.Ext(name))
	if contentType == "" {
		contentType = "application/octet-stream" // never sniffed: every response is nosniff
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = io.Copy(w, f)
}
