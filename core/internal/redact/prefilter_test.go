package redact

import (
	"regexp"
	"strings"
	"testing"
)

// The fast paths (the stem prefilter, the length and letter tables, the bounded segment scan, the
// anchor searches, the auth check and the JSON decode skip) are only optimizations: each must
// give exactly what the plain rule gives. These references state each rule with no fast path.

var refWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range sensitiveWords {
		m[w] = true
	}
	return m
}()

// refForms are the readings rule 1 and rule 3 give a name: lower-cased with '-' as '_', and the
// same with '_' at camelCase word boundaries.
func refForms(s string) []string {
	return []string{string(normalize(nil, s, false)), string(normalize(nil, s, true))}
}

func refSensitiveKey(k string) bool {
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		k = k[i+1:]
	}
	for _, f := range refForms(k) {
		if refWords[f] {
			return true
		}
	}
	return false
}

// refSensitiveColumn tries every run of adjacent parts. A run is grown one part at a time and
// dropped once it is longer than the longest listed word, which it can then never equal; without
// that bound a name of thousands of '-' takes cubic time (a fuzzer found one: testdata/fuzz).
func refSensitiveColumn(name string) bool {
	longest := 0
	for w := range refWords {
		longest = max(longest, len(w))
	}
	for _, f := range refForms(name) {
		parts := strings.Split(f, "_")
		for i := range parts {
			for run, j := parts[i], i+1; len(run) <= longest; j++ {
				if refWords[run] {
					return true
				}
				if j == len(parts) {
					break
				}
				run += "_" + parts[j]
			}
		}
	}
	return false
}

var refAuth = regexp.MustCompile(`^(Bearer|Basic) \S+`)

func refShapes(s string) string {
	s = rePEM.ReplaceAllLiteralString(s, MarkerPEM)
	s = reJWT.ReplaceAllLiteralString(s, MarkerJWT)
	return reAWS.ReplaceAllLiteralString(s, MarkerAWS)
}

// sensitiveNames writes every listed word, and every run of its '_'-separated parts that is
// itself a word ("api_key" in "x_api_key", "token" in "access_token"), in snake, kebab, camel,
// Pascal and upper case, alone and between other parts.
func sensitiveNames(t *testing.T) []string {
	t.Helper()
	var runs []string
	for _, w := range sensitiveWords {
		parts := strings.Split(w, "_")
		for i := range parts {
			for j := i + 1; j <= len(parts); j++ {
				if run := strings.Join(parts[i:j], "_"); refWords[run] {
					runs = append(runs, run)
				}
			}
		}
	}
	title := func(p string) string { return strings.ToUpper(p[:1]) + p[1:] }
	var names []string
	for _, run := range runs {
		parts := strings.Split(run, "_")
		var camel, pascal strings.Builder
		for i, p := range parts {
			if i == 0 {
				camel.WriteString(p)
			} else {
				camel.WriteString(title(p))
			}
			pascal.WriteString(title(p))
		}
		kebab := strings.ReplaceAll(run, "_", "-")
		for _, f := range []string{run, kebab, camel.String(), pascal.String(), strings.ToUpper(run), strings.ToUpper(kebab)} {
			names = append(names, f, "user_"+f, f+"_hash", "old_"+f+"_v2", "user-"+f, "x"+title(f), "my"+title(f)+"Hash")
		}
	}
	if len(names) < len(sensitiveWords)*6*7 {
		t.Fatalf("only %d names", len(names))
	}
	return names
}

func TestPrefilterPassesEverySensitiveName(t *testing.T) {
	for _, name := range sensitiveNames(t) {
		if !refSensitiveColumn(name) {
			t.Fatalf("the reference rule does not mark %q sensitive: the test's names are wrong", name)
		}
		if !mentionsStem(name) {
			t.Errorf("mentionsStem(%q) = false for a sensitive name", name)
		}
		if !SensitiveColumn(name) {
			t.Errorf("SensitiveColumn(%q) = false", name)
		}
		// A statement naming the column passes the prefilter too, so it is tokenized.
		if stmt := "UPDATE t SET " + name + " = $1"; !mentionsStem(stmt) {
			t.Errorf("mentionsStem(%q) = false", stmt)
		}
	}
	for _, w := range sensitiveWords {
		for _, k := range []string{w, strings.ReplaceAll(w, "_", "-"), strings.ToUpper(w), "a.b." + w, "http.request.header." + strings.ReplaceAll(w, "_", "-")} {
			if !SensitiveKey(k) {
				t.Errorf("SensitiveKey(%q) = false", k)
			}
		}
	}
}

// Each stem lies inside every word it stands for, and every word holds one: the property that
// makes the prefilter sound, checked on the list itself so a word added later cannot slip past.
func TestStemsCoverEveryWord(t *testing.T) {
	for _, w := range sensitiveWords {
		covered := false
		for _, part := range strings.Split(w, "_") {
			for _, st := range stems {
				covered = covered || strings.Contains(part, st)
			}
		}
		if !covered {
			t.Errorf("no stem lies inside one part of %q", w)
		}
	}
}

// FuzzFastPaths: every fast path gives exactly what its plain rule gives, on any input.
func FuzzFastPaths(f *testing.F) {
	for _, s := range []string{"password", "user_api_key", "PasswordHash", "x-api-key", "http.request.header.Set-Cookie",
		"token_count", "APIKey", "sessionId", "a.b.c", "", "-", "_password_", "eyJabcde.fghij.k", testJWT, testAWS, testPEM,
		"Bearer x", "Basic  y", "SELECT * FROM users WHERE pwd = $1", `ab\"c`, `eyJ`, "passéword", "ÀKIA"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := SensitiveKey(s), refSensitiveKey(s); got != want {
			t.Fatalf("SensitiveKey(%q) = %v, reference %v", s, got, want)
		}
		if got, want := SensitiveColumn(s), refSensitiveColumn(s); got != want {
			t.Fatalf("SensitiveColumn(%q) = %v, reference %v", s, got, want)
		}
		if refSensitiveColumn(s) && !mentionsStem(s) {
			t.Fatalf("mentionsStem(%q) = false for a name the reference marks sensitive", s)
		}
		if got, want := Shapes(s), refShapes(s); got != want {
			t.Fatalf("Shapes(%q) = %q, reference %q", s, got, want)
		}
		if got, want := isAuth(s), refAuth.MatchString(s); got != want {
			t.Fatalf("isAuth(%q) = %v, reference %v", s, got, want)
		}
		// The JSON scanner leaves an escaped string undecoded only when decoding could not change it.
		if lit := quote(s); strings.ContainsRune(lit, '\\') && !mayChange(lit[1:len(lit)-1]) {
			if dec := unquote(lit); value(dec) != dec {
				t.Fatalf("mayChange(%q) = false, but its value %q changes", lit, dec)
			}
		}
	})
}
