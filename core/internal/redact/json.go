package redact

import (
	"encoding/json"
	"strings"
)

// truncatedSuffix ends a body the Node shim cut at 16 KB (packages/shim-node/src/capture.mjs).
const truncatedSuffix = "...[truncated]"

const quotedMarker = `"` + Marker + `"`

// maxJSONDepth bounds nesting as encoding/json does; deeper text is read as free text.
const maxJSONDepth = 10000

// jsonText redacts a JSON document, or a stream of them (NDJSON), by rules 1 and 4, and reports
// whether s is one: the value of every sensitive object key at any depth becomes "[redacted]",
// and every other string value is redacted as a value. Only the redacted values change; key
// order, spacing, escapes and numbers elsewhere stay as recorded, so the body still reads as it
// was sent (REQ-029).
//
// Text that stops parsing part-way, such as a body the Node shim cut at 16 KB, keeps the values
// redacted up to that point; a sensitive value the break runs through is redacted up to the cut,
// and the whole text is then scanned as free text. A secret is not kept because a body was large.
func jsonText(s string) (string, bool) {
	if !looksJSON(s) {
		return s, false
	}
	w := jsonWalker{src: s, open: -1}
	for {
		w.space()
		if w.i == len(s) {
			return w.apply(), true
		}
		if !w.value(walkNormal) {
			break
		}
	}
	if len(w.edits) == 0 && w.open < 0 {
		return s, false // not JSON at all
	}
	cut := len(s)
	if strings.HasSuffix(s, truncatedSuffix) {
		cut -= len(truncatedSuffix)
	}
	if w.open >= 0 && w.open < cut {
		w.edit(w.open, cut, quotedMarker)
	}
	return Shapes(w.apply()), true
}

func looksJSON(s string) bool {
	w := jsonWalker{src: s}
	w.space()
	return w.i < len(s) && (s[w.i] == '{' || s[w.i] == '[')
}

type walkMode uint8

const (
	walkNormal walkMode = iota // redact by the rules
	walkRedact                 // the value of a sensitive key: replace it whole
	walkSkip                   // inside a value being replaced whole
)

// jsonWalker scans a document once, without decoding it, and records the byte ranges it
// replaces. Edits are in document order and never overlap, because the children of a value
// replaced whole are only read past.
type jsonWalker struct {
	src   string
	i     int // read position
	depth int
	open  int // start of the sensitive value being read, or -1
	edits []jsonEdit
}

type jsonEdit struct {
	start, end int
	text       string
}

func (w *jsonWalker) space() {
	for w.i < len(w.src) {
		switch w.src[w.i] {
		case ' ', '\t', '\n', '\r':
			w.i++
		default:
			return
		}
	}
}

// value reads one value at w.i and reports whether it was well formed.
func (w *jsonWalker) value(mode walkMode) bool {
	w.space()
	start := w.i
	if mode == walkRedact {
		w.open = start // before reading: the text may end inside this very value
	}
	if w.i >= len(w.src) {
		return false
	}
	switch c := w.src[w.i]; c {
	case '{', '[':
		if !w.composite(c, mode) {
			return false
		}
		if mode == walkRedact {
			w.edit(start, w.i, quotedMarker)
		}
	case '"':
		end, escaped, ok := w.str()
		if !ok {
			return false
		}
		switch {
		case mode == walkRedact && end-start > 2 && w.src[start:end] != quotedMarker:
			w.edit(start, end, quotedMarker) // a value the shim already redacted is left as it is
		case mode == walkNormal:
			s := w.src[start+1 : end-1]
			if escaped {
				if !mayChange(s) {
					break
				}
				s = unquote(w.src[start:end])
			}
			if r := value(s); r != s {
				w.edit(start, end, quote(r))
			}
		}
	default:
		if !w.scalar() {
			return false
		}
		if mode == walkRedact && w.src[start:w.i] != "null" {
			w.edit(start, w.i, quotedMarker)
		}
	}
	if mode == walkRedact {
		w.open = -1
	}
	return true
}

// composite reads the object or array starting at w.i.
func (w *jsonWalker) composite(open byte, mode walkMode) bool {
	if w.depth++; w.depth > maxJSONDepth {
		return false
	}
	closing := byte(']')
	if open == '{' {
		closing = '}'
	}
	child := mode
	if mode == walkRedact {
		child = walkSkip
	}
	w.i++
	w.space()
	if w.i < len(w.src) && w.src[w.i] == closing {
		w.i++
		w.depth--
		return true
	}
	for {
		elem := child
		if open == '{' {
			w.space()
			start := w.i
			if w.i >= len(w.src) || w.src[w.i] != '"' {
				return false
			}
			end, escaped, ok := w.str()
			if !ok {
				return false
			}
			key := w.src[start+1 : end-1]
			if escaped {
				key = unquote(w.src[start:end])
			}
			if child == walkNormal && SensitiveKey(key) {
				elem = walkRedact
			}
			w.space()
			if w.i >= len(w.src) || w.src[w.i] != ':' {
				return false
			}
			w.i++
		}
		if !w.value(elem) {
			return false
		}
		w.space()
		if w.i >= len(w.src) {
			return false
		}
		switch w.src[w.i] {
		case ',':
			w.i++
		case closing:
			w.i++
			w.depth--
			return true
		default:
			return false
		}
	}
}

// str reads the string starting at w.i (a '"') and returns the offset just past it and whether
// it holds an escape.
func (w *jsonWalker) str() (end int, escaped bool, ok bool) {
	for j := w.i + 1; j < len(w.src); j++ {
		switch w.src[j] {
		case '"':
			w.i = j + 1
			return w.i, escaped, true
		case '\\':
			escaped = true
			j++ // past the escaped byte
		}
	}
	return len(w.src), escaped, false
}

// scalar reads a number, true, false or null at w.i.
func (w *jsonWalker) scalar() bool {
	rest := w.src[w.i:]
	for _, lit := range [...]string{"true", "false", "null"} {
		if strings.HasPrefix(rest, lit) {
			w.i += len(lit)
			return true
		}
	}
	j := w.i
	for j < len(w.src) && strings.IndexByte("0123456789+-.eE", w.src[j]) >= 0 {
		j++
	}
	if !validNumber(w.src[w.i:j]) {
		return false
	}
	w.i = j
	return true
}

// validNumber reports whether s is a JSON number: -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func validNumber(s string) bool {
	i := 0
	digits := func() bool {
		from := i
		for i < len(s) && isDigit(s[i]) {
			i++
		}
		return i > from
	}
	if i < len(s) && s[i] == '-' {
		i++
	}
	switch {
	case i < len(s) && s[i] == '0':
		i++
	case !digits():
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		if !digits() {
			return false
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if !digits() {
			return false
		}
	}
	return i == len(s)
}

func (w *jsonWalker) edit(start, end int, text string) {
	w.edits = append(w.edits, jsonEdit{start, end, text})
}

func (w *jsonWalker) apply() string {
	if len(w.edits) == 0 {
		return w.src
	}
	var b strings.Builder
	b.Grow(len(w.src))
	at := 0
	for _, e := range w.edits {
		b.WriteString(w.src[at:e.start])
		b.WriteString(e.text)
		at = e.end
	}
	b.WriteString(w.src[at:])
	return b.String()
}

// mayChange reports whether an escaped JSON string could change under rule 4 once decoded. An
// escape other than \u only stands for '"', '\', '/' or a control character, none of which is in a
// credential shape or an auth scheme, so without a \u escape the decoded text can only change when
// the raw text holds a shape's fixed prefix or starts with 'B'. Decoding allocates, and most
// escaped strings (quoted header values) need none.
func mayChange(raw string) bool {
	return raw[0] == 'B' || strings.Contains(raw, `\u`) || strings.Contains(raw, "eyJ") ||
		strings.Contains(raw, "AKIA") || strings.Contains(raw, "-----BEGIN ")
}

// unquote decodes a JSON string literal holding escapes; one that does not decode is used as
// written.
func unquote(lit string) string {
	var s string
	if json.Unmarshal([]byte(lit), &s) != nil {
		return lit[1 : len(lit)-1]
	}
	return s
}

// quote encodes s as a JSON string, leaving '<', '>' and '&' as they are.
func quote(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}
