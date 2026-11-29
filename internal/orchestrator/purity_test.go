package orchestrator

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Every non-test source file of this package is named here as pure or as
// glue. A file that is not named fails the test, so a new file cannot slip in
// without someone choosing its class.
//
// Pure files import nothing that can read the clock, the network, a file, the
// environment, a program or a random source, and their text calls none of
// them. The one glue file may import config and harness, and may hold only
// the functions listed below. It holds no decision.
var (
	pureFiles = map[string]bool{
		"actions.go": true, "comments.go": true, "configfacts.go": true, "decide.go": true,
		"plan.go": true, "safetext.go": true, "snapshot.go": true, "trigger.go": true,
	}
	glueFiles = map[string]bool{"glue.go": true}
	glueFuncs = map[string]bool{"FromConfig": true, "PromptParts": true}
)

var (
	pureImports = map[string]bool{
		"bytes": true, "encoding/json": true, "errors": true, "fmt": true, "regexp": true, "slices": true,
		"sort": true, "strconv": true, "strings": true, "time": true, "unicode": true, "unicode/utf8": true,
		"github.com/openagentix/factory/internal/api":   true,
		"github.com/openagentix/factory/internal/store": true, // for store.PlannedStep only
	}
	glueImports = map[string]bool{
		"slices": true,
		"github.com/openagentix/factory/internal/api":     true,
		"github.com/openagentix/factory/internal/config":  true,
		"github.com/openagentix/factory/internal/harness": true,
	}
	forbidden = regexp.MustCompile(`\b(exec\.|os\.|net\.|http\.|rand\.|ioutil\.|syscall\.|filepath\.|runtime\.|unsafe\.|` +
		`time\.(Now|Since|Until|Sleep|After|AfterFunc|Tick|NewTimer|NewTicker|Local|LoadLocation)\b|` +
		`api\.NewRunID|store\.(Open|New))`)
	// Decision words that glue must not use.
	glueBanned = regexp.MustCompile(`\b(Plan|Decide|Snapshot|Hold|StartWork|ticketVerdict|globalBlock)\b|api\.Held|api\.End`)
)

// purityProblems checks every non-test file in dir and says what is wrong.
func purityProblems(dir string) []string {
	var out []string
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	sort.Strings(files)
	scanned := 0
	for _, path := range files {
		name := filepath.Base(path)
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		src, err := os.ReadFile(path)
		if err != nil {
			return append(out, name+": "+err.Error())
		}
		var allowed map[string]bool
		switch {
		case pureFiles[name]:
			allowed = pureImports
		case glueFiles[name]:
			allowed = glueImports
		default:
			out = append(out, name+": a file this test does not know. Add it to pureFiles or glueFiles")
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments)
		if err != nil {
			out = append(out, name+": "+err.Error())
			continue
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if !allowed[p] {
				out = append(out, name+": imports "+p)
			}
		}
		if m := forbidden.Find(src); m != nil {
			out = append(out, name+": uses "+string(m))
		}
		if glueFiles[name] {
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if d.Recv != nil || !glueFuncs[d.Name.Name] {
						out = append(out, name+": function "+d.Name.Name+" is not in the glue list")
					}
				case *ast.GenDecl:
					if d.Tok != token.IMPORT {
						out = append(out, name+": glue holds a declaration other than imports and functions")
					}
				}
			}
			// Look at code only: comments may use the words.
			var code strings.Builder
			ast.Inspect(f, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					code.WriteString(id.Name + " ")
				}
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok {
						code.WriteString(x.Name + "." + sel.Sel.Name + " ")
					}
				}
				return true
			})
			if m := glueBanned.FindString(code.String()); m != "" {
				out = append(out, name+": glue uses the decision word "+m)
			}
		}
	}
	if scanned < 5 {
		out = append(out, "too few source files were scanned")
	}
	return out
}

func TestEveryFileIsClassifiedAndClean(t *testing.T) {
	for _, p := range purityProblems(".") {
		t.Error(p)
	}
	// Every file that is named must exist, so the lists do not rot.
	for name := range pureFiles {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("pure file %s is listed and missing", name)
		}
	}
	for name := range glueFiles {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("glue file %s is listed and missing", name)
		}
	}
}

// The checker must be able to fail. Each case builds a package in a temp
// directory and expects a problem.
func TestPurityCheckerCatchesBadFiles(t *testing.T) {
	base := map[string]string{}
	for n := range pureFiles {
		base[n] = "package x\n"
	}
	base["glue.go"] = "package x\n"
	cases := map[string]map[string]string{
		"unknown new file":       {"newthing.go": "package x\n"},
		"time.Now in decide":     {"decide.go": "package x\nimport \"time\"\nvar _ = time.Now()\n"},
		"os import in pure file": {"plan.go": "package x\nimport \"os\"\nvar _ = os.Args\n"},
		"exec in pure file":      {"trigger.go": "package x\nimport \"os/exec\"\nvar _ = exec.Command\n"},
		"rand import":            {"actions.go": "package x\nimport \"math/rand\"\nvar _ = rand.Int\n"},
		"http import":            {"comments.go": "package x\nimport \"net/http\"\nvar _ = http.Get\n"},
		"glue with a decision":   {"glue.go": "package x\nfunc FromConfig() {}\nfunc ticketVerdict() {}\n"},
		"glue with a method":     {"glue.go": "package x\ntype T struct{}\nfunc (T) FromConfig() {}\n"},
		"glue with a type":       {"glue.go": "package x\ntype T struct{}\n"},
		"glue using hold words":  {"glue.go": "package x\nfunc FromConfig() { _ = Hold{} }\n"},
		"glue reading a file":    {"glue.go": "package x\nimport \"os\"\nfunc FromConfig() { os.ReadFile(\"x\") }\n"},
	}
	for name, over := range cases {
		dir := t.TempDir()
		for n, c := range base {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for n, c := range over {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if len(purityProblems(dir)) == 0 {
			t.Errorf("%s: no problem found", name)
		}
	}
	// A clean copy of the same layout passes.
	dir := t.TempDir()
	for n, c := range base {
		_ = os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600)
	}
	if p := purityProblems(dir); len(p) != 0 {
		t.Errorf("clean layout reported %v", p)
	}
}
