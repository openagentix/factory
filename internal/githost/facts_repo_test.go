package githost

import (
	"context"
	"errors"
	"testing"
)

// protectionJSON is the body of the host's classic protection read for these
// facts.
func protectionJSON(p ProtectionFacts) map[string]any {
	out := map[string]any{
		"enforce_admins":     map[string]any{"enabled": p.EnforceAdmins},
		"allow_force_pushes": map[string]any{"enabled": !p.ForcePushesBlocked},
		"allow_deletions":    map[string]any{"enabled": !p.DeletionBlocked},
	}
	if p.ApprovalsRequired > 0 {
		r := map[string]any{
			"dismiss_stale_reviews": p.DismissStale, "require_code_owner_reviews": false,
			"required_approving_review_count": p.ApprovalsRequired, "require_last_push_approval": p.LastPushApproval,
		}
		switch {
		case p.ReviewBypass:
			r["bypass_pull_request_allowances"] = map[string]any{"users": []any{map[string]any{"login": "someone"}}, "teams": []any{}, "apps": []any{}}
		case !p.BypassUnknown:
			r["bypass_pull_request_allowances"] = map[string]any{"users": []any{}, "teams": []any{}, "apps": []any{}}
		}
		out["required_pull_request_reviews"] = r
	}
	return out
}

// rulesJSON is the body of the host's read of the active rules of the branch.
func rulesJSON(p ProtectionFacts) []any {
	out := []any{}
	if p.ApprovalsRequired > 0 {
		out = append(out, map[string]any{"type": "pull_request", "ruleset_id": 1, "parameters": map[string]any{
			"required_approving_review_count": p.ApprovalsRequired, "dismiss_stale_reviews_on_push": p.DismissStale,
			"require_last_push_approval": p.LastPushApproval, "require_code_owner_review": false, "required_review_thread_resolution": false}})
	}
	if p.ForcePushesBlocked {
		out = append(out, map[string]any{"type": "non_fast_forward", "ruleset_id": 1})
	}
	if p.DeletionBlocked {
		out = append(out, map[string]any{"type": "deletion", "ruleset_id": 1})
	}
	return out
}

// rulesetsFor is what the read of ruleset 1 answers for these facts. An unknown
// self-bypass is a ruleset the token cannot read.
func rulesetsFor(p ProtectionFacts) map[int]map[string]any {
	switch p.SelfBypass {
	case SelfBypassNever:
		return map[int]map[string]any{1: {"id": 1, "enforcement": "active", "current_user_can_bypass": "never"}}
	case SelfBypassPossible:
		return map[int]map[string]any{1: {"id": 1, "enforcement": "active", "current_user_can_bypass": "always"}}
	}
	return map[int]map[string]any{}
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
		{"access is a fact the host must give, all three parts", func(t *testing.T, w *world) {
			if a, err := w.host.Access(ctx); err == nil {
				t.Fatalf("the host said nothing and Access gave %+v with no error", a)
			}
			if can, err := w.host.CanPush(ctx); err == nil {
				t.Fatalf("the host said nothing and CanPush gave %v with no error", can)
			}
			for _, want := range []Access{{Push: true}, {Push: true, Maintain: true}, {Push: true, Maintain: true, Admin: true}, {}} {
				w.setAccess(want)
				got, err := w.host.Access(ctx)
				if err != nil || got != want {
					t.Fatalf("access %+v: got %+v %v", want, got, err)
				}
				if can, err := w.host.CanPush(ctx); err != nil || can != want.Push {
					t.Fatalf("CanPush %+v: %v %v", want, can, err)
				}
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
		{"protection facts from the classic source and from rulesets", func(t *testing.T, w *world) {
			w.setAccess(Access{Push: true})
			// Nothing was set: the token cannot read the rules.
			if p, err := w.host.BranchProtection(ctx); err != nil || p.Readable || p.AnswersCheck5() {
				t.Fatalf("unset: %+v %v", p, err)
			}
			classic := ProtectionFacts{Readable: true, Source: ProtectionClassic, Branch: w.defaultName, ApprovalsRequired: 1, LastPushApproval: true,
				DismissStale: true, ForcePushesBlocked: true, DeletionBlocked: true, EnforceAdmins: true}
			rulesets := ProtectionFacts{Readable: true, Source: ProtectionRulesets, Branch: w.defaultName, ApprovalsRequired: 2, LastPushApproval: true,
				DismissStale: true, ForcePushesBlocked: true, DeletionBlocked: true, BypassUnknown: true, SelfBypass: SelfBypassNever}
			for _, full := range []ProtectionFacts{classic, rulesets} {
				w.setProtection(full)
				p, err := w.host.BranchProtection(ctx)
				must(t, err)
				if p != full || !p.AnswersCheck5() {
					t.Fatalf("%v: got %+v, want %+v (and check 5 true)", full.Source, p, full)
				}
				// An administrator token could remove the rules: check 5 fails.
				w.setAccess(Access{Push: true, Maintain: true, Admin: true})
				p, err = w.host.BranchProtection(ctx)
				must(t, err)
				if !p.TokenAdmin || p.AnswersCheck5() {
					t.Fatalf("%v, admin token: %+v", full.Source, p)
				}
				w.setAccess(Access{Push: true})
				for name, mutate := range map[string]func(p *ProtectionFacts){
					"no approval needed": func(p *ProtectionFacts) {
						p.ApprovalsRequired, p.LastPushApproval, p.DismissStale = 0, false, false
						p.BypassUnknown = true // no review rule: the answer has no bypass allowances
					},
					"not of the last push": func(p *ProtectionFacts) { p.LastPushApproval = false },
					"stale kept":           func(p *ProtectionFacts) { p.DismissStale = false },
					"force push allowed":   func(p *ProtectionFacts) { p.ForcePushesBlocked = false },
					"deletion allowed":     func(p *ProtectionFacts) { p.DeletionBlocked = false },
				} {
					weak := full
					mutate(&weak)
					w.setProtection(weak)
					got, err := w.host.BranchProtection(ctx)
					must(t, err)
					if got != weak || got.AnswersCheck5() {
						t.Errorf("%v, %s: %+v", full.Source, name, got)
					}
				}
			}
			// The rulesets source also needs the token's own account to be unable to bypass.
			for _, sb := range []SelfBypass{SelfBypassPossible, SelfBypassUnknown} {
				weak := rulesets
				weak.SelfBypass = sb
				w.setProtection(weak)
				got, err := w.host.BranchProtection(ctx)
				must(t, err)
				if got != weak || got.AnswersCheck5() {
					t.Errorf("rulesets, self bypass %v: %+v", sb, got)
				}
			}
			// The classic source also needs admins held to the rules and a known, empty bypass.
			for name, mutate := range map[string]func(p *ProtectionFacts){
				"admins may bypass": func(p *ProtectionFacts) { p.EnforceAdmins = false },
				"named bypass":      func(p *ProtectionFacts) { p.ReviewBypass = true },
				"bypass not said":   func(p *ProtectionFacts) { p.BypassUnknown = true },
			} {
				weak := classic
				mutate(&weak)
				w.setProtection(weak)
				got, err := w.host.BranchProtection(ctx)
				must(t, err)
				if got != weak || got.AnswersCheck5() {
					t.Errorf("classic, %s: %+v", name, got)
				}
			}
			w.setProtection(ProtectionFacts{})
			if p, err := w.host.BranchProtection(ctx); err != nil || p.Readable || p != (ProtectionFacts{}) {
				t.Fatalf("unreadable: %+v %v", p, err)
			}
		}},
		{"protection needs the access answer", func(t *testing.T, w *world) {
			w.setProtection(ProtectionFacts{Readable: true, Source: ProtectionClassic, ApprovalsRequired: 1})
			if p, err := w.host.BranchProtection(ctx); err == nil || p.Readable {
				t.Fatalf("no access answer: %+v %v", p, err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, mk(t)) })
	}
}
