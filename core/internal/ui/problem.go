package ui

import (
	"encoding/json"
	"net/http"
	"strings"
)

// The read API's errors are RFC 9457 Problem Details (Technical Design §6.1): type
// urn:rewynd:problem:<slug>, a title, the status, a one-line detail that never holds a stack or
// recorded content, and the extensions each slug names.
const problemTypePrefix = "urn:rewynd:problem:"

const (
	slugInvalidParameter     = "invalid-parameter"      // extension param
	slugForbidden            = "forbidden"              //
	slugNotFound             = "not-found"              // extension id or name
	slugAmbiguousID          = "ambiguous-id"           // extension candidates
	slugConflict             = "conflict"               // extension name
	slugTooLarge             = "too-large"              //
	slugUnsupportedMediaType = "unsupported-media-type" //
	slugUnreadableBaseline   = "unreadable-baseline"    //
	slugStoreUnavailable     = "store-unavailable"      // extension db_path
	slugInternal             = "internal"               //
)

var problemTypes = map[string]struct {
	status int
	title  string
}{
	slugInvalidParameter:     {http.StatusBadRequest, "Invalid parameter"},
	slugForbidden:            {http.StatusForbidden, "Forbidden"},
	slugNotFound:             {http.StatusNotFound, "Not found"},
	slugAmbiguousID:          {http.StatusConflict, "Ambiguous id"},
	slugConflict:             {http.StatusConflict, "Conflict"},
	slugTooLarge:             {http.StatusRequestEntityTooLarge, "Request body too large"},
	slugUnsupportedMediaType: {http.StatusUnsupportedMediaType, "Unsupported media type"},
	slugUnreadableBaseline:   {http.StatusUnprocessableEntity, "Unreadable baseline"},
	slugStoreUnavailable:     {http.StatusServiceUnavailable, "Store unavailable"},
	slugInternal:             {http.StatusInternalServerError, "Internal error"},
}

// writeProblem answers with the Problem of slug. It sets the security headers itself, so a
// refusal or a recovered panic carries them even when it is answered before the headers
// middleware runs.
func writeProblem(w http.ResponseWriter, slug, detail string, ext map[string]any) {
	t := problemTypes[slug]
	body := map[string]any{
		"api_version": apiVersion,
		"type":        problemTypePrefix + slug,
		"title":       t.title,
		"status":      t.status,
		"detail":      strings.Join(strings.Fields(detail), " "), // one line
	}
	for k, v := range ext {
		body[k] = v
	}
	h := w.Header()
	setSecurityHeaders(h)
	h.Set("Content-Type", "application/problem+json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(t.status)
	_ = json.NewEncoder(w).Encode(body)
}
