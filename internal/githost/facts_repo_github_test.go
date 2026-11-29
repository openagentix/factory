package githost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// repoServer answers the repository read with repoBody and the protection read
// with the given status and body, and everything else with 404.
func repoServer(t *testing.T, repoBody string, protStatus int, protBody string) (*GitHub, *[]string) {
	t.Helper()
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		switch r.URL.Path {
		case "/repos/demo/demo":
			fmt.Fprint(w, repoBody)
		case "/repos/demo/demo/branches/main/protection":
			if protStatus >= 400 {
				w.WriteHeader(protStatus)
			}
			fmt.Fprint(w, protBody)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return newGitHubClient(t, srv.URL, "github.com", newTestClock().Now, false), &paths
}

const repoOK = `{"default_branch":"main","full_name":"demo/demo","visibility":"private","private":true,"permissions":{"push":true}}`

func TestUserAnswersAreChecked_GitHub(t *testing.T) {
	ctx := context.Background()
	var paths []string
	answer := ""
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		w.WriteHeader(status)
		fmt.Fprint(w, answer)
	}))
	defer srv.Close()
	g := newGitHubClient(t, srv.URL, "github.com", newTestClock().Now, false)
	bad := map[string]string{
		"another login":    `{"login":"mallory","id":5,"type":"User"}`,
		"no id":            `{"login":"alice","type":"User"}`,
		"id zero":          `{"login":"alice","id":0,"type":"User"}`,
		"negative id":      `{"login":"alice","id":-4,"type":"User"}`,
		"no type":          `{"login":"alice","id":5}`,
		"a type not known": `{"login":"alice","id":5,"type":"Mannequin"}`,
		"not json":         `<html>`,
		"empty":            ``,
	}
	for name, body := range bad {
		answer = body
		if id, kind, err := g.User(ctx, "alice"); err == nil || id != (Identity{}) || kind != 0 {
			t.Errorf("%s: %+v %v %v", name, id, kind, err)
		}
	}
	answer, status = `{"login":"alice","id":5,"type":"User"}`, 304
	if _, _, err := g.User(ctx, "alice"); err == nil {
		t.Errorf("304 gave a user")
	}
	status = 404
	answer = `{"message":"Not Found"}`
	if _, _, err := g.User(ctx, "alice"); !errors.Is(err, ErrNotFound) {
		t.Errorf("404: %v", err)
	}
	status, answer = 200, `{"login":"helper[bot]","id":9,"type":"Bot"}`
	paths = nil
	if id, kind, err := g.User(ctx, "helper[bot]"); err != nil || id.ID != 9 || kind != AccountBot {
		t.Errorf("bot: %+v %v %v", id, kind, err)
	}
	if len(paths) != 1 || paths[0] != "/users/helper%5Bbot%5D" {
		t.Errorf("path = %v", paths)
	}
}

func TestRepositoryReadsAreChecked_GitHub(t *testing.T) {
	ctx := context.Background()
	push := func(body string) (bool, error) {
		g, _ := repoServer(t, body, 200, "{}")
		return g.CanPush(ctx)
	}
	vis := func(body string) (Visibility, error) {
		g, _ := repoServer(t, body, 200, "{}")
		return g.Visibility(ctx)
	}
	for name, body := range map[string]string{
		"no permissions":   `{"default_branch":"main","full_name":"demo/demo"}`,
		"no push":          `{"default_branch":"main","full_name":"demo/demo","permissions":{"admin":true}}`,
		"no name":          `{"default_branch":"main","permissions":{"push":true}}`,
		"another name":     `{"default_branch":"main","full_name":"other/demo","permissions":{"push":true}}`,
		"not json":         `x`,
		"permissions null": `{"default_branch":"main","full_name":"demo/demo","permissions":null}`,
	} {
		if can, err := push(body); err == nil || can {
			t.Errorf("CanPush, %s: %v %v", name, can, err)
		}
	}
	if _, err := push(`{"default_branch":"main","full_name":"other/demo","permissions":{"push":true}}`); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("moved: %v", err)
	}
	if can, err := push(`{"default_branch":"main","full_name":"Demo/Demo","permissions":{"push":false}}`); err != nil || can {
		t.Errorf("push false: %v %v", can, err)
	}
	for name, body := range map[string]string{
		"nothing":            `{"default_branch":"main","full_name":"demo/demo"}`,
		"unknown word":       `{"default_branch":"main","full_name":"demo/demo","visibility":"secret"}`,
		"public and private": `{"default_branch":"main","full_name":"demo/demo","visibility":"public","private":true}`,
		"private and public": `{"default_branch":"main","full_name":"demo/demo","visibility":"private","private":false}`,
		"internal, public":   `{"default_branch":"main","full_name":"demo/demo","visibility":"internal","private":false}`,
		"empty word":         `{"default_branch":"main","full_name":"demo/demo","visibility":""}`,
	} {
		if v, err := vis(body); err == nil || v != 0 {
			t.Errorf("Visibility, %s: %v %v", name, v, err)
		}
	}
	for name, c := range map[string]struct {
		body string
		want Visibility
	}{
		"public word":    {`{"default_branch":"main","full_name":"demo/demo","visibility":"public","private":false}`, VisibilityPublic},
		"internal word":  {`{"default_branch":"main","full_name":"demo/demo","visibility":"internal","private":true}`, VisibilityInternal},
		"flag only":      {`{"default_branch":"main","full_name":"demo/demo","private":false}`, VisibilityPublic},
		"flag private":   {`{"default_branch":"main","full_name":"demo/demo","private":true}`, VisibilityPrivate},
		"word, no flag":  {`{"default_branch":"main","full_name":"demo/demo","visibility":"Private"}`, VisibilityPrivate},
		"internal only":  {`{"default_branch":"main","full_name":"demo/demo","visibility":"internal"}`, VisibilityInternal},
		"public no flag": {`{"default_branch":"main","full_name":"demo/demo","visibility":"public"}`, VisibilityPublic},
	} {
		if v, err := vis(c.body); err != nil || v != c.want {
			t.Errorf("Visibility, %s: %v %v", name, v, err)
		}
	}
	if v, _ := vis(`{"default_branch":"main","full_name":"demo/demo","visibility":"internal","private":true}`); v.IsPublic() {
		t.Error("internal counts as public")
	}
}

func TestProtectionReadIsNeverProtectedWhenItCannotBeRead_GitHub(t *testing.T) {
	ctx := context.Background()
	const good = `{"required_pull_request_reviews":{"dismiss_stale_reviews":true,"required_approving_review_count":1,"require_last_push_approval":true},"enforce_admins":{"enabled":true}}`
	read := func(status int, body string) (ProtectionFacts, error) {
		g, _ := repoServer(t, repoOK, status, body)
		return g.BranchProtection(ctx)
	}
	for _, st := range []int{403, 404} {
		if p, err := read(st, `{"message":"Not Found"}`); err != nil || p.Readable || p.AnswersCheck5() || p != (ProtectionFacts{}) {
			t.Errorf("status %d: %+v %v", st, p, err)
		}
	}
	for _, st := range []int{401, 500, 502} {
		if p, err := read(st, `{"message":"x"}`); err == nil || p.Readable {
			t.Errorf("status %d: %+v %v", st, p, err)
		}
	}
	if p, err := read(200, good); err != nil || !p.AnswersCheck5() || p.Branch != "main" || p.ApprovalsRequired != 1 {
		t.Errorf("good: %+v %v", p, err)
	}
	for name, body := range map[string]string{
		"no enforce_admins": `{"required_pull_request_reviews":{"dismiss_stale_reviews":true,"required_approving_review_count":1,"require_last_push_approval":true}}`,
		"enabled missing":   `{"enforce_admins":{}}`,
		"no count":          `{"required_pull_request_reviews":{"dismiss_stale_reviews":true,"require_last_push_approval":true},"enforce_admins":{"enabled":true}}`,
		"not json":          `<html>`,
		"empty":             ``,
	} {
		if p, err := read(200, body); err == nil || p.Readable {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	// A field that is left out reads as the strict value.
	p, err := read(200, `{"required_pull_request_reviews":{"required_approving_review_count":2},"enforce_admins":{"enabled":true}}`)
	if err != nil || !p.Readable || p.DismissStale || p.LastPushApproval || p.ApprovalsRequired != 2 || p.AnswersCheck5() {
		t.Errorf("fields left out: %+v %v", p, err)
	}
	p, err = read(200, `{"enforce_admins":{"enabled":true}}`)
	if err != nil || !p.Readable || p.ApprovalsRequired != 0 || p.AnswersCheck5() {
		t.Errorf("no review rule: %+v %v", p, err)
	}
	for _, by := range []string{`"users":[{"login":"x"}]`, `"teams":[{"slug":"x"}]`, `"apps":[{"slug":"x"}]`} {
		p, err = read(200, `{"required_pull_request_reviews":{"dismiss_stale_reviews":true,"required_approving_review_count":1,"require_last_push_approval":true,"bypass_pull_request_allowances":{`+by+`}},"enforce_admins":{"enabled":true}}`)
		if err != nil || !p.ReviewBypass || p.AnswersCheck5() {
			t.Errorf("bypass %s: %+v %v", by, p, err)
		}
	}
	// A rate limit is an error and is never "not readable".
	g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/protection") {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(403)
			fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
			return
		}
		fmt.Fprint(w, repoOK)
	})
	var rl *RateLimitError
	if p, err := g.BranchProtection(ctx); !errors.As(err, &rl) || p.Readable {
		t.Errorf("rate limit: %+v %v", p, err)
	}
	// A repository that moved, and a default branch that is the staging branch.
	g, _ = repoServer(t, `{"default_branch":"main","full_name":"other/demo"}`, 200, good)
	if _, err := g.BranchProtection(ctx); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("moved: %v", err)
	}
	g, _ = repoServer(t, `{"default_branch":"factory-staging","full_name":"demo/demo"}`, 200, good)
	if _, err := g.BranchProtection(ctx); !errors.Is(err, ErrRefused) {
		t.Errorf("staging as default: %v", err)
	}
}
