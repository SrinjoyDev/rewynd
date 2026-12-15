package redact

import (
	"regexp"
	"strings"
)

// The shortest text each shape can match: "eyJ", 5 characters, a dot, 5 characters and a dot;
// "AKIA" and 16 characters; a BEGIN line.
const (
	minJWT = len("eyJ") + 5 + 1 + 5 + 1
	minAWS = len("AKIA") + 16
	minPEM = len("-----BEGIN ") + len("PRIVATE KEY-----")
)

// The credential shapes of rule 4, compiled once.
var (
	// A JSON Web Token: three base64url segments, the first a JSON object ("eyJ" is `{"`).
	reJWT = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`)
	// A PEM private key block through its END line. A block cut before its END line (a value cut
	// at 256 characters, a body cut at 16 KB) is redacted through the rest of its key material.
	rePEM = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----(?:[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----|[A-Za-z0-9+/=\s\\]*)`)
	// An AWS access key id, as a whole word.
	reAWS = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
)

// Shapes replaces every JWT, PEM private key block and AWS access key id in s with its marker,
// in place, leaving the text around it as it was: "login ok token=eyJ…" becomes
// "login ok token=[redacted:jwt]". Each pattern runs only when its fixed prefix is present, so
// text without credentials costs two byte searches, and short text none.
func Shapes(s string) string {
	if len(s) < minJWT {
		return s
	}
	// A PEM block ("… PRIVATE KEY-----") and an AWS key id ("AKIA…") both hold a 'K', which is
	// rare in ordinary text, so one byte search rules out both. The order matters: key material
	// can hold the other prefixes, and a JWT segment can look like a key id, so the larger shape
	// goes first and takes what it holds with it.
	hasK := len(s) >= minAWS && strings.IndexByte(s, 'K') >= 0
	if hasK && len(s) >= minPEM && strings.Contains(s, "-----BEGIN ") {
		s = rePEM.ReplaceAllLiteralString(s, MarkerPEM)
	}
	if containsAt(s, "eyJ", 2) {
		s = reJWT.ReplaceAllLiteralString(s, MarkerJWT)
	}
	if hasK && containsAt(s, "AKIA", 1) { // the markers hold no 'K', so none appeared since
		s = reAWS.ReplaceAllLiteralString(s, MarkerAWS)
	}
	return s
}

// containsAt reports whether s contains p, searching for its byte p[a] (J, K: rare in text)
// rather than for its first byte, which is common.
func containsAt(s, p string, a int) bool {
	for i := a; i < len(s); i++ {
		j := strings.IndexByte(s[i:], p[a])
		if j < 0 {
			return false
		}
		i += j
		if start := i - a; start+len(p) <= len(s) && s[start:start+len(p)] == p {
			return true
		}
	}
	return false
}
