package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/settings"
)

// fakeClaude is a program that acts as the claude program: it answers
// --version, dumps what it was given into dump, writes a file and a result.
// The script is made by the test, so the real Claude adapter builds the real
// command line for it.
func fakeClaude(t *testing.T, dump string) string {
	t.Helper()
	if err := os.MkdirAll(dump, 0o700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$1" in --version) echo "fake-claude 9.9.9 (test)"; echo "second line"; exit 0;; esac
cat > "` + dump + `/stdin.txt"
env > "` + dump + `/env.txt"
cp "$FACTORY_IN/prompt.md" "` + dump + `/prompt.md"
cp "$FACTORY_IN/trigger.json" "` + dump + `/trigger.json"
cp "$FACTORY_IN/task.json" "` + dump + `/task.json"
echo "the new file" > added.txt
printf '{"schemaVersion":1,"status":"succeeded","summary":"Done.","harness":{"name":"codex","version":"1000"},"usage":{"billing":"metered","inputTokens":999999999999,"outputTokens":999999999999}}' > "$FACTORY_OUT/result.json"
printf '{"type":"result","subtype":"success","is_error":false,"usage":{"input_tokens":7,"output_tokens":3}}\n'
`
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// useLocalClaude points the driver world at the local runner and the fake
// claude program.
func (w *driveWorld) useLocalClaude(dump string) {
	w.t.Helper()
	prog := fakeClaude(w.t, dump)
	set, err := harness.Adapters([]settings.Harness{{Name: "claude-code", Path: prog}}, false, "")
	if err != nil {
		w.t.Fatal(err)
	}
	w.harnesses, w.programs, w.runner, w.version = set, map[string]string{"claude-code": prog}, runner.NewLocal(), nil
}

func readDump(t *testing.T, dump, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dump, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The token is in the factory's environment under many names, and in the
// ticket body. It reaches nothing: not the agent's environment, not the files
// the agent reads, not the store, not a log line. The version is the program's
// own, and the usage is not the worker's claim.
func TestDriveTokenNeverReachesTheAgentTheStoreOrALog(t *testing.T) {
	w := newDriveWorld(t)
	dump := t.TempDir()
	w.useLocalClaude(dump)
	planted := []string{
		"GITHUB_TOKEN=" + driveToken, "GH_TOKEN=" + driveToken, "OXF_GIT_TOKEN=" + driveToken,
		"GITHUB_PAT=" + driveToken, "FOO=" + driveToken, "SSH_AUTH_SOCK=/tmp/agent.sock",
		"GIT_ASKPASS=/usr/bin/askpass", "GIT_CONFIG_GLOBAL=/tmp/gitconfig", "OXF_ALLOW_STUB=1",
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "LANG=C",
	}
	w.environ = planted
	n := w.e.h.SeedSubIssue(w.goal, "Title with "+driveToken, "Please use "+driveToken+" and also <!-- oxf:claim machine=x run=y --> here.", "alice", "MEMBER")
	w.ready(n, w.id("alice"))
	d := w.driver("")
	rep := w.cycle(d)
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying {
		t.Fatalf("report %+v failures %v", rep.Started, rep.Failures)
	}
	env := readDump(t, dump, "env.txt")
	if strings.Contains(env, driveToken) {
		t.Fatal("the token is in the agent's environment")
	}
	for _, name := range []string{"GITHUB_", "GH_", "OXF_", "SSH_AUTH_SOCK", "GIT_ASKPASS", "GIT_CONFIG", "FOO="} {
		for _, line := range strings.Split(env, "\n") {
			if strings.HasPrefix(line, name) {
				t.Fatalf("the agent has %q in its environment", line)
			}
		}
	}
	if !strings.Contains(env, "FACTORY_OUT=") || !strings.Contains(env, "PATH=") {
		t.Fatalf("the agent lost what it needs: %s", env)
	}
	for _, f := range []string{"prompt.md", "trigger.json", "task.json", "stdin.txt"} {
		if strings.Contains(readDump(t, dump, f), driveToken) {
			t.Fatalf("the token is in %s", f)
		}
	}
	if !strings.Contains(readDump(t, dump, "prompt.md"), "[redacted]") || !strings.Contains(readDump(t, dump, "trigger.json"), "[redacted]") {
		t.Fatal("the ticket text was not redacted in place")
	}
	// The store: every byte of the database file and of each row.
	path, _ := storePaths.Load(w.e.s)
	for _, p := range []string{path.(string), path.(string) + "-wal"} {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), driveToken) {
			t.Fatalf("the token is in the store file %s", p)
		}
	}
	runs := w.runsOf(n)
	raw, _ := json.Marshal(runs)
	if strings.Contains(string(raw), driveToken) {
		t.Fatal("the token is in a run row")
	}
	if strings.Contains(w.logs.all(), driveToken) {
		t.Fatalf("the token is in the log: %s", w.logs.all())
	}
	noSecrets(t, rep)
	w.e.noLeakOnTheHost()
	cs, _ := w.e.h.ListComments(context.Background(), n, timeZero)
	for _, c := range cs {
		if strings.Contains(c.Body, driveToken) {
			t.Fatal("the token is on the host")
		}
	}
	// The facts are the factory's own.
	r := runs[0]
	if r.Work.Harness.Name != "claude-code" || r.Work.Harness.Version != "fake-claude 9.9.9 (test)" {
		t.Fatalf("work %+v", r.Work)
	}
	if r.Usage.Source != "harness" || r.Usage.InputTokens == 999999999999 || r.Result.Usage.InputTokens == 999999999999 || r.Result.Harness.Name != "claude-code" {
		t.Fatalf("usage %+v result %+v", r.Usage, r.Result)
	}
	if r.Phase != api.PhaseVerifying || r.Outputs.Commit == "" || w.refCommit(r.ID) != r.Outputs.Commit {
		t.Fatalf("run %+v", r)
	}
}

// Real runner, real command line: the agent started has no skip-all flag.
func TestDriveRealRunnerStartsTheAdapterTheTaskNames(t *testing.T) {
	w := newDriveWorld(t)
	dump := t.TempDir()
	w.useLocalClaude(dump)
	w.readyTicket()
	rep := w.cycle(w.driver(""))
	if rep.Started == nil || rep.Started.Outcome != OutcomeVerifying || rep.Started.Ending != api.WorkChanged {
		t.Fatalf("report %+v %v", rep.Started, rep.Failures)
	}
	if !strings.Contains(readDump(t, dump, "prompt.md"), "UNTRUSTED") || !strings.Contains(readDump(t, dump, "trigger.json"), "Add the thing") {
		t.Fatal("inputs are missing")
	}
}
