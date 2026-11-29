package orchestrator

import (
	"time"

	"github.com/openagentix/factory/internal/api"
)

// Read is one part of the snapshot together with the state of its read. A
// part is usable only when Good is true. Err is a short code the caller
// chooses. It is never shown to a person and never put in host text.
type Read[T any] struct {
	V   T
	OK  bool
	Err string
}

// Ok is a part that was read fine.
func Ok[T any](v T) Read[T] { return Read[T]{V: v, OK: true} }

// Failed is a part that could not be read. The zero Read is the same: a
// missing part is a failed part.
func Failed[T any](code string) Read[T] { return Read[T]{Err: code} }

// Good is true only for a part that was read, with no error code. A value
// with OK set and an error code is not good (the stricter reading).
func (r Read[T]) Good() bool { return r.OK && r.Err == "" }

// Snapshot is everything one cycle knows. The driver fills it, calls Plan or
// Decide, and carries out the actions. Nothing in it is read again by the
// decision. A part that failed, is missing, was cut short or is damaged means
// "do not start" for whatever needs it.
type Snapshot struct {
	// Start is true in the first cycle after the process started. A working
	// run with no live handle is then a cut-off, not a run with no process.
	Start bool
	// Host is the host's time: the Date header of a list response. The
	// local clock is never used.
	Host Read[time.Time]
	// Repository is the --repo value, as owner/name.
	Repository string
	// Default is the default branch after this cycle's fetch.
	Default Read[DefaultBranch]
	// Config is the configuration loaded from the fetched commit.
	Config Read[ConfigFacts]
	// Machine is this machine: its id and installed harnesses.
	Machine Read[Machine]
	// Paused is the pause flag of this machine (record 0004). Unreadable
	// holds everything.
	Paused Read[bool]
	// Tickets are the tickets that carry the ready label.
	Tickets Read[[]Ticket]
	// Runs are the unfinished runs, and the finished runs of the tickets in
	// view.
	Runs Read[RunSet]
	// EndedDamaged are the damaged runs that a repair call ended.
	EndedDamaged Read[[]EndedDamaged]
	// Levels holds the stored dial level of each task name.
	Levels map[string]Read[Level]
	// OpenAgentPRs is the count of open agent pull requests of the host.
	OpenAgentPRs Read[OpenPRs]
	// Live holds the ids of runs that have a live handle in this process.
	Live Read[map[string]bool]
	// StartedToday holds, per task, how many runs started in the last 24
	// hours of host time. Needed only for a task with a throttle.
	StartedToday map[string]Read[int]
	// NewRunIDs are candidate run ids made by the caller. Decide uses the
	// first one that is valid and unused.
	NewRunIDs []string
}

// DefaultBranch is the default branch as fetched and as the host reports it.
type DefaultBranch struct {
	Name string
	// Commit is the head the fetch brought in.
	Commit string
	// HostHead is the head the host's API reports.
	HostHead string
}

// Machine is what the settings say of this machine.
type Machine struct {
	ID        string
	Harnesses []string
	// Demo is true in demo mode, the only mode that may run the stub.
	Demo bool
}

// OpenPRs is the count of open agent pull requests.
type OpenPRs struct {
	N int
	// Truncated is true when the list was cut short. The count is then
	// unknown.
	Truncated bool
}

// Level is a stored dial level with the ceiling that applies to it.
type Level struct {
	Value   api.Level
	Set     bool
	Ceiling api.Level
}

// RunSet is the list of runs and the ids of runs that could not be read.
type RunSet struct {
	Runs []RunView
	// Damaged holds ids of unrepaired damaged runs. Such a row cannot be
	// tied to a ticket, so any of them holds everything.
	Damaged []string
}

// RunView is the part of a run record the decision needs.
type RunView struct {
	ID         string
	Task       string
	Ticket     int
	Goal       int
	Attempt    int
	Phase      api.Phase
	HeldReason string
	EndReason  string
	Key        string
	// HasClaim is true when the run has a claim comment.
	HasClaim      bool
	ClaimComment  int64
	ClaimReleased bool
}

// EndedDamaged is a damaged run that a repair call ended. Every field comes
// from the columns.
type EndedDamaged struct {
	Run          string
	Task         string
	Ticket       int
	ClaimComment int64
	// ClaimOpen is true while the release of the claim is owed.
	ClaimOpen bool
}

// Count is a count from the store and the ids of damaged runs it met.
type Count struct {
	N       int
	Damaged []string
}

// TicketCounts are the three counts the store keeps per ticket.
type TicketCounts struct {
	Attempts  Read[Count]
	CutOffs   Read[Count]
	ClaimLost Read[Count]
}

// LabelActor is who put the ready label on, as the host's events say.
type LabelActor struct {
	// Known is false when the host could not name the actor.
	Known bool
	// CanWrite is true when the actor has write permission or is the
	// factory's own user.
	CanWrite bool
}

// Ticket is a ticket with the label and every verdict about it. The verdicts
// are made by the caller. Decide never computes trust from the host.
type Ticket struct {
	Number int
	// Goal is the number of the parent goal. 0 means none.
	Goal int
	// Open is true while the issue is open.
	Open bool
	// Ready is the effective state of the ready label by the rule of record
	// 0003, not whether the label is on the issue: an add or a removal by
	// anyone who is not a trusted person or the factory changes nothing.
	Ready bool
	// BodyHash is the SHA-256 of the ticket text as the caller read it, in
	// lower case hex. The caller says what it covers. The driver compares it
	// again before a start.
	BodyHash string
	// LabelActor says who added the ready label.
	LabelActor Read[LabelActor]
	// ActorTrusted says that the label actor is a trusted person: on the
	// list by id, with write permission.
	ActorTrusted Read[bool]
	// TicketTrusted says that the ticket text may start work. It has two
	// meanings, one for each version of record 0003. The factory made the
	// ticket from a goal, which is the first meaning and is not built. In the
	// first version on a real repository a trusted person wrote it: the
	// author is a trusted person, and neither the body nor the title was
	// changed at or after the latest add of the ready label by a trusted
	// person. A verdict that could not be read is a failed Read, never true.
	TicketTrusted Read[bool]
	// GoalKnown says that the store knows the parent goal.
	GoalKnown Read[bool]
	// GoalApproved says that the goal is approved now.
	GoalApproved Read[bool]
	// NeedsHuman is the effective state of factory:needs-human.
	NeedsHuman bool
	// NeedsHumanComment is true when the factory's needs-human comment for
	// this ticket is already posted.
	NeedsHumanComment bool
	Counts            TicketCounts
	// Question is the state of the question the agent asked, if any.
	Question Read[QuestionState]
	// DepsInStaging says that every ticket this one depends on is in staging.
	DepsInStaging Read[bool]
	// ManifestInStaging says that the acceptance manifest of the goal is in
	// staging (with or without a check for every criterion).
	ManifestInStaging Read[bool]
	// CountsResetFor is the id of the latest removal that the cut-off and
	// lost claim counts were reset for. 0 means none.
	CountsResetFor int64
	// LatestRemoval is the host's id of the latest removal of
	// factory:needs-human by a trusted person or the factory. 0 means none.
	LatestRemoval int64
}

// QuestionState is the state of the question of a run that ended with one
// (record 0003, "When an agent ends with a question").
type QuestionState struct {
	// Open is true when the run that asked the question is still the
	// ticket's latest implement run that used an attempt. A later run that
	// used no attempt (cut off, claim lost, goal not approved) leaves the
	// question open, so its answers reach the next try. The caller works
	// this out from the run list, never from host comments alone.
	Open bool
	// Comment is the id of the question comment. Run and Attempt come from
	// its run marker and the run record.
	Comment int64
	Run     string
	Attempt int
	// AnswerIDs are the comment ids of the answers that count (see
	// SelectAnswers), in order, at most MaxAnswers. None means no answer.
	AnswerIDs []int64
	// PutBackFor is the id of the latest label removal that already has a
	// "No answer was found" comment. 0 means none.
	PutBackFor int64
}
