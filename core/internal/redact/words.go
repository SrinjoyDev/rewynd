package redact

// sensitiveWords is REQ-041 criterion 1's list: the union of the Node shim's header and body
// lists and common credential and payment field names, in normalized form (see normalize).
var sensitiveWords = []string{
	"authorization", "cookie", "set_cookie", "proxy_authorization", "x_api_key", "api_key", "apikey",
	"password", "passwd", "pwd", "secret", "client_secret", "token", "access_token", "refresh_token",
	"id_token", "session", "sessionid", "private_key", "credit_card", "card_number", "cvv", "ssn",
}

// The lengths of the shortest and longest words; nothing else can match one.
const (
	minWordLen = len("pwd")
	maxWordLen = len("proxy_authorization")
)

// wordsByLen groups the words by length, so a name is only compared with words as long as it.
var wordsByLen = func() (by [maxWordLen + 1][]string) {
	for _, w := range sensitiveWords {
		by[len(w)] = append(by[len(w)], w)
	}
	return by
}()

// wordEnds holds, for each length and first letter, the set of last letters of the words, so
// nearly every name that is not a word is turned down before any comparison.
var wordEnds = func() (t [maxWordLen + 1][26]uint32) {
	for _, w := range sensitiveWords {
		t[len(w)][w[0]-'a'] |= 1 << (w[len(w)-1] - 'a')
	}
	return t
}()

// lastSegment is k after its last '.', or a suffix of it too long to be a word.
func lastSegment(k string) string {
	for i := len(k) - 1; i >= 0 && i >= len(k)-maxWordLen-1; i-- {
		if k[i] == '.' {
			return k[i+1:]
		}
	}
	return k[max(0, len(k)-maxWordLen-1):]
}

// anyWordEnds reports whether a word of any length starts with first and ends with last,
// ignoring case.
func anyWordEnds(first, last byte) bool {
	f, l := letterIndex(first), letterIndex(last)
	return f < 26 && l < 26 && wordEndsAnyLen[f]&(1<<l) != 0
}

// wordEndsAnyLen holds, for each first letter, the set of last letters of the words of any length.
var wordEndsAnyLen = func() (t [26]uint32) {
	for _, w := range sensitiveWords {
		t[w[0]-'a'] |= 1 << (w[len(w)-1] - 'a')
	}
	return t
}()

// letterIndex is c's place in the alphabet, ignoring case, or 26 or more when c is not a letter.
func letterIndex(c byte) byte { return c | 0x20 - 'a' }

// isWord reports whether s, lower-cased with '-' read as '_', is one of the words.
func isWord[T string | []byte](s T) bool {
	n := len(s)
	if n < minWordLen || n > maxWordLen {
		return false
	}
	first, last := letterIndex(s[0]), letterIndex(s[n-1])
	if first >= 26 || last >= 26 || wordEnds[n][first]&(1<<last) == 0 {
		return false
	}
	for _, w := range wordsByLen[n] {
		if foldEqual(s, w) {
			return true
		}
	}
	return false
}

// foldEqual reports whether s, lower-cased with '-' read as '_', equals w, which is as long.
func foldEqual[T string | []byte](s T, w string) bool {
	for j := 0; j < len(w); j++ {
		c := s[j]
		switch {
		case c == '-':
			c = '_'
		case 'A' <= c && c <= 'Z':
			c += 'a' - 'A'
		}
		if c != w[j] {
			return false
		}
	}
	return true
}

// stems are fragments of the words, at least one inside each word and none across a '_'. A name
// that contains none of them, ignoring case, cannot be sensitive however it is written, so a
// statement without one needs no tokenizing.
var stems = []string{"api", "auth", "card", "cookie", "cvv", "passw", "private", "pwd", "secret", "session", "ssn", "token"}

// stemNext holds, for each byte that is a stem's first letter in either case, the set of letters
// that follow it in a stem; for every other byte it is empty.
var stemNext = func() (t [256]uint32) {
	for _, st := range stems {
		bit := uint32(1) << (st[1] - 'a')
		t[st[0]] |= bit
		t[st[0]-'a'+'A'] |= bit
	}
	return t
}()

// stemsByPair lists the stems by their first two letters, so a pair common in SQL ("SE" in
// SELECT, "PR", "CO", "TO") is compared with the one or two stems that start with it.
var stemsByPair = func() (t [26 * 26][]string) {
	for _, st := range stems {
		i := int(st[0]-'a')*26 + int(st[1]-'a')
		t[i] = append(t[i], st)
	}
	return t
}()

// mentionsStem reports whether s contains one of the stems, ignoring ASCII case.
func mentionsStem(s string) bool {
	for i := 0; i+minWordLen <= len(s); i++ {
		next := stemNext[s[i]]
		if next == 0 {
			continue
		}
		c1 := letterIndex(s[i+1])
		if c1 >= 26 || next&(1<<c1) == 0 {
			continue
		}
		for _, st := range stemsByPair[int(letterIndex(s[i]))*26+int(c1)] {
			if hasFoldPrefix(s[i+2:], st[2:]) {
				return true
			}
		}
	}
	return false
}

// hasFoldPrefix reports whether s starts with the lower-case ASCII word p, ignoring case.
func hasFoldPrefix(s, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for j := 0; j < len(p); j++ {
		if s[j]|0x20 != p[j] {
			return false
		}
	}
	return true
}

// SensitiveKey reports whether a key names a secret (rule 1): its last dot-separated segment,
// lower-cased with '-' read as '_', is on REQ-041's list ("http.request.header.x-api-key",
// "Set-Cookie", "db.query.parameter.password"). A camelCase segment is also read with '_' at its
// word boundaries, so "accessToken" and "clientSecret" match as "access_token" and
// "client_secret" while "sessionId" still matches as "sessionid".
func SensitiveKey(k string) bool {
	k = lastSegment(k)
	if len(k) < minWordLen || len(k) > maxWordLen || !anyWordEnds(k[0], k[len(k)-1]) {
		return false // the camelCase reading has the same ends, and is never shorter
	}
	if isWord(k) {
		return true
	}
	if !hasUpper(k) {
		return false
	}
	var buf [2 * maxWordLen]byte
	return isWord(normalize(buf[:0], k, true))
}

// SensitiveColumn reports whether a column name names a secret (rule 3): any '_'-separated part
// of it, or any run of adjacent parts, is on REQ-041's list, so "password_hash", "user_api_key"
// and "PasswordHash" match. False positives such as "token_count" are accepted (risk R2).
func SensitiveColumn(name string) bool {
	if !mentionsStem(name) {
		return false
	}
	var buf [64]byte
	if hasSensitiveRun(normalize(buf[:0], name, false)) {
		return true
	}
	return hasUpper(name) && hasSensitiveRun(normalize(buf[:0], name, true))
}

// hasSensitiveRun reports whether any run of adjacent '_'-separated parts of n is a sensitive word.
func hasSensitiveRun(n []byte) bool {
	for start := 0; start < len(n); start++ {
		if start > 0 && n[start-1] != '_' {
			continue // runs start at a part boundary
		}
		for end := start + 1; end <= len(n) && end-start <= maxWordLen; end++ {
			if end < len(n) && n[end] != '_' {
				continue // and end at one
			}
			if isWord(n[start:end]) {
				return true
			}
		}
	}
	return false
}

// normalize appends s to dst lower-cased, with '-' as '_' and, when camel is set, '_' inserted at
// camelCase word boundaries ("userAPIKey" -> "user_api_key"). Bytes outside ASCII are copied.
func normalize(dst []byte, s string, camel bool) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '-':
			c = '_'
		case 'A' <= c && c <= 'Z':
			if camel && i > 0 && boundary(s, i) {
				dst = append(dst, '_')
			}
			c += 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}

// boundary reports whether the upper-case letter at s[i] starts a camelCase word: it follows a
// lower-case letter or digit ("userId"), or it ends an acronym before a lower-case letter
// ("APIKey" at 'K').
func boundary(s string, i int) bool {
	prev := s[i-1]
	if 'a' <= prev && prev <= 'z' || '0' <= prev && prev <= '9' {
		return true
	}
	return 'A' <= prev && prev <= 'Z' && i+1 < len(s) && 'a' <= s[i+1] && s[i+1] <= 'z'
}

func hasUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if 'A' <= s[i] && s[i] <= 'Z' {
			return true
		}
	}
	return false
}
