package orchestrator

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/openagentix/factory/internal/api"
)

// TaskImplement is the one task this build serves.
const TaskImplement = api.TaskImplement

// ReadyLabel is the one trigger label this build serves.
const ReadyLabel = "factory:ready"

// MaxCutOffs is the number of cut-offs, or of lost claims, that stops a
// ticket (record 0003).
const MaxCutOffs = 3

var (
	repoRE  = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}\z`)
	hashRE  = regexp.MustCompile(`\A[0-9a-f]{64}\z`)
	idRE    = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,64}\z`)
	keyRE   = regexp.MustCompile(`\A[\x21-\x7e]{1,200}\z`)
	keyVars = regexp.MustCompile(`\{\{\s*\.(Number|Kind)\s*\}\}`)
)

// Decide returns the actions for one snapshot. It is Plan without the report.
func Decide(s Snapshot) []Action { return Plan(s).Actions }

// Plan decides what the driver does next. It is pure: no clock, no I/O and
// no randomness. The same snapshot always gives the same result, in a fixed
// order. Run ids and the host's time come in through the snapshot.
func Plan(s Snapshot) Result {
	var r Result
	cfg := s.Config.V
	r.Refused = refusals(s)
	recoverRuns(s, &r)

	if !s.Tickets.Good() {
		r.Global = api.HeldReadFailed
		return r
	}
	tickets := slices.Clone(s.Tickets.V)
	sort.Slice(tickets, func(i, j int) bool { return tickets[i].Number < tickets[j].Number })
	global := globalBlock(s, tickets)
	r.Global = global

	var (
		task    TaskFacts
		inGood  = s.Config.Good()
		runs    []RunView
		started int
		used    = map[string]bool{}
	)
	if inGood {
		task, _ = cfg.task(TaskImplement)
	}
	if s.Runs.Good() {
		runs = s.Runs.V.Runs
		for _, run := range runs {
			used[run.ID] = true
		}
	}
	damagedTickets := map[int]bool{}
	if s.EndedDamaged.Good() {
		for _, d := range s.EndedDamaged.V {
			damagedTickets[d.Ticket] = true
		}
	}

	for _, t := range tickets {
		if !t.Open || !t.Ready {
			continue
		}
		if inFlight(runs, t.Number) {
			continue
		}
		reason := global
		var mark *MarkNeedsHuman
		var start *StartWork
		if reason == "" {
			reason, mark, start = ticketVerdict(s, task, t, runs, damagedTickets, started, used)
		}
		if mark != nil {
			r.Actions = append(r.Actions, *mark)
		}
		if start != nil {
			started++
			used[start.RunID] = true
			r.Actions = append(r.Actions, *start)
			continue
		}
		if reason == "" {
			reason = api.HeldReadFailed
		}
		r.Held = append(r.Held, HeldTicket{Ticket: t.Number, Reason: reason})
		if !heldAlready(runs, t.Number, reason) {
			r.Actions = append(r.Actions, Hold{Ticket: t.Number, Reason: reason})
		}
	}
	return r
}

// inFlight is true when the ticket has a run that is not held and not ended.
func inFlight(runs []RunView, ticket int) bool {
	for _, run := range runs {
		if run.Ticket == ticket && running(run.Phase) {
			return true
		}
	}
	return false
}

// running is true for a phase in which a run is under way. A queued run
// counts: it is about to work.
func running(p api.Phase) bool {
	switch p {
	case api.PhaseQueued, api.PhaseWorking, api.PhaseVerifying, api.PhasePublishing:
		return true
	}
	return false
}

func heldAlready(runs []RunView, ticket int, reason string) bool {
	for _, run := range runs {
		if run.Ticket == ticket && run.Phase == api.PhaseHeld && run.HeldReason == reason {
			return true
		}
	}
	return false
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// refusals names every task and trigger kind this build does not serve.
func refusals(s Snapshot) []Refusal {
	if !s.Config.Good() {
		return nil
	}
	var out []Refusal
	for _, t := range s.Config.V.Tasks {
		switch {
		case t.Name != TaskImplement:
			out = append(out, Refusal{Task: t.Name, Why: RefusedTask})
		case !servedTrigger(t.Task):
			out = append(out, Refusal{Task: t.Name, Why: RefusedTrigger})
		}
	}
	return out
}

// servedTrigger is true only for the issueLabeled trigger on the ready label.
func servedTrigger(t *api.Task) bool {
	if t == nil {
		return false
	}
	tr := t.Spec.Trigger
	return tr.Kind() == "issueLabeled" && tr.IssueLabeled != nil && tr.IssueLabeled.Label == ReadyLabel
}

// recoverRuns plans the actions on runs that already exist. They need no gate:
// a pause or a level never leaves a half finished run alone.
func recoverRuns(s Snapshot, r *Result) {
	if s.Runs.Good() {
		runs := slices.Clone(s.Runs.V.Runs)
		sort.Slice(runs, func(i, j int) bool { return runs[i].ID < runs[j].ID })
		for _, run := range runs {
			switch run.Phase {
			case api.PhaseWorking:
				if s.Live.Good() && !s.Live.V[run.ID] {
					if s.Start {
						r.Actions = append(r.Actions, CutOffRun{RunID: run.ID})
					} else {
						r.Actions = append(r.Actions, FailRun{RunID: run.ID, EndReason: api.EndNoProcess})
					}
				}
			case api.PhaseVerifying, api.PhasePublishing:
				if s.Live.Good() && !s.Live.V[run.ID] {
					r.Actions = append(r.Actions, ResumeRun{RunID: run.ID, Phase: run.Phase})
				}
			default:
				if run.Phase.IsTerminal() && run.HasClaim && !run.ClaimReleased && run.ClaimComment > 0 {
					r.Actions = append(r.Actions, ReleaseClaim{RunID: run.ID, Ticket: run.Ticket, Comment: run.ClaimComment})
				}
			}
		}
	}
	if s.EndedDamaged.Good() {
		ds := slices.Clone(s.EndedDamaged.V)
		sort.Slice(ds, func(i, j int) bool { return ds[i].Run < ds[j].Run })
		for _, d := range ds {
			if d.ClaimOpen && d.ClaimComment > 0 {
				r.Actions = append(r.Actions, ReleaseClaim{RunID: d.Run, Ticket: d.Ticket, Comment: d.ClaimComment, Damaged: true})
			}
		}
	}
}

// globalBlock returns the held reason that stops every start, or "".
// Anything missing, failed, cut short or damaged is read_failed.
func globalBlock(s Snapshot, tickets []Ticket) string {
	fail := api.HeldReadFailed
	if !s.Host.Good() || s.Host.V.IsZero() {
		return fail
	}
	if !s.Default.Good() {
		return fail
	}
	d := s.Default.V
	// A stale base starts nothing: the head the fetch brought in must be the
	// head the host reports now. The record has no code for it, so it is
	// read_failed (the stricter reading).
	if d.Name == "" || !api.ValidCommitID(d.Commit) || d.Commit != d.HostHead {
		return fail
	}
	if !s.Config.Good() || s.Config.V.Commit != d.Commit {
		return fail
	}
	c := s.Config.V
	if !repoRE.MatchString(s.Repository) || !repoRE.MatchString(c.Repository) ||
		asciiLower(s.Repository) != asciiLower(c.Repository) {
		return fail
	}
	t, ok := c.task(TaskImplement)
	if !ok || !t.Runnable || t.Task == nil || !servedTrigger(t.Task) {
		return fail
	}
	if !s.Machine.Good() || !idRE.MatchString(s.Machine.V.ID) {
		return fail
	}
	h := t.Task.Spec.Worker.Harness
	if h == "" || !slices.Contains(s.Machine.V.Harnesses, h) || (h == api.HarnessStub && !s.Machine.V.Demo) {
		return fail
	}
	if !s.Paused.Good() || !s.Runs.Good() || len(s.Runs.V.Damaged) > 0 || !s.EndedDamaged.Good() {
		return fail
	}
	if !s.OpenAgentPRs.Good() || s.OpenAgentPRs.V.Truncated || s.OpenAgentPRs.V.N < 0 {
		return fail
	}
	if c.MaxOpenAgentPullRequests < 1 {
		return fail
	}
	seen := map[int]bool{}
	for _, tk := range tickets {
		if tk.Number < 1 || seen[tk.Number] {
			return fail
		}
		seen[tk.Number] = true
	}
	if s.Paused.V {
		return api.HeldPaused
	}
	return ""
}

func countOK(c Read[Count]) bool { return c.Good() && c.V.N >= 0 && len(c.V.Damaged) == 0 }

// ticketVerdict runs the per ticket rules in a fixed order. It returns a
// held reason, or a start. The first rule that holds the ticket wins.
func ticketVerdict(s Snapshot, task TaskFacts, t Ticket, runs []RunView, damaged map[int]bool, started int, used map[string]bool) (string, *MarkNeedsHuman, *StartWork) {
	if !countOK(t.Counts.Attempts) || !countOK(t.Counts.CutOffs) || !countOK(t.Counts.ClaimLost) || damaged[t.Number] {
		return api.HeldReadFailed, nil, nil
	}
	if t.NeedsHuman {
		// A label put on by a person needs no comment. A ticket that ran out
		// of tries and has the label, with no comment yet, still gets it.
		if why, _ := exhausted(t, task.Task.Spec.Limits.MaxAttempts); why != "" && !t.NeedsHumanComment {
			if last := lastRun(runs, t.Number); last != "" {
				return api.HeldNeedsHuman, &MarkNeedsHuman{Ticket: t.Number, Why: why, Run: last, PostComment: true}, nil
			}
		}
		return api.HeldNeedsHuman, nil, nil
	}
	// Trust. A verdict that failed is read_failed, a verdict that says no is
	// not trusted.
	if !t.LabelActor.Good() || !t.ActorTrusted.Good() || !t.FactoryAuthored.Good() || !t.GoalKnown.Good() || !t.GoalApproved.Good() {
		return api.HeldReadFailed, nil, nil
	}
	if !t.FactoryAuthored.V || !t.LabelActor.V.Known || !t.LabelActor.V.CanWrite || !t.ActorTrusted.V || t.Goal < 1 || !t.GoalKnown.V {
		return api.HeldUntrustedTrigger, nil, nil
	}
	if !t.GoalApproved.V {
		return api.HeldGoalNotApproved, nil, nil
	}
	if !hashRE.MatchString(t.BodyHash) {
		return api.HeldReadFailed, nil, nil
	}
	if reason := levelVerdict(s.Levels[TaskImplement], task.Task); reason != "" {
		return reason, nil, nil
	}
	max := task.Task.Spec.Limits.MaxAttempts
	if max < 1 {
		return api.HeldReadFailed, nil, nil
	}
	if why, reason := exhausted(t, max); why != "" {
		last := lastRun(runs, t.Number)
		if last == "" {
			return api.HeldReadFailed, nil, nil
		}
		// The label is not on yet (that case returned above).
		return reason, &MarkNeedsHuman{Ticket: t.Number, Why: why, Run: last, AddLabel: true, PostComment: !t.NeedsHumanComment}, nil
	}
	key, ok := resolveKey(task.Task.Spec.ConcurrencyKey, t.Number)
	if !ok {
		return api.HeldReadFailed, nil, nil
	}
	own := ""
	for _, run := range runs {
		if run.Ticket == t.Number && run.Phase == api.PhaseHeld {
			if own != "" {
				return api.HeldReadFailed, nil, nil // two held runs for one ticket
			}
			own = run.ID
		}
	}
	for _, run := range runs {
		if run.Key == key && run.ID != own && !run.Phase.IsTerminal() {
			return api.HeldKeyBusy, nil, nil
		}
	}
	// One run at a time per machine, and one start per cycle.
	busy := started > 0
	inflight := 0
	for _, run := range runs {
		if running(run.Phase) {
			busy = true
		}
		switch run.Phase {
		case api.PhaseWorking, api.PhaseVerifying, api.PhasePublishing:
			inflight++
		}
	}
	// The record has no code for "the machine is busy". cap is the nearest:
	// the line is full.
	if busy {
		return api.HeldCap, nil, nil
	}
	if s.OpenAgentPRs.V.N+inflight+started >= s.Config.V.MaxOpenAgentPullRequests {
		return api.HeldCap, nil, nil
	}
	if th := task.Task.Spec.Trigger.Throttle; th != nil {
		n := s.StartedToday[TaskImplement]
		if !n.Good() || n.V < 0 {
			return api.HeldReadFailed, nil, nil
		}
		if n.V+started >= th.MaxPerDay {
			return api.HeldThrottle, nil, nil
		}
	}
	id := own
	if id == "" {
		for _, c := range s.NewRunIDs {
			if strings.HasPrefix(c, "r_") && len(c) <= 31 && api.ValidRunID(c) && !used[c] {
				id = c
				break
			}
		}
	}
	if id == "" {
		return api.HeldReadFailed, nil, nil
	}
	return "", nil, &StartWork{
		Ticket: t.Number, Goal: t.Goal, Attempt: t.Counts.Attempts.V.N + 1, Task: TaskImplement,
		RunID: id, FromHeld: own != "", Base: s.Default.V.Commit, BodyHash: t.BodyHash,
		ConcurrencyKey: key, MaxAttempts: max, TriggerKind: "issueLabeled", TriggerRef: "#" + strconv.Itoa(t.Number),
	}
}

// exhausted says why a ticket has no tries left, and the held reason for it.
func exhausted(t Ticket, max int) (why, reason string) {
	switch {
	case t.Counts.Attempts.V.N >= max:
		return WhyAttempts, api.HeldNeedsHuman
	case t.Counts.CutOffs.V.N >= MaxCutOffs:
		return WhyCutOffs, api.HeldTooManyCutOffs
	case t.Counts.ClaimLost.V.N >= MaxCutOffs:
		// The record has no code for lost claims. It holds the ticket the
		// same way as cut-offs, so the code is too_many_cut_offs.
		return WhyClaimLost, api.HeldTooManyCutOffs
	}
	return "", ""
}

// lastRun is the highest run id of the ticket. Ids sort in time order.
func lastRun(runs []RunView, ticket int) string {
	last := ""
	for _, run := range runs {
		if run.Ticket == ticket && run.ID > last {
			last = run.ID
		}
	}
	return last
}

// levelVerdict returns a held reason, or "" when the level lets work start.
// Only a level that was read, is set, is clamped to the ceiling and equals 2
// starts work. Level 3 is shown and not active in this release, so it does
// not start either (the record has no code for it, so level_unset).
func levelVerdict(l Read[Level], t *api.Task) string {
	if !l.Good() || !l.V.Set || !l.V.Value.Valid() || !l.V.Ceiling.Valid() {
		return api.HeldLevelUnset
	}
	if t == nil || t.Spec.Autonomy.Ceiling == nil || !t.Spec.Autonomy.Ceiling.Valid() {
		return api.HeldLevelUnset
	}
	ceiling := min(l.V.Ceiling, *t.Spec.Autonomy.Ceiling)
	switch min(l.V.Value, ceiling) {
	case api.LevelOff:
		return api.HeldLevelOff
	case api.LevelGuided:
		return api.HeldLevelGuided
	case api.LevelAutopilot:
		return ""
	}
	return api.HeldLevelUnset
}

// resolveKey fills the concurrency key template. Only {{ .Number }} and
// {{ .Kind }} are known. Any other action, an empty template or a result that
// is not a plain key fails, so a key is never guessed.
func resolveKey(tmpl string, number int) (string, bool) {
	if strings.TrimSpace(tmpl) == "" {
		return "", false
	}
	out := keyVars.ReplaceAllStringFunc(tmpl, func(m string) string {
		if strings.Contains(m, "Number") {
			return strconv.Itoa(number)
		}
		return "issue"
	})
	if strings.Contains(out, "{{") || strings.Contains(out, "}}") || !keyRE.MatchString(out) {
		return "", false
	}
	return out, true
}
