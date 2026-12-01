package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/githost"
)

// runUntil runs "oxf run --once" until the ticket has a pull request or a
// factory comment other than claims, at most four times.
func (w *cw) prs(t *testing.T) []githost.PullRequest {
	t.Helper()
	prs, err := w.host.ListAgentPullRequests(context.Background(), githost.PROpen)
	if err != nil {
		t.Fatal(err)
	}
	return prs
}

func TestEndToEndReadyTicketToDraftPullRequest(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	_, ticket := w.ticket()
	var all string
	for i := 0; i < 4 && len(w.prs(t)) == 0; i++ {
		r := w.runCmd("--repo", "demo/demo", "--once")
		all += r.all()
		if r.code != 0 {
			t.Fatalf("run %d: code %d\n%s", i, r.code, r.all())
		}
	}
	prs := w.prs(t)
	if len(prs) != 1 {
		t.Fatalf("no pull request\n%s", all)
	}
	pr := prs[0]
	if !pr.Draft || pr.Base != "main" || !strings.HasPrefix(pr.Head, "factory/") {
		t.Errorf("pull request %+v", pr)
	}
	if !strings.Contains(all, "draft pull request #") || !strings.Contains(all, "for ticket #") {
		t.Errorf("the finish line is missing:\n%s", all)
	}
	if strings.Contains(all, cmdToken) {
		t.Error("token in the output")
	}
	cs, _ := w.host.ListComments(context.Background(), ticket, time.Time{})
	for _, c := range cs {
		if strings.Contains(c.Body, cmdToken) && c.Author == "factory-bot" {
			t.Error("token in a comment of the factory")
		}
	}
	w.noTokenOnDisk(t)
}

func TestEndToEndFailureEndsInAFixedComment(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.stubBody = `{"files":[{"path":"hello.txt","content":"x"}],"result":{"schemaVersion":1,"status":"failed","summary":"I could not."},"exitCode":1}`
	w.ready()
	_, ticket := w.ticket()
	var all string
	failed := false
	for i := 0; i < 8 && !failed; i++ {
		r := w.runCmd("--repo", "demo/demo", "--once")
		all += r.all()
		failed = strings.Contains(r.out, "failed on ticket")
	}
	if !failed {
		t.Fatalf("no failure line\n%s", all)
	}
	if len(w.prs(t)) != 0 {
		t.Error("a pull request exists")
	}
	cs, _ := w.host.ListComments(context.Background(), ticket, time.Time{})
	seen := false
	for _, c := range cs {
		if c.Author == "factory-bot" && c.Claim == nil && c.Release == nil {
			seen = true
			if strings.Contains(c.Body, cmdToken) || strings.Contains(c.Body, "I could not.") {
				t.Errorf("comment holds text it must not: %q", c.Body)
			}
		}
	}
	if !seen {
		t.Error("no failure comment")
	}
	w.noTokenOnDisk(t)
}

// noTokenOnDisk looks at every file under the data directory and the
// database bytes.
func (w *cw) noTokenOnDisk(t *testing.T) {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(w.data, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		n++
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), cmdToken) {
			t.Errorf("the token is in %s", p)
		}
		return nil
	})
	if n == 0 {
		t.Error("no file in the data directory")
	}
}
