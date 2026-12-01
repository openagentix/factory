package api

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Held reasons: why a run waits in the held phase (record 0003, "Run record
// additions"). The list is fixed. An unknown code is invalid.
const (
	HeldCap              = "cap"
	HeldThrottle         = "throttle"
	HeldStagingFrozen    = "staging_frozen"
	HeldLevelUnset       = "level_unset"
	HeldLevelOff         = "level_off"
	HeldLevelGuided      = "level_guided"
	HeldReadFailed       = "read_failed"
	HeldKeyBusy          = "key_busy"
	HeldUntrustedTrigger = "untrusted_trigger"
	HeldTooManyCutOffs   = "too_many_cut_offs"
	HeldNeedsHuman       = "needs_human"
	HeldGoalNotApproved  = "goal_not_approved"
	HeldPaused           = "paused"
	// HeldMachineBusy: this machine runs one run at a time in this version, and
	// a run is under way. Not in record 0003 yet.
	HeldMachineBusy = "machine_busy"
	// HeldWaitingDependency: a ticket it depends on, or the acceptance
	// manifest of its goal, is not in staging yet (record 0004 has the code).
	HeldWaitingDependency = "waiting_dependency"
)

var heldReasons = []string{
	HeldCap, HeldThrottle, HeldStagingFrozen, HeldLevelUnset, HeldLevelOff, HeldLevelGuided,
	HeldReadFailed, HeldKeyBusy, HeldUntrustedTrigger, HeldTooManyCutOffs, HeldNeedsHuman,
	HeldGoalNotApproved, HeldPaused, HeldMachineBusy, HeldWaitingDependency,
}

// HeldReasons returns a copy of the held reason codes.
func HeldReasons() []string { return slices.Clone(heldReasons) }

// ValidHeldReason reports whether s is a held reason code.
func ValidHeldReason(s string) bool { return slices.Contains(heldReasons, s) }

// End reasons of a failed run that are not rework reasons.
const (
	// EndClaimLost: the claim expired or was lost. No attempt is used.
	EndClaimLost = "claim_lost"
	// EndGoalNotApproved: the goal stopped being approved. No attempt is used.
	EndGoalNotApproved = "goal_not_approved"
	// EndCutOff: a restart or a stop ended the run. No attempt is used.
	EndCutOff = "cut_off"
	// EndNoProcess: a working run had no live process. It uses an attempt.
	EndNoProcess = "no_process"
)

// reworkReasons are the reasons of the rework brief (record 0003,
// "trigger.json"). Each of them uses an attempt.
var reworkReasons = []string{
	"check_failed", "protected_path", "acceptance_regressed", "review_disagrees",
	"person_said_no", "no_change", "bad_result", "deadline", "pull_request_closed",
}

// ValidEndReason reports whether s may be the end reason of a failed run.
func ValidEndReason(s string) bool {
	switch s {
	case EndClaimLost, EndGoalNotApproved, EndCutOff, EndNoProcess:
		return true
	}
	return slices.Contains(reworkReasons, s)
}

// EndReasonUsesAttempt reports whether a run that ended for this reason used
// up an attempt. Only a cut-off, a lost claim and a goal that was not
// approved use none. An empty or unknown reason counts as an attempt, the
// safe reading.
func EndReasonUsesAttempt(s string) bool {
	switch s {
	case EndClaimLost, EndGoalNotApproved, EndCutOff:
		return false
	}
	return true
}

// RunSubject names the change a review run looks at.
type RunSubject struct {
	Run     string `json:"run"`
	Commit  string `json:"commit"`
	Attempt int    `json:"attempt"`
}

// RunClaim records the claim comment of a run and whether its release was
// posted.
type RunClaim struct {
	Comment  int64 `json:"comment"`
	Released bool  `json:"released"`
}

var (
	runIDRE    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,31}$`)
	fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	keyRE      = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)
)

// ValidCommitID reports whether s is a full commit id: 40 lowercase hex.
func ValidCommitID(s string) bool { return fullCommit.MatchString(s) }

// ValidRunID reports whether s can be a run id and a run marker id.
func ValidRunID(s string) bool { return runIDRE.MatchString(s) }

// checkRunFields checks the fields that record 0003 added to the run record.
func (r *Run) checkRunFields(p *problems) {
	if !ValidRunID(r.ID) && !blank(r.ID) {
		p.add("id", "must be 1 to 64 letters, digits, dot, dash or underscore")
	}
	switch {
	case r.Phase == PhaseHeld && !ValidHeldReason(r.HeldReason):
		p.add("heldReason", "must be one of %v in the held phase", heldReasons)
	case r.Phase != PhaseHeld && r.HeldReason != "":
		p.add("heldReason", "must be empty unless the run is held")
	}
	switch {
	case r.Phase == PhaseFailed && !ValidEndReason(r.EndReason):
		p.add("endReason", "must be a rework reason, %s, %s, %s or %s in the failed phase",
			EndClaimLost, EndGoalNotApproved, EndCutOff, EndNoProcess)
	case r.Phase != PhaseFailed && r.EndReason != "":
		p.add("endReason", "must be empty unless the run failed")
	}
	if r.ConcurrencyKey != "" && !keyRE.MatchString(r.ConcurrencyKey) {
		p.add("concurrencyKey", "must be 1 to 200 printable ASCII characters with no space")
	}
	if r.Input.Base != "" && !ValidCommitID(r.Input.Base) {
		p.add("input.base", "must be a full commit id (40 lowercase hex)")
	}
	switch s := r.Input.Subject; {
	case r.Task == TaskReview && s == nil:
		p.add("input.subject", "must be set for a review run")
	case r.Task != TaskReview && s != nil:
		p.add("input.subject", "is only for a review run")
	case s != nil:
		if !ValidRunID(s.Run) {
			p.add("input.subject.run", "must be a run id")
		}
		if !ValidCommitID(s.Commit) {
			p.add("input.subject.commit", "must be a full commit id (40 lowercase hex)")
		}
		if s.Attempt < 1 {
			p.add("input.subject.attempt", "must be 1 or more")
		}
	}
	if r.Claim != nil && r.Claim.Comment < 1 {
		p.add("claim.comment", "must be 1 or more")
	}
	if r.StartedOnHost != nil && r.StartedOnHost.IsZero() {
		p.add("startedOnHost", "must not be the zero time")
	}
	if r.StartedOnHost != nil && (r.Phase == PhaseQueued || r.Phase == PhaseHeld) {
		p.add("startedOnHost", "must be empty until the run has reached the working phase")
	}
}

func (s RunSubject) String() string { return fmt.Sprintf("%s@%s#%d", s.Run, s.Commit, s.Attempt) }

// How the work stage of a run ended, as the factory itself saw it. U7 reads
// this to choose the next step. It is never taken from the agent.
const (
	// WorkChanged: the agent finished and the files changed. The run has a commit.
	WorkChanged = "changed"
	// WorkNoChange: the agent finished and changed nothing.
	WorkNoChange = "no_change"
	// WorkQuestion: the agent ended with a question for a person.
	WorkQuestion = "question"
	// WorkTimedOut: the deadline passed.
	WorkTimedOut = "timed_out"
	// WorkCancelled: the run was cancelled.
	WorkCancelled = "cancelled"
	// WorkFailed: no usable result, a bad exit code, or an import that was refused.
	WorkFailed = "failed"
)

// RunWork holds what the factory saw of the work stage. The harness name
// and version are the factory's own reads. They are never taken from the
// agent's result or its output stream.
type RunWork struct {
	Ending  string      `json:"ending"`
	Harness HarnessInfo `json:"harness"`
}

func validWorkEnding(s string) bool {
	switch s {
	case WorkChanged, WorkNoChange, WorkQuestion, WorkTimedOut, WorkCancelled, WorkFailed:
		return true
	}
	return false
}

// MaxWorkVersionBytes is the longest harness version a run record keeps.
const MaxWorkVersionBytes = 64

func printableASCII(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// checkWork checks the work facts of a run, when there are any. A run with
// none (every older row) is not checked, so no stored row becomes invalid.
func (r *Run) checkWork(p *problems) {
	w := r.Work
	if w == nil {
		return
	}
	if !validWorkEnding(w.Ending) {
		p.add("work.ending", "must be one of changed, no_change, question, timed_out, cancelled, failed")
	}
	if !printableASCII(w.Harness.Name, MaxWorkVersionBytes) {
		p.add("work.harness.name", "must be 1 to %d printable ASCII characters", MaxWorkVersionBytes)
	}
	if !printableASCII(w.Harness.Version, MaxWorkVersionBytes) {
		p.add("work.harness.version", "must be 1 to %d printable ASCII characters", MaxWorkVersionBytes)
	}
}

// RunStart is what the factory read from the host when a run began to work.
// ReadyEvent is the id of the add of the ready label that the run started
// under, and Visibility is the repository's visibility then: "public",
// "private" or "internal". A later step compares what it reads now with these.
type RunStart struct {
	ReadyEvent string `json:"readyEvent"`
	Visibility string `json:"visibility"`
}

// MaxReadyEventBytes is the longest ready event id a run record keeps.
const MaxReadyEventBytes = 200

// checkStart checks the start facts of a run, when there are any.
func (r *Run) checkStart(p *problems) {
	s := r.Start
	if s == nil {
		return
	}
	if !printableASCII(s.ReadyEvent, MaxReadyEventBytes) || s.ReadyEvent != strings.TrimSpace(s.ReadyEvent) {
		p.add("start.readyEvent", "must be 1 to %d printable ASCII characters", MaxReadyEventBytes)
	}
	switch s.Visibility {
	case "public", "private", "internal":
	default:
		p.add("start.visibility", "must be public, private or internal")
	}
}
