package ui

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// apiDocPath is the dashboard API's reference (REQ-061 criterion 2), from this package's folder.
var apiDocPath = filepath.Join("..", "..", "..", "docs", "dashboard-api.md")

// route is one pattern the package registers, as registered ("GET /api/v1/requests/{id}"), and
// the file and line that registers it.
type route struct {
	pattern, at string
}

// registeredRoutes reads the routes files register: every call of a function or method named
// HandleFunc or Handle with two arguments, whose first is the pattern. A pattern that is not a
// string literal cannot be read here, so it is an error rather than a route silently left out,
// and so is finding no route at all.
func registeredRoutes(fset *token.FileSet, files []*ast.File) ([]route, error) {
	var routes []route
	var errs []error
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
				return true
			}
			pos := fset.Position(call.Pos())
			at := fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line)
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				errs = append(errs, fmt.Errorf("%s: the %s pattern is not a string literal, so the API reference check cannot read it", at, sel.Sel.Name))
				return true
			}
			pattern, err := strconv.Unquote(lit.Value)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %v", at, err))
				return true
			}
			routes = append(routes, route{pattern, at})
			return true
		})
	}
	if len(routes) == 0 && len(errs) == 0 {
		errs = append(errs, errors.New("no HandleFunc or Handle call registers a route"))
	}
	return routes, errors.Join(errs...)
}

// packageRoutes reads the routes this package's own non-test Go files register.
func packageRoutes(t *testing.T) []route {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	routes, err := registeredRoutes(fset, files)
	if err != nil {
		t.Fatal(err)
	}
	return routes
}

// readAPIDoc reads docs/dashboard-api.md.
func readAPIDoc(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile(apiDocPath)
	if err != nil {
		t.Fatalf("%v (a sparse checkout must include the docs: git sparse-checkout add docs)", err)
	}
	return string(doc)
}

// undocumented are the routes the document does not name as code: the pattern exactly as
// registered, between backticks, so a documented route never stands in for a longer one.
func undocumented(routes []route, doc string) []string {
	var missing []string
	for _, r := range routes {
		if !strings.Contains(doc, "`"+r.pattern+"`") {
			missing = append(missing, r.pattern)
		}
	}
	return missing
}

// docRoute is a route as the document names it: a method and a path between backticks.
var docRoute = regexp.MustCompile("`((?:GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS) /[^`\\s]*)`")

// unregistered are the routes the document names that no file registers, which a reader would
// call in vain.
func unregistered(routes []route, doc string) []string {
	var stale []string
	for _, m := range docRoute.FindAllStringSubmatch(doc, -1) {
		if !slices.ContainsFunc(routes, func(r route) bool { return r.pattern == m[1] }) && !slices.Contains(stale, m[1]) {
			stale = append(stale, m[1])
		}
	}
	return stale
}

// TestAPIDocListsEveryRoute (REQ-061 criterion 2): docs/dashboard-api.md names, as code, every
// route the dashboard server registers, and names no route it does not. The routes are read from
// the package's source, and each is checked against the server's real mux, so a route the test
// reads is one the server serves.
func TestAPIDocListsEveryRoute(t *testing.T) {
	routes := packageRoutes(t)
	mux := newServer(Options{UIAddr: "127.0.0.1:4319"}).routes()
	for _, r := range routes {
		method, path, ok := strings.Cut(r.pattern, " ")
		if !ok {
			method, path = "GET", r.pattern
		}
		// A request to the pattern with each wildcard filled in reaches that pattern.
		target := regexp.MustCompile(`\{[^}]*\}`).ReplaceAllStringFunc(path, func(w string) string {
			if w == "{$}" {
				return ""
			}
			return "x"
		})
		if _, got := mux.Handler(httptest.NewRequest(method, target, nil)); got != r.pattern {
			t.Errorf("%s: %q read from the source, but %s %s reaches %q on the server's mux", r.at, r.pattern, method, target, got)
		}
	}
	doc := readAPIDoc(t)
	for _, p := range undocumented(routes, doc) {
		t.Errorf("docs/dashboard-api.md does not list `%s`: document its method, path, parameters, body, response, status codes and guards", p)
	}
	for _, p := range unregistered(routes, doc) {
		t.Errorf("docs/dashboard-api.md lists `%s`, which the dashboard server does not register", p)
	}
	if !t.Failed() {
		t.Logf("%d routes registered, all documented in docs/dashboard-api.md", len(routes))
	}
}

// TestAPIDocCoverageReportsGaps proves the check above fails when it should: a route missing
// from the document, including the real document with a route added to the real server, a route
// documented only by a shorter one, a documented route that is not registered, a pattern the
// check cannot read, and no route at all.
func TestAPIDocCoverageReportsGaps(t *testing.T) {
	realDoc := readAPIDoc(t)
	const meta = "mux.HandleFunc(\"GET /api/v1/meta\", s.meta)\n"
	cases := []struct {
		name        string
		body        string // statements of a function in package ui
		withPackage bool   // the package's own routes as well
		doc         string
		missing     []string
		stale       []string
		err         string
	}{
		{
			name: "every route documented",
			body: meta + "mux.Handle(\"POST /api/v1/clear\", h)",
			doc:  "| `GET /api/v1/meta` | boot data |\n| `POST /api/v1/clear` | clear |",
		},
		{
			name:    "an undocumented route",
			body:    meta + "mux.HandleFunc(\"GET /api/v1/secret\", s.secret)",
			doc:     "`GET /api/v1/meta`",
			missing: []string{"GET /api/v1/secret"},
		},
		{
			name:        "the real document and an undocumented route added to the real server",
			body:        "mux.HandleFunc(\"GET /api/v1/undocumented\", s.undocumented)",
			withPackage: true,
			doc:         realDoc,
			missing:     []string{"GET /api/v1/undocumented"},
		},
		{
			name:    "a route documented only by a shorter one, or not as code",
			body:    "mux.HandleFunc(\"GET /api/v1/requests\", s.list)\nmux.HandleFunc(\"GET /api/v1/requests/{id}\", s.detail)",
			doc:     "`GET /api/v1/requests` lists them; GET /api/v1/requests/{id} is one",
			missing: []string{"GET /api/v1/requests/{id}"},
		},
		{
			name:  "a documented route the server does not register",
			body:  meta,
			doc:   "`GET /api/v1/meta` and `DELETE /api/v1/requests`, twice: `DELETE /api/v1/requests`",
			stale: []string{"DELETE /api/v1/requests"},
		},
		{
			name: "a pattern that is not a string literal",
			body: meta + "mux.HandleFunc(\"GET \"+prefix+\"/stats\", s.stats)",
			doc:  "`GET /api/v1/meta`",
			err:  "the HandleFunc pattern is not a string literal",
		},
		{
			name: "no route at all",
			body: "mux.Handler(r)",
			err:  "no HandleFunc or Handle call registers a route",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "case.go", "package ui\n\nfunc routes() {\n"+c.body+"\n}\n", parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			routes, err := registeredRoutes(fset, []*ast.File{f})
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("error = %v, want one saying %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.withPackage {
				routes = append(packageRoutes(t), routes...)
			}
			if got := undocumented(routes, c.doc); !slices.Equal(got, c.missing) {
				t.Errorf("undocumented = %q, want %q", got, c.missing)
			}
			if got := unregistered(routes, c.doc); !slices.Equal(got, c.stale) {
				t.Errorf("unregistered = %q, want %q", got, c.stale)
			}
		})
	}
}
