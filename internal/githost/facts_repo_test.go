package githost

import (
	"context"
	"errors"
	"testing"
)

// protectionJSON is the body of the host's protection read for these facts.
func protectionJSON(p ProtectionFacts) map[string]any {
	out := map[string]any{"enforce_admins": map[string]any{"enabled": p.EnforceAdmins}}
	if p.ApprovalsRequired > 0 {
		r := map[string]any{
			"dismiss_stale_reviews": p.DismissStale, "require_code_owner_reviews": false,
			"required_approving_review_count": p.ApprovalsRequired, "require_last_push_approval": p.LastPushApproval,
		}
		if p.ReviewBypass {
			r["bypass_pull_request_allowances"] = map[string]any{"users": []any{map[string]any{"login": "someone"}}, "teams": []any{}, "apps": []any{}}
		}
		out["required_pull_request_reviews"] = r
	}
	return out
}

func runRepoFactsSuite(t *testing.T, mk func(t *testing.T) *world) {
	ctx := context.Background()
	tests := []struct {
		name string
		fn   func(t *testing.T, w *world)
	}{
		{"a user is read by login, with id and kind", func(t *testing.T, w *world) {
			w.addUser(Identity{"alice", 1001}, AccountUser)
			w.addUser(Identity{"helper[bot]", 5000}, AccountBot)
			w.addUser(Identity{"acme", 6000}, AccountOrganization)
			for _, c := range []struct {
				id   Identity
				kind AccountKind
			}{{Identity{"alice", 1001}, AccountUser}, {Identity{"helper[bot]", 5000}, AccountBot}, {Identity{"acme", 6000}, AccountOrganization}} {
				got, kind, err := w.host.User(ctx, c.id.Login)
				if err != nil || got != c.id || kind != c.kind {
					t.Errorf("%s: %+v %v %v", c.id.Login, got, kind, err)
				}
			}
			// The login is found in ASCII letter case, and answers with the host's spelling.
			got, _, err := w.host.User(ctx, "ALICE")
			if err != nil || got != (Identity{"alice", 1001}) {
				t.Errorf("ALICE: %+v %v", got, err)
			}
		}},
		{"a user that is not there, and a login that is not one", func(t *testing.T, w *world) {
			if got, kind, err := w.host.User(ctx, "nobody-here"); !errors.Is(err, ErrNotFound) || got != (Identity{}) || kind != 0 {
				t.Errorf("not found: %+v %v %v", got, kind, err)
			}
			for _, bad := range []string{"", "a b", "../x", "a/b", "-x", "x?y=1", "a--b", "ghost\n"} {
				if _, _, err := w.host.User(ctx, bad); !errors.Is(err, ErrRefused) {
					t.Errorf("login %q: %v", bad, err)
				}
			}
		}},
		{"push permission is a fact the host must give", func(t *testing.T, w *world) {
			if can, err := w.host.CanPush(ctx); err == nil {
				t.Fatalf("the host said nothing and CanPush gave %v with no error", can)
			}
			w.setPush(true)
			if can, err := w.host.CanPush(ctx); err != nil || !can {
				t.Fatalf("push true: %v %v", can, err)
			}
			w.setPush(false)
			if can, err := w.host.CanPush(ctx); err != nil || can {
				t.Fatalf("push false: %v %v", can, err)
			}
		}},
		{"visibility is a fact the host must give", func(t *testing.T, w *world) {
			if v, err := w.host.Visibility(ctx); err == nil {
				t.Fatalf("the host said nothing and Visibility gave %v with no error", v)
			}
			for _, v := range []Visibility{VisibilityPublic, VisibilityPrivate, VisibilityInternal} {
				w.setVisibility(v)
				got, err := w.host.Visibility(ctx)
				if err != nil || got != v || got.IsPublic() != (v == VisibilityPublic) {
					t.Errorf("%v: got %v %v", v, got, err)
				}
			}
		}},
		{"protection facts, and rules that cannot be read", func(t *testing.T, w *world) {
			// Nothing was set: the token cannot read the rules.
			if p, err := w.host.BranchProtection(ctx); err != nil || p.Readable || p.AnswersCheck5() {
				t.Fatalf("unset: %+v %v", p, err)
			}
			full := ProtectionFacts{Readable: true, Branch: w.defaultName, ApprovalsRequired: 1, LastPushApproval: true, DismissStale: true, EnforceAdmins: true}
			w.setProtection(full)
			p, err := w.host.BranchProtection(ctx)
			must(t, err)
			if p != full || !p.AnswersCheck5() {
				t.Fatalf("full = %+v, want %+v", p, full)
			}
			for name, mutate := range map[string]func(p *ProtectionFacts){
				"no approval needed":   func(p *ProtectionFacts) { p.ApprovalsRequired = 0; p.LastPushApproval = false; p.DismissStale = false },
				"not of the last push": func(p *ProtectionFacts) { p.LastPushApproval = false },
				"stale kept":           func(p *ProtectionFacts) { p.DismissStale = false },
				"admins may bypass":    func(p *ProtectionFacts) { p.EnforceAdmins = false },
				"named bypass":         func(p *ProtectionFacts) { p.ReviewBypass = true },
			} {
				weak := full
				mutate(&weak)
				w.setProtection(weak)
				got, err := w.host.BranchProtection(ctx)
				must(t, err)
				if got != weak || got.AnswersCheck5() {
					t.Errorf("%s: %+v", name, got)
				}
			}
			w.setProtection(ProtectionFacts{})
			if p, err := w.host.BranchProtection(ctx); err != nil || p.Readable || p != (ProtectionFacts{}) {
				t.Fatalf("unreadable: %+v %v", p, err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, mk(t)) })
	}
}
