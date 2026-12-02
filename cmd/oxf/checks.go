package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

// checkOutcome is the result of one of the seven checks at start (record
// 0003). A check that cannot be read is a failed check. Sentence is a fixed
// plain sentence. It holds no text of the host and no error text.
type checkOutcome struct {
	N        int
	OK       bool
	Sentence string // set when the check failed
}

// startReading is what the checks read and what the command needs afterwards.
type startReading struct {
	Outcomes []checkOutcome
	// Config is nil when check 3 failed.
	Config *configHolder
	// Self is the identity of the factory account, zero when it was not read.
	Self githost.Identity
	// Public is true when the repository is public or its visibility is not
	// known.
	Public bool
	// Visibility is what the host said, zero when it was not read.
	Visibility githost.Visibility
	// VisibilityRead is true only when the host answered.
	VisibilityRead bool
}

func (r startReading) failed() []checkOutcome {
	var out []checkOutcome
	for _, o := range r.Outcomes {
		if !o.OK {
			out = append(out, o)
		}
	}
	return out
}

type configHolder struct{ C *config.Config }

// runChecks evaluates checks 2 to 7. Check 1, the settings and the locks, was
// done by openSession. Every check is evaluated, so that "init" can say which
// pass now.
func (s *session) runChecks(ctx context.Context) startReading {
	cfg, reason := s.loadDefaultConfig(ctx)
	return s.checksFor(ctx, cfg, reason)
}

// checksFor is runChecks on a configuration that is already loaded, as the
// cycle loaded it. A nil cfg is a failed check 3 with the reason given.
func (s *session) checksFor(ctx context.Context, cfg *config.Config, reason string) startReading {
	var r startReading
	pass := func(n int) { r.Outcomes = append(r.Outcomes, checkOutcome{N: n, OK: true}) }
	fail := func(n int, format string, a ...any) {
		r.Outcomes = append(r.Outcomes, checkOutcome{N: n, Sentence: fmt.Sprintf("Check %d failed: ", n) + fmt.Sprintf(format, a...)})
	}
	pass(1)

	// 2. The token is in the credential store (openSession read it). Its user
	// can push.
	if acc, err := s.world.Host.Access(ctx); err != nil || !acc.Push {
		fail(2, "the factory account cannot push to %s, or the host did not say. Give it write access, then start again.", s.name)
	} else {
		pass(2)
	}

	// 3. The configuration of the default branch.
	switch {
	case cfg == nil:
		fail(3, "the configuration cannot be loaded from the default branch of %s (reason: %s). It needs .factory/factory.yaml with spec.repository set to %s, and one task that can run on this machine. Fix the files on the default branch, then start again.", s.name, reason, s.name)
	case len(cfg.TaskNames()) == 0 || cfg.Factory() == nil:
		fail(3, "the default branch of %s has no task that can run on this machine. Fix .factory/tasks, then start again.", s.name)
	case !holdsGithubPath(cfg.Factory()):
		fail(3, "spec.protectedPaths in .factory/factory.yaml does not hold .github/**. A run that changes CI configuration must not be published. Add it, then start again.")
	default:
		pass(3)
		r.Config = &configHolder{C: cfg}
	}

	// 4. The trusted list matches the host, and the factory account is on it.
	self, selfErr := s.world.Host.Self(ctx)
	if selfErr == nil {
		r.Self = self
	}
	switch {
	case r.Config == nil:
		fail(4, "the trusted list cannot be read because the configuration did not load (check 3).")
	case selfErr != nil || self.ID < 1 || !validLogin(self.Login):
		fail(4, "the account of the propose token cannot be read from the host.")
	default:
		if msg := s.trustProblem(ctx, r.Config.C.Factory(), self); msg != "" {
			fail(4, "%s Fix spec.trustedLogins in .factory/factory.yaml, then start again.", msg)
		} else {
			pass(4)
		}
	}

	// 5. The protection of the default branch.
	if pf, err := s.world.Host.BranchProtection(ctx); err != nil || !pf.AnswersCheck5() {
		fail(5, "the default branch of %s is not protected as required, or its rules cannot be read with this token. It needs a required approving review of the latest push from someone other than the author and the pusher, a new push that dismisses old approvals, no force push, no deletion, and no bypass for administrators. Set the protection, then start again.", s.name)
	} else {
		pass(5)
	}

	// 6. Visibility. Unknown counts as public.
	vis, verr := s.world.Host.Visibility(ctx)
	r.Visibility, r.VisibilityRead = vis, verr == nil && vis != 0
	r.Public = verr != nil || vis != githost.VisibilityPrivate
	switch {
	case !r.VisibilityRead:
		fail(6, "the visibility of %s could not be read from the host. Nothing starts until it can be read.", s.name)
	case r.Config == nil:
		fail(6, "the visibility rule cannot be applied because the configuration did not load (check 3).")
	case r.Public && lockTickets(r.Config.C.Factory()):
		fail(6, "%s is not private (it is public or internal, or the host did not say), and spec.lockTickets is true. The factory cannot lock tickets yet. Set lockTickets: false in .factory/factory.yaml, or use a private repository.", s.name)
	default:
		pass(6)
	}

	// 7. A level for each task that can run, written by oxf init, and the ids
	// of the fixed labels.
	if msg := s.initProblem(ctx, r.Config); msg != "" {
		fail(7, "%s Run: oxf init --repo %s", msg, s.name)
	} else {
		pass(7)
	}
	return r
}

func lockTickets(f *api.Factory) bool { return f.Spec.LockTickets == nil || *f.Spec.LockTickets }

// holdsGithubPath is true when .github/** is in the protected paths.
func holdsGithubPath(f *api.Factory) bool {
	for _, p := range append(f.FixedProtectedPaths(), f.Spec.ProtectedPaths...) {
		if p == ".github/**" {
			return true
		}
	}
	return false
}

// trustProblem returns a fixed sentence, or "" when check 4 holds. The logins
// are checked by the loader of the configuration, so naming one is safe.
func (s *session) trustProblem(ctx context.Context, f *api.Factory, self githost.Identity) string {
	onList := false
	for _, tl := range f.Spec.TrustedLogins {
		id, kind, err := s.world.Host.User(ctx, tl.Login)
		switch {
		case err != nil:
			return fmt.Sprintf("the trusted login %q cannot be read on the host.", tl.Login)
		case id.ID != tl.ID || !strings.EqualFold(id.Login, tl.Login):
			return fmt.Sprintf("the trusted login %q does not have the id %d on the host.", tl.Login, tl.ID)
		case kind != githost.AccountUser:
			return fmt.Sprintf("the trusted login %q is not a user account.", tl.Login)
		}
		if tl.ID == self.ID {
			onList = true
		}
	}
	if !onList {
		return "the factory account is not on the trusted list."
	}
	return ""
}

// taskCeilings gives the autonomy ceiling of each runnable task that has one.
func taskCeilings(c *config.Config) map[string]api.Level {
	out := map[string]api.Level{}
	if c == nil {
		return out
	}
	for _, t := range c.Tasks() {
		if t.Spec.Autonomy.Ceiling != nil && t.Spec.Autonomy.Ceiling.Valid() {
			out[t.Metadata.Name] = *t.Spec.Autonomy.Ceiling
		}
	}
	return out
}

// levelTasks are the tasks that can run and have a ceiling, with the level
// oxf init would give: the smaller of 2 and the ceiling.
func levelTasks(c *config.Config) map[string]api.Level {
	out := map[string]api.Level{}
	if c == nil {
		return out
	}
	for _, t := range c.Tasks() {
		if t.Spec.Autonomy.Ceiling == nil || !t.Spec.Autonomy.Ceiling.Valid() {
			continue
		}
		out[t.Metadata.Name] = min(api.DefaultLevel, *t.Spec.Autonomy.Ceiling)
	}
	return out
}

// initProblem returns a fixed sentence when check 7 does not hold.
func (s *session) initProblem(ctx context.Context, cfg *configHolder) string {
	if _, err := s.st.GetFixedLabelIDs(ctx, githost.FixedLabels()); err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrLabelNamesMissing) {
			return "the ids of the fixed labels are not stored."
		}
		return "the ids of the fixed labels cannot be read from the store."
	}
	if cfg == nil {
		return "no level can be checked because the configuration did not load."
	}
	tasks := levelTasks(cfg.C)
	if len(tasks) == 0 {
		return "no task that can run has an autonomy ceiling."
	}
	for name := range tasks {
		if _, set, err := s.st.GetLevel(ctx, name); err != nil || !set {
			return fmt.Sprintf("no level was written for the task %s.", name)
		}
	}
	return ""
}
