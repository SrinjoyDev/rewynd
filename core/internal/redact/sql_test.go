package redact

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
)

// pos builds positional parameters "0", "1", … from values.
func pos(values ...string) []model.QueryParam {
	ps := make([]model.QueryParam, len(values))
	for i, v := range values {
		ps[i] = model.QueryParam{Key: strconv.Itoa(i), Value: v}
	}
	return ps
}

// named builds parameters from key, value pairs.
func named(kv ...string) []model.QueryParam {
	var ps []model.QueryParam
	for i := 0; i+1 < len(kv); i += 2 {
		ps = append(ps, model.QueryParam{Key: kv[i], Value: kv[i+1]})
	}
	return ps
}

const R = Marker

func TestParams(t *testing.T) {
	for _, c := range []struct {
		name     string
		stmt     string
		in, want []model.QueryParam
	}{
		// AC-2's statements and placeholder styles; the parameter bound to email keeps its value.
		{"password = $2", "SELECT id FROM users WHERE email = $1 AND password = $2",
			pos("a@b.example", "hunter2"), pos("a@b.example", R)},
		{"SET token = $1", "UPDATE users SET token = $1 WHERE id = $2", pos("t0k", "42"), pos(R, "42")},
		{"INSERT … (email, password_hash) VALUES ($1, $2)", "INSERT INTO users (email, password_hash) VALUES ($1, $2)",
			pos("a@b.example", "$2b$10$hash"), pos("a@b.example", R)},
		{"a multi-row INSERT", "INSERT INTO users (email, password_hash) VALUES ($1, $2), ($3, $4) RETURNING id",
			pos("a@b.example", "h1", "c@d.example", "h2"), pos("a@b.example", R, "c@d.example", R)},
		{"? placeholders by occurrence", "SELECT * FROM users WHERE email = ? AND password = ? LIMIT ?",
			pos("a@b.example", "hunter2", "1"), pos("a@b.example", R, "1")},
		{"? in an INSERT", "INSERT INTO `users` (`email`, `api_key`) VALUES (?, ?)", pos("a@b.example", "k"), pos("a@b.example", R)},
		{"psycopg2 %s", "UPDATE accounts SET api_key = %s WHERE owner = %s", pos("k-1", "ada"), pos(R, "ada")},
		{"psycopg2 %(name)s", "SELECT * FROM users WHERE email = %(email)s AND password = %(pw)s",
			named("email", "a@b.example", "pw", "hunter2"), named("email", "a@b.example", "pw", R)},
		{":name", "UPDATE users SET refresh_token = :rt WHERE id = :id", named("rt", "r-1", "id", "7"), named("rt", R, "id", "7")},
		{"@name, keyed with its sigil", "SELECT * FROM people WHERE ssn = @p1 AND name = @p2",
			named("@p1", "078-05-1120", "@p2", "ada"), named("@p1", R, "@p2", "ada")},
		{"a named parameter whose own name is sensitive", "SELECT 1", named("password", "x", "user", "ada"), named("password", R, "user", "ada")},
		{"<placeholder> <op> <column>", "SELECT * FROM users WHERE $1 = password OR $2::text = u.token",
			pos("x", "y"), pos(R, R)},
		{"qualified, quoted and cast columns", `SELECT * FROM "users" u WHERE "u"."password" = $1::text AND u.email = $2`,
			pos("x", "a@b.example"), pos(R, "a@b.example")},
		{"Sequelize", `INSERT INTO "Users" ("id","email","password","createdAt") VALUES (DEFAULT,$1,$2,$3) RETURNING "id"`,
			pos("a@b.example", "hunter2", "2026-10-28"), pos("a@b.example", R, "2026-10-28")},
		{"Prisma (camelCase, fully qualified)",
			`SELECT "public"."User"."id" FROM "public"."User" WHERE ("public"."User"."email" = $1 AND "public"."User"."passwordHash" = $2) LIMIT $3 OFFSET $4`,
			pos("a@b.example", "h", "1", "0"), pos("a@b.example", R, "1", "0")},
		{"IN lists", "DELETE FROM sessions WHERE token IN ($1, $2, $3) AND user_id = $4",
			pos("a", "b", "c", "9"), pos(R, R, R, "9")},
		{"NOT IN, LIKE, NOT ILIKE, <> and !=", "SELECT 1 FROM t WHERE secret NOT IN ($1) OR pwd LIKE $2 OR cvv NOT ILIKE $3 OR ssn <> $4 OR passwd != $5 OR name LIKE $6",
			pos("1", "2", "3", "4", "5", "6"), pos(R, R, R, R, R, "6")},
		{"a function around the placeholder", "UPDATE users SET password = crypt($1, gen_salt('bf')), name = $2 WHERE id = $3",
			pos("hunter2", "Ada", "1"), pos(R, "Ada", "1")},
		{"= ANY($1)", "SELECT * FROM api_tokens WHERE token = ANY($1::text[]) AND id > $2", pos("{a,b}", "0"), pos(R, "0")},
		{"CASE … END", "UPDATE users SET password = CASE WHEN $1 THEN $2 ELSE password END, name = $3",
			pos("true", "hunter2", "Ada"), pos(R, R, "Ada")},
		{"ON CONFLICT … SET", "INSERT INTO creds (user_id, token) VALUES ($1, $2) ON CONFLICT (user_id) DO UPDATE SET token = EXCLUDED.token",
			pos("1", "t"), pos("1", R)},
		{"the jsonb ? operator and :: casts are not placeholders", "SELECT * FROM t WHERE data ?| array['a'] AND id = $1::int AND token = $2::text",
			pos("1", "t"), pos("1", R)},
		{"dollar-quoted text is skipped", "SELECT $$ password = $1 $$, $tag$ token = $2 $tag$ FROM t WHERE id = $1 AND x = $2",
			pos("1", "2"), pos("1", "2")},

		// The single-string form is replaced whole when the statement touches a sensitive column.
		{"a values string, sensitive statement", "INSERT INTO users (email, password) VALUES (%s, %s)",
			named("values", "('a@b.example', 'hunter2')"), named("values", R)},
		{"a values string, plain statement", "SELECT * FROM posts WHERE id = %s", named("values", "(1,)"), named("values", "(1,)")},

		// Negative cases: nothing sensitive is bound, so nothing changes.
		{"no sensitive column", "SELECT id, title FROM posts WHERE user_id = $1", pos("42"), pos("42")},
		{"a quoted 'password' in data is not a column", "SELECT * FROM audit WHERE kind = 'password' AND actor = $1",
			pos("ada"), pos("ada")},
		{"a quoted 'password' does not make a values string sensitive", "SELECT * FROM audit WHERE kind = 'password = %s' AND actor = %s",
			named("values", "('ada',)"), named("values", "('ada',)")},
		{"comments are skipped", "SELECT * FROM t /* password = $1 */ WHERE id = $1 -- token = $2\n AND n = $2",
			pos("1", "2"), pos("1", "2")},
		{"a literal on the other side", "SELECT * FROM users WHERE password = 'x' AND id = $1", pos("1"), pos("1")},
		{"a sensitive column compared with another column", "SELECT * FROM a JOIN b ON a.token = b.token WHERE a.id = $1",
			pos("1"), pos("1")},

		// Rule 4 on every other value, and the markers ingest writes.
		{"credential shapes in values", "SELECT * FROM t WHERE a = $1 AND b = $2 AND c = $3",
			pos("Bearer xyz", "x "+testJWT, "plain"), pos(MarkerAuth, "x "+MarkerJWT, "plain")},
		{"empty values and the +N more marker are kept", "SELECT * FROM t WHERE password = $1",
			append(pos(""), model.QueryParam{Key: "…", Value: "+3 more"}), append(pos(""), model.QueryParam{Key: "…", Value: "+3 more"})},
		{"a parameter past the kept 100 is not touched", "SELECT * FROM t WHERE password = $150", pos("x"), pos("x")},
		{"no statement", "", pos("x"), pos("x")},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := append([]model.QueryParam(nil), c.in...)
			got := Params(c.stmt, in)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Params(%q, %v)\n got %v\nwant %v", c.stmt, c.in, got, c.want)
			}
			if !reflect.DeepEqual(in, c.in) {
				t.Errorf("Params changed its input: %v", in)
			}
			if reflect.DeepEqual(c.in, c.want) && len(in) > 0 && &got[0] != &in[0] {
				t.Error("Params copied a list it did not change")
			}
		})
	}
	if got := Params("SELECT 1", nil); got != nil {
		t.Errorf("Params(nil) = %v", got)
	}
}

func TestTokenizePlaceholders(t *testing.T) {
	for stmt, want := range map[string]string{
		"a = $1 AND b = $12 AND c = $0":            "0 11 -1",
		"a = ? AND b IN (?, ?) AND c ?| d":         "0 1 2",
		"a = %s AND b = %(nm)s AND c = %s %% 2":    "0 nm 1",
		"a = :x AND b = @y AND c::int = d AND @@v": "x y",
		"a = '?' AND b = \"?\" AND c = ?":          "0",
		"a = $q$ ? $1 $q$ AND b = ?":               "0",
		"unterminated 'literal ? $1":               "",
		"unterminated /* comment ? $1":             "",
		"unterminated \"ident ? $1":                "",
		"$$ never closed ? $1":                     "",
	} {
		var got []string
		for _, tk := range tokenize(stmt) {
			if tk.kind != tPlaceholder {
				continue
			}
			if tk.text != "" {
				got = append(got, tk.text)
			} else {
				got = append(got, strconv.Itoa(tk.pos))
			}
		}
		if g := strings.Join(got, " "); g != want {
			t.Errorf("tokenize(%q) placeholders = %q, want %q", stmt, g, want)
		}
	}
}

// FuzzParams runs the tokenizer and the binding over any statement: they never panic, never
// change a key or the length of the list, and only ever replace a value with a marker or with its
// shape-redacted self.
func FuzzParams(f *testing.F) {
	for _, s := range []string{
		"SELECT id FROM users WHERE email = $1 AND password = $2",
		"INSERT INTO users (email, password_hash) VALUES ($1, $2), ($3, $4)",
		"UPDATE t SET token = ? WHERE id = ?",
		"SELECT * FROM t WHERE a = %(pw)s AND b = %s",
		"SELECT $$ x $$, $a$ y $a$, 'it''s', \"q\"\"q\", `b`, /* c */ -- d\n :n @m @@v ?| ?? ::int",
		"INSERT INTO t (a, (b VALUES (((",
		"VALUES ( , ) , ( ",
		"%( %(x %(y)s %",
		"'unterminated",
		"$",
		"CASE END END ) ) password = = $1",
	} {
		f.Add(s, "hunter2")
	}
	f.Fuzz(func(t *testing.T, stmt, v string) {
		in := []model.QueryParam{
			{Key: "0", Value: v}, {Key: "1", Value: v}, {Key: "2", Value: v},
			{Key: "values", Value: v}, {Key: "pw", Value: v}, {Key: "@p1", Value: v}, {Key: "…", Value: v},
		}
		out := Params(stmt, append([]model.QueryParam(nil), in...))
		if len(out) != len(in) {
			t.Fatalf("Params returned %d parameters for %d", len(out), len(in))
		}
		for i := range in {
			got := out[i]
			if got.Key != in[i].Key {
				t.Fatalf("key %q became %q", in[i].Key, got.Key)
			}
			if got.Value != v && got.Value != Marker && got.Value != MarkerAuth && got.Value != Shapes(v) {
				t.Fatalf("value %q became %q", v, got.Value)
			}
		}
	})
}
