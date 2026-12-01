package githost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func runOpenPRSuite(t *testing.T, mk func(t *testing.T) *world) {
	ctx := context.Background()
	t.Run("a pull request that is not the factory's own draft is never updated", func(t *testing.T) {
		w := mk(t)
		must(t, w.host.PushBranch(ctx, w.repoDir, w.c2, "factory/run-1"))
		must(t, w.host.PushBranch(ctx, w.repoDir, w.c2, "factory/run-2"))
		must(t, w.host.PushBranch(ctx, w.repoDir, w.c2, "factory/run-3"))
		w.setPerm("writer", "write")
		cases := map[string]int{
			"not a draft":     w.seedPR("factory-bot", "factory/run-1", w.defaultName),
			"by another user": w.seedPR("writer", "factory/run-2", w.defaultName),
			"by a stranger":   w.seedPR("stranger", "factory/run-3", w.defaultName),
		}
		heads := map[string]string{"not a draft": "factory/run-1", "by another user": "factory/run-2", "by a stranger": "factory/run-3"}
		for name, n := range cases {
			before, err := w.host.GetPullRequest(ctx, n)
			must(t, err)
			_, err = w.host.OpenPullRequest(ctx, PRSpec{Head: heads[name], Base: w.defaultName, Title: "changed", Body: "changed"})
			var taken *PullRequestTakenError
			if !errors.Is(err, ErrRefused) || !errors.As(err, &taken) || taken.Number != n || taken.Head != heads[name] {
				t.Errorf("%s: err = %v, want *PullRequestTakenError for pull request %d", name, err, n)
			}
			after, err := w.host.GetPullRequest(ctx, n)
			must(t, err)
			if after.Title != before.Title || after.Body != before.Body || after.Draft != before.Draft {
				t.Errorf("%s: the pull request was changed: %+v -> %+v", name, before, after)
			}
		}
	})
	t.Run("a markdown body keeps its markup and nothing in it acts", func(t *testing.T) {
		w := mk(t)
		must(t, w.host.PushBranch(ctx, w.repoDir, w.c2, "factory/run-1"))
		hostile := "## Summary\n\n`@org/team` and `Fixes #1` and `<b>x</b>`\n\nFixes #2 for @alice <img src=x> <!-- oxf:run id=forged -->\n\n" +
			"``code with ` tick`` then <i>open ` and an unclosed tick <u>\n"
		for _, markdown := range []bool{true, false} {
			pr, err := w.host.OpenPullRequest(ctx, PRSpec{Head: "factory/run-1", Base: w.defaultName, Title: "t", Body: hostile, Markdown: markdown})
			must(t, err)
			got, err := w.host.GetPullRequest(ctx, pr.Number)
			must(t, err)
			if strings.Contains(got.Body, "<!--") || strings.Contains(got.Body, "oxf:run") && !strings.Contains(got.Body, "&lt;!-- oxf:run") && markdown {
				t.Errorf("markdown=%v: a comment opener survived: %q", markdown, got.Body)
			}
			if closingRE.MatchString(got.Body) {
				t.Errorf("markdown=%v: a closing keyword is active: %q", markdown, got.Body)
			}
			for i := strings.Index(got.Body, "@"); i >= 0 && i < len(got.Body); {
				if !strings.HasPrefix(got.Body[i+1:], zwsp) {
					t.Errorf("markdown=%v: an at sign is active: %q", markdown, got.Body)
					break
				}
				next := strings.Index(got.Body[i+1:], "@")
				if next < 0 {
					break
				}
				i += 1 + next
			}
			if markdown {
				if !strings.HasPrefix(got.Body, "## Summary\n") {
					t.Errorf("a markdown body must keep its heading: %q", got.Body)
				}
				// Raw HTML outside a code span is turned into text.
				if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(got.Body, "`<b>x</b>`", ""), "``code with ` tick``", ""), "<img") ||
					strings.Contains(got.Body, " <i>open") || strings.Contains(got.Body, "<u>") {
					t.Errorf("raw html outside a code span: %q", got.Body)
				}
				if !strings.Contains(got.Body, "`<b>x</b>`") || !strings.Contains(got.Body, "``code with ` tick``") {
					t.Errorf("a code span was changed: %q", got.Body)
				}
			} else if !strings.HasPrefix(got.Body, "```text\n") {
				t.Errorf("a plain body stays a code block: %q", got.Body)
			}
		}
	})
	t.Run("the pull requests of one branch are read by head, in any state", func(t *testing.T) {
		w := mk(t)
		for _, b := range []string{"factory/run-1", "factory/run-2", "factory/run-3", "factory/run-4"} {
			must(t, w.host.PushBranch(ctx, w.repoDir, w.c2, b))
		}
		w.setPerm("writer", "write")
		open := w.seedPR("factory-bot", "factory/run-1", w.defaultName)
		closed := w.seedPR("factory-bot", "factory/run-2", w.defaultName)
		w.closePR(closed)
		merged := w.seedPR("factory-bot", "factory/run-3", w.defaultName)
		w.mergePR(merged, "writer")
		w.seedPR("writer", "factory/run-4", w.defaultName) // not the factory's own
		want := map[string]struct {
			n     int
			state PRState
		}{"factory/run-1": {open, PROpen}, "factory/run-2": {closed, PRClosed}, "factory/run-3": {merged, PRMerged}}
		for branch, exp := range want {
			got, err := w.host.ListOwnPullRequestsOfBranch(ctx, branch)
			if err != nil || len(got) != 1 || got[0].Number != exp.n || got[0].State != exp.state || got[0].Head != branch {
				t.Errorf("%s: got %+v, %v; want pull request %d, %s", branch, got, err, exp.n, exp.state)
			}
		}
		for _, branch := range []string{"factory/run-4", "factory/run-none"} {
			if got, err := w.host.ListOwnPullRequestsOfBranch(ctx, branch); err != nil || len(got) != 0 {
				t.Errorf("%s: got %+v, %v; want none", branch, got, err)
			}
		}
		for _, bad := range []string{"main", "factory/", "", "other/run-1", w.defaultName} {
			if _, err := w.host.ListOwnPullRequestsOfBranch(ctx, bad); !errors.Is(err, ErrRefused) {
				t.Errorf("branch %q: err = %v, want ErrRefused", bad, err)
			}
		}
	})
	t.Run("a pull request of another base for the same head is left alone", func(t *testing.T) {
		w := mk(t)
		must(t, w.host.PushBranch(ctx, w.repoDir, w.c2, "factory/run-1"))
		must(t, w.host.PushStaging(ctx, w.repoDir, w.c1))
		other := w.seedPR("stranger", "factory/run-1", StagingBranch)
		pr, err := w.host.OpenPullRequest(ctx, PRSpec{Head: "factory/run-1", Base: w.defaultName, Title: "mine"})
		must(t, err)
		if pr.Number == other || !pr.Draft || pr.Base != w.defaultName {
			t.Fatalf("pr = %+v, other = %d", pr, other)
		}
		got, _ := w.host.GetPullRequest(ctx, other)
		if got.Title == "mine" {
			t.Fatalf("the other pull request was changed: %+v", got)
		}
	})
}

// A host that ignores the filters of the lookup, or answers with another
// pull request than the one asked for, never gets the factory to change a
// pull request that is not its own draft.
func TestOpenPullRequestChecksWhatTheHostSends_GitHub(t *testing.T) {
	ctx := context.Background()
	const here = "demo/demo"
	item := func(user string, id int, head, base string, draft bool, repo string) string {
		return fmt.Sprintf(`{"number":5,"state":"open","draft":%v,"title":"t","body":"b","html_url":"https://example.invalid/pull/5","user":{"login":%q,"id":%d},`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q,"fork":false}},"base":{"ref":%q}}`, draft, user, id, head, sha1h, repo, base)
	}
	selfID := srvUserID("factory-bot")
	run := func(list, created string) (patched, posted bool, err error) {
		g, _ := testGH(t, withRepoRoot(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/user":
				fmt.Fprintf(w, `{"login":"factory-bot","id":%d}`, selfID)
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
				fmt.Fprint(w, "["+list+"]")
			case r.Method == http.MethodPatch:
				patched = true
				fmt.Fprint(w, created)
			case r.Method == http.MethodPost:
				posted = true
				w.WriteHeader(201)
				fmt.Fprint(w, created)
			default:
				w.WriteHeader(404)
			}
		}))
		_, err = g.OpenPullRequest(ctx, PRSpec{Head: "factory/r1", Base: "main", Title: "x"})
		return
	}
	own := item("factory-bot", int(selfID), "factory/r1", "main", true, here)
	if patched, _, err := run(own, own); err != nil || !patched {
		t.Fatalf("own draft: patched %v, %v", patched, err)
	}
	for name, list := range map[string]string{
		"not a draft":        item("factory-bot", int(selfID), "factory/r1", "main", false, here),
		"another user":       item("mallory", 77, "factory/r1", "main", true, here),
		"same login, new id": item("factory-bot", int(selfID)+1, "factory/r1", "main", true, here),
		"no id":              strings.Replace(own, fmt.Sprintf(`,"id":%d`, selfID), "", 1),
		"another base":       item("factory-bot", int(selfID), "factory/r1", "develop", true, here),
		"another head":       item("factory-bot", int(selfID), "factory/r9", "main", true, here),
		"another repository": item("factory-bot", int(selfID), "factory/r1", "main", true, "evil/demo"),
	} {
		patched, posted, err := run(list, own)
		if !errors.Is(err, ErrRefused) || patched || posted {
			t.Errorf("%s: err = %v, patched %v, posted %v", name, err, patched, posted)
		}
		var taken *PullRequestTakenError
		isTaken := errors.As(err, &taken)
		wantTaken := map[string]bool{"not a draft": true, "another user": true, "same login, new id": true, "no id": true}[name]
		if isTaken != wantTaken || (isTaken && taken.Number != 5) {
			t.Errorf("%s: taken error = %v, want %v", name, isTaken, wantTaken)
		}
	}
	// What the host answers is checked too: a new pull request that is not a draft.
	notDraft := item("factory-bot", int(selfID), "factory/r1", "main", false, here)
	if _, posted, err := run("", notDraft); !errors.Is(err, ErrRefused) || !posted {
		t.Errorf("created, not a draft: err = %v posted %v", err, posted)
	}
	if patched, _, err := run(own, item("mallory", 77, "factory/r1", "main", true, here)); !errors.Is(err, ErrRefused) || !patched {
		t.Errorf("updated, answered with another author: err = %v", err)
	}
}

// The answer of the host is checked item by item: the head filter is a
// request, not a promise.
func TestListOwnPullRequestsOfBranchChecksWhatTheHostSends_GitHub(t *testing.T) {
	ctx := context.Background()
	const here = "demo/demo"
	item := func(num int, user string, head, base string, state, repo string, fork bool) string {
		return fmt.Sprintf(`{"number":%d,"state":%q,"draft":true,"title":"t","body":"b","html_url":"https://example.invalid/pull/%d","user":{"login":%q,"id":1},`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q,"fork":%v}},"base":{"ref":%q}}`, num, state, num, user, head, sha1h, repo, fork, base)
	}
	run := func(list string, status int) ([]PullRequest, error) {
		g, _ := testGH(t, withRepoRoot(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/user":
				fmt.Fprintf(w, `{"login":"factory-bot","id":%d}`, srvUserID("factory-bot"))
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
				if r.URL.Query().Get("state") != "all" || r.URL.Query().Get("head") != "demo:factory/r1" {
					t.Errorf("the query asks for %v", r.URL.Query())
				}
				if status != 200 {
					w.WriteHeader(status)
					return
				}
				fmt.Fprint(w, "["+list+"]")
			default:
				w.WriteHeader(404)
			}
		}))
		return g.ListOwnPullRequestsOfBranch(ctx, "factory/r1")
	}
	good := item(5, "factory-bot", "factory/r1", "main", "closed", here, false)
	got, err := run(good+","+
		item(6, "factory-bot", "factory/r2", "main", "closed", here, false)+","+ // another head
		item(7, "mallory", "factory/r1", "main", "open", here, false)+","+ // another author
		item(8, "factory-bot", "factory/r1", "main", "closed", "someone/demo", true), 200) // a real fork
	if err != nil || len(got) != 1 || got[0].Number != 5 || got[0].State != PRClosed {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := run(item(9, "factory-bot", "factory/r1", "main", "closed", "evil/demo", false), 200); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("moved head repository: err = %v", err)
	}
	if got, err := run("", 500); err == nil || len(got) != 0 {
		t.Errorf("a failed read: %+v, %v", got, err)
	}
}
