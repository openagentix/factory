package githost

import (
	"errors"
	"fmt"
	"time"
)

// This file holds the types of the facts reads that record 0003 asks for: the
// one-response read of an issue, the identity reads, and the repository facts
// for the checks at start. The reads decide nothing. A caller decides trust and
// the effective state of a label from these facts.

// AccountKind tells what kind of account a login is. The zero value means
// "not known" and is never returned without an error.
type AccountKind int

const (
	// AccountUser is a person's account.
	AccountUser AccountKind = iota + 1
	// AccountBot is an app or bot account.
	AccountBot
	// AccountOrganization is an organisation.
	AccountOrganization
)

func (k AccountKind) String() string {
	switch k {
	case AccountUser:
		return "user"
	case AccountBot:
		return "bot"
	case AccountOrganization:
		return "organization"
	}
	return "unknown"
}

// LabelRef is a label by its node id and its name as the host has it now.
// The name is untrusted text and can be changed by anyone who may edit the
// labels of the repository. The id does not change.
type LabelRef struct {
	ID   string
	Name string
}

// LabelEvent is one add or removal of a label, from the issue's own timeline.
// Every label event of the window is returned, whatever the label is.
//
// MATCH A LABEL BY ITS ID, NEVER BY ITS NAME. The host shows the label's
// CURRENT name on every event, old ones included, so renaming a label
// rewrites history. A caller records the ids of the factory's labels at setup
// (FixedLabelIDs) and compares LabelID with them.
//
// Actor: the host spells a bot's login without the "[bot]" suffix here. Match
// an actor on the numeric id and the kind, and require AccountUser for a
// person.
//
// Unknown parts. A deleted user leaves an event with no actor: ActorKnown is
// false and Actor and ActorKind are zero. An event with an unknown actor is
// NEVER by a trusted person. A deleted label leaves an event with no label:
// LabelKnown is false and LabelID and Label are empty. An event with an
// unknown label is NEVER an event of a factory label whose id is recorded.
// When the parts are known, an actor with no numeric id still fails the whole
// read.
type LabelEvent struct {
	// ID is the host's opaque id of the event. It is not a number and is not
	// ordered. The order of the events in IssueFacts.LabelEvents is the order
	// on the host, and their times never go back.
	ID      string
	LabelID string
	// Label is the label's name now, not when the event happened.
	Label      string
	LabelKnown bool
	Added      bool
	Actor      Identity
	ActorKind  AccountKind
	ActorKnown bool
	At         time.Time
}

// Is reports whether the event is an event of the label with this id. It is
// false when labelID is empty or the event's label is unknown. Callers match
// label events only through it, so an empty stored id never matches an event
// of a deleted label.
func (e LabelEvent) Is(labelID string) bool {
	return labelID != "" && e.LabelKnown && e.LabelID != "" && e.LabelID == labelID
}

// IssueRef names an issue, possibly in another repository.
type IssueRef struct {
	Owner, Name string
	Number      int
}

// SameRepository reports whether the issue is in the repository r, comparing
// names in ASCII letter case only.
func (i IssueRef) SameRepository(r Repo) bool {
	return asciiEqualFold(i.Owner, r.Owner) && asciiEqualFold(i.Name, r.Name)
}

// IssueFacts is what one response of the host says about one issue. It is
// returned only when the response was whole as far as the rules below say: a
// cut list of labels, a partial answer or a missing required value is an error
// and no facts. Title, Body and label names are untrusted text.
//
// Comparing times. The host's times have one second of precision. A caller
// compares them like this: a body that was never edited (BodyEdited false)
// passes; an edit time EQUAL TO or after the time of a label event counts as
// edited after it; the same holds for the time of a title change. A time more
// than 10 minutes after the Date of the response is refused by the read.
//
// The timeline window. Only the newest 100 label and title events are read.
// When older ones exist, EventsCut is true and OldestEventAt is the time of the
// oldest event read. That is not an error. The caller's rule when EventsCut is
// true: a label that is on the issue now with no event of it in LabelEvents
// has an UNKNOWN history; and a title change is known only when it is in the
// window (TitleChangeKnown says so).
type IssueFacts struct {
	Number int
	// State is "open" or "closed".
	State string
	Title string
	Body  string
	// Author is who made the issue. AuthorKind says what kind of account.
	Author     Identity
	AuthorKind AccountKind
	// Created is when the issue was made.
	Created time.Time
	// BodyEdited is true when the host says the body was edited. BodyEditedAt
	// is then the time of the last body edit. When the body was never edited,
	// BodyEditedAt is Created. It is never the zero time.
	BodyEdited   bool
	BodyEditedAt time.Time
	// TitleChanged is true when a title change is in the window.
	// TitleChangedAt is then the latest one. It is never the zero time.
	// TitleChangeKnown is false when EventsCut is true and no title change is
	// in the window: one may have happened before OldestEventAt, and
	// TitleChangedAt is then OldestEventAt, an upper bound. With no cut and no
	// title change, TitleChanged is false and TitleChangedAt is Created.
	TitleChanged     bool
	TitleChangeKnown bool
	TitleChangedAt   time.Time
	// Labels are the labels on the issue now, with their ids. The list is
	// whole, or the read fails.
	Labels []LabelRef
	// LabelEvents are the adds and removals of labels in the window, oldest
	// first.
	LabelEvents []LabelEvent
	// EventsCut is true when older label or title events exist that were not
	// read. OldestEventAt is the time of the oldest one that was read, or the
	// zero time when the window is empty.
	EventsCut     bool
	OldestEventAt time.Time
	// Parent is the parent issue, or nil when the issue has none. The caller
	// must look at its repository.
	Parent *IssueRef
	// Complete is true on every value this package returns. It is there so a
	// caller that stores the facts keeps the claim with them.
	Complete bool
}

// HasLabel reports whether the issue has a label with this NAME now, by ASCII
// letter case. A name can be changed by others: a caller that decides
// something uses HasLabelID with an id it recorded.
func (f IssueFacts) HasLabel(name string) bool {
	for _, l := range f.Labels {
		if asciiEqualFold(l.Name, name) {
			return true
		}
	}
	return false
}

// HasLabelID reports whether the issue has the label with this id now.
func (f IssueFacts) HasLabelID(id string) bool {
	for _, l := range f.Labels {
		if l.ID == id {
			return true
		}
	}
	return false
}

// Visibility is the visibility of a repository. The zero value means "not
// known" and is never returned without an error.
type Visibility int

const (
	VisibilityPublic Visibility = iota + 1
	VisibilityPrivate
	// VisibilityInternal is a repository that only an enterprise's members
	// see. It is not public. A caller that must treat all but a private one
	// with care can tell it apart here.
	VisibilityInternal
)

func (v Visibility) String() string {
	switch v {
	case VisibilityPublic:
		return "public"
	case VisibilityPrivate:
		return "private"
	case VisibilityInternal:
		return "internal"
	}
	return "unknown"
}

// IsPublic is true only for a public repository.
func (v Visibility) IsPublic() bool { return v == VisibilityPublic }

// Access is what the host says the propose token's user may do in the
// repository. All three are always read, or the read fails.
type Access struct {
	Push     bool
	Maintain bool
	// Admin is true when the user can change the repository's settings, the
	// protection rules of its branches included.
	Admin bool
}

// ProtectionSource says which read the protection facts come from.
type ProtectionSource int

const (
	// ProtectionClassic is the branch protection read (needs rights over the
	// repository's settings, which a read-only token usually lacks).
	ProtectionClassic ProtectionSource = iota + 1
	// ProtectionRulesets is the read of the active rules that apply to the
	// branch, which any user with read access can make.
	ProtectionRulesets
)

func (s ProtectionSource) String() string {
	switch s {
	case ProtectionClassic:
		return "classic"
	case ProtectionRulesets:
		return "rulesets"
	}
	return "unknown"
}

// SelfBypass says whether the propose token's own account can bypass the rules
// that were read. The zero value is "not known" and never passes a check.
type SelfBypass int

const (
	SelfBypassUnknown SelfBypass = iota
	// SelfBypassNever is true only when every ruleset that supplied a rule is
	// active and the host says the current user can never bypass it.
	SelfBypassNever
	// SelfBypassPossible is when a ruleset says the current user can bypass.
	SelfBypassPossible
)

func (b SelfBypass) String() string {
	switch b {
	case SelfBypassNever:
		return "never"
	case SelfBypassPossible:
		return "possible"
	}
	return "unknown"
}

// ProtectionFacts are the facts of the rules of the default branch, as far as
// the propose token can read them, from one source. When Readable is false
// every other field is empty and means nothing: not readable is never
// "protected" and never "not protected".
type ProtectionFacts struct {
	Readable bool
	// Source says which read answered. It is set when Readable is true.
	Source ProtectionSource
	// Branch is the default branch the facts are about.
	Branch string
	// TokenAdmin is true when the propose token's user is an administrator of
	// the repository. Such a user could remove the rules.
	TokenAdmin bool
	// ApprovalsRequired is the number of approving reviews a pull request needs
	// (0 when no review is required).
	ApprovalsRequired int
	// LastPushApproval is true when the approving review must be of the latest
	// push, from someone other than the one who pushed it.
	LastPushApproval bool
	// DismissStale is true when a new push dismisses earlier approvals.
	DismissStale bool
	// ForcePushesBlocked and DeletionBlocked are true only when the source says
	// so: force pushes to the branch, and its deletion, are not allowed. A
	// value the source leaves out is false.
	ForcePushesBlocked bool
	DeletionBlocked    bool
	// EnforceAdmins is true when administrators are held to the rules too.
	// Only the classic source says; it is false for rulesets.
	EnforceAdmins bool
	// ReviewBypass is true when users, teams or apps are named as allowed to
	// skip the pull request reviews. Only the classic source says.
	ReviewBypass bool
	// SelfBypass is read for the rulesets source: whether the token's own
	// account can bypass the rulesets that supplied the rules. It is
	// SelfBypassUnknown for the classic source, which has no such read; there an
	// admin token is told by TokenAdmin and named bypass by ReviewBypass.
	SelfBypass SelfBypass
	// BypassUnknown is true when WHO ELSE may bypass the rules cannot be read. It is
	// always true for rulesets: a user without rights over the settings cannot
	// read the bypass actors of a ruleset. That is a limit the record names
	// (the factory cannot see who else has a bypass). For the classic source it
	// is true when the answer leaves the bypass allowances out.
	BypassUnknown bool
}

// AnswersCheck5 says whether these facts show what check 5 of record 0003
// asks for. All of these must hold, and anything not read counts as not
// holding: the token's user is not an administrator; an approving review is
// required (1 or more), of the latest push, and a new push dismisses earlier
// approvals; force pushes and deletion of the branch are blocked; and, for the
// classic source only, administrators are held to the rules and no bypass is
// named and the bypass is known. Rulesets cannot show their bypass actors, so
// BypassUnknown (who else can bypass) does not fail them: that is the limit the record names. They also need the token's own account to be unable to bypass (SelfBypass).
func (p ProtectionFacts) AnswersCheck5() bool {
	if !p.Readable || p.TokenAdmin || p.ApprovalsRequired < 1 || !p.LastPushApproval || !p.DismissStale || !p.ForcePushesBlocked || !p.DeletionBlocked {
		return false
	}
	switch p.Source {
	case ProtectionClassic:
		return p.EnforceAdmins && !p.ReviewBypass && !p.BypassUnknown
	case ProtectionRulesets:
		return p.SelfBypass == SelfBypassNever
	}
	return false
}

// GraphQLError is a failed GraphQL answer. The text is the host's, with every
// secret removed and the length cut.
type GraphQLError struct {
	// Type is the host's error type, such as NOT_FOUND. It may be empty.
	Type    string
	Message string
}

func (e *GraphQLError) Error() string {
	return fmt.Sprintf("githost: the host's GraphQL answer holds an error (%s): %s", e.Type, e.Message)
}

// Is lets errors.Is(err, ErrNotFound) match a NOT_FOUND error.
func (e *GraphQLError) Is(target error) bool { return target == ErrNotFound && e.Type == "NOT_FOUND" }

// errIncompleteFacts is wrapped in the error of a facts read whose answer was
// complete as a JSON text but not as facts.
var errIncompleteFacts = errors.New("githost: the host's answer is incomplete or odd, so no facts are taken")

func oddFacts(what string) error {
	return fmt.Errorf("%w (%s)", errIncompleteFacts, what)
}

// canonicalFactoryLabel returns the FixedLabels spelling of a label name that
// equals a factory label in ASCII letter case.
func canonicalFactoryLabel(name string) (string, bool) {
	for _, f := range FixedLabels() {
		if asciiEqualFold(name, f) {
			return f, true
		}
	}
	return "", false
}
