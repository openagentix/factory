package engine

import (
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// These files decide and make no call: no context, no clock, no file, no
// network, no program, no randomness. The test reads their imports and looks
// for the clock. It is a source scan and does not catch everything.
func TestPureFilesImportNothingThatActs(t *testing.T) {
	allowed := map[string]bool{
		"errors": true, "regexp": true, "slices": true, "strconv": true, "strings": true, "time": true,
		modPath + "api": true, modPath + "githost": true, modPath + "store": true,
	}
	for _, name := range []string{"trust.go", "effective.go", "goalparse.go", "goalplan.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if !allowed[p] {
				t.Errorf("%s imports %s", name, p)
			}
		}
		src := readFile(t, name)
		for _, bad := range []string{"time.Now", "time.Since", "time.Until", "context."} {
			if strings.Contains(src, bad) {
				t.Errorf("%s uses %s", name, bad)
			}
		}
	}
}

const modPath = "github.com/openagentix/factory/internal/"
