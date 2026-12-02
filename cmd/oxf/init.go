package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"sort"
	"strings"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
)

const initUsage = "Usage: oxf init --repo owner/name [--yes]"

// initRepo is "oxf init --repo owner/name [--yes]".
//
// It reads everything first and writes only at the end, after the person has
// typed yes. It creates nothing on the host. Exit codes: 0 when it finished
// (also when some of the seven checks do not pass yet, because the report says
// which), 1 for a refusal, 2 for a usage error.
func initRepo(args []string, stdout, stderr io.Writer, env realEnv) (code int) {
	repoArg, flags, ok := parseRepoFlags(args, "--yes")
	if !ok || repoArg == "" {
		fmt.Fprintln(stderr, "oxf init: bad arguments. "+initUsage)
		return 2
	}
	r, ok := parseRepo(repoArg)
	if !ok {
		fmt.Fprintln(stderr, "oxf init: --repo must be owner/name. "+initUsage)
		return 2
	}
	var s *session
	var ctl *control
	defer func() {
		rec, stack := recover(), debug.Stack()
		if rec == nil && ctl != nil {
			rec, stack = ctl.takePanic()
		}
		if rec != nil {
			code = panicExit(s, env, rec, stack, stderr)
		}
	}()
	lo, le := &lockedWriter{w: stdout}, &lockedWriter{w: stderr}
	co, ce := newCleanWriter(lo), newCleanWriter(le)
	defer co.Close()
	defer ce.Close()
	ctl = newControl(env, co)
	defer ctl.close()
	ctx := ctl.ctx

	s, sentence := openSession(ctx, env, repoArg, r, lo, le)
	if s == nil {
		if ctx.Err() != nil {
			fmt.Fprintln(ce, "Stopped before the start finished. Nothing was written.")
		} else {
			fmt.Fprintln(ce, sentence)
		}
		return 1
	}
	defer s.Close()
	defer func() {
		rec, stack := recover(), debug.Stack()
		if rec == nil {
			rec, stack = ctl.takePanic()
		}
		if rec != nil {
			code = panicExit(s, env, rec, stack, stderr)
		}
	}()
	say := func(format string, a ...any) { fmt.Fprintf(s.out, format+"\n", a...) }
	refuse := func(format string, a ...any) int { fmt.Fprintf(s.err, format+"\n", a...); return 1 }
	stopped := func() int { say("Stopped. Nothing was written."); return 1 }
	host := s.world.Host

	// Reads. Nothing is written until the person has said yes.
	self, err := host.Self(ctx)
	if ctx.Err() != nil {
		return stopped()
	}
	if err != nil || self.ID < 1 || !validLogin(self.Login) {
		return refuse("oxf init: the account of the propose token cannot be read from the host, or its login is not one this version can use. Nothing was written.")
	}
	ids, err := host.FixedLabelIDs(ctx)
	if ctx.Err() != nil {
		return stopped()
	}
	if err != nil {
		return refuse("oxf init: the fixed labels cannot be read on %s. Each of these labels must exist on the repository. Create the missing ones by hand (oxf creates nothing on the host): %s. Nothing was written.", s.name, strings.Join(githost.FixedLabels(), ", "))
	}
	writeLabels := true
	switch stored, err := s.st.GetFixedLabelIDs(ctx, githost.FixedLabels()); {
	case err == nil:
		if !sameIDs(stored, ids) {
			return refuse("oxf init: label ids are already stored and they differ from the host now. A label may have been deleted and made again. Nothing was written. The factory never replaces stored ids by itself.")
		}
		writeLabels = false
	case errors.Is(err, store.ErrNotFound):
	case errors.Is(err, store.ErrLabelNamesMissing):
		return refuse("oxf init: the stored label ids lack a label this version needs. Nothing was written.")
	default:
		return refuse("oxf init: the stored label ids cannot be read. Nothing was written.")
	}

	cfg, reason := s.loadDefaultConfig(ctx)
	if ctx.Err() != nil {
		return stopped()
	}
	if cfg == nil {
		say("The default branch of %s has no usable configuration (reason: %s). Starter files follow. Commit them to the default branch, then run oxf init again.", s.name, reason)
		say("%s", starterFiles(s.name, self, s.harnessName()))
		say("Nothing was written.")
		return 0
	}
	levels, ceilings := levelTasks(cfg), taskCeilings(cfg)
	var pending []string
	for _, name := range sortedKeys(levels) {
		lv, set, err := s.st.GetLevel(ctx, name)
		if err != nil {
			return refuse("oxf init: the stored level of the task %s cannot be read. Nothing was written.", name)
		}
		if !set {
			pending = append(pending, name)
			say("Task %s will get level %d.", name, levels[name])
		} else if lv > ceilings[name] {
			say("Task %s keeps its stored level %d. The ceiling in the task file is %d, so the factory uses %d. oxf init does not change a stored level.", name, lv, ceilings[name], ceilings[name])
		} else {
			say("Task %s keeps its level %d. oxf init never changes a level that exists.", name, lv)
		}
	}
	for _, n := range cfg.TaskNames() {
		if _, has := levels[n]; !has {
			say("Task %s has no autonomy ceiling, so it will not run and gets no level.", n)
		}
	}
	_, pausedSet, err := s.st.GetPaused(ctx)
	if err != nil {
		return refuse("oxf init: the pause flag cannot be read. Nothing was written.")
	}

	// What would be written. Nothing is written without a yes.
	var plan []string
	if !s.bound {
		plan = append(plan, "tie this data directory to "+s.name)
	}
	if s.tmpStore || s.tmpMirror {
		plan = append(plan, "make the store and the local copy of the repository in the data directory")
	}
	if writeLabels {
		plan = append(plan, "store the ids of the fixed labels")
	}
	for _, name := range pending {
		plan = append(plan, fmt.Sprintf("write level %d for the task %s", levels[name], name))
	}
	if !pausedSet {
		plan = append(plan, "set the pause flag to off")
	}
	if len(plan) > 0 {
		say("It will %s.", strings.Join(plan, "; "))
		if !flags["--yes"] {
			if !env.stdinIsTerminal() {
				return refuse("oxf init: it needs your yes before it writes, and the input is not a terminal. Run it in a terminal, or add --yes. Nothing was written.")
			}
			fmt.Fprint(s.out, "Type yes to go on: ")
			line, _ := bufio.NewReader(env.stdin()).ReadString('\n')
			if strings.TrimSpace(strings.ToLower(line)) != "yes" {
				say("")
				say("Nothing was written.")
				return 1
			}
		}
		if ctx.Err() != nil {
			return stopped()
		}
		// Writes.
		if err := s.materialize(ctx); err != nil {
			return refuse("oxf init: the data directory cannot be set up.")
		}
		if writeLabels {
			if err := s.st.SetFixedLabelIDs(ctx, ids); err != nil {
				return refuse("oxf init: the label ids could not be stored.")
			}
		}
		for _, name := range pending {
			if err := s.st.SetLevel(ctx, name, levels[name], levels[name]); err != nil {
				return refuse("oxf init: the level of the task %s could not be written.", name)
			}
		}
		if !pausedSet {
			if err := s.st.SetPaused(ctx, false); err != nil {
				return refuse("oxf init: the pause flag could not be written.")
			}
		}
	}

	// The setup report.
	say("")
	say("Setup report for %s.", s.name)
	say("The factory account is %s, id %d.", self.Login, self.ID)
	reading := s.checksFor(ctx, cfg, "")
	if reading.Config != nil {
		for _, tl := range reading.Config.C.Factory().Spec.TrustedLogins {
			id, _, err := host.User(ctx, tl.Login)
			switch {
			case err != nil:
				say("Trusted login %s: not readable on the host.", tl.Login)
			case !validLogin(id.Login):
				say("Trusted login %s: the host gave a login this version cannot show.", tl.Login)
			default:
				say("Trusted login %s: the host gives id %d (the list says %d).", id.Login, id.ID, tl.ID)
			}
		}
	}
	for _, o := range reading.Outcomes {
		if o.OK {
			say("Check %d passes.", o.N)
		} else {
			say("%s", o.Sentence)
		}
	}
	return 0
}

func (s *session) harnessName() string {
	names := s.harness.Names()
	if len(names) == 0 {
		return "claude-code"
	}
	return names[0]
}

func sameIDs(a, b map[string]string) bool {
	for _, n := range githost.FixedLabels() {
		if a[n] != b[n] {
			return false
		}
	}
	return true
}

func isPending(p []string, n string) bool {
	for _, x := range p {
		if x == n {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]api.Level) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// starterFiles is the text of the files a person commits to the default
// branch by hand. The trusted list holds the factory account and nobody else:
// the person adds themselves, with the id the host gives.
func starterFiles(repository string, self githost.Identity, harnessName string) string {
	return fmt.Sprintf(`--- .factory/factory.yaml
apiVersion: factory.openagentix.org/v1alpha1
kind: Factory
metadata: { name: main }
spec:
  repository: %[1]s
  defaultWorker: { harness: %[2]s }
  pollInterval: 1m
  # Add the people who may start work, approve and answer, as login and id.
  # The factory account must be on the list.
  trustedLogins:
    - { login: %[3]s, id: %[4]d }
  # Set this to false only on a public repository. The factory cannot lock tickets yet.
  lockTickets: true
  protectedPaths: [".github/**"]

--- .factory/tasks/implement.yaml
apiVersion: factory.openagentix.org/v1alpha1
kind: Task
metadata: { name: implement }
spec:
  description: Build one ready ticket as a change.
  trigger:
    issueLabeled: { label: "factory:ready" }
  worker: { harness: %[2]s }
  method: builtin
  prompt: prompts/implement.md
  permissions:
    commands: []
  limits: { deadline: 30m, maxAttempts: 3 }
  autonomy: { ceiling: 2 }
  outputs: { pullRequest: { draft: true }, comment: true }

--- .factory/prompts/implement.md
Build the ticket. Keep the change small. Do not edit .github or .factory.
`, repository, harnessName, self.Login, self.ID)
}
