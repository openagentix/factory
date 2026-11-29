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
	return repoServerRules(t, repoBody, protStatus, protBody, 404, `{"message":"Not Found"}`)
}

// repoServerRules is repoServer that also answers the read of the active rules.
func repoServerRules(t *testing.T, repoBody string, protStatus int, protBody string, rulesStatus int, rulesBody string) (*GitHub, *[]string) {
	return repoServerAll(t, repoBody, protStatus, protBody, rulesStatus, rulesBody, map[string]rulesetAnswer{"1": {200, `{"id":1,"enforcement":"active","current_user_can_bypass":"never"}`}})
}

type rulesetAnswer struct {
	status int
	body   string
}

// repoServerAll is repoServerRules that also answers the reads of single
// rulesets, by id. A ruleset not listed answers 404.
func repoServerAll(t *testing.T, repoBody string, protStatus int, protBody string, rulesStatus int, rulesBody string, rulesets map[string]rulesetAnswer) (*GitHub, *[]string) {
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
		case "/repos/demo/demo/rulesets/1", "/repos/demo/demo/rulesets/2", "/repos/demo/demo/rulesets/3":
			a, ok := rulesets[strings.TrimPrefix(r.URL.Path, "/repos/demo/demo/rulesets/")]
			if !ok {
				a = rulesetAnswer{404, `{"message":"Not Found"}`}
			}
			if a.status >= 400 {
				w.WriteHeader(a.status)
			}
			fmt.Fprint(w, a.body)
		case "/repos/demo/demo/rules/branches/main":
			if rulesStatus >= 400 {
				w.WriteHeader(rulesStatus)
			}
			fmt.Fprint(w, rulesBody)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return newGitHubClient(t, srv.URL, "github.com", newTestClock().Now, false), &paths
}

const repoOK = `{"default_branch":"main","full_name":"demo/demo","visibility":"private","private":true,"permissions":{"admin":false,"maintain":false,"push":true}}`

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
		"no push":          `{"default_branch":"main","full_name":"demo/demo","permissions":{"admin":true,"maintain":true}}`,
		"no admin":         `{"default_branch":"main","full_name":"demo/demo","permissions":{"push":true,"maintain":false}}`,
		"no maintain":      `{"default_branch":"main","full_name":"demo/demo","permissions":{"push":true,"admin":false}}`,
		"no name":          `{"default_branch":"main","permissions":{"push":true,"admin":false,"maintain":false}}`,
		"another name":     `{"default_branch":"main","full_name":"other/demo","permissions":{"push":true,"admin":false,"maintain":false}}`,
		"not json":         `x`,
		"permissions null": `{"default_branch":"main","full_name":"demo/demo","permissions":null}`,
	} {
		if can, err := push(body); err == nil || can {
			t.Errorf("CanPush, %s: %v %v", name, can, err)
		}
	}
	if _, err := push(`{"default_branch":"main","full_name":"other/demo","permissions":{"push":true,"admin":false,"maintain":false}}`); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("moved: %v", err)
	}
	if can, err := push(`{"default_branch":"main","full_name":"Demo/Demo","permissions":{"push":false,"admin":false,"maintain":false}}`); err != nil || can {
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

const classicGood = `{"required_pull_request_reviews":{"dismiss_stale_reviews":true,"required_approving_review_count":1,"require_last_push_approval":true,` +
	`"bypass_pull_request_allowances":{"users":[],"teams":[],"apps":[]}},"enforce_admins":{"enabled":true},` +
	`"allow_force_pushes":{"enabled":false},"allow_deletions":{"enabled":false}}`

func TestProtectionReadIsNeverProtectedWhenItCannotBeRead_GitHub(t *testing.T) {
	ctx := context.Background()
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
	p, err := read(200, classicGood)
	if err != nil || !p.AnswersCheck5() || p.Source != ProtectionClassic || p.Branch != "main" || p.ApprovalsRequired != 1 || p.TokenAdmin {
		t.Errorf("good: %+v %v", p, err)
	}
	for name, body := range map[string]string{
		"no enforce_admins": strings.Replace(classicGood, `"enforce_admins":{"enabled":true},`, "", 1),
		"enabled missing":   strings.Replace(classicGood, `"enforce_admins":{"enabled":true}`, `"enforce_admins":{}`, 1),
		"no count":          strings.Replace(classicGood, `"required_approving_review_count":1,`, "", 1),
		"not json":          `<html>`,
		"empty":             ``,
	} {
		if p, err := read(200, body); err == nil || p.Readable {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	// What is left out reads as the strict value, and the check fails.
	weak := map[string]string{
		"dismiss left out":      strings.Replace(classicGood, `"dismiss_stale_reviews":true,`, "", 1),
		"last push left out":    strings.Replace(classicGood, `"require_last_push_approval":true,`, "", 1),
		"force pushes left out": strings.Replace(classicGood, `"allow_force_pushes":{"enabled":false},`, "", 1),
		"force pushes allowed":  strings.Replace(classicGood, `"allow_force_pushes":{"enabled":false}`, `"allow_force_pushes":{"enabled":true}`, 1),
		"deletions left out":    strings.Replace(classicGood, `,"allow_deletions":{"enabled":false}`, "", 1),
		"deletions allowed":     strings.Replace(classicGood, `"allow_deletions":{"enabled":false}`, `"allow_deletions":{"enabled":true}`, 1),
		"bypass left out":       strings.Replace(classicGood, `,"bypass_pull_request_allowances":{"users":[],"teams":[],"apps":[]}`, "", 1),
		"admins not enforced":   strings.Replace(classicGood, `"enforce_admins":{"enabled":true}`, `"enforce_admins":{"enabled":false}`, 1),
		"user may bypass":       strings.Replace(classicGood, `"users":[]`, `"users":[{"login":"x"}]`, 1),
		"team may bypass":       strings.Replace(classicGood, `"teams":[]`, `"teams":[{"slug":"x"}]`, 1),
		"app may bypass":        strings.Replace(classicGood, `"apps":[]`, `"apps":[{"slug":"x"}]`, 1),
		"no review rule":        `{"enforce_admins":{"enabled":true},"allow_force_pushes":{"enabled":false},"allow_deletions":{"enabled":false}}`,
	}
	for name, body := range weak {
		p, err := read(200, body)
		if err != nil || !p.Readable || p.AnswersCheck5() {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	p, _ = read(200, weak["bypass left out"])
	if !p.BypassUnknown || p.ReviewBypass {
		t.Errorf("bypass left out: %+v", p)
	}
	p, _ = read(200, weak["user may bypass"])
	if !p.ReviewBypass || p.BypassUnknown {
		t.Errorf("bypass named: %+v", p)
	}
	// A rate limit is an error and is never "not readable".
	g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/protection") || strings.Contains(r.URL.Path, "/rules/") {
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
	g, _ = repoServer(t, `{"default_branch":"main","full_name":"other/demo","permissions":{"push":true,"admin":false,"maintain":false}}`, 200, classicGood)
	if _, err := g.BranchProtection(ctx); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("moved: %v", err)
	}
	g, _ = repoServer(t, `{"default_branch":"factory-staging","full_name":"demo/demo","permissions":{"push":true,"admin":false,"maintain":false}}`, 200, classicGood)
	if _, err := g.BranchProtection(ctx); !errors.Is(err, ErrRefused) {
		t.Errorf("staging as default: %v", err)
	}
	// An administrator token, and an answer with no permissions.
	admin := `{"default_branch":"main","full_name":"demo/demo","permissions":{"push":true,"maintain":true,"admin":true}}`
	g, _ = repoServer(t, admin, 200, classicGood)
	if p, err := g.BranchProtection(ctx); err != nil || !p.TokenAdmin || p.AnswersCheck5() {
		t.Errorf("admin: %+v %v", p, err)
	}
	g, _ = repoServer(t, `{"default_branch":"main","full_name":"demo/demo"}`, 200, classicGood)
	if p, err := g.BranchProtection(ctx); err == nil || p.Readable {
		t.Errorf("no permissions: %+v %v", p, err)
	}
}

const rulesGood = `[{"type":"pull_request","ruleset_id":1,"parameters":{"required_approving_review_count":1,"dismiss_stale_reviews_on_push":true,"require_last_push_approval":true}},` +
	`{"type":"non_fast_forward","ruleset_id":1},{"type":"deletion","ruleset_id":1},{"type":"creation","ruleset_id":1}]`

func TestProtectionFromRulesetsWhenTheClassicReadIsNotAllowed_GitHub(t *testing.T) {
	ctx := context.Background()
	read := func(classic int, status int, body string) (ProtectionFacts, error) {
		g, _ := repoServerRules(t, repoOK, classic, `{"message":"Not Found"}`, status, body)
		return g.BranchProtection(ctx)
	}
	for _, classic := range []int{403, 404} {
		p, err := read(classic, 200, rulesGood)
		want := ProtectionFacts{Readable: true, Source: ProtectionRulesets, Branch: "main", ApprovalsRequired: 1, LastPushApproval: true, DismissStale: true,
			ForcePushesBlocked: true, DeletionBlocked: true, BypassUnknown: true, SelfBypass: SelfBypassNever}
		if err != nil || p != want || !p.AnswersCheck5() {
			t.Errorf("classic %d: %+v %v", classic, p, err)
		}
	}
	for name, body := range map[string]string{
		"no rules":             `[]`,
		"no pull request rule": `[{"type":"non_fast_forward","ruleset_id":1},{"type":"deletion","ruleset_id":1}]`,
		"no force push rule":   `[{"type":"pull_request","ruleset_id":1,"parameters":{"required_approving_review_count":1,"dismiss_stale_reviews_on_push":true,"require_last_push_approval":true}},{"type":"deletion","ruleset_id":1}]`,
		"no deletion rule":     `[{"type":"pull_request","ruleset_id":1,"parameters":{"required_approving_review_count":1,"dismiss_stale_reviews_on_push":true,"require_last_push_approval":true}},{"type":"non_fast_forward","ruleset_id":1}]`,
		"zero approvals":       strings.Replace(rulesGood, `"required_approving_review_count":1`, `"required_approving_review_count":0`, 1),
		"no count":             strings.Replace(rulesGood, `"required_approving_review_count":1,`, "", 1),
		"stale kept":           strings.Replace(rulesGood, `"dismiss_stale_reviews_on_push":true`, `"dismiss_stale_reviews_on_push":false`, 1),
		"stale left out":       strings.Replace(rulesGood, `"dismiss_stale_reviews_on_push":true,`, "", 1),
		"last push left out":   strings.Replace(rulesGood, `,"require_last_push_approval":true`, "", 1),
		"no parameters":        `[{"type":"pull_request","ruleset_id":1},{"type":"non_fast_forward","ruleset_id":1},{"type":"deletion","ruleset_id":1}]`,
	} {
		p, err := read(404, 200, body)
		if err != nil || !p.Readable || p.Source != ProtectionRulesets || p.AnswersCheck5() {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	// Rules from several rulesets add up: the strictest of each counts.
	p, err := read(404, 200, `[{"type":"pull_request","ruleset_id":1,"parameters":{"required_approving_review_count":1}},`+
		`{"type":"pull_request","ruleset_id":1,"parameters":{"required_approving_review_count":2,"dismiss_stale_reviews_on_push":true,"require_last_push_approval":true}},{"type":"non_fast_forward","ruleset_id":1},{"type":"deletion","ruleset_id":1}]`)
	if err != nil || p.ApprovalsRequired != 2 || !p.AnswersCheck5() {
		t.Errorf("several: %+v %v", p, err)
	}
	// Rules the token cannot read, odd answers and errors.
	for _, st := range []int{403, 404} {
		if p, err := read(404, st, `{"message":"Not Found"}`); err != nil || p.Readable || p != (ProtectionFacts{}) {
			t.Errorf("rules %d: %+v %v", st, p, err)
		}
	}
	for _, st := range []int{401, 500} {
		if p, err := read(404, st, `{"message":"x"}`); err == nil || p.Readable {
			t.Errorf("rules %d: %+v %v", st, p, err)
		}
	}
	for name, body := range map[string]string{"not json": `<html>`, "null": `null`, "an object": `{"type":"deletion"}`, "bad item": `["x"]`} {
		if p, err := read(404, 200, body); err == nil || p.Readable {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	// A classic answer that is readable is used, and the rules are not read.
	g, paths := repoServerRules(t, repoOK, 200, classicGood, 200, rulesGood)
	if p, err := g.BranchProtection(ctx); err != nil || p.Source != ProtectionClassic {
		t.Errorf("classic first: %+v %v", p, err)
	}
	for _, x := range *paths {
		if strings.Contains(x, "/rules/") {
			t.Errorf("the rules were read although the classic read worked: %v", *paths)
		}
	}
	// A cut list of rules is an error, never a short answer.
	g, _ = repoServerRules(t, repoOK, 404, `{}`, 200, rulesGood)
	g.maxPages = 0
	g.maxBytes = 10
	if p, err := g.BranchProtection(ctx); err == nil || p.Readable {
		t.Errorf("cut rules: %+v %v", p, err)
	}
}

// The token's own account must not be able to bypass any ruleset that gave a
// rule. Every distinct ruleset is read once.
func TestRulesetSelfBypass_GitHub(t *testing.T) {
	ctx := context.Background()
	never := rulesetAnswer{200, `{"id":1,"enforcement":"active","current_user_can_bypass":"never"}`}
	two := `[{"type":"pull_request","ruleset_id":1,"parameters":{"required_approving_review_count":1,"dismiss_stale_reviews_on_push":true,"require_last_push_approval":true}},` +
		`{"type":"non_fast_forward","ruleset_id":2},{"type":"deletion","ruleset_id":2},{"type":"deletion","ruleset_id":2}]`
	read := func(rules string, answers map[string]rulesetAnswer) (ProtectionFacts, error, []string) {
		g, paths := repoServerAll(t, repoOK, 404, `{}`, 200, rules, answers)
		p, err := g.BranchProtection(ctx)
		return p, err, *paths
	}
	p, err, paths := read(two, map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"enforcement":"active","current_user_can_bypass":"never"}`}})
	n := 0
	for _, x := range paths {
		if strings.Contains(x, "/rulesets/") {
			n++
		}
	}
	if err != nil || p.SelfBypass != SelfBypassNever || !p.AnswersCheck5() || n != 2 {
		t.Fatalf("both never: %+v %v, ruleset reads %d (want 2)", p, err, n)
	}
	for name, c := range map[string]struct {
		answers map[string]rulesetAnswer
		want    SelfBypass
	}{
		"one can bypass":       {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"enforcement":"active","current_user_can_bypass":"always"}`}}, SelfBypassPossible},
		"pull requests only":   {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"enforcement":"active","current_user_can_bypass":"pull_requests_only"}`}}, SelfBypassPossible},
		"exempt":               {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"enforcement":"active","current_user_can_bypass":"exempt"}`}}, SelfBypassPossible},
		"one not readable 403": {map[string]rulesetAnswer{"1": never, "2": {403, `{"message":"x"}`}}, SelfBypassUnknown},
		"one not readable 404": {map[string]rulesetAnswer{"1": never}, SelfBypassUnknown},
		"not active":           {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"enforcement":"evaluate","current_user_can_bypass":"never"}`}}, SelfBypassUnknown},
		"enforcement missing":  {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"current_user_can_bypass":"never"}`}}, SelfBypassUnknown},
		"bypass field missing": {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"enforcement":"active"}`}}, SelfBypassUnknown},
		"another id":           {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":3,"enforcement":"active","current_user_can_bypass":"never"}`}}, SelfBypassUnknown},
		"no id in the answer":  {map[string]rulesetAnswer{"1": never, "2": {200, `{"enforcement":"active","current_user_can_bypass":"never"}`}}, SelfBypassUnknown},
		"bypass odd value":     {map[string]rulesetAnswer{"1": never, "2": {200, `{"id":2,"enforcement":"active","current_user_can_bypass":"sometimes"}`}}, SelfBypassUnknown},
	} {
		p, err, _ := read(two, c.answers)
		if err != nil || !p.Readable || p.SelfBypass != c.want || p.AnswersCheck5() {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	// A rule with no ruleset id: not known.
	noID := strings.Replace(rulesGood, `{"type":"deletion","ruleset_id":1}`, `{"type":"deletion"}`, 1)
	if p, err, _ := read(noID, map[string]rulesetAnswer{"1": never}); err != nil || p.SelfBypass != SelfBypassUnknown || p.AnswersCheck5() {
		t.Errorf("no ruleset id: %+v %v", p, err)
	}
	// A rate limit or a server error on a ruleset read is an error.
	if p, err, _ := read(two, map[string]rulesetAnswer{"1": never, "2": {200, `<html>`}}); err == nil || p.Readable {
		t.Errorf("ruleset read, not json: %+v %v", p, err)
	}
	for _, st := range []int{500, 502, 401} {
		if p, err, _ := read(two, map[string]rulesetAnswer{"1": never, "2": {st, `{"message":"x"}`}}); err == nil || p.Readable {
			t.Errorf("ruleset read %d: %+v %v", st, p, err)
		}
	}
	g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/protection"):
			w.WriteHeader(404)
		case strings.Contains(r.URL.Path, "/rules/branches"):
			fmt.Fprint(w, rulesGood)
		case strings.Contains(r.URL.Path, "/rulesets/"):
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(403)
			fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
		default:
			fmt.Fprint(w, repoOK)
		}
	})
	var rl *RateLimitError
	if p, err := g.BranchProtection(ctx); !errors.As(err, &rl) || p.Readable {
		t.Errorf("rate limit on a ruleset: %+v %v", p, err)
	}
	// Facts with no rules at all read no ruleset.
	p, err, paths = read(`[]`, nil)
	for _, x := range paths {
		if strings.Contains(x, "/rulesets/") {
			t.Errorf("a ruleset was read with no rule: %v", paths)
		}
	}
	if err != nil || p.AnswersCheck5() {
		t.Errorf("no rules: %+v %v", p, err)
	}
}
