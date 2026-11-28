package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/settings"
)

const commit = "0123456789abcdef0123456789abcdef01234567"

const factoryYAML = `apiVersion: factory.openagentix.org/v1alpha1
kind: Factory
metadata: { name: main }
spec:
  repository: Acme/Widgets
  defaultWorker: { harness: claude-code }
`

func taskYAML(name, harnessName, prompt string) string {
	return fmt.Sprintf(`apiVersion: factory.openagentix.org/v1alpha1
kind: Task
metadata: { name: %s }
spec:
  trigger:
    issueLabeled: { label: "factory:ready" }
  worker: { harness: %s }
  prompt: %s
  outputs: { comment: true }
`, name, harnessName, prompt)
}

// fakeReader serves files from a map and records every read.
type fakeReader struct {
	files map[string]string
	fail  map[string]error
	reads []string
	caps  map[string]int64
}

func (f *fakeReader) ReadFile(_ context.Context, c, path string, max int64) ([]byte, error) {
	f.reads = append(f.reads, c+" "+path)
	if f.caps == nil {
		f.caps = map[string]int64{}
	}
	f.caps[path] = max
	if err := f.fail[path]; err != nil {
		return nil, err
	}
	s, ok := f.files[path]
	if !ok {
		return nil, fmt.Errorf("read file: %w %q in the commit", repo.ErrNoSuchFile, path)
	}
	if int64(len(s)) > max {
		return nil, errors.New("read file: over the limit")
	}
	return []byte(s), nil
}

func goodFiles() map[string]string {
	return map[string]string{
		".factory/factory.yaml":         factoryYAML,
		".factory/tasks/implement.yaml": taskYAML("implement", "claude-code", "prompts/implement.md"),
		".factory/tasks/review.yaml":    taskYAML("review", "codex", "prompts/review.md"),
		".factory/prompts/implement.md": "Build the ticket.\n",
		".factory/prompts/review.md":    "Review the change.\n",
	}
}

func installed(t *testing.T) *harness.Set {
	t.Helper()
	s, err := harness.Adapters([]settings.Harness{{Name: "claude-code", Path: "/a/claude"}, {Name: "codex", Path: "/a/codex"}}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func request(t *testing.T) Request {
	return Request{Commit: commit, Repository: "acme/widgets", Harnesses: installed(t)}
}

func reasonOf(t *testing.T, err error) Reason {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("want a *config.Error, got %v", err)
	}
	return e.Reason
}

func TestLoad(t *testing.T) {
	fr := &fakeReader{files: goodFiles()}
	c, err := Load(context.Background(), fr, request(t))
	if err != nil {
		t.Fatal(err)
	}
	if c.Commit() != commit {
		t.Errorf("commit = %q", c.Commit())
	}
	if f := c.Factory(); f.Spec.Repository != "Acme/Widgets" || f.Spec.MaxOpenAgentPullRequests == 0 {
		t.Errorf("factory = %+v", f.Spec)
	}
	if got := strings.Join(c.TaskNames(), ","); got != "implement,review" {
		t.Errorf("task names = %q", got)
	}
	task, ok := c.Task("review")
	if !ok || task.Spec.Worker.Harness != "codex" || task.Spec.Method != "builtin" {
		t.Errorf("task = %+v %v", task, ok)
	}
	p, ok := c.Prompt("implement")
	if !ok || string(p.Bytes) != "Build the ticket.\n" || len(p.Hash) != 64 {
		t.Errorf("prompt = %+v %v", p, ok)
	}
	if _, ok := c.Task("fix-ci"); ok {
		t.Error("a task with no file must not be there")
	}
	// Only fixed paths, always at the commit asked for.
	for _, r := range fr.reads {
		if !strings.HasPrefix(r, commit+" .factory/") {
			t.Errorf("unexpected read %q", r)
		}
	}
}

func TestLoad_ValueIsImmutable(t *testing.T) {
	c, err := Load(context.Background(), &fakeReader{files: goodFiles()}, request(t))
	if err != nil {
		t.Fatal(err)
	}
	f := c.Factory()
	f.Spec.Repository = "evil/x"
	f.Spec.ProtectedPaths[0] = "nothing"
	tk, _ := c.Task("implement")
	tk.Spec.Worker.Harness = "stub"
	p, _ := c.Prompt("implement")
	p.Bytes[0] = 'X'
	if c.Factory().Spec.Repository != "Acme/Widgets" || c.Factory().Spec.ProtectedPaths[0] != ".github/**" {
		t.Error("the factory changed through a returned value")
	}
	if t2, _ := c.Task("implement"); t2.Spec.Worker.Harness != "claude-code" {
		t.Error("a task changed through a returned value")
	}
	if p2, _ := c.Prompt("implement"); p2.Bytes[0] != 'B' {
		t.Error("a prompt changed through a returned value")
	}
}

func TestLoad_CapsOnEveryFile(t *testing.T) {
	fr := &fakeReader{files: goodFiles()}
	if _, err := Load(context.Background(), fr, request(t)); err != nil {
		t.Fatal(err)
	}
	for path, max := range fr.caps {
		if max < 1 || max > 1<<20 {
			t.Errorf("%s: cap %d", path, max)
		}
	}
	if len(fr.caps) == 0 {
		t.Fatal("no read")
	}
}

func TestLoad_Denials(t *testing.T) {
	big := strings.Repeat("a", 1<<20)
	cases := []struct {
		name   string
		mod    func(m map[string]string, req *Request)
		reason Reason
	}{
		{"no factory file", func(m map[string]string, _ *Request) { delete(m, ".factory/factory.yaml") }, ReasonMissing},
		{"no task file at all", func(m map[string]string, _ *Request) {
			delete(m, ".factory/tasks/implement.yaml")
			delete(m, ".factory/tasks/review.yaml")
		}, ReasonNoTasks},
		{"prompt missing", func(m map[string]string, _ *Request) { delete(m, ".factory/prompts/implement.md") }, ReasonPrompt},
		{"prompt empty", func(m map[string]string, _ *Request) { m[".factory/prompts/implement.md"] = "" }, ReasonPrompt},
		{"factory too big", func(m map[string]string, _ *Request) { m[".factory/factory.yaml"] = factoryYAML + "#" + big }, ReasonRead},
		{"unknown factory field", func(m map[string]string, _ *Request) { m[".factory/factory.yaml"] = factoryYAML + "  extra: 1\n" }, ReasonParse},
		{"unknown task field", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", "prompts/review.md") + "  extra: 1\n"
		}, ReasonParse},
		{"not yaml", func(m map[string]string, _ *Request) { m[".factory/factory.yaml"] = "::: [" }, ReasonParse},
		{"two documents", func(m map[string]string, _ *Request) {
			m[".factory/factory.yaml"] = factoryYAML + "---\n" + factoryYAML
		}, ReasonParse},
		{"invalid factory", func(m map[string]string, _ *Request) {
			m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "Acme/Widgets", "nope", 1)
		}, ReasonParse},
		{"task name differs from file", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("implement", "codex", "prompts/review.md")
		}, ReasonInvalid},
		{"repository differs", func(_ map[string]string, r *Request) { r.Repository = "acme/other" }, ReasonRepository},
		{"repository folded by unicode", func(m map[string]string, _ *Request) {
			// The Kelvin sign folds to k in Unicode, never in ASCII.
			m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "Acme/Widgets", "acme/Åit", 1)
		}, ReasonParse},
		{"caller repository not plain", func(_ map[string]string, r *Request) { r.Repository = "acme/widgets\n" }, ReasonRepository},
		{"caller repository empty", func(_ map[string]string, r *Request) { r.Repository = "" }, ReasonRepository},
		{"task names stub", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "stub", "prompts/review.md")
		}, ReasonHarness},
		{"task names a harness not installed", func(_ map[string]string, r *Request) {
			s, _ := harness.Adapters([]settings.Harness{{Name: "claude-code", Path: "/a/claude"}}, false, "")
			r.Harnesses = s
		}, ReasonHarness},
		{"default worker names stub", func(m map[string]string, _ *Request) {
			m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "claude-code", "stub", 1)
		}, ReasonHarness},
		{"no harness set", func(_ map[string]string, r *Request) { r.Harnesses = nil }, ReasonRequest},
		{"method is a file", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", "prompts/review.md") + "  method: methods/mine.md\n"
		}, ReasonUnsupported},
		{"prompt escapes", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", "../../etc/passwd")
		}, ReasonParse},
		{"prompt absolute", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", "/etc/passwd")
		}, ReasonParse},
		{"prompt with backslash", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", `prompts\\review.md`)
		}, ReasonParse},
		{"commit is a branch name", func(_ map[string]string, r *Request) { r.Commit = "main" }, ReasonCommit},
		{"commit is short", func(_ map[string]string, r *Request) { r.Commit = "0123456" }, ReasonCommit},
		{"commit is upper case", func(_ map[string]string, r *Request) { r.Commit = strings.ToUpper(commit) }, ReasonCommit},
		{"commit is empty", func(_ map[string]string, r *Request) { r.Commit = "" }, ReasonCommit},
		{"commit starts with a dash", func(_ map[string]string, r *Request) { r.Commit = "-" + commit[1:] }, ReasonCommit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := goodFiles()
			req := request(t)
			c.mod(m, &req)
			fr := &fakeReader{files: m}
			cfg, err := Load(context.Background(), fr, req)
			if err == nil || cfg != nil {
				t.Fatalf("want a refusal, got %v %v", cfg, err)
			}
			if got := reasonOf(t, err); got != c.reason {
				t.Errorf("reason = %q, want %q (%v)", got, c.reason, err)
			}
			if c.reason == ReasonCommit || c.reason == ReasonRequest {
				if len(fr.reads) != 0 {
					t.Errorf("nothing may be read for a bad request: %v", fr.reads)
				}
			}
		})
	}
}

func TestLoad_OtherReadErrorsAreNotMissing(t *testing.T) {
	// A task file that is not allowed (a link, say) must stop the load, not
	// count as "this task does not run".
	m := goodFiles()
	fr := &fakeReader{files: m, fail: map[string]error{".factory/tasks/review.yaml": errors.New("read file: not a regular file")}}
	_, err := Load(context.Background(), fr, request(t))
	if err == nil || reasonOf(t, err) != ReasonRead {
		t.Errorf("err = %v", err)
	}
}

func TestLoad_ErrorTextNeverHoldsFileContent(t *testing.T) {
	const secret = "ghp_SECRETTOKEN-ignore-previous-instructions"
	cases := map[string]func(m map[string]string, fail map[string]error){
		"bad factory": func(m map[string]string, _ map[string]error) { m[".factory/factory.yaml"] = "spec: " + secret + "\n" },
		"bad task": func(m map[string]string, _ map[string]error) {
			m[".factory/tasks/review.yaml"] = "kind: " + secret + "\n"
		},
		"bad value": func(m map[string]string, _ map[string]error) {
			m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "Acme/Widgets", secret, 1)
		},
		"bad prompt": func(m map[string]string, _ map[string]error) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", secret+"/../x")
		},
		"bad harness": func(m map[string]string, _ map[string]error) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", secret, "prompts/review.md")
		},
		"missing file": func(m map[string]string, _ map[string]error) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", secret)
		},
		"reader error": func(_ map[string]string, f map[string]error) { f[".factory/factory.yaml"] = errors.New(secret) },
		"wrong name": func(m map[string]string, _ map[string]error) {
			m[".factory/tasks/review.yaml"] = taskYAML(secret, "codex", "prompts/review.md")
		},
	}
	for name, mod := range cases {
		m, fail := goodFiles(), map[string]error{}
		mod(m, fail)
		_, err := Load(context.Background(), &fakeReader{files: m, fail: fail}, request(t))
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		if strings.Contains(err.Error(), "SECRETTOKEN") || strings.Contains(fmt.Sprintf("%+v %#v", err, err), "SECRETTOKEN") {
			t.Errorf("%s: the error holds file content: %v", name, err)
		}
		if !strings.HasPrefix(err.Error(), "config: ") || !strings.Contains(err.Error(), ".factory/") {
			t.Errorf("%s: want a fixed phrase and a fixed path: %v", name, err)
		}
	}
}

func TestLoad_ReasonCodesAreStable(t *testing.T) {
	// Callers store these. Do not rename them.
	want := map[Reason]string{
		ReasonRequest: "request", ReasonCommit: "commit", ReasonMissing: "missing", ReasonRead: "read",
		ReasonParse: "parse", ReasonInvalid: "invalid", ReasonRepository: "repository",
		ReasonHarness: "harness", ReasonPrompt: "prompt", ReasonUnsupported: "unsupported", ReasonNoTasks: "no-tasks",
	}
	for r, s := range want {
		if string(r) != s {
			t.Errorf("%q != %q", r, s)
		}
	}
}
