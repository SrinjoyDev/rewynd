package redact

import (
	"strings"
	"testing"
)

func TestShapes(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"REQ-041's example", "login ok token=" + fakeJWT(jwtHeader, "eyJzdWIiOiIxIn0", "sig"), "login ok token=" + MarkerJWT},
		{"a JWT inside text", "auth failed for " + testJWT + ", retrying", "auth failed for " + MarkerJWT + ", retrying"},
		{"an unsigned JWT", "t=" + fakeJWT("eyJhbGciOiJub25lIn0", "eyJzdWIiOiIxIn0", ""), "t=" + MarkerJWT},
		{"two JWTs", testJWT + " and " + testJWT, MarkerJWT + " and " + MarkerJWT},
		{"too short to be a JWT", "eyJabc.def.ghi", "eyJabc.def.ghi"},
		{"a PEM block inside a stack", "Error: x\n" + testPEM + "\n  at y", "Error: x\n" + MarkerPEM + "\n  at y"},
		{"other private key types",
			fakePEM("", "MIIB") + " / " + fakePEM("EC ", "MHc") + " / " + fakePEM("OPENSSH ", "b3Bl") + " / " + fakePEM("ENCRYPTED ", "MIIF"),
			MarkerPEM + " / " + MarkerPEM + " / " + MarkerPEM + " / " + MarkerPEM},
		{"a PEM block cut before its END line", "key=" + testPEM[:120] + "…[truncated]", "key=" + MarkerPEM + "…[truncated]"},
		{"a PEM block with escaped newlines", `"` + strings.ReplaceAll(testPEM, "\n", `\n`) + `"`, `"` + MarkerPEM + `"`},
		{"public keys and certificates are not secrets",
			"-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY----- -----BEGIN CERTIFICATE-----\nMIIC\n-----END CERTIFICATE-----",
			"-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY----- -----BEGIN CERTIFICATE-----\nMIIC\n-----END CERTIFICATE-----"},
		{"an AWS access key id", "rejected key " + testAWS + " for us-east-1", "rejected key " + MarkerAWS + " for us-east-1"},
		{"an AWS key id in a URL", "https://s3.example/?X-Amz-Credential=" + testAWS + "/2026", "https://s3.example/?X-Amz-Credential=" + MarkerAWS + "/2026"},
		{"not a whole word", "X" + testAWS + " " + testAWS + "Z", "X" + testAWS + " " + testAWS + "Z"},
		{"too short, or lower case", "AKIAIOSFODNN7EXAMP akiaiosfodnn7example", "AKIAIOSFODNN7EXAMP akiaiosfodnn7example"},
		{"all three", testAWS + " " + testJWT + " " + testPEM, MarkerAWS + " " + MarkerJWT + " " + MarkerPEM},
		{"nothing to replace", "SELECT * FROM users WHERE id = $1", "SELECT * FROM users WHERE id = $1"},
		{"empty", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Shapes(c.in)
			if got != c.want {
				t.Errorf("Shapes(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
			if again := Shapes(got); again != got {
				t.Errorf("not idempotent: %q", again)
			}
		})
	}
}

// value applies the whole-value auth rule before the shapes: a value of exactly
// ^(Bearer|Basic) \S+.
func TestValueAuth(t *testing.T) {
	for in, want := range map[string]string{
		"Bearer abc":              MarkerAuth,
		"Bearer " + testJWT:       MarkerAuth,
		"Basic dXNlcjpwYXNz":      MarkerAuth,
		"Basic auth failed":       MarkerAuth, // a value is replaced whole; free text never is
		"Bearer":                  "Bearer",
		"Bearer ":                 "Bearer ",
		"Bearer  abc":             "Bearer  abc",
		" Bearer abc":             " Bearer abc",
		"bearer abc":              "bearer abc",
		"BearerToken abc":         "BearerToken abc",
		"Digest username=\"ada\"": "Digest username=\"ada\"",
		"token " + testJWT:        "token " + MarkerJWT,
	} {
		if got := value(in); got != want {
			t.Errorf("value(%q) = %q, want %q", in, got, want)
		}
	}
}
