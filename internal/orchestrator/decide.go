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
	sort.SliceStable(tickets, func(i, j int) bool { return tickets[i].Number < tickets[j].Number })
	global := globalBlock(s, tickets)
	r.Global = global

	var (
		task    TaskFacts
		runs    []RunView
		started int
		used    = map[string]bool{}
		count   = map[int]int{}
	)
	if s.Config.Good() {
		task, _ = cfg.task(TaskImplement)
	}
	if s.Runs.Good() {
		runs = s.Runs.V.Runs
		for _, run := range runs {
			used[run.ID] = true
		}
		for _, id := range s.Runs.V.Damaged {
			used[id] = true
		}
	}
	damagedTickets := map[int]bool{}
	if s.EndedDamaged.Good() {
		for _, d := range s.EndedDamaged.V {
			damagedTickets[d.Ticket] = true
			used[d.Run] = true
		}
	}
	for _, t := range tickets {
		count[t.Number]++
	}

	for _, t := range tickets {
		if !t.Open || !t.Ready {
			continue
		}
		if inFlight(runs, t.Number) {
			continue
		}
		// A hold is a stored row. It is written only when the run list is
		// readable and the ticket number is one a person can mean.
		canHold := s.Runs.Good() && runsValid(s.Runs.V) && len(s.Runs.V.Damaged) == 0 && t.Number >= 1 && count[t.Number] == 1
		reason := global
		var extra Action
		var start *StartWork
		if reason == "" {
			reason, extra, start = ticketVerdict(s, task, t, runs, damagedTickets, started, used)
		}
		if extra != nil {
			r.Actions = append(r.Actions, extra)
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
		if canHold && !heldAlready(runs, t.Number, reason) {
			r.Actions = append(r.Actions, Hold{Ticket: t.Number, Reason: reason})
		}
	}
	return r
}

// runsValid is false when a run view cannot be right: an empty or unknown
// phase, an id that cannot be a run id, no task, a bad ticket number, a held
// run with no stored reason, or an id seen twice. Such a list is damaged.
func runsValid(rs RunSet) bool {
	seen := map[string]bool{}
	for _, run := range rs.Runs {
		switch {
		case !api.ValidRunID(run.ID) || seen[run.ID]:
			return false
		case run.Task == "" || !run.Phase.Valid():
			return false
		case run.Ticket < 0 || (run.Task == TaskImplement && run.Ticket < 1):
			return false
		case run.Phase == api.PhaseHeld && !api.ValidHeldReason(run.HeldReason):
			return false
		}
		seen[run.ID] = true
	}
	return true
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

// running is true for a phase in which a run is under way. A queued run is
// not: it lost no work and holds nothing but its key (record 0003).
func running(p api.Phase) bool {
	switch p {
	case api.PhaseWorking, api.PhaseVerifying, api.PhasePublishing:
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
	if s.Runs.Good() && runsValid(s.Runs.V) {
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
	if !s.Paused.Good() || !s.Runs.Good() || len(s.Runs.V.Damaged) > 0 || !runsValid(s.Runs.V) || !s.EndedDamaged.Good() {
		return fail
	}
	// A run id that is in the runs and also in a damaged list cannot be right.
	inView := map[string]bool{}
	for _, run := range s.Runs.V.Runs {
		inView[run.ID] = true
	}
	for _, id := range s.Runs.V.Damaged {
		if inView[id] {
			return fail
		}
	}
	for _, d := range s.EndedDamaged.V {
		if inView[d.Run] {
			return fail
		}
	}
	// A limit below 1 is unknown. It never reads as "all attempts used".
	if t.Task.Spec.Limits.MaxAttempts < 1 {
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
// held reason, an extra action for the ticket (a needs-human mark or a
// put-back) and a start. The first rule that holds the ticket wins.
func ticketVerdict(s Snapshot, task TaskFacts, t Ticket, runs []RunView, damaged map[int]bool, started int, used map[string]bool) (string, Action, *StartWork) {
	if !countOK(t.Counts.Attempts) || !countOK(t.Counts.CutOffs) || !countOK(t.Counts.ClaimLost) || damaged[t.Number] {
		return api.HeldReadFailed, nil, nil
	}
	if !t.Question.Good() || !questionValid(t.Question.V) || t.LatestRemoval < 0 || t.CountsResetFor < 0 {
		return api.HeldReadFailed, nil, nil
	}
	q := t.Question.V
	if q.Open {
		// The question must belong to the latest run that used an attempt,
		// and that run must have ended with the needs-human ending. Runs
		// after it that used no attempt (a cut-off, a lost claim, a goal
		// that stopped being approved) keep the question open with its
		// answers. A later run that used an attempt closes it.
		last, ok := lastAttemptRun(runs, t.Number)
		if !ok || last.ID != q.Run || last.Phase != api.PhaseNeedsHuman || last.Attempt != q.Attempt {
			return api.HeldReadFailed, nil, nil
		}
	}
	// A removal of the label whose counts are not reset yet: the driver
	// resets them, and the next cycle decides on fresh counts. Until then the
	// ticket waits, so a person's removal is never undone on old counts.
	if t.LatestRemoval > t.CountsResetFor {
		return api.HeldReadFailed, nil, nil
	}
	max := task.Task.Spec.Limits.MaxAttempts
	if t.NeedsHuman {
		// A label put on by a person needs no comment. A ticket that ran out
		// of tries and has the label, with no comment yet, still gets it.
		if why, _ := exhausted(t, max); why != "" && !t.NeedsHumanComment {
			if last, ok := lastWorked(runs, t.Number); ok {
				return api.HeldNeedsHuman, mark(t, why, last.ID, false, true), nil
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
	// Claim time checks (record 0003 "Labels", record 0001 "Tasks"): the
	// dependencies and the acceptance manifest must be in staging.
	if !t.DepsInStaging.Good() || !t.ManifestInStaging.Good() {
		return api.HeldReadFailed, nil, nil
	}
	if !t.DepsInStaging.V || !t.ManifestInStaging.V {
		return api.HeldWaitingDependency, nil, nil
	}
	if !hashRE.MatchString(t.BodyHash) {
		return api.HeldReadFailed, nil, nil
	}
	if reason := levelVerdict(s.Levels[TaskImplement], task.Task); reason != "" {
		return reason, nil, nil
	}
	if why, reason := exhausted(t, max); why != "" {
		last, ok := lastWorked(runs, t.Number)
		if !ok {
			return api.HeldReadFailed, nil, nil
		}
		// The label is not on (that case returned above). After a removal
		// the comment is already there, so only the label goes back. The
		// record says no more about this case.
		return reason, mark(t, why, last.ID, true, !t.NeedsHumanComment), nil
	}
	// A question nobody answered: the label goes back and nothing starts.
	// Attempts are checked first, so no one is asked to answer when no try is left.
	if q.Open && len(q.AnswerIDs) > 0 && t.LatestRemoval <= 0 {
		// Answers count only after a removal of the label was seen.
		return api.HeldNeedsHuman, nil, nil
	}
	if q.Open && len(q.AnswerIDs) == 0 {
		return api.HeldNeedsHuman, PutBackNeedsHuman{
			Ticket: t.Number, Question: q.Comment, Removal: t.LatestRemoval, Run: q.Run, Attempt: q.Attempt,
			PostComment: t.LatestRemoval > q.PutBackFor,
		}, nil
	}
	key, ok := resolveKey(task.Task.Spec.ConcurrencyKey, t.Number)
	if !ok {
		return api.HeldReadFailed, nil, nil
	}
	// A held or queued implement run of this ticket is reused. A queued run
	// with a live handle is a start in progress.
	own, rows, live := "", 0, false
	for _, run := range runs {
		if run.Ticket != t.Number || run.Task != TaskImplement || (run.Phase != api.PhaseHeld && run.Phase != api.PhaseQueued) {
			continue
		}
		rows++
		own = run.ID
		if run.Phase == api.PhaseQueued {
			if !s.Live.Good() {
				return api.HeldReadFailed, nil, nil
			}
			live = s.Live.V[run.ID]
		}
	}
	if rows > 1 {
		return api.HeldReadFailed, nil, nil
	}
	if live {
		return api.HeldKeyBusy, nil, nil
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
		// A queued run with a live handle is a start in progress, and one
		// whose handle is unknown might be (the stricter reading).
		underway := running(run.Phase) || (run.Phase == api.PhaseQueued && (!s.Live.Good() || s.Live.V[run.ID]))
		if underway {
			busy = true
			inflight++
		}
	}
	if busy {
		return api.HeldMachineBusy, nil, nil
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
	// The store's count is the number of runs that started. The new run is
	// the next one: with a limit of 3, counts 0, 1 and 2 start attempts 1, 2
	// and 3, and a count of 3 or more holds (record 0001: one first try and
	// two rework rounds).
	var answers []int64
	if q.Open {
		answers = slices.Clone(q.AnswerIDs)
	}
	return "", nil, &StartWork{
		Ticket: t.Number, Goal: t.Goal, Attempt: t.Counts.Attempts.V.N + 1, Task: TaskImplement,
		RunID: id, Reuse: own != "", Base: s.Default.V.Commit, BodyHash: t.BodyHash,
		AnswerIDs: answers, ConcurrencyKey: key, MaxAttempts: max, TriggerKind: "issueLabeled", TriggerRef: "#" + strconv.Itoa(t.Number),
	}
}

func mark(t Ticket, why, last string, label, comment bool) MarkNeedsHuman {
	return MarkNeedsHuman{Ticket: t.Number, Why: why, Run: last, AddLabel: label, PostComment: comment, Removal: t.LatestRemoval}
}

// exhausted says why a ticket has no tries left, and the held reason for it.
func exhausted(t Ticket, max int) (why, reason string) {
	if max < 1 {
		return "", ""
	}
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

// lastWorked is the implement run of the ticket with the highest id that
// reached the work stage. Held and queued rows did not. Ids sort in time order.
func lastWorked(runs []RunView, ticket int) (RunView, bool) {
	var last RunView
	found := false
	for _, run := range runs {
		if run.Ticket != ticket || run.Task != TaskImplement || run.Phase == api.PhaseHeld || run.Phase == api.PhaseQueued {
			continue
		}
		if !found || run.ID > last.ID {
			last, found = run, true
		}
	}
	return last, found
}

// lastAttemptRun is the implement run of the ticket with the highest id that
// reached the work stage and used an attempt, or has not ended. A run that
// ended with cut_off, claim_lost or goal_not_approved used none.
func lastAttemptRun(runs []RunView, ticket int) (RunView, bool) {
	var last RunView
	found := false
	for _, run := range runs {
		if run.Ticket != ticket || run.Task != TaskImplement || run.Phase == api.PhaseHeld || run.Phase == api.PhaseQueued {
			continue
		}
		if run.Phase == api.PhaseFailed && !api.EndReasonUsesAttempt(run.EndReason) {
			continue
		}
		if !found || run.ID > last.ID {
			last, found = run, true
		}
	}
	return last, found
}

// questionValid checks the question state for shape. The answer ids must be
// comments after the question, in order, with no repeat, at most MaxAnswers.
func questionValid(q QuestionState) bool {
	if q.PutBackFor < 0 || len(q.AnswerIDs) > MaxAnswers {
		return false
	}
	if !q.Open {
		return len(q.AnswerIDs) == 0
	}
	if q.Comment < 1 || !api.ValidRunID(q.Run) || q.Attempt < 1 {
		return false
	}
	prev := q.Comment
	for _, id := range q.AnswerIDs {
		if id <= prev {
			return false
		}
		prev = id
	}
	return true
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
