package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/repo"
)

// gitRepo is a real repository and a work tree, so these tests run the real
// ReadFile.
type gitRepo struct {
	t         *testing.T
	dir, wt   string
	indexFile string
}

func newGitRepo(t *testing.T) *gitRepo {
	t.Helper()
	g := &gitRepo{t: t, dir: filepath.Join(t.TempDir(), "repo.git"), wt: t.TempDir(), indexFile: filepath.Join(t.TempDir(), "index")}
	if err := repo.Init(g.dir); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *gitRepo) git(args ...string) string {
	g.t.Helper()
	full := append([]string{"--git-dir=" + g.dir, "--work-tree=" + g.wt, "-c", "core.bare=false", "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = g.wt
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_INDEX_FILE="+g.indexFile,
		"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	_ = os.Remove(filepath.Join(g.dir, "COMMIT_EDITMSG"))
	if err != nil {
		g.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g *gitRepo) write(name, content string) {
	g.t.Helper()
	full := filepath.Join(g.wt, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitRepo) commit() string {
	g.t.Helper()
	g.git("add", "-A")
	g.git("commit", "-q", "-m", "c")
	return g.git("rev-parse", "HEAD")
}

func (g *gitRepo) writeGood() {
	for p, c := range goodFiles() {
		g.write(p, c)
	}
}

func (g *gitRepo) open() *repo.Repo {
	g.t.Helper()
	r, err := repo.Open(g.dir)
	if err != nil {
		g.t.Fatal(err)
	}
	return r
}

func TestLoad_RealRepository(t *testing.T) {
	g := newGitRepo(t)
	g.writeGood()
	first := g.commit()
	g.write(".factory/prompts/implement.md", "Build it, second version.\n")
	second := g.commit()
	// A dirty work tree file must never be read.
	g.write(".factory/prompts/implement.md", "UNCOMMITTED\n")

	req := request(t)
	req.Commit = first
	c1, err := Load(context.Background(), g.open(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.Commit = second
	c2, err := Load(context.Background(), g.open(), req)
	if err != nil {
		t.Fatal(err)
	}
	p1, _ := c1.Prompt("implement")
	p2, _ := c2.Prompt("implement")
	if string(p1.Bytes) != "Build the ticket.\n" || string(p2.Bytes) != "Build it, second version.\n" || p1.Hash == p2.Hash {
		t.Errorf("the commit alone decides: %q %q", p1.Bytes, p2.Bytes)
	}
}

func TestLoad_RealRepositoryRefusals(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(g *gitRepo)
		reason Reason
	}{
		{"task file is a link", func(g *gitRepo) {
			if err := os.Remove(filepath.Join(g.wt, ".factory/tasks/review.yaml")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("implement.yaml", filepath.Join(g.wt, ".factory/tasks/review.yaml")); err != nil {
				t.Fatal(err)
			}
		}, ReasonRead},
		{"factory file is a link", func(g *gitRepo) {
			os.Remove(filepath.Join(g.wt, ".factory/factory.yaml"))
			if err := os.Symlink("/etc/hosts", filepath.Join(g.wt, ".factory/factory.yaml")); err != nil {
				t.Fatal(err)
			}
		}, ReasonRead},
		{"prompt is a link", func(g *gitRepo) {
			os.Remove(filepath.Join(g.wt, ".factory/prompts/implement.md"))
			if err := os.Symlink("/etc/hosts", filepath.Join(g.wt, ".factory/prompts/implement.md")); err != nil {
				t.Fatal(err)
			}
		}, ReasonRead},
		{"the .factory directory is a link", func(g *gitRepo) {
			if err := os.RemoveAll(filepath.Join(g.wt, ".factory")); err != nil {
				t.Fatal(err)
			}
			g.write("elsewhere/factory.yaml", factoryYAML)
			if err := os.Symlink("elsewhere", filepath.Join(g.wt, ".factory")); err != nil {
				t.Fatal(err)
			}
		}, ReasonMissing},
		{"the prompts directory is a link", func(g *gitRepo) {
			if err := os.RemoveAll(filepath.Join(g.wt, ".factory/prompts")); err != nil {
				t.Fatal(err)
			}
			g.write("elsewhere/implement.md", "x\n")
			g.write("elsewhere/review.md", "x\n")
			if err := os.Symlink("../elsewhere", filepath.Join(g.wt, ".factory/prompts")); err != nil {
				t.Fatal(err)
			}
		}, ReasonPrompt},
		{"prompt names the git directory", func(g *gitRepo) {
			g.write(".factory/tasks/review.yaml", taskYAML("review", "codex", ".git/config"))
		}, ReasonRead},
		{"prompt is a directory", func(g *gitRepo) {
			g.write(".factory/tasks/review.yaml", taskYAML("review", "codex", "prompts"))
		}, ReasonRead},
		{"prompt is over its cap", func(g *gitRepo) {
			g.write(".factory/prompts/review.md", strings.Repeat("a", MaxPromptBytes+1))
		}, ReasonRead},
		{"task file is over its cap", func(g *gitRepo) {
			g.write(".factory/tasks/review.yaml", taskYAML("review", "codex", "prompts/review.md")+"#"+strings.Repeat("a", MaxTaskBytes))
		}, ReasonRead},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newGitRepo(t)
			g.writeGood()
			c.setup(g)
			sha := g.commit()
			req := request(t)
			req.Commit = sha
			cfg, err := Load(context.Background(), g.open(), req)
			if err == nil || cfg != nil {
				t.Fatalf("want a refusal, got %v %v", cfg, err)
			}
			if got := ReasonOf(err); got != c.reason {
				t.Errorf("reason = %q, want %q (%v)", got, c.reason, err)
			}
		})
	}
}

func TestLoad_RealRepositoryAnnotatedTagIsNotACommit(t *testing.T) {
	g := newGitRepo(t)
	g.writeGood()
	sha := g.commit()
	g.git("tag", "-a", "-m", "v", "v1")
	tag := g.git("rev-parse", "v1")
	if tag == sha {
		t.Fatal("test setup: the tag must have its own id")
	}
	req := request(t)
	req.Commit = tag
	if _, err := Load(context.Background(), g.open(), req); ReasonOf(err) != ReasonCommit {
		t.Errorf("annotated tag: %v", err)
	}
	req.Commit = g.git("rev-parse", "HEAD^{tree}")
	if _, err := Load(context.Background(), g.open(), req); ReasonOf(err) != ReasonCommit {
		t.Errorf("tree id: %v", err)
	}
	req.Commit = strings.Repeat("c", 40)
	if _, err := Load(context.Background(), g.open(), req); ReasonOf(err) != ReasonCommit {
		t.Errorf("unknown id: %v", err)
	}
	req.Commit = sha
	if _, err := Load(context.Background(), g.open(), req); err != nil {
		t.Errorf("the commit itself: %v", err)
	}
}

func TestLoad_RealRepositoryCancelled(t *testing.T) {
	g := newGitRepo(t)
	g.writeGood()
	req := request(t)
	req.Commit = g.commit()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Load(ctx, g.open(), req)
	if ReasonOf(err) != ReasonCanceled || !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}
