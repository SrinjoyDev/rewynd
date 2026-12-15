package redact

import "strings"

// Test credentials, shaped like the real thing and valid for nothing. They are put together at
// run time, so that no line of the source looks like a credential to a secret scanner.

const jwtHeader = "eyJhbGciOiJIUzI1NiJ9" // {"alg":"HS256"}

// fakeJWT joins a JWT's three segments.
func fakeJWT(header, payload, signature string) string {
	return header + "." + payload + "." + signature
}

// fakePEM is a PEM private key block of the given type ("RSA ", "EC ", or "") around its lines.
func fakePEM(typ string, lines ...string) string {
	armour := typ + "PRIVATE KEY-----"
	return "-----" + "BEGIN " + armour + "\n" + strings.Join(lines, "\n") + "\n-----" + "END " + armour
}

var (
	testJWT = fakeJWT(jwtHeader, "eyJzdWIiOiIxIn0", "c2lnbmF0dXJlLXNlY3JldA")
	testAWS = "AKIA" + "IOSFODNN7EXAMPLE"
	testPEM = fakePEM("RSA ",
		"MIIEowIBAAKCAQEAfakeRedactionTestKeyMaterialLineOneAbCdEfGhIjKlMn",
		"OpQrStUvWxYzfakeRedactionTestKeyMaterialLineTwo0123456789AbCdEfGh")
)
