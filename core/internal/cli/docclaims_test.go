package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// What the docs say exists (agent-loop REQ-161): every `rewynd <command> --flag` and every MCP
// tool name in the README, the agent texts and the language guide must exist in the real command
// tree and among the tools the real `rewynd mcp` registers, so a renamed or invented one fails
// here instead of misleading a developer or an agent.

// docClaimFiles are the documents read, relative to the repository root.
var docClaimFiles = []string{
	"README.md",
	"integrations/AGENTS.md",
	"integrations/claude-code/skills/rewynd/SKILL.md",
	"integrations/cursor/rewynd.mdc",
	"docs/languages.md",
}

func TestDocClaims(t *testing.T) {
	c := newDocChecker(t)
	tools := 0
	for _, name := range docClaimFiles {
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(name)))
			if err != nil {
				t.Fatalf("%v (a sparse checkout must include the docs: git sparse-checkout add integrations docs)", err)
			}
			r := c.check(name, src)
			for _, p := range r.problems {
				t.Error(p)
			}
			if r.commands == 0 {
				t.Errorf("%s: no rewynd command found, so the extraction no longer reads this file", name)
			}
			t.Logf("%s: %d rewynd commands and %d tool names read", name, r.commands, len(r.tools))
			tools += len(r.tools)
		})
	}
	if tools == 0 {
		t.Error("no MCP tool name found in any document, so the extraction no longer reads them")
	}
}

// TestDocClaimsReports shows each kind of wrong claim reported with its file and line (AC-2 is
// the first two cases), and the forms that must never be reported.
func TestDocClaimsReports(t *testing.T) {
	c := newDocChecker(t)
	readme, err := os.ReadFile(filepath.Join("..", "..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimRight(strings.ReplaceAll(string(readme), "\r\n", "\n"), "\n")
	added := strings.Count(base, "\n") + 4 // after base: a blank line, the fence, then the command

	cases := []struct {
		name, file, doc string
		want            []string
	}{
		{"AC-2 rewynd watch --since-now added to the README", "README.md",
			base + "\n\n```bash\nrewynd watch --since-now\n```\n",
			[]string{fmt.Sprintf("README.md:%d: unknown flag --since-now for rewynd watch", added)}},
		{"AC-2 rewynd watch --since-now in inline code", "doc.md",
			"Then wait:\nrun `rewynd watch --since-now --json`.\n",
			[]string{"doc.md:2: unknown flag --since-now for rewynd watch"}},
		{"unknown command", "doc.md",
			"```bash\nrewynd lst --json\n```\n",
			[]string{"doc.md:2: unknown command rewynd lst"}},
		{"unknown shorthand flag", "doc.md",
			"`rewynd export <id> -x out.html`\n",
			[]string{"doc.md:1: unknown flag -x for rewynd export"}},
		{"a flag that only another command has", "doc.md",
			"`rewynd ls --since <cursor>`\n",
			[]string{"doc.md:1: unknown flag --since for rewynd ls"}},
		{"a flag named in a fence line's comment", "doc.md",
			"```bash\nrewynd ls --json   # also --status 5xx, --slow --lookback\n```\n",
			[]string{"doc.md:2: unknown flag --lookback for rewynd ls"}},
		{"a flag in a commands table row", "doc.md",
			"| Command | What it does |\n|---|---|\n| `rewynd ls` | List requests (`--json`, `--since <cursor>`) |\n",
			[]string{"doc.md:3: unknown flag --since for rewynd ls"}},
		{"unknown MCP tool in the get_ form", "doc.md",
			"Then call `get_trace` with the id.\n",
			[]string{"doc.md:1: unknown tool get_trace"}},
		{"unknown MCP tool in a pseudo-code fence", "doc.md",
			"```\n1. clear\n2. wait_for_requests status=5xx\n```\n",
			[]string{"doc.md:3: unknown tool wait_for_requests"}},
		{"unknown MCP tool in a Tool table", "doc.md",
			"| Tool | Use it to |\n|---|---|\n| `diagnose` | Explain one request. |\n| `explain` | Explain one request. |\n",
			[]string{"doc.md:4: unknown tool explain"}},
		{"unknown MCP tool after the word tools", "doc.md",
			"Tools: `explain`\nand `clear`. `wait_for_request` takes `since`.\n",
			[]string{"doc.md:1: unknown tool explain"}},
		{"unknown MCP tool listed with a get_ tool", "doc.md",
			"Use `get_last_error`, `last_errors`\nor `list_requests`.\n",
			[]string{"doc.md:1: unknown tool last_errors"}},
		{"unknown MCP tool in bold prose", "doc.md",
			"1. **get_statistics** — what is recorded.\n",
			[]string{"doc.md:1: unknown tool get_statistics"}},
		{"unknown flag given as the CLI form of a tool input", "doc.md",
			"pass it as `since` (CLI:\n`--since-now`).\n",
			[]string{"doc.md:2: unknown flag --since-now for any rewynd command"}},
		{"never reported", "doc.md", strings.Join([]string{
			"Run `rewynd run -- python app.py --port 8000 --since-now`, `rewynd run npm run dev --watch` or",
			"`rewynd-run --anything uvicorn app:app`; install with `pip install rewynd` or",
			"`go install github.com/SrinjoyDev/rewynd/core/cmd/rewynd@latest`, call `rewynd.Start(ctx)`. Then",
			"`rewynd <command>`, `rewynd show <id> --json`, `rewynd watch --since <cursor> --service <your-service>`,",
			"`rewynd --help`, `rewynd help watch`, `rewynd ls -h`, `rewynd stats --save=before`, `rewynd completion bash`.",
			"Pass `--since` to wait from a cursor: `clear`, trigger, then read. `has_error`, `lookback_seconds`,",
			"`n_plus_one`, `unknown_service` and `npm_package_name` are not tools, and all tools take `service`.",
			"Tools: `get_stats`, `get_load_stats`, `list_requests`, `get_request`, `wait_for_request`,",
			"`diagnose`, `get_last_error`, `clear`. `wait_for_request` takes `status`, `path`, `has_error`,",
			"`slow`, `lookback_seconds` and `timeout_seconds`, and `get_stats`, `clear` and every wait return",
			"a cursor; pass it as `since` (CLI: `--since`), and `has_error` (CLI: `--has-error`) finds a job.",
			"1. **get_stats** — then **clear**, **trigger** and **wait_for_request**; Java takes `-Dotel.x=true`.",
			"",
			"```bash",
			"OTEL_SERVICE_NAME=billing rewynd run -- java -jar app.jar --since-now",
			"claude mcp add rewynd -- rewynd mcp --service <your-service>",
			"rewynd clear && rewynd ls --json | jq . # `rewynd show <id>` for one",
			"```",
			"",
			"```text",
			"$ rewynd version",
			"rewynd 0.0.0-dev",
			"```",
			"",
			"```python",
			"rewynd = list_users()",
			"```",
		}, "\n"), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.check(tc.file, []byte(tc.doc)).problems; !slices.Equal(got, tc.want) {
				t.Errorf("problems\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// docChecker holds what exists: the command tree and the registered MCP tools.
type docChecker struct {
	root     *cobra.Command
	commands []*cobra.Command // every command in the tree, root included
	tools    map[string]bool
	verbs    map[string]bool // the first word of each multi-word tool name: get, list, wait
}

func newDocChecker(t *testing.T) docChecker {
	t.Helper()
	c := docChecker{root: newRoot("0.0.0-docclaims"), tools: map[string]bool{}, verbs: map[string]bool{}}
	// Cobra adds these when it executes, so `rewynd help`, `rewynd completion` and --help are real.
	c.root.InitDefaultHelpCmd()
	c.root.InitDefaultCompletionCmd()
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmd.InitDefaultHelpFlag()
		c.commands = append(c.commands, cmd)
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(c.root)

	home := t.TempDir()
	cs := fixture{home: home, db: filepath.Join(home, "rewynd.sqlite")}.mcpSession(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list the tools of rewynd mcp: %v", err)
		}
		c.tools[tool.Name] = true
		if verb, _, ok := strings.Cut(tool.Name, "_"); ok {
			c.verbs[verb] = true
		}
	}
	if len(c.tools) == 0 {
		t.Fatal("rewynd mcp registered no tools")
	}
	return c
}

// docReport is what one document claims: the commands and tool names read, and each one that
// does not exist as "<file>:<line>: unknown <command|flag|tool> <name>".
type docReport struct {
	commands int
	tools    map[string]bool // "<file>:<line> <name>", once however many rules read it
	problems []string
}

func (r *docReport) problem(format string, args ...any) {
	if p := fmt.Sprintf(format, args...); !slices.Contains(r.problems, p) {
		r.problems = append(r.problems, p)
	}
}

var (
	docFenceRE = regexp.MustCompile("^(`{3,}|~{3,})\\s*([^`\\s]*)")
	// Shell and plain fences are read. Code in a programming or configuration language (go,
	// python, json, …) is an app's or a tool's own code, where `rewynd` or get_user is a name of
	// that code, not a claim about rewynd.
	docShellFences = map[string]bool{"": true, "text": true, "console": true, "shell": true, "sh": true,
		"bash": true, "zsh": true, "powershell": true, "pwsh": true}
	docTokenRE   = regexp.MustCompile(`<[^<>\n]*>|\S+`) // a placeholder such as <your command> is one word
	docEnvRE     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	docCommentRE = regexp.MustCompile(`(^|\s)#`)
	docFlagRE    = regexp.MustCompile(`^(?:--[A-Za-z][A-Za-z0-9-]*|-[A-Za-z])(?:=.*)?$`)
	docNameRE    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	docSnakeRE   = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$`)
	docToolsRE   = regexp.MustCompile(`(?i)\btools:?\s+$`)
	docListRE    = regexp.MustCompile(`^(?:\s*,\s*|\s*,?\s+(and|or)\s+)$`) // between two names of a list
	docCLIRE     = regexp.MustCompile(`CLI:\s*$`)                          // "`since` (CLI: `--since`)"

	// Words that end one shell command and start the next, and words that leave the next word in
	// the command's place: a prompt, or a launcher such as npx.
	docSeparators = map[string]bool{"&&": true, "||": true, ";": true, "|": true, "--": true}
	docPrefixes   = map[string]bool{"$": true, "npx": true, "sudo": true, "env": true, "exec": true}
)

// check reads a markdown document: its prose, inline code and tables, and its shell and plain
// fences.
func (c docChecker) check(file string, src []byte) docReport {
	r := docReport{tools: map[string]bool{}}
	var para []string
	paraLine := 0
	inTable, toolTable := false, false
	flush := func() {
		if len(para) > 0 {
			c.paragraph(&r, file, paraLine, strings.Join(para, "\n"))
		}
		para = nil
	}
	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if m := docFenceRE.FindStringSubmatch(t); m != nil {
			flush()
			inTable = false
			end := i + 1 // the closing fence, or the end of the document
			for ; end < len(lines); end++ {
				if e := strings.TrimSpace(lines[end]); strings.HasPrefix(e, m[1]) && strings.Trim(e, m[1][:1]) == "" {
					break
				}
			}
			if docShellFences[strings.ToLower(m[2])] {
				c.fence(&r, file, i+2, lines[i+1:end])
			}
			i = end
			continue
		}
		at := fmt.Sprintf("%s:%d", file, i+1)
		c.toolWords(&r, at, t)
		if strings.HasPrefix(t, "|") {
			flush()
			if !inTable { // the header row
				cells := docCells(t)
				inTable = true
				toolTable = len(cells) > 0 && slices.Contains([]string{"tool", "tools"}, strings.ToLower(strings.Trim(cells[0], " *`")))
				continue
			}
			c.tableRow(&r, at, t, toolTable)
			continue
		}
		inTable = false
		if t == "" {
			flush()
			continue
		}
		if len(para) == 0 {
			paraLine = i + 1
		}
		para = append(para, lines[i])
	}
	flush()
	return r
}

// fence reads the lines of a shell or plain fence. When some lines start with a $ prompt, only
// those are commands, and the others are their output.
func (c docChecker) fence(r *docReport, file string, first int, lines []string) {
	prompt := func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "$ ") }
	prompted := slices.ContainsFunc(lines, prompt)
	for k, l := range lines {
		if at := fmt.Sprintf("%s:%d", file, first+k); !prompted || prompt(l) {
			c.code(r, at, l, nil)
			c.toolWords(r, at, l)
		}
	}
}

// paragraph reads the inline code of a paragraph, which may run over several lines: each piece
// of code, the lists of names that are tool lists, and a flag given as the CLI form of a tool
// input.
func (c docChecker) paragraph(r *docReport, file string, first int, text string) {
	type name struct{ at, text string }
	var list []name // names joined by commas, with at most a final "and" or "or"
	afterTools, closed := false, false
	endList := func() {
		if afterTools || slices.ContainsFunc(list, func(n name) bool { return c.toolForm(n.text) }) {
			for _, n := range list {
				c.tool(r, n.at, n.text)
			}
		}
		list = nil
	}
	spans := docSpans(text)
	for k, s := range spans {
		at := fmt.Sprintf("%s:%d", file, first+strings.Count(text[:s.start], "\n"))
		c.code(r, at, s.text, nil)
		gap := text[:s.start]
		if k > 0 {
			gap = text[spans[k-1].end:s.start]
		}
		if docCLIRE.MatchString(gap) && strings.HasPrefix(s.text, "-") {
			c.anyCommandFlag(r, at, docTokenRE.FindString(s.text))
		}
		join := docListRE.FindStringSubmatch(gap)
		switch {
		case !docNameRE.MatchString(s.text):
			endList()
		case len(list) > 0 && !closed && join != nil:
			list, closed = append(list, name{at, s.text}), join[1] != ""
		default:
			endList()
			list, afterTools, closed = []name{{at, s.text}}, docToolsRE.MatchString(gap), false
		}
	}
	endList()
}

// tableRow reads a table body row. A first cell naming one rewynd command reads with the flags
// the other cells show for it, as in the README's command table; under a header "Tool", the
// first cell is a tool name.
func (c docChecker) tableRow(r *docReport, at, row string, toolTable bool) {
	cells := docCells(row)
	if len(cells) == 0 || strings.Trim(row, "|-: \t") == "" { // the line under the header
		return
	}
	var flags [][]string
	for _, cell := range cells[1:] {
		for _, s := range docSpans(cell) {
			if strings.HasPrefix(s.text, "-") {
				flags = append(flags, docTokenRE.FindAllString(s.text, -1))
			}
			c.code(r, at, s.text, nil)
		}
	}
	first := docSpans(cells[0])
	if len(first) != 1 {
		flags = nil
	}
	for _, s := range first {
		if toolTable && docNameRE.MatchString(s.text) {
			c.tool(r, at, s.text)
		}
		c.code(r, at, s.text, flags)
	}
}

// code reads one piece of code: an inline code span, or a line of a fence. A comment's inline
// code is read too, and when the line runs one rewynd command, the flags its comment names
// (`rewynd watch --json  # also --status, --since`) are that command's, as are the flags a table
// row shows for it (more).
func (c docChecker) code(r *docReport, at, text string, more [][]string) {
	code, comment := text, ""
	if loc := docCommentRE.FindStringIndex(text); loc != nil {
		code, comment = text[:loc[0]], text[loc[0]:]
	}
	var prose strings.Builder // the comment without its inline code
	last := 0
	for _, s := range docSpans(comment) {
		c.code(r, at, s.text, nil)
		prose.WriteString(comment[last:s.start])
		last = s.end
	}
	prose.WriteString(comment[last:])
	for _, w := range strings.FieldsFunc(prose.String(), func(ch rune) bool { return unicode.IsSpace(ch) || strings.ContainsRune("(),;[]", ch) }) {
		if w = strings.TrimRight(w, ".:"); docFlagRE.MatchString(w) {
			more = append(more, []string{w})
		}
	}
	invocations := docInvocations(code)
	if len(invocations) != 1 {
		more = nil
	}
	for _, args := range invocations {
		c.invocation(r, at, args, more)
	}
}

// docInvocations returns the arguments of each rewynd command in a line of shell: `rewynd` where
// a command starts (first, or after a separator, a prompt, a launcher or VAR=value), up to the
// next separator. Elsewhere it is an argument (`pip install rewynd`), and `rewynd-run`,
// `rewynd.Start` and `.../rewynd@latest` are other words.
func docInvocations(code string) [][]string {
	var words []string
	for _, w := range docTokenRE.FindAllString(code, -1) {
		if len(w) > 1 && strings.HasSuffix(w, ";") {
			words = append(words, w[:len(w)-1], ";")
		} else {
			words = append(words, w)
		}
	}
	var out [][]string
	start := true
	for i := 0; i < len(words); i++ {
		switch w := words[i]; {
		case docSeparators[w]:
			start = true
		case !start || docPrefixes[w] || docEnvRE.MatchString(w):
		case w == "rewynd":
			args := []string{}
			for i++; i < len(words) && !docSeparators[words[i]]; i++ {
				args = append(args, words[i])
			}
			out = append(out, args) // and the separator it stopped at starts the next command
		default:
			start = false
		}
	}
	return out
}

// invocation checks one `rewynd <args>`: its command must exist, and every flag in args and in
// more must be one that command takes.
func (c docChecker) invocation(r *docReport, at string, args []string, more [][]string) {
	r.commands++
	for i, a := range args { // [--json] is optional-flag notation
		if strings.HasPrefix(a, "[-") && strings.HasSuffix(a, "]") {
			args[i] = a[1 : len(a)-1]
		}
	}
	name := ""
	if i := slices.IndexFunc(args, func(a string) bool { return !strings.HasPrefix(a, "-") }); i >= 0 {
		name = args[i]
	}
	if docPlaceholder(name) { // `rewynd <command>` names no command
		return
	}
	cmd, rest, err := c.root.Find(args)
	if err != nil {
		r.problem("%s: unknown command rewynd %s", at, name)
		return
	}
	if cmd.DisableFlagParsing { // `rewynd run -- <cmd>`: the rest is the child command's
		return
	}
	for _, group := range append([][]string{rest}, more...) {
		for _, flag := range docUnknownFlags(cmd, group) {
			r.problem("%s: unknown flag %s for %s", at, flag, cmd.CommandPath())
		}
	}
}

// docUnknownFlags returns the flags in args that cmd does not take, skipping each known flag's
// value, as pflag parses them.
func docUnknownFlags(cmd *cobra.Command, args []string) []string {
	var unknown []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if len(a) < 2 || a[0] != '-' || a[1] >= '0' && a[1] <= '9' || docPlaceholder(strings.TrimLeft(a, "-")) {
			continue
		}
		var (
			f             *pflag.Flag
			shown         string
			valueAttached bool
		)
		if strings.HasPrefix(a, "--") {
			name, _, eq := strings.Cut(a[2:], "=")
			shown, valueAttached = "--"+name, eq
			if f = cmd.Flags().Lookup(name); f == nil {
				f = cmd.InheritedFlags().Lookup(name)
			}
		} else {
			shown, valueAttached = a[:2], len(a) > 2
			if f = cmd.Flags().ShorthandLookup(a[1:2]); f == nil {
				f = cmd.InheritedFlags().ShorthandLookup(a[1:2])
			}
		}
		switch {
		case f == nil:
			unknown = append(unknown, shown)
		case !valueAttached && f.NoOptDefVal == "":
			i++ // its value
		}
	}
	return unknown
}

// anyCommandFlag checks a flag the docs give as the CLI form of an MCP input, which some command
// must take.
func (c docChecker) anyCommandFlag(r *docReport, at, flag string) {
	for _, cmd := range c.commands {
		if len(docUnknownFlags(cmd, []string{flag})) == 0 {
			return
		}
	}
	r.problem("%s: unknown flag %s for any rewynd command", at, docUnknownFlags(c.root, []string{flag})[0])
}

// MCP tool names are read only where a name can only be a tool, so ordinary words (clear,
// trigger, status) and other snake_case names (has_error, n_plus_one, npm_package_name) are never
// reported:
//   - a word in the verb_noun form of the registered tools (get_, list_, wait_), in prose or code;
//     no input, output or other name in the docs starts with those verbs;
//   - the first column of a table headed "Tool";
//   - every name in a list of code names (`a`, `b` and `c`) that follows the word "tools" or
//     holds a verb_noun tool, as the docs list the tools.

// toolForm reports a name in the verb_noun form of the registered tools.
func (c docChecker) toolForm(w string) bool {
	verb, _, _ := strings.Cut(w, "_")
	return c.verbs[verb] && docSnakeRE.MatchString(w)
}

// toolWords reads the words of a line in the verb_noun form of the registered tools.
func (c docChecker) toolWords(r *docReport, at, line string) {
	for _, w := range strings.Fields(line) {
		w = strings.TrimLeft(w, "`*\"'([{")
		w, _, _ = strings.Cut(w, "(") // get_request(id)
		w, _, _ = strings.Cut(w, "=")
		if w = strings.TrimRight(w, "`*\"',.;:!?)]}"); c.toolForm(w) {
			c.tool(r, at, w)
		}
	}
}

func (c docChecker) tool(r *docReport, at, name string) {
	r.tools[at+" "+name] = true
	if !c.tools[name] {
		r.problem("%s: unknown tool %s", at, name)
	}
}

// docPlaceholder reports a word that stands for something: <id>, [args...], {name}, $VAR, ….
func docPlaceholder(w string) bool {
	for _, p := range []string{"<>", "[]", "{}"} {
		if strings.HasPrefix(w, p[:1]) && strings.HasSuffix(w, p[1:]) {
			return true
		}
	}
	return strings.HasPrefix(w, "$") || strings.Trim(w, ".…") == ""
}

type docSpan struct {
	start, end int // offsets of the opening backticks and past the closing ones
	text       string
}

// docSpans returns the inline code spans in s, as CommonMark finds them: a run of n backticks up
// to the next run of exactly n, a line break inside read as a space.
func docSpans(s string) []docSpan {
	run := func(i int) int {
		n := 0
		for i+n < len(s) && s[i+n] == '`' {
			n++
		}
		return n
	}
	var spans []docSpan
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		n := run(i)
		end := -1
		for j := i + n; j < len(s); {
			if s[j] != '`' {
				j++
				continue
			}
			m := run(j)
			if m == n {
				end = j
				break
			}
			j += m
		}
		if end < 0 { // no closing run: literal backticks
			i += n
			continue
		}
		text := strings.ReplaceAll(s[i+n:end], "\n", " ")
		if len(text) > 2 && text[0] == ' ' && text[len(text)-1] == ' ' {
			text = text[1 : len(text)-1]
		}
		spans = append(spans, docSpan{start: i, end: end + n, text: text})
		i = end + n
	}
	return spans
}

// docCells splits a table row at each unescaped pipe, as GitHub's tables do, code spans included.
func docCells(row string) []string {
	var cells []string
	last := 0
	for i := 0; i < len(row); i++ {
		if row[i] == '|' && (i == 0 || row[i-1] != '\\') {
			cells = append(cells, row[last:i])
			last = i + 1
		}
	}
	cells = append(cells, row[last:])
	if len(cells) > 0 && strings.TrimSpace(cells[0]) == "" {
		cells = cells[1:]
	}
	if len(cells) > 0 && strings.TrimSpace(cells[len(cells)-1]) == "" {
		cells = cells[:len(cells)-1]
	}
	return cells
}
