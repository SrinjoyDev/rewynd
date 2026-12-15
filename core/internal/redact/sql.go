package redact

import (
	"strconv"
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// Params redacts a query's parameters and returns them; the input slice is never changed, and is
// returned as it is when nothing in it needs redacting. A parameter becomes Marker when its name
// is sensitive (rule 2), when the statement binds it to a sensitive column (rule 3), or, for a
// driver's single "values" string that cannot be mapped to columns, when the statement references
// any sensitive column. Every other value is redacted as a value (rule 4).
func Params(statement string, params []model.QueryParam) []model.QueryParam {
	if len(params) == 0 {
		return params
	}
	var b binding
	if mentionsStem(statement) { // otherwise it names no sensitive column
		b = bindStatement(statement)
	}
	var out []model.QueryParam
	for i, p := range params {
		v := p.Value
		switch {
		case p.Key == "…": // the "+N more" marker ingest appends past 100 parameters
		case v == "":
		case SensitiveKey(p.Key), p.Key == "values" && b.sensitive, b.bound(p.Key):
			v = Marker
		default:
			v = value(v)
		}
		if v != p.Value {
			if out == nil {
				out = append([]model.QueryParam(nil), params...)
			}
			out[i].Value = v
		}
	}
	if out == nil {
		return params
	}
	return out
}

// A small SQL tokenizer, not a parser (Technical Design §5.4). It skips string literals,
// dollar-quoted strings and comments, so text inside them is never read as a column or a
// placeholder, and it reads quoted identifiers ("password", `token`) as the columns they name, as
// ORMs such as Sequelize and Prisma quote every one. It never fails: malformed SQL just yields
// fewer bindings.

type tokKind uint8

const (
	tIdent tokKind = iota + 1 // a name, unquoted or quoted; keywords are identifiers too
	tPlaceholder
	tOp    // = <> != and the other operators
	tPunct // ( ) , . ; ::
	tOther // literals and anything else
)

type token struct {
	kind tokKind
	text string // the name (without quotes), operator or punctuation; a named placeholder's name
	pos  int    // a positional placeholder's 0-based index, or -1
}

// tokenize splits a statement into tokens. Positional placeholders are numbered as their drivers
// number them: $n is index n-1, and ? and %s count by occurrence.
func tokenize(s string) []token {
	toks := make([]token, 0, len(s)/5+4)
	anon := 0
	add := func(k tokKind, text string) { toks = append(toks, token{kind: k, text: text, pos: -1}) }
	for i := 0; i < len(s); {
		c := s[i]
		next := byte(0)
		if i+1 < len(s) {
			next = s[i+1]
		}
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && next == '-': // a line comment
			i = skipTo(s, i+2, "\n")
		case c == '/' && next == '*': // a block comment
			i = skipTo(s, i+2, "*/")
		case c == '\'': // a string literal; '' is a quote inside it
			i = skipQuoted(s, i, '\'')
			add(tOther, "")
		case c == '"' || c == '`': // a quoted identifier
			end := skipQuoted(s, i, c)
			name := s[i+1 : end]
			if name != "" && name[len(name)-1] == c { // closed
				name = name[:len(name)-1]
			}
			add(tIdent, name)
			i = end
		case c == '$' && isDigit(next): // $1
			j := scan(s, i+1, isDigit)
			pos := -1
			if n, err := strconv.Atoi(s[i+1 : j]); err == nil && n > 0 {
				pos = n - 1
			}
			toks = append(toks, token{kind: tPlaceholder, pos: pos})
			i = j
		case c == '$' && (next == '$' || isIdentStart(next)): // $tag$ … $tag$, or a stray $
			if tagEnd := scan(s, i+1, isTagPart); tagEnd < len(s) && s[tagEnd] == '$' {
				tag := s[i : tagEnd+1]
				i = tagEnd + 1
				if j := strings.Index(s[i:], tag); j >= 0 {
					i += j + len(tag)
				} else {
					i = len(s)
				}
				add(tOther, "")
			} else {
				add(tOther, "$")
				i++
			}
		case c == '?':
			if next == '?' || next == '|' || next == '&' { // ?? ?| ?& are operators (jsonb, PDO)
				add(tOp, s[i:i+2])
				i += 2
				break
			}
			toks = append(toks, token{kind: tPlaceholder, pos: anon})
			anon++
			i++
		case c == '%' && next == 's' && (i+2 >= len(s) || !isIdentPart(s[i+2])): // psycopg2 %s
			toks = append(toks, token{kind: tPlaceholder, pos: anon})
			anon++
			i += 2
		case c == '%' && next == '(': // psycopg2 %(name)s
			if j := strings.IndexByte(s[i:], ')'); j > 0 && i+j+1 < len(s) && s[i+j+1] == 's' {
				toks = append(toks, token{kind: tPlaceholder, text: s[i+2 : i+j], pos: -1})
				i += j + 2
			} else {
				add(tOp, "%")
				i++
			}
		case c == '%' && next == '%': // an escaped percent sign
			add(tOp, "%")
			i += 2
		case c == ':' && next == ':': // a cast
			add(tPunct, "::")
			i += 2
		case (c == ':' || c == '@') && isIdentStart(next): // :name, @name
			j := scan(s, i+1, isIdentPart)
			toks = append(toks, token{kind: tPlaceholder, text: s[i+1 : j], pos: -1})
			i = j
		case c == '@' && next == '@': // @@system_variable
			i = scan(s, i+2, isIdentPart)
			add(tOther, "")
		case isDigit(c) || c == '.' && isDigit(next): // a number
			i = scan(s, i+1, func(b byte) bool { return isIdentPart(b) || b == '.' })
			add(tOther, "")
		case isIdentStart(c):
			j := scan(s, i+1, isIdentPart)
			add(tIdent, s[i:j])
			i = j
		default:
			n := 1
			if two := s[i:min(i+2, len(s))]; two == "<>" || two == "!=" || two == "<=" || two == ">=" || two == "=>" || two == ":=" {
				n = 2
			}
			switch op := s[i : i+n]; op {
			case "(", ")", ",", ".", ";":
				add(tPunct, op)
			default:
				add(tOp, op)
			}
			i += n
		}
	}
	return toks
}

func skipTo(s string, from int, end string) int {
	if j := strings.Index(s[from:], end); j >= 0 {
		return from + j + len(end)
	}
	return len(s)
}

// skipQuoted returns the offset just past the quoted text starting at s[i]; a doubled quote is
// one quote inside it. An unclosed quote runs to the end.
func skipQuoted(s string, i int, q byte) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] == q {
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1
		}
	}
	return len(s)
}

func scan(s string, i int, ok func(byte) bool) int {
	for i < len(s) && ok(s[i]) {
		i++
	}
	return i
}

func isDigit(b byte) bool { return '0' <= b && b <= '9' }
func isIdentStart(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || b == '_' || b >= 0x80
}
func isIdentPart(b byte) bool { return isTagPart(b) || b == '$' }
func isTagPart(b byte) bool   { return isIdentStart(b) || isDigit(b) }

// binding is what a statement says about its parameters: the placeholders bound to a sensitive
// column, and whether it references a sensitive column at all.
type binding struct {
	positions map[int]bool
	names     map[string]bool
	sensitive bool
}

// bound reports whether the parameter with this key is bound to a sensitive column: a 0-based
// position, or a name, with or without its :, @ or $ sigil.
func (b binding) bound(key string) bool {
	if n, err := strconv.Atoi(key); err == nil && isDigits(key) {
		return b.positions[n]
	}
	return b.names[strings.TrimLeft(key, ":@$")]
}

func (b *binding) bind(t token) {
	switch {
	case t.pos >= 0:
		if b.positions == nil {
			b.positions = map[int]bool{}
		}
		b.positions[t.pos] = true
	case t.text != "":
		if b.names == nil {
			b.names = map[string]bool{}
		}
		b.names[t.text] = true
	}
}

// bindStatement finds the placeholders a statement binds to sensitive columns, in three shapes:
//   - <column> <op> <expression> and <placeholder> <op> <column>, where op is =, <>, !=, LIKE,
//     ILIKE or IN, optionally after NOT; this covers SET column = … too. Every placeholder in the
//     expression is bound, so "password = crypt($1, password)" and "token IN ($1, $2)" are;
//   - INSERT … (<columns>) VALUES (<expressions>)[, (…)], paired by position.
func bindStatement(s string) binding {
	var b binding
	toks := tokenize(s)
	for i, t := range toks {
		if t.kind == tIdent && !b.sensitive && SensitiveColumn(t.text) {
			b.sensitive = true
		}
		switch {
		case isComparison(t):
			if col, ok := columnBefore(toks, i); ok && SensitiveColumn(col) {
				for _, p := range expression(toks, i+1) {
					b.bind(p)
				}
			}
			if p, ok := placeholderBefore(toks, i); ok {
				if col, ok := columnAt(toks, i+1); ok && SensitiveColumn(col) {
					b.bind(p)
				}
			}
		case t.kind == tIdent && (strings.EqualFold(t.text, "VALUES") || strings.EqualFold(t.text, "VALUE")):
			bindValues(toks, i, &b)
		}
	}
	return b
}

func isComparison(t token) bool {
	switch t.kind {
	case tOp:
		return t.text == "=" || t.text == "<>" || t.text == "!="
	case tIdent:
		return strings.EqualFold(t.text, "LIKE") || strings.EqualFold(t.text, "ILIKE") || strings.EqualFold(t.text, "IN")
	}
	return false
}

// columnBefore returns the column on the left of the comparison at toks[i]: the last name of a
// dotted chain (u.password), past a NOT and past casts (password::text).
func columnBefore(toks []token, i int) (string, bool) {
	j := i - 1
	if j >= 0 && toks[j].kind == tIdent && strings.EqualFold(toks[j].text, "NOT") {
		j--
	}
	j = skipCastsBack(toks, j)
	if j >= 0 && toks[j].kind == tIdent {
		return toks[j].text, true
	}
	return "", false
}

// placeholderBefore returns the placeholder on the left of the comparison at toks[i] ($1::text = …).
func placeholderBefore(toks []token, i int) (token, bool) {
	j := skipCastsBack(toks, i-1)
	if j >= 0 && toks[j].kind == tPlaceholder {
		return toks[j], true
	}
	return token{}, false
}

// skipCastsBack steps back over trailing "::type" casts ending at toks[j].
func skipCastsBack(toks []token, j int) int {
	for j >= 2 && toks[j].kind == tIdent && toks[j-1].kind == tPunct && toks[j-1].text == "::" {
		j -= 2
	}
	return j
}

// columnAt returns the column a dotted chain starting at toks[i] names, if one starts there.
func columnAt(toks []token, i int) (string, bool) {
	if i >= len(toks) || toks[i].kind != tIdent {
		return "", false
	}
	for i+2 < len(toks) && toks[i+1].kind == tPunct && toks[i+1].text == "." && toks[i+2].kind == tIdent {
		i += 2
	}
	return toks[i].text, true
}

// expressionEnds are the keywords that end the right-hand side of a comparison.
var expressionEnds = map[string]bool{
	"AND": true, "OR": true, "WHERE": true, "FROM": true, "GROUP": true, "ORDER": true, "LIMIT": true,
	"OFFSET": true, "RETURNING": true, "HAVING": true, "UNION": true, "JOIN": true, "ON": true,
	"THEN": true, "WHEN": true, "ELSE": true, "END": true, "SET": true, "VALUES": true, "USING": true,
}

// expression returns the placeholders of the expression starting at toks[i]: up to a ',' ')' or
// ';' at its own depth, a comparison, or a keyword of expressionEnds. Parentheses and CASE … END
// nest.
func expression(toks []token, i int) []token {
	var phs []token
	depth := 0
	for ; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t.kind == tPlaceholder:
			phs = append(phs, t)
		case t.kind == tPunct && t.text == "(", t.kind == tIdent && strings.EqualFold(t.text, "CASE"):
			depth++
		case t.kind == tPunct && t.text == ")", depth > 0 && t.kind == tIdent && strings.EqualFold(t.text, "END"):
			if depth == 0 {
				return phs
			}
			depth--
		case depth == 0 && (t.kind == tPunct && (t.text == "," || t.text == ";") || isComparison(t) && t.kind == tOp):
			return phs
		case depth == 0 && t.kind == tIdent && expressionEnds[strings.ToUpper(t.text)]:
			return phs
		}
	}
	return phs
}

// bindValues pairs the rows after VALUES at toks[v] with the column list just before it.
func bindValues(toks []token, v int, b *binding) {
	cols, ok := columnList(toks, v-1)
	if !ok {
		return
	}
	for i := v + 1; i < len(toks) && toks[i].kind == tPunct && toks[i].text == "("; {
		col, depth := 0, 0
	row:
		for i++; i < len(toks); i++ {
			t := toks[i]
			switch {
			case t.kind == tPunct && t.text == "(":
				depth++
			case t.kind == tPunct && t.text == ")" && depth > 0:
				depth--
			case t.kind == tPunct && t.text == ")":
				break row
			case t.kind == tPunct && t.text == "," && depth == 0:
				col++
			case t.kind == tPlaceholder && col < len(cols) && SensitiveColumn(cols[col]):
				b.bind(t)
			}
		}
		// Past the row's ')': another row follows a ','.
		if i+2 >= len(toks) || toks[i+1].kind != tPunct || toks[i+1].text != "," {
			return
		}
		i += 2
	}
}

// columnList reads the parenthesized list of column names ending at toks[end] (a ')').
func columnList(toks []token, end int) ([]string, bool) {
	if end < 0 || toks[end].kind != tPunct || toks[end].text != ")" {
		return nil, false
	}
	var cols []string
	for i := end - 1; i >= 0; i-- {
		t := toks[i]
		switch {
		case t.kind == tPunct && t.text == "(":
			for l, r := 0, len(cols)-1; l < r; l, r = l+1, r-1 {
				cols[l], cols[r] = cols[r], cols[l]
			}
			return cols, len(cols) > 0
		case t.kind == tIdent && (i == end-1 || toks[i+1].kind == tPunct && toks[i+1].text == ","):
			cols = append(cols, t.text)
		case t.kind == tPunct && (t.text == "," || t.text == "."):
		case t.kind == tIdent: // the qualifier of a dotted name
		default:
			return nil, false
		}
	}
	return nil, false
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
