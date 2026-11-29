package orchestrator

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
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
// Pure files import only the packages listed below, with no alias and no dot,
// have no init function, and use from each package only what is allowed. They
// cannot read the clock, the network, a file, the environment, a program or a
// random source. The one glue file may import config and harness, may hold
// only the functions listed below, and may call only the listed functions and
// methods. It holds no decision.
//
// The checks look at the syntax tree. A call is judged by the path of the
// package it resolves to, not by its spelling.
const modPath = "github.com/openagentix/factory/internal/"

var (
	pureFiles = map[string]bool{
		"actions.go": true, "comments.go": true, "configfacts.go": true, "decide.go": true,
		"plan.go": true, "safetext.go": true, "snapshot.go": true, "trigger.go": true,
	}
	glueFiles = map[string]bool{"glue.go": true}
	glueFuncs = map[string]bool{"FromConfig": true, "PromptParts": true}

	pureImports = map[string]bool{
		"bytes": true, "encoding/json": true, "errors": true, "fmt": true, "regexp": true, "slices": true,
		"sort": true, "strconv": true, "strings": true, "time": true, "unicode": true, "unicode/utf8": true,
		modPath + "api": true, modPath + "store": true,
	}
	glueImports = map[string]bool{
		"slices": true, modPath + "api": true, modPath + "config": true, modPath + "harness": true,
	}

	// allowOnly lists the only names a file may use from a package. A package
	// that is not here is limited by denySel only.
	pureAllow = map[string]map[string]bool{
		"time":            {"Time": true},
		modPath + "store": {"PlannedStep": true, "StepPush": true, "StepPullRequest": true, "StepComment": true, "StepLabel": true},
	}
	pureDeny = map[string]map[string]bool{
		modPath + "api": {"NewRunID": true},
		// Fprint and Sprint are fine: the only writers a pure file can
		// reach are values it made itself, because os is not importable.
		"fmt": {"Print": true, "Printf": true, "Println": true, "Scan": true, "Scanf": true, "Scanln": true,
			"Fscan": true, "Fscanf": true, "Fscanln": true},
	}
	glueAllow = map[string]map[string]bool{
		"slices":            {"Clone": true},
		modPath + "api":     {"Task": true},
		modPath + "config":  {"Config": true},
		modPath + "harness": {"PromptParts": true},
	}
	glueCalls   = map[string]bool{"Ok": true, "Failed": true, "TriggerJSON": true, "TriggerText": true, "append": true}
	glueMethods = map[string]bool{"Factory": true, "Commit": true, "AllTaskNames": true, "LoadedTask": true, "Runnable": true}
	glueBanned  = regexp.MustCompile(`\b(Plan|Decide|Snapshot|Hold|StartWork|ticketVerdict|globalBlock)\b|api\.Held|api\.End`)
)

// purityProblems checks every non-test file in dir and says what is wrong.
func purityProblems(dir string) []string {
	var out []string
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	sort.Strings(files)
	scanned := 0
	for _, file := range files {
		name := filepath.Base(file)
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		isGlue := glueFiles[name]
		if !isGlue && !pureFiles[name] {
			out = append(out, name+": a file this test does not know. Add it to pureFiles or glueFiles")
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			out = append(out, name+": "+err.Error())
			continue
		}
		allowedImports := pureImports
		if isGlue {
			allowedImports = glueImports
		}
		local := map[string]string{} // local package name to import path
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if imp.Name != nil {
				out = append(out, name+": the import of "+p+" has a name or a dot")
				continue
			}
			if !allowedImports[p] {
				out = append(out, name+": imports "+p)
				continue
			}
			local[path.Base(p)] = p
		}
		var idents strings.Builder
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name == "init" {
					out = append(out, name+": has an init function")
				}
				if isGlue && (d.Recv != nil || !glueFuncs[d.Name.Name]) {
					out = append(out, name+": function "+d.Name.Name+" is not in the glue list")
				}
			case *ast.GenDecl:
				if isGlue && d.Tok != token.IMPORT {
					out = append(out, name+": glue holds a declaration other than imports and functions")
				}
			}
		}
		pkgOf := func(e ast.Expr) (string, bool) {
			id, ok := e.(*ast.Ident)
			if !ok {
				return "", false
			}
			p, ok := local[id.Name]
			return p, ok
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				idents.WriteString(n.Name + " ")
			case *ast.SelectorExpr:
				p, ok := pkgOf(n.X)
				if !ok {
					break
				}
				sel := n.Sel.Name
				idents.WriteString(path.Base(p) + "." + sel + " ")
				if isGlue {
					if !glueAllow[p][sel] {
						out = append(out, name+": uses "+path.Base(p)+"."+sel+", which glue may not")
					}
				} else if a, ok := pureAllow[p]; ok && !a[sel] {
					out = append(out, name+": uses "+path.Base(p)+"."+sel)
				} else if pureDeny[p][sel] {
					out = append(out, name+": uses "+path.Base(p)+"."+sel)
				}
			case *ast.CallExpr:
				if !isGlue {
					break
				}
				fun := n.Fun
				for {
					if ix, ok := fun.(*ast.IndexExpr); ok {
						fun = ix.X
					} else if ix, ok := fun.(*ast.IndexListExpr); ok {
						fun = ix.X
					} else {
						break
					}
				}
				switch fn := fun.(type) {
				case *ast.Ident:
					if !glueCalls[fn.Name] {
						out = append(out, name+": glue calls "+fn.Name)
					}
				case *ast.SelectorExpr:
					if _, isPkg := pkgOf(fn.X); !isPkg && !glueMethods[fn.Sel.Name] {
						out = append(out, name+": glue calls the method "+fn.Sel.Name)
					}
				default:
					out = append(out, name+": glue makes a call this test cannot judge")
				}
			}
			return true
		})
		if isGlue {
			if m := glueBanned.FindString(idents.String()); m != "" {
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
	for _, list := range []map[string]bool{pureFiles, glueFiles} {
		for name := range list {
			if _, err := os.Stat(name); err != nil {
				t.Errorf("%s is listed and missing", name)
			}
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
	const cfg = "\"" + modPath + "config\""
	cases := map[string]map[string]string{
		"unknown new file":         {"newthing.go": "package x\n"},
		"time.Now in decide":       {"decide.go": "package x\nimport \"time\"\nvar _ = time.Now()\n"},
		"aliased time":             {"decide.go": "package x\nimport t \"time\"\nvar _ = t.Now()\n"},
		"dot imported time":        {"decide.go": "package x\nimport . \"time\"\nvar _ = Now()\n"},
		"blank import":             {"decide.go": "package x\nimport _ \"time\"\n"},
		"time.Since":               {"plan.go": "package x\nimport \"time\"\nvar _ = time.Since\n"},
		"fmt.Println in init":      {"plan.go": "package x\nimport \"fmt\"\nfunc init() { fmt.Println(\"x\") }\n"},
		"init with no call":        {"plan.go": "package x\nfunc init() {}\n"},
		"fmt.Println in a var":     {"plan.go": "package x\nimport \"fmt\"\nvar _ = fmt.Sprint\nvar x = func() int { fmt.Println(1); return 1 }()\n"},
		"os import in pure file":   {"plan.go": "package x\nimport \"os\"\nvar _ = os.Args\n"},
		"exec in pure file":        {"trigger.go": "package x\nimport \"os/exec\"\nvar _ = exec.Command\n"},
		"rand import":              {"actions.go": "package x\nimport \"math/rand\"\nvar _ = rand.Int\n"},
		"http import":              {"comments.go": "package x\nimport \"net/http\"\nvar _ = http.Get\n"},
		"api.NewRunID":             {"plan.go": "package x\nimport \"" + modPath + "api\"\nvar _ = api.NewRunID\n"},
		"store use beyond steps":   {"plan.go": "package x\nimport \"" + modPath + "store\"\nvar _ store.Store\n"},
		"glue with a decision":     {"glue.go": "package x\nfunc FromConfig() {}\nfunc ticketVerdict() {}\n"},
		"glue with a method":       {"glue.go": "package x\ntype T struct{}\nfunc (T) FromConfig() {}\n"},
		"glue with a type":         {"glue.go": "package x\ntype T struct{}\n"},
		"glue using hold words":    {"glue.go": "package x\nfunc FromConfig() { _ = Hold{} }\n"},
		"glue reading a file":      {"glue.go": "package x\nimport \"os\"\nfunc FromConfig() { os.ReadFile(\"x\") }\n"},
		"glue calling config.Load": {"glue.go": "package x\nimport " + cfg + "\nfunc FromConfig() { config.Load(nil, nil, config.Request{}) }\n"},
		"glue with an alias":       {"glue.go": "package x\nimport c " + cfg + "\nfunc FromConfig() { var _ *c.Config }\n"},
		"glue calling a function":  {"glue.go": "package x\nfunc FromConfig() { helper() }\n"},
		"glue calling a method":    {"glue.go": "package x\nfunc FromConfig() { var c interface{ Dangerous() }; c.Dangerous() }\n"},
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
	// A clean copy of the same layout passes, with the allowed uses.
	dir := t.TempDir()
	for n, c := range base {
		_ = os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600)
	}
	_ = os.WriteFile(filepath.Join(dir, "plan.go"), []byte("package x\nimport (\n\t\"time\"\n\t\"fmt\"\n)\nvar _ time.Time\nvar _ = fmt.Sprintf\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "glue.go"), []byte("package x\nimport "+"\""+modPath+"config\""+"\nfunc FromConfig(c *config.Config) { _ = c.Factory(); _ = Ok(1) }\n"), 0o600)
	if p := purityProblems(dir); len(p) != 0 {
		t.Errorf("clean layout reported %v", p)
	}
}
