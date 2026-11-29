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
// person. Both parts of Actor are always set: an event with no actor, or with
// an actor with no numeric id, fails the whole read.
type LabelEvent struct {
	// ID is the host's opaque id of the event. It is not a number and is not
	// ordered. The order of the events in IssueFacts.LabelEvents is the order
	// on the host, and their times never go back.
	ID      string
	LabelID string
	// Label is the label's name now, not when the event happened.
	Label     string
	Added     bool
	Actor     Identity
	ActorKind AccountKind
	At        time.Time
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

// ProtectionFacts are the facts of the default branch's classic protection
// rules, as far as the propose token can read them. When Readable is false
// every other field is empty and means nothing: not readable is never
// "protected" and never "not protected".
type ProtectionFacts struct {
	Readable bool
	// Branch is the default branch the facts are about.
	Branch string
	// ApprovalsRequired is the number of approving reviews a pull request needs
	// (0 when no review is required).
	ApprovalsRequired int
	// LastPushApproval is true when the approving review must be of the latest
	// push, from someone other than the one who pushed it.
	LastPushApproval bool
	// DismissStale is true when a new push dismisses earlier approvals.
	DismissStale bool
	// EnforceAdmins is true when administrators are held to the rules too.
	EnforceAdmins bool
	// ReviewBypass is true when users, teams or apps may skip the pull request
	// reviews.
	ReviewBypass bool
}

// AnswersCheck5 says whether these facts show what check 5 of record 0003
// asks for: an approving review is required, of the latest push, from someone
// other than the author and the latest pusher; a new push removes earlier
// approvals; and administrators and named bypassers cannot skip the rules.
// Facts that are not readable never do. The factory cannot see rulesets or
// every other way to bypass; that is a limit.
func (p ProtectionFacts) AnswersCheck5() bool {
	return p.Readable && p.ApprovalsRequired >= 1 && p.LastPushApproval && p.DismissStale && p.EnforceAdmins && !p.ReviewBypass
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
