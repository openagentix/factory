package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	oxfOnce sync.Once
	oxfDir  string
	oxfBin  string
	oxfErr  error
)

// TestMain removes the oxf binary that the end to end tests build, if any.
func TestMain(m *testing.M) {
	code := m.Run()
	if oxfDir != "" {
		os.RemoveAll(oxfDir)
	}
	os.Exit(code)
}

// oxfBinary builds the oxf binary once. The stub harness is a subcommand of it.
func oxfBinary(t *testing.T) string {
	t.Helper()
	oxfOnce.Do(func() {
		oxfDir, oxfErr = os.MkdirTemp("", "engine-oxf-")
		if oxfErr != nil {
			return
		}
		oxfBin = filepath.Join(oxfDir, "oxf")
		if out, err := exec.Command("go", "build", "-o", oxfBin, "github.com/openagentix/factory/cmd/oxf").CombinedOutput(); err != nil {
			oxfErr = fmt.Errorf("building oxf: %v\n%s", err, out)
		}
	})
	if oxfErr != nil {
		t.Fatal(oxfErr)
	}
	return oxfBin
}

func writeScript(path, body string) error { return os.WriteFile(path, []byte(body), 0o700) }
