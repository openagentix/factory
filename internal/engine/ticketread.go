package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/orchestrator"
	"github.com/openagentix/factory/internal/store"
)

// TicketHost is the part of the git host the ticket reader calls.
type TicketHost interface {
	ListOpenIssues(ctx context.Context, label string) ([]githost.Issue, error)
	IssueFacts(ctx context.Context, number int) (githost.IssueFacts, error)
	ListComments(ctx context.Context, number int, since time.Time) ([]githost.Comment, error)
}

// TicketStore is the part of the store the ticket reader calls. NoteRemoval is
// the only write.
type TicketStore interface {
	CountAttempts(ctx context.Context, ticket int) (int, []string, error)
	CountCutOffs(ctx context.Context, ticket int) (int, []string, error)
	CountClaimLost(ctx context.Context, ticket int) (int, []string, error)
	NoteRemoval(ctx context.Context, ticket int, eventID string, at time.Time) (int64, error)
	GetRemoval(ctx context.Context, ticket int, seq int64) (store.Removal, error)
	LatestRemoval(ctx context.Context, ticket int) (int64, error)
	CountsResetFor(ctx context.Context, ticket int) (int64, error)
	LatestDoneRemoval(ctx context.Context, ticket int, kind string) (int64, bool, error)
	TicketActionDone(ctx context.Context, ticket int, kind string, removal int64) (bool, error)
	ListSteps(ctx context.Context, run string) ([]store.PublishStep, error)
}

var (
	_ TicketStore    = store.Store(nil)
	_ TicketHost     = githost.Proposer(nil)
	_ TicketReader   = (*TicketsReader)(nil)
	_ TicketReporter = (*TicketsReader)(nil)
)

// Codes of a failed ticket read. A code is never host text.
const (
	CodeTicketsList      = "tickets_list"
	CodeTicketFacts      = "ticket_facts"
	CodeTicketReady      = "ticket_ready"
	CodeTicketNeedsHuman = "ticket_needs_human"
	CodeTicketAuthor     = "ticket_author"
	CodeTicketTitle      = "ticket_title"
	CodeTicketGoal       = "ticket_goal"
	CodeTicketRemoval    = "ticket_removal"
	CodeTicketCounts     = "ticket_counts"
	CodeTicketActions    = "ticket_actions"
	CodeTicketQuestion   = "ticket_question"
)

// MaxTicketsPerCycle is the most tickets one cycle reads. One ticket is one
// request for its facts.
const MaxTicketsPerCycle = 50

// TicketReport is what the ticket step did in one cycle.
type TicketReport struct {
	// Candidates is how many tickets were meant to be read, before the cap.
	Candidates int
	// CapHit is true when more than the cap were candidates. Unread lists the
	// numbers that were not read this cycle. Such a ticket is not in the
	// snapshot, so nothing starts for it and nothing is held for it.
	CapHit bool
	Unread []int
	// ListCut is true when the list of open tickets with the ready label hit a
	// size cap. Tickets after the cut were not seen.
	ListCut bool
	// Failed lists the tickets whose facts could not be read. Each is in the
	// snapshot as a ticket whose verdicts are failed reads.
	Failed []int
	// HeldWithoutLabel is the ids of held runs whose ticket no longer has the
	// ready label. Such a ticket is not read. The label check here is by NAME,
	// which an untrusted writer controls. A driver must check the effective
	// state by label id before it ends such a run.
	HeldWithoutLabel []string
	// DroppedUntrustedAuthor counts ready tickets left out because their
	// author is not on the trusted list. They can never start.
	DroppedUntrustedAuthor int
	// ReadyEvents is, for each ticket read whole whose ready label is in
	// effect, the id of the label event of the latest add by a trusted person.
	// A ticket with no entry has none that is known.
	ReadyEvents map[int]string
}

// TicketReporter is a TicketReader that also says what it did.
type TicketReporter interface {
	Report() TicketReport
}

// TicketsReader is the TicketReader of the first version on a real repository
// (record 0003, "The first version on a real repository"). Build it with
// NewTicketReader and give it to Sources.Tickets. A Gather with no reader
// starts nothing, so a forgotten wiring holds everything.
//
// Candidates. First, every ticket with a run under way (working, verifying,
// publishing or queued), and every ticket with a held run that still has the
// ready label. A held run of a ticket without the label makes no candidate; its
// id is in TicketReport.HeldWithoutLabel. Then the open issues that carry the
// ready label by NAME now (a filter only: each decision is by label id from
// that issue's facts), whose author's login is on the trusted list, by rising
// number. A list read gives the author's login and no id, so the login is the
// only thing to check; the ticket's facts check the id. An issue whose author
// is not on the list can never start and is dropped before the cap, and
// counted. At most MaxTicketsPerCycle are read, in that order. A ticket left
// out by the cap is not in the snapshot, so nothing starts or is held for it.
// A list of open tickets that hit a size cap is used as far as it goes (a
// ticket that is not seen is never started); a list that failed fails the
// whole part.
//
// An edited question comment fails the question read. The ticket then stays
// held and cannot continue. A person closes it and writes a new ticket. This
// is a limit named in the record.
//
// Limits. The parent of a ticket can be changed after the trusted add of the
// ready label. This is not detected: the parent is read as it is now. A
// comment carries no account kind, so Trust.Person is called with the user
// kind for comment authors; the match on id and login and the permission read
// are what decide.
//
// Cost of one cycle for N candidate tickets (each request is one call to the
// host): 1 list of ready tickets (one request per 100 tickets), N reads of one
// ticket's facts (one GraphQL request each), at most one permission read per
// listed person that acted, cached for the cycle and shared with the goal
// step, and one read of a ticket's comments for each ticket with an open
// question, no needs-human label on it and a noted removal. The store reads
// are local, and the only store write is NoteRemoval.
type TicketsReader struct {
	host TicketHost
	st   TicketStore
	max  int

	mu   sync.Mutex
	last TicketReport
	// events is the ready event of each ticket read in the cycle under way.
	events map[int]string
}

// NewTicketReader makes the reader.
func NewTicketReader(h TicketHost, st TicketStore) *TicketsReader {
	return &TicketsReader{host: h, st: st, max: MaxTicketsPerCycle}
}

// SetCap sets how many tickets one cycle reads. A value below 1 is ignored.
func (r *TicketsReader) SetCap(n int) {
	if n >= 1 {
		r.max = n
	}
}

// Report says what the last ReadTickets did.
func (r *TicketsReader) Report() TicketReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep := r.last
	rep.Unread = slices.Clone(rep.Unread)
	rep.Failed = slices.Clone(rep.Failed)
	rep.HeldWithoutLabel = slices.Clone(rep.HeldWithoutLabel)
	rep.ReadyEvents = maps.Clone(rep.ReadyEvents)
	return rep
}

// TicketTextHash is the BodyHash of a ticket: the SHA-256, in lower case hex,
// of the title and the body exactly as the host gave them, each with its byte
// length in front so that no title and body pair can read as another. The
// driver reads the ticket again before a start and compares with this.
func TicketTextHash(title, body string) string {
	h := sha256.New()
	fmt.Fprintf(h, "oxf-ticket-v1\n%d\n%s\n%d\n%s", len(title), title, len(body), body)
	return hex.EncodeToString(h.Sum(nil))
}

// ReadTickets reads every candidate ticket. See TicketsReader.
func (r *TicketsReader) ReadTickets(ctx context.Context, env TicketEnv) orchestrator.Read[[]orchestrator.Ticket] {
	fail := orchestrator.Failed[[]orchestrator.Ticket]
	if r == nil || r.host == nil || r.st == nil || env.Trust == nil || !env.Snapshot.Runs.Good() {
		return fail(CodeTicketsPrereq)
	}
	if ctx.Err() != nil {
		return fail(CodeCanceled)
	}
	var rep TicketReport
	r.mu.Lock()
	r.events = map[int]string{}
	r.mu.Unlock()
	issues, err := r.host.ListOpenIssues(ctx, githost.LabelReady)
	var cut *githost.TruncatedError
	switch {
	case errors.As(err, &cut):
		rep.ListCut = true
	case err != nil:
		return fail(CodeTicketsList)
	}
	// A list read gives the author's login and no id. A login that is not on
	// the trusted list cannot be a trusted person, so such a ticket can never
	// start and takes no slot. A login that is on the list is kept: the facts
	// of the ticket then check the id.
	labeled := map[int]bool{}
	trusted := map[int]bool{}
	for _, is := range issues {
		if is.Number < 1 || is.State != "open" {
			continue
		}
		labeled[is.Number] = true
		trusted[is.Number] = env.Trust.IsListedLogin(is.Author)
	}
	// A ticket is read for its runs when a run is under way (working,
	// verifying, publishing or queued), or a run is held and the ticket still
	// has the ready label. A held run of a ticket without the label does not
	// make it a candidate. Its id is reported.
	active := map[int]bool{}   // a run is working, verifying, publishing or queued
	heldOnly := map[int]bool{} // the only runs are held ones, and the ticket has the label
	junk := map[int]bool{}     // a held run says untrusted_trigger
	for _, run := range env.Snapshot.Runs.V.Runs {
		if run.Ticket < 1 || run.Phase.IsTerminal() {
			continue
		}
		if run.Phase == api.PhaseHeld {
			if !labeled[run.Ticket] {
				rep.HeldWithoutLabel = append(rep.HeldWithoutLabel, run.ID)
				continue
			}
			heldOnly[run.Ticket] = true
			if run.HeldReason == api.HeldUntrustedTrigger {
				junk[run.Ticket] = true
			}
			continue
		}
		active[run.Ticket] = true
	}
	sort.Strings(rep.HeldWithoutLabel)
	// Order: tickets with an active run; then held and trusted-author ready
	// tickets together by rising number (a held row gives no priority); last
	// the tickets whose held row says untrusted_trigger, so old junk cannot
	// fill the cap.
	rest, last := map[int]bool{}, map[int]bool{}
	for n := range labeled {
		switch {
		case active[n]:
		case heldOnly[n] || trusted[n]:
			if junk[n] {
				last[n] = true
			} else {
				rest[n] = true
			}
		default:
			rep.DroppedUntrustedAuthor++
		}
	}
	for n := range active {
		delete(rest, n)
		delete(last, n)
	}
	order := append(append(sortedKeys(active), sortedKeys(rest)...), sortedKeys(last)...)
	rep.Candidates = len(order)
	if len(order) > r.max {
		rep.CapHit, rep.Unread = true, slices.Clone(order[r.max:])
		sort.Ints(rep.Unread)
		order = order[:r.max]
	}
	out := make([]orchestrator.Ticket, 0, len(order))
	for _, n := range order {
		if ctx.Err() != nil {
			return fail(CodeCanceled)
		}
		tk, ok := r.readTicket(ctx, env, n)
		if !ok {
			rep.Failed = append(rep.Failed, n)
		}
		out = append(out, tk)
	}
	if ctx.Err() != nil {
		return fail(CodeCanceled)
	}
	r.mu.Lock()
	rep.ReadyEvents = maps.Clone(r.events)
	r.last = rep
	r.mu.Unlock()
	return orchestrator.Ok(out)
}

func sortedKeys(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// failedTicket is a ticket whose facts could not be read. Every verdict is a
// failed read, so the decision holds it with read_failed. It is never left
// out of the list: a ticket with a run must not vanish.
func failedTicket(n int, code string) orchestrator.Ticket {
	f := orchestrator.Failed[bool]
	return orchestrator.Ticket{
		Number: n, Open: true, Ready: true,
		LabelActor: orchestrator.Failed[orchestrator.LabelActor](code), ActorTrusted: f(code), TicketTrusted: f(code),
		GoalKnown: f(code), GoalApproved: f(code),
		Counts: orchestrator.TicketCounts{
			Attempts:  orchestrator.Failed[orchestrator.Count](code),
			CutOffs:   orchestrator.Failed[orchestrator.Count](code),
			ClaimLost: orchestrator.Failed[orchestrator.Count](code),
		},
		Question:      orchestrator.Failed[orchestrator.QuestionState](code),
		DepsInStaging: f(code), ManifestInStaging: f(code),
	}
}

// readTicket reads one ticket. ok is false when its facts could not be read.
func (r *TicketsReader) readTicket(ctx context.Context, env TicketEnv, n int) (orchestrator.Ticket, bool) {
	f, err := r.host.IssueFacts(ctx, n)
	if err != nil || !f.Complete || f.Number != n || (f.State != "open" && f.State != "closed") {
		return failedTicket(n, CodeTicketFacts), false
	}
	t := env.Trust
	readyID, nhID := env.Labels.ID(githost.LabelReady), env.Labels.ID(githost.LabelNeedsHuman)
	tk := orchestrator.Ticket{
		Number: n, Open: f.State == "open", BodyHash: TicketTextHash(f.Title, f.Body),
		// Interim rules of record 0003: a ticket written by a person has no
		// dependencies, and the acceptance manifest is not checked yet.
		DepsInStaging:     orchestrator.Ok(true),
		ManifestInStaging: orchestrator.Ok(true),
	}

	perms := permissionsFor(ctx, f, t, readyID, nhID)
	ready, readyEv := Effective(f, readyID, t, perms, true)
	if ready == LabelOn && readyEv.ID != "" {
		r.mu.Lock()
		if r.events == nil {
			r.events = map[int]string{}
		}
		r.events[n] = readyEv.ID
		r.mu.Unlock()
	}
	human, _ := EffectiveNeedsHuman(f, nhID, t, perms)
	r.labelVerdicts(&tk, f, readyID, ready)
	tk.TicketTrusted = r.ticketTrusted(ctx, t, f, ready, readyEv)
	r.goalVerdicts(&tk, f, env)

	// What the plain fields cannot say as failed reads is said by the question
	// part, which the decision checks first.
	hold := ""
	switch human {
	case LabelOn:
		tk.NeedsHuman = true
	case LabelUnknown:
		hold = CodeTicketNeedsHuman
	}

	latest, code := r.noteRemovals(ctx, t, f, nhID, n)
	if code != "" && hold == "" {
		hold = code
	}
	tk.LatestRemoval = latest
	if reset, err := r.st.CountsResetFor(ctx, n); err != nil || reset < 0 {
		if hold == "" {
			hold = CodeTicketRemoval
		}
	} else {
		tk.CountsResetFor = reset
	}
	// The needs-human comment is posted once for a ticket. It is tied to the
	// removal it answered, or to none when it came before any removal. A
	// comment done for any removal counts: after a removal the label goes
	// back with no second comment (record 0003).
	if done, err := r.needsHumanCommentDone(ctx, n); err != nil {
		if hold == "" {
			hold = CodeTicketActions
		}
	} else {
		tk.NeedsHumanComment = done
	}
	tk.Counts = r.counts(ctx, n)
	if hold != "" {
		tk.Question = orchestrator.Failed[orchestrator.QuestionState](hold)
	} else {
		var pending bool
		tk.Question, pending = r.question(ctx, env, n, tk.NeedsHuman, latest)
		// The question was asked after the latest removal, and the label is
		// not on yet. The label may be off on the host in this case, and the
		// factory does not put it back. A person adds the label, answers and
		// removes it. The ticket waits for a person. The snapshot has no field
		// for this, so NeedsHuman says it: the decision then holds the ticket
		// as needs_human and posts and puts back nothing.
		if pending {
			tk.NeedsHuman = true
		}
	}
	return tk, true
}

func (r *TicketsReader) needsHumanCommentDone(ctx context.Context, n int) (bool, error) {
	if done, err := r.st.TicketActionDone(ctx, n, store.ActionNeedsHumanComment, 0); err != nil || done {
		return done, err
	}
	_, found, err := r.st.LatestDoneRemoval(ctx, n, store.ActionNeedsHumanComment)
	return found, err
}

// permissionsFor reads the write permission of every listed person who has an
// event of the ready or the needs-human label. Trust caches it for the cycle.
func permissionsFor(ctx context.Context, f githost.IssueFacts, t *Trust, ids ...string) Permissions {
	perms := Permissions{}
	for _, e := range f.LabelEvents {
		if !e.ActorKnown || !t.IsPerson(e.Actor, e.ActorKind) {
			continue
		}
		for _, id := range ids {
			if e.Is(id) {
				ok, known := t.Person(ctx, e.Actor, e.ActorKind)
				perms[e.Actor.ID] = Permission{Write: ok, Known: known}
				break
			}
		}
	}
	return perms
}

// labelVerdicts fills Ready, LabelActor and ActorTrusted from the effective
// state of the ready label.
//
//   - On: a trusted person with write permission added it last.
//   - Off while the label is on the issue now: someone else put it there. The
//     ticket is kept in view, with a verdict that makes the decision hold it
//     as untrusted_trigger.
//   - Off and not on the issue: not ready.
//   - Unknown: the ticket is kept in view with failed verdicts, so it is held
//     with read_failed and never dropped.
func (r *TicketsReader) labelVerdicts(tk *orchestrator.Ticket, f githost.IssueFacts, readyID string, state LabelState) {
	switch state {
	case LabelOn:
		tk.Ready = true
		tk.LabelActor = orchestrator.Ok(orchestrator.LabelActor{Known: true, CanWrite: true})
		tk.ActorTrusted = orchestrator.Ok(true)
	case LabelOff:
		tk.Ready = f.HasLabelID(readyID)
		tk.LabelActor = orchestrator.Ok(orchestrator.LabelActor{})
		tk.ActorTrusted = orchestrator.Ok(false)
	default:
		tk.Ready = true
		tk.LabelActor = orchestrator.Failed[orchestrator.LabelActor](CodeTicketReady)
		tk.ActorTrusted = orchestrator.Failed[bool](CodeTicketReady)
	}
}

// ticketTrusted is the interim verdict of record 0003 for a ticket a person
// wrote: true only when its author is a trusted person and neither its body
// nor its title was changed at or after the latest add of the ready label by
// a trusted person. A body that was never edited passes. An edit time equal to
// the add time counts as after it (the host's times have one second). A title
// change that the host could not place (TitleChangeKnown false) is unknown,
// and so is anything that cannot be read.
func (r *TicketsReader) ticketTrusted(ctx context.Context, t *Trust, f githost.IssueFacts, ready LabelState, ev githost.LabelEvent) orchestrator.Read[bool] {
	switch ready {
	case LabelUnknown:
		return orchestrator.Failed[bool](CodeTicketReady)
	case LabelOff:
		return orchestrator.Ok(false)
	}
	if ev.At.IsZero() {
		return orchestrator.Failed[bool](CodeTicketReady)
	}
	ok, known := t.Person(ctx, f.Author, f.AuthorKind)
	if !known {
		return orchestrator.Failed[bool](CodeTicketAuthor)
	}
	if !ok {
		return orchestrator.Ok(false)
	}
	if f.BodyEdited {
		if f.BodyEditedAt.IsZero() {
			return orchestrator.Failed[bool](CodeTicketFacts)
		}
		if !f.BodyEditedAt.Before(ev.At) {
			return orchestrator.Ok(false)
		}
	}
	if !f.TitleChangeKnown {
		return orchestrator.Failed[bool](CodeTicketTitle)
	}
	if f.TitleChanged {
		if f.TitleChangedAt.IsZero() {
			return orchestrator.Failed[bool](CodeTicketFacts)
		}
		if !f.TitleChangedAt.Before(ev.At) {
			return orchestrator.Ok(false)
		}
	}
	return orchestrator.Ok(true)
}

// goalVerdicts fills Goal, GoalKnown and GoalApproved. The parent must be in
// the same repository. No parent, or a parent in another repository, gives
// Goal 0 and a verdict the decision holds as untrusted_trigger. A goal whose
// state this cycle is not Approved is held as goal_not_approved, and one whose
// state is Unknown as read_failed.
func (r *TicketsReader) goalVerdicts(tk *orchestrator.Ticket, f githost.IssueFacts, env TicketEnv) {
	no := func() {
		tk.GoalKnown, tk.GoalApproved = orchestrator.Ok(false), orchestrator.Ok(false)
	}
	if f.Parent == nil {
		no()
		return
	}
	owner, name, ok := strings.Cut(env.Snapshot.Repository, "/")
	if !ok || owner == "" || name == "" || f.Parent.Number < 1 {
		tk.GoalKnown, tk.GoalApproved = orchestrator.Failed[bool](CodeTicketGoal), orchestrator.Failed[bool](CodeTicketGoal)
		return
	}
	if !f.Parent.SameRepository(githost.Repo{Owner: owner, Name: name}) {
		no()
		return
	}
	tk.Goal = f.Parent.Number
	switch env.Goals.State(tk.Goal) {
	case GoalStateApproved:
		tk.GoalKnown, tk.GoalApproved = orchestrator.Ok(true), orchestrator.Ok(true)
	case GoalStateNotApproved:
		tk.GoalKnown, tk.GoalApproved = orchestrator.Ok(true), orchestrator.Ok(false)
	default:
		tk.GoalKnown, tk.GoalApproved = orchestrator.Failed[bool](CodeTicketGoal), orchestrator.Failed[bool](CodeTicketGoal)
	}
}

// noteRemovals notes every removal of factory:needs-human by a trusted person,
// in the host's order, oldest first, with the host's time of the event (never
// the local clock). A removal by the factory's own account, by a stranger or by
// a listed person without write permission is never noted. It returns the
// store's latest removal number. A code is returned when it could not be done
// in full: an actor whose permission is unknown, events that are out of order,
// or a store that refused.
func (r *TicketsReader) noteRemovals(ctx context.Context, t *Trust, f githost.IssueFacts, nhID string, n int) (int64, string) {
	if nhID == "" {
		return 0, CodeTicketRemoval
	}
	for i, e := range f.LabelEvents {
		if i > 0 && e.At.Before(f.LabelEvents[i-1].At) {
			return 0, CodeTicketRemoval
		}
	}
	// A removal older than the latest one the store holds is superseded
	// history. A permission that changed later can make it trusted now, and the
	// store would refuse it as out of order. It is skipped, never a failure.
	var latestAt time.Time
	if have, err := r.st.LatestRemoval(ctx, n); err != nil || have < 0 {
		return 0, CodeTicketRemoval
	} else if have > 0 {
		rm, err := r.st.GetRemoval(ctx, n, have)
		if err != nil || rm.At.IsZero() {
			return 0, CodeTicketRemoval
		}
		latestAt = rm.At
	}
	code := ""
	for _, e := range f.LabelEvents {
		if !e.Is(nhID) || e.Added || !e.ActorKnown || e.At.Before(latestAt) {
			continue
		}
		ok, known := t.Person(ctx, e.Actor, e.ActorKind)
		if !known {
			code = CodeTicketRemoval
			break
		}
		if !ok {
			continue
		}
		if e.ID == "" || e.At.IsZero() {
			code = CodeTicketRemoval
			break
		}
		if _, err := r.st.NoteRemoval(ctx, n, e.ID, e.At); err != nil && !errors.Is(err, store.ErrRemovalOutOfOrder) {
			code = CodeTicketRemoval
			break
		}
	}
	latest, err := r.st.LatestRemoval(ctx, n)
	if err != nil || latest < 0 {
		return 0, CodeTicketRemoval
	}
	return latest, code
}

func (r *TicketsReader) counts(ctx context.Context, n int) orchestrator.TicketCounts {
	one := func(fn func(context.Context, int) (int, []string, error)) orchestrator.Read[orchestrator.Count] {
		c, damaged, err := fn(ctx, n)
		if err != nil || c < 0 {
			return orchestrator.Failed[orchestrator.Count](CodeTicketCounts)
		}
		return orchestrator.Ok(orchestrator.Count{N: c, Damaged: slices.Clone(damaged)})
	}
	return orchestrator.TicketCounts{Attempts: one(r.st.CountAttempts), CutOffs: one(r.st.CountCutOffs), ClaimLost: one(r.st.CountClaimLost)}
}

// questionRun is the ticket's latest implement run that reached the work stage
// and used an attempt (or is not over), the run list's rule of record 0003.
// The question is open only when that run ended with the needs-human ending.
func questionRun(runs []orchestrator.RunView, ticket int) (orchestrator.RunView, bool) {
	var last orchestrator.RunView
	found := false
	for _, run := range runs {
		if run.Ticket != ticket || run.Task != orchestrator.TaskImplement || run.Phase == api.PhaseHeld || run.Phase == api.PhaseQueued {
			continue
		}
		if run.Phase == api.PhaseFailed && !api.EndReasonUsesAttempt(run.EndReason) {
			continue
		}
		if !found || run.ID > last.ID {
			last, found = run, true
		}
	}
	return last, found && last.Phase == api.PhaseNeedsHuman
}

// question works out the question state from the run list, never from host
// comments alone. The question comment is the one the run's comment step
// recorded. The answers are read only when the question is open, the label is
// off and a removal by a trusted person was noted.
func (r *TicketsReader) question(ctx context.Context, env TicketEnv, n int, labelOn bool, latest int64) (orchestrator.Read[orchestrator.QuestionState], bool) {
	fail := func() (orchestrator.Read[orchestrator.QuestionState], bool) {
		return orchestrator.Failed[orchestrator.QuestionState](CodeTicketQuestion), false
	}
	putSeq, found, err := r.st.LatestDoneRemoval(ctx, n, store.ActionPutBackComment)
	if err != nil || putSeq < 0 {
		return orchestrator.Failed[orchestrator.QuestionState](CodeTicketActions), false
	}
	if !found {
		putSeq = 0
	}
	run, open := questionRun(env.Snapshot.Runs.V.Runs, n)
	if !open {
		return orchestrator.Ok(orchestrator.QuestionState{PutBackFor: putSeq}), false
	}
	steps, err := r.st.ListSteps(ctx, run.ID)
	if err != nil {
		return fail()
	}
	var qid int64
	for _, s := range steps {
		if s.Slot != orchestrator.SlotComment || s.Kind != store.StepComment || s.State != store.StepDone {
			continue
		}
		id, err := strconv.ParseInt(s.HostRef, 10, 64)
		if err != nil || id < 1 || qid != 0 {
			return fail()
		}
		qid = id
	}
	if qid < 1 {
		return fail()
	}
	qs := orchestrator.QuestionState{Open: true, Comment: qid, Run: run.ID, Attempt: run.Attempt, PutBackFor: putSeq}
	if labelOn || latest < 1 {
		return orchestrator.Ok(qs), false
	}
	rm, err := r.st.GetRemoval(ctx, n, latest)
	if err != nil || rm.At.IsZero() {
		return fail()
	}
	comments, err := r.host.ListComments(ctx, n, time.Time{})
	if err != nil {
		return fail()
	}
	var question *githost.Comment
	for i := range comments {
		if comments[i].ID == qid {
			question = &comments[i]
		}
	}
	if question == nil || question.Kind != githost.KindFactory || question.RunID != run.ID+"."+orchestrator.SlotComment {
		return fail()
	}
	// The factory's token can edit its own comment. An edited question is not
	// the question the people answered.
	if question.Edited {
		return fail()
	}
	// A removal made before the question was asked answered an earlier one.
	if !rm.At.After(question.Created) {
		return orchestrator.Ok(qs), true
	}
	var cands []orchestrator.AnswerCandidate
	for _, c := range comments {
		if c.ID <= qid {
			continue
		}
		cand := orchestrator.AnswerCandidate{ID: c.ID, Body: c.Body, Edited: c.Edited, BeforeRemoval: c.Created.Before(rm.At)}
		if !c.Edited && cand.BeforeRemoval && c.Kind == githost.KindPerson && c.AuthorID > 0 {
			ok, known := env.Trust.Person(ctx, githost.Identity{Login: c.Author, ID: c.AuthorID}, githost.AccountUser)
			if !known {
				return fail()
			}
			cand.AuthorTrusted = ok
		}
		cands = append(cands, cand)
	}
	for _, a := range orchestrator.SelectAnswers(qid, question.Body, cands) {
		qs.AnswerIDs = append(qs.AnswerIDs, a.ID)
	}
	return orchestrator.Ok(qs), false
}
