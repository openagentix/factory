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
  trustedLogins:
    - { login: alice, id: 1001 }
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
	files   map[string]string
	fail    map[string]error
	reads   []string
	caps    map[string]int64
	resolve map[string]string
	// cancelOn cancels the context passed to Load when this path is read.
	cancelOn string
	cancel   context.CancelFunc
}

func (f *fakeReader) Resolve(_ context.Context, rev string) (string, error) {
	if r, ok := f.resolve[rev]; ok {
		return r, nil
	}
	return rev, nil
}

func (f *fakeReader) ReadFile(ctx context.Context, c, path string, max int64) ([]byte, error) {
	f.reads = append(f.reads, c+" "+path)
	if path == f.cancelOn {
		f.cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
	pad := func(base string, size int) string {
		// A YAML comment at the end keeps the file valid.
		fill := size - len(base) - 1
		return base + "#" + strings.Repeat("a", fill)
	}
	files := []struct {
		path string
		max  int
		make func(size int) string
	}{
		{".factory/factory.yaml", MaxFactoryBytes, func(n int) string { return pad(factoryYAML, n) }},
		{".factory/tasks/review.yaml", MaxTaskBytes, func(n int) string { return pad(taskYAML("review", "codex", "prompts/review.md"), n) }},
		{".factory/prompts/review.md", MaxPromptBytes, func(n int) string { return strings.Repeat("a", n) }},
	}
	for _, f := range files {
		for _, over := range []int{0, 1} {
			m := goodFiles()
			m[f.path] = f.make(f.max + over)
			if len(m[f.path]) != f.max+over {
				t.Fatalf("%s: test file is %d bytes, want %d", f.path, len(m[f.path]), f.max+over)
			}
			_, err := Load(context.Background(), &fakeReader{files: m}, request(t))
			switch {
			case over == 0 && err != nil:
				t.Errorf("%s at the cap must load: %v", f.path, err)
			case over == 1 && ReasonOf(err) != ReasonRead:
				t.Errorf("%s one byte over the cap must be refused with read: %v", f.path, err)
			}
		}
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
		{"non-ASCII repository in the file is invalid", func(m map[string]string, _ *Request) {
			// The Kelvin sign folds to k in Unicode, never in ASCII.
			m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "Acme/Widgets", "acme/\u212Bit", 1)
		}, ReasonParse},
		{"caller repository with a Kelvin sign", func(_ map[string]string, r *Request) { r.Repository = "acme/\u212Aidgets" }, ReasonRepository},
		{"annotated tag id", func(_ map[string]string, r *Request) {}, ReasonCommit},
		{"caller repository not plain", func(_ map[string]string, r *Request) { r.Repository = "acme/widgets\n" }, ReasonRepository},
		{"caller repository empty", func(_ map[string]string, r *Request) { r.Repository = "" }, ReasonRepository},
		{"task names stub", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "stub", "prompts/review.md")
		}, ReasonHarness},
		{"default worker names stub", func(m map[string]string, _ *Request) {
			m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "claude-code", "stub", 1)
		}, ReasonHarness},
		{"no harness set", func(_ map[string]string, r *Request) { r.Harnesses = nil }, ReasonRequest},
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
			if c.name == "annotated tag id" {
				fr.resolve = map[string]string{commit: strings.Repeat("b", 40)}
			}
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
		ReasonCanceled: "canceled", ReasonHarnessNotInstalled: "harness_not_installed",
		ReasonParse: "parse", ReasonInvalid: "invalid", ReasonRepository: "repository",
		ReasonHarness: "harness", ReasonPrompt: "prompt", ReasonUnsupported: "unsupported", ReasonNoTasks: "no-tasks",
	}
	for r, s := range want {
		if string(r) != s {
			t.Errorf("%q != %q", r, s)
		}
	}
}

func TestLoad_NotRunnableTasksDoNotFailTheLoad(t *testing.T) {
	scheduled := strings.Replace(taskYAML("review", "codex", "prompts/review.md"),
		`issueLabeled: { label: "factory:ready" }`, `schedule: { cron: "0 3 * * 1" }`, 1)
	oneHarness, err := harness.Adapters([]settings.Harness{{Name: "claude-code", Path: "/a/claude"}}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		mod    func(m map[string]string, req *Request)
		task   string
		reason Reason
	}{
		{"harness not installed", func(_ map[string]string, r *Request) { r.Harnesses = oneHarness }, "review", ReasonHarnessNotInstalled},
		{"schedule trigger", func(m map[string]string, _ *Request) { m[".factory/tasks/review.yaml"] = scheduled }, "review", ReasonUnsupported},
		{"brainstorm", func(m map[string]string, _ *Request) {
			m[".factory/tasks/brainstorm.yaml"] = taskYAML("brainstorm", "claude-code", "prompts/review.md")
		}, "brainstorm", ReasonUnsupported},
		{"decompose", func(m map[string]string, _ *Request) {
			m[".factory/tasks/decompose.yaml"] = taskYAML("decompose", "claude-code", "prompts/review.md")
		}, "decompose", ReasonUnsupported},
		{"plugin method", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", "prompts/review.md") + "  method: plugin:superpowers\n"
		}, "review", ReasonUnsupported},
		{"method file", func(m map[string]string, _ *Request) {
			m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", "prompts/review.md") + "  method: methods/mine.md\n"
		}, "review", ReasonUnsupported},
		{"unsupported wins over not installed", func(m map[string]string, r *Request) {
			r.Harnesses = oneHarness
			m[".factory/tasks/review.yaml"] = scheduled
		}, "review", ReasonUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := goodFiles()
			req := request(t)
			c.mod(m, &req)
			cfg, err := Load(context.Background(), &fakeReader{files: m}, req)
			if err != nil {
				t.Fatalf("the load must succeed: %v", err)
			}
			ok, why := cfg.Runnable(c.task)
			if ok || why != c.reason {
				t.Errorf("Runnable(%s) = %v %q, want false %q", c.task, ok, why, c.reason)
			}
			found := false
			for _, nr := range cfg.NotRunnable() {
				if nr.Task == c.task && nr.Reason == c.reason {
					found = true
				}
			}
			if !found {
				t.Errorf("NotRunnable() = %+v", cfg.NotRunnable())
			}
			if ok, why := cfg.Runnable("implement"); c.name != "harness not installed" && (!ok || why != "") {
				t.Errorf("implement must still run: %v %q", ok, why)
			}
		})
	}
	// A default worker that is not installed is not an error.
	m := goodFiles()
	m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "defaultWorker: { harness: claude-code }", "defaultWorker: { harness: codex }", 1)
	req := request(t)
	req.Harnesses = oneHarness
	if _, err := Load(context.Background(), &fakeReader{files: m}, req); err != nil {
		t.Errorf("an uninstalled default worker must not fail the load: %v", err)
	}
	cfg, _ := Load(context.Background(), &fakeReader{files: goodFiles()}, request(t))
	if ok, why := cfg.Runnable("nothing"); ok || why == "" {
		t.Errorf("an unknown task is not runnable: %v %q", ok, why)
	}
}

func TestLoad_DemoRunsTheStubOnly(t *testing.T) {
	demo, err := harness.Adapters(nil, true, "/opt/oxf/oxf")
	if err != nil {
		t.Fatal(err)
	}
	m := goodFiles()
	m[".factory/factory.yaml"] = strings.Replace(factoryYAML, "claude-code", "stub", 1)
	m[".factory/tasks/review.yaml"] = taskYAML("review", "stub", "prompts/review.md")
	req := request(t)
	req.Harnesses = demo
	cfg, err := Load(context.Background(), &fakeReader{files: m}, req)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := cfg.Runnable("review"); !ok {
		t.Error("a stub task runs in demo")
	}
	if ok, why := cfg.Runnable("implement"); ok || why != ReasonHarnessNotInstalled {
		t.Errorf("a claude-code task does not run in demo: %v %q", ok, why)
	}
}

func TestLoad_CancelledContextIsNeverMissing(t *testing.T) {
	// Already cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Load(ctx, &fakeReader{files: goodFiles()}, request(t))
	if ReasonOf(err) != ReasonCanceled || !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	// Cancelled while a task file is read. The task must not be skipped.
	for _, path := range []string{".factory/factory.yaml", ".factory/tasks/implement.yaml", ".factory/tasks/review.yaml", ".factory/prompts/review.md"} {
		ctx, cancel := context.WithCancel(context.Background())
		fr := &fakeReader{files: goodFiles(), cancelOn: path, cancel: cancel}
		cfg, err := Load(ctx, fr, request(t))
		if cfg != nil || ReasonOf(err) != ReasonCanceled || !errors.Is(err, context.Canceled) {
			t.Errorf("cancel at %s: %v %v", path, cfg, err)
		}
		cancel()
	}
	// A reader that fails with a missing-file error while the context is
	// cancelled still counts as cancelled.
	ctx, cancel = context.WithCancel(context.Background())
	fr := &fakeReader{files: map[string]string{}, cancelOn: ".factory/factory.yaml", cancel: cancel}
	fr.fail = map[string]error{".factory/factory.yaml": fmt.Errorf("x: %w", repo.ErrNoSuchFile)}
	if _, err := Load(ctx, fr, request(t)); ReasonOf(err) != ReasonCanceled {
		t.Errorf("err = %v", err)
	}
	// A deadline.
	ctx, cancel = context.WithTimeout(context.Background(), 0)
	defer cancel()
	_, err = Load(ctx, &fakeReader{files: goodFiles()}, request(t))
	if ReasonOf(err) != ReasonCanceled || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deadline: %v", err)
	}
	// The text stays fixed.
	if !strings.HasPrefix(err.Error(), "config: ") {
		t.Errorf("text = %q", err)
	}
}

func TestConfig_AccessorsServeRunnableTasksOnly(t *testing.T) {
	m := goodFiles()
	m[".factory/tasks/review.yaml"] = taskYAML("review", "codex", "prompts/review.md") + "  method: plugin:superpowers\n"
	cfg, err := Load(context.Background(), &fakeReader{files: m}, request(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.TaskNames(), ","); got != "implement" {
		t.Errorf("TaskNames = %q", got)
	}
	if n := len(cfg.Tasks()); n != 1 {
		t.Errorf("Tasks = %d", n)
	}
	if tk, ok := cfg.Task("review"); ok || tk != nil {
		t.Errorf("Task must not serve a task that cannot run: %v %v", tk, ok)
	}
	if p, ok := cfg.Prompt("review"); ok || p.Bytes != nil || p.Hash != "" {
		t.Errorf("Prompt must not serve a task that cannot run: %+v %v", p, ok)
	}
	if _, ok := cfg.Task("implement"); !ok {
		t.Error("a runnable task is served")
	}
	// The loaded accessors say they are for display.
	if got := strings.Join(cfg.AllTaskNames(), ","); got != "implement,review" {
		t.Errorf("AllTaskNames = %q", got)
	}
	if tk, ok := cfg.LoadedTask("review"); !ok || tk.Metadata.Name != "review" {
		t.Errorf("LoadedTask = %v %v", tk, ok)
	}
	if p, ok := cfg.LoadedPrompt("review"); !ok || len(p.Bytes) == 0 {
		t.Errorf("LoadedPrompt = %+v %v", p, ok)
	}
	if _, ok := cfg.LoadedTask("fix-ci"); ok {
		t.Error("a task that was not loaded is not there")
	}
}

func TestConfig_NilIsEmpty(t *testing.T) {
	var c *Config
	if c.Commit() != "" || c.Factory() != nil || c.TaskNames() != nil || c.AllTaskNames() != nil || len(c.Tasks()) != 0 || len(c.NotRunnable()) != 0 {
		t.Error("a nil config answers empty")
	}
	if tk, ok := c.Task("implement"); ok || tk != nil {
		t.Error("Task")
	}
	if tk, ok := c.LoadedTask("implement"); ok || tk != nil {
		t.Error("LoadedTask")
	}
	if _, ok := c.Prompt("implement"); ok {
		t.Error("Prompt")
	}
	if _, ok := c.LoadedPrompt("implement"); ok {
		t.Error("LoadedPrompt")
	}
	if ok, why := c.Runnable("implement"); ok || why != ReasonMissing {
		t.Errorf("Runnable = %v %q", ok, why)
	}
	zero := &Config{}
	if ok, why := zero.Runnable("x"); ok || why != ReasonMissing {
		t.Errorf("zero Runnable = %v %q", ok, why)
	}
}
