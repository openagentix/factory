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
