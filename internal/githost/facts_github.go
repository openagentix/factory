package githost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// issueFactsQuery is the one GraphQL query of IssueFacts. It holds no text
// from outside: the repository and the issue number go in as variables.
//
// The labels are read from the front: a list of more than 100 fails the read.
// The timeline is read from the back, the newest 100 events, because the newest
// events decide; the host says whether older ones exist (IssueFacts.EventsCut).
// The totals are compared with what came.
const issueFactsQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    issue(number: $number) {
      number
      state
      title
      body
      createdAt
      lastEditedAt
      repository { nameWithOwner }
      author { ...Who }
      labels(first: 100) { totalCount pageInfo { hasNextPage } nodes { id name } }
      parent { number repository { nameWithOwner } }
      timelineItems(last: 100, itemTypes: [LABELED_EVENT, UNLABELED_EVENT, RENAMED_TITLE_EVENT]) {
        totalCount
        pageInfo { hasPreviousPage }
        nodes {
          __typename
          ... on LabeledEvent { id createdAt actor { ...Who } label { id name } }
          ... on UnlabeledEvent { id createdAt actor { ...Who } label { id name } }
          ... on RenamedTitleEvent { id createdAt }
        }
      }
    }
  }
}
fragment Who on Actor {
  __typename
  login
  ... on User { databaseId }
  ... on Bot { databaseId }
  ... on Organization { databaseId }
}`

// timelineWindow is the number of timeline items one IssueFacts response holds
// (the "last: 100" of the query).
const timelineWindow = 100

// graphqlURL is the GraphQL address for the REST base address: the base
// with /graphql added, or, for a base that ends in /api/v3 (an enterprise
// server), /api/graphql.
func (g *GitHub) graphqlURL() string {
	u := *g.base
	p := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(p, "/api/v3") {
		u.Path = strings.TrimSuffix(p, "/v3") + "/graphql"
	} else {
		u.Path = p + "/graphql"
	}
	return u.String()
}

// gqlQuery sends one GraphQL request and returns the "data" member. It takes
// only a 200 with a body. Any "errors" member fails the whole call, even when
// data came with it: a partial answer is never facts.
func (g *GitHub) gqlQuery(ctx context.Context, query string, vars map[string]any) (json.RawMessage, http.Header, error) {
	var out struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	hdr, status, _, err := g.doStatusH(ctx, g.propose, http.MethodPost, g.graphqlURL(),
		map[string]any{"query": query, "variables": vars}, &out, g.maxBytes, map[string]string{"GraphQL-Features": "sub_issues"})
	if errors.Is(err, errTooLarge) {
		return nil, nil, &TruncatedError{Reason: "the answer is larger than the size limit"}
	}
	if err != nil {
		return nil, nil, err
	}
	if status != http.StatusOK {
		return nil, nil, errOddAnswer
	}
	if len(out.Errors) > 0 {
		e := out.Errors[0]
		ge := &GraphQLError{Type: clip(redactLine(g.redact(e.Type)), 40), Message: clip(redactLine(g.redact(e.Message)), 200)}
		if e.Type == "RATE_LIMITED" {
			return nil, nil, &RateLimitError{}
		}
		return nil, nil, ge
	}
	if len(out.Data) == 0 || string(out.Data) == "null" {
		return nil, nil, oddFacts("no data")
	}
	return out.Data, hdr, nil
}

type gqlActor struct {
	Typename   string `json:"__typename"`
	Login      *string
	DatabaseID *int64 `json:"databaseId"`
}

type gqlConn struct {
	TotalCount *int `json:"totalCount"`
	PageInfo   *struct {
		HasNextPage     *bool `json:"hasNextPage"`
		HasPreviousPage *bool `json:"hasPreviousPage"`
	} `json:"pageInfo"`
}

// complete checks a connection: the totals are there, there is no next page,
// and the number of nodes read equals the total. Anything else is a cut list.
func (c gqlConn) complete(what string, got int) error {
	if c.TotalCount == nil || c.PageInfo == nil || c.PageInfo.HasNextPage == nil {
		return oddFacts(what + " has no totals")
	}
	if *c.PageInfo.HasNextPage || *c.TotalCount != got {
		return &TruncatedError{Read: got, Reason: what + " hold more than one response"}
	}
	return nil
}

// tail checks a connection read from the back. It returns true when older
// items exist that were not read. The number read must equal the total when
// nothing is older, and be less than it when something is.
func (c gqlConn) tail(what string, got, window int) (bool, error) {
	if c.TotalCount == nil || c.PageInfo == nil || c.PageInfo.HasPreviousPage == nil {
		return false, oddFacts(what + " has no totals")
	}
	cut := *c.PageInfo.HasPreviousPage
	if (!cut && *c.TotalCount != got) || (cut && (*c.TotalCount <= got || got != window)) {
		// A cut answer holds exactly the window. Fewer is not "the newest 100".
		return false, oddFacts(what + " has a total that does not fit the items read")
	}
	return cut, nil
}

// who turns an actor of the answer into an identity. Both the login and the
// numeric id must be there, and the login must be a valid one.
func (a *gqlActor) who(what string) (Identity, AccountKind, error) {
	if a == nil || a.Login == nil || a.DatabaseID == nil || *a.DatabaseID <= 0 {
		return Identity{}, 0, oddFacts(what + " has no login and numeric id")
	}
	if !loginRE.MatchString(*a.Login) {
		return Identity{}, 0, oddFacts(what + " has a login that is not valid")
	}
	var kind AccountKind
	switch a.Typename {
	case "User":
		kind = AccountUser
	case "Bot":
		kind = AccountBot
	case "Organization":
		kind = AccountOrganization
	default:
		return Identity{}, 0, oddFacts(what + " is an account of a kind that is not known")
	}
	return Identity{Login: *a.Login, ID: *a.DatabaseID}, kind, nil
}

func parseGQLTime(s *string, what string) (time.Time, error) {
	if s == nil {
		return time.Time{}, oddFacts(what + " is missing")
	}
	t, err := time.Parse(time.RFC3339, *s)
	if err != nil || t.Year() < 2000 {
		return time.Time{}, oddFacts(what + " is not a time")
	}
	return t.UTC(), nil
}

// maxAheadOfHost is how far after the Date of the response a time from the same
// response may be. The host's own clocks differ a little; more is not believed.
const maxAheadOfHost = 10 * time.Minute

func notInTheFuture(t, hostNow time.Time, what string) error {
	if t.After(hostNow.Add(maxAheadOfHost)) {
		return oddFacts(what + " is after the time of the host's answer")
	}
	return nil
}

func (g *GitHub) IssueFacts(ctx context.Context, number int) (IssueFacts, error) {
	if number <= 0 {
		return IssueFacts{}, refuse("an issue number must be above 0")
	}
	data, hdr, err := g.gqlQuery(ctx, issueFactsQuery, map[string]any{"owner": g.repo.Owner, "name": g.repo.Name, "number": number})
	if err != nil {
		return IssueFacts{}, err
	}
	hostNow, err := hostDate(hdr)
	if err != nil {
		return IssueFacts{}, err
	}
	var d struct {
		Repository *struct {
			NameWithOwner *string `json:"nameWithOwner"`
			Issue         *struct {
				Number       *int    `json:"number"`
				State        *string `json:"state"`
				Title        *string `json:"title"`
				Body         *string `json:"body"`
				CreatedAt    *string `json:"createdAt"`
				LastEditedAt *string `json:"lastEditedAt"`
				Repository   *struct {
					NameWithOwner *string `json:"nameWithOwner"`
				} `json:"repository"`
				Author *gqlActor `json:"author"`
				Labels *struct {
					gqlConn
					Nodes []*struct {
						ID   *string `json:"id"`
						Name *string `json:"name"`
					} `json:"nodes"`
				} `json:"labels"`
				Parent *struct {
					Number     *int `json:"number"`
					Repository *struct {
						NameWithOwner *string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"parent"`
				TimelineItems *struct {
					gqlConn
					Nodes []*struct {
						Typename  string    `json:"__typename"`
						ID        *string   `json:"id"`
						CreatedAt *string   `json:"createdAt"`
						Actor     *gqlActor `json:"actor"`
						Label     *struct {
							ID   *string `json:"id"`
							Name *string `json:"name"`
						} `json:"label"`
					} `json:"nodes"`
				} `json:"timelineItems"`
			} `json:"issue"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return IssueFacts{}, oddFacts("the data is not the expected shape")
	}
	if d.Repository == nil || d.Repository.NameWithOwner == nil {
		return IssueFacts{}, oddFacts("no repository")
	}
	if !g.sameRepo(*d.Repository.NameWithOwner) {
		return IssueFacts{}, movedError("the issue read", *d.Repository.NameWithOwner)
	}
	is := d.Repository.Issue
	if is == nil {
		return IssueFacts{}, &APIError{Status: 404, Message: "issue not found"}
	}
	if is.Repository == nil || is.Repository.NameWithOwner == nil {
		return IssueFacts{}, oddFacts("the issue names no repository")
	}
	if !g.sameRepo(*is.Repository.NameWithOwner) {
		return IssueFacts{}, movedError("the issue", *is.Repository.NameWithOwner)
	}
	if is.Number == nil || *is.Number != number {
		return IssueFacts{}, oddFacts("the issue number is not the one asked for")
	}
	f := IssueFacts{Number: number}
	if is.State == nil {
		return IssueFacts{}, oddFacts("no state")
	}
	switch *is.State {
	case "OPEN":
		f.State = "open"
	case "CLOSED":
		f.State = "closed"
	default:
		return IssueFacts{}, oddFacts("a state that is not known")
	}
	if is.Title == nil || is.Body == nil {
		return IssueFacts{}, oddFacts("no title or body")
	}
	f.Title, f.Body = *is.Title, *is.Body
	if f.Created, err = parseGQLTime(is.CreatedAt, "the creation time"); err != nil {
		return IssueFacts{}, err
	}
	if err := notInTheFuture(f.Created, hostNow, "the creation time"); err != nil {
		return IssueFacts{}, err
	}
	f.BodyEditedAt = f.Created
	if is.LastEditedAt != nil {
		t, err := parseGQLTime(is.LastEditedAt, "the time of the last edit")
		if err != nil {
			return IssueFacts{}, err
		}
		if t.Before(f.Created) {
			return IssueFacts{}, oddFacts("the last edit is before the creation")
		}
		if err := notInTheFuture(t, hostNow, "the time of the last edit"); err != nil {
			return IssueFacts{}, err
		}
		f.BodyEdited, f.BodyEditedAt = true, t
	}
	if f.Author, f.AuthorKind, err = is.Author.who("the author"); err != nil {
		return IssueFacts{}, err
	}

	if is.Labels == nil {
		return IssueFacts{}, oddFacts("no labels")
	}
	f.Labels = []LabelRef{}
	for _, n := range is.Labels.Nodes {
		if n == nil || n.Name == nil || *n.Name == "" || n.ID == nil || *n.ID == "" {
			return IssueFacts{}, oddFacts("a label with no id or no name")
		}
		f.Labels = append(f.Labels, LabelRef{ID: *n.ID, Name: *n.Name})
	}
	if err := is.Labels.complete("the labels", len(is.Labels.Nodes)); err != nil {
		return IssueFacts{}, err
	}

	if p := is.Parent; p != nil {
		if p.Number == nil || *p.Number <= 0 || p.Repository == nil || p.Repository.NameWithOwner == nil {
			return IssueFacts{}, oddFacts("the parent has no number or repository")
		}
		owner, name, ok := strings.Cut(*p.Repository.NameWithOwner, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return IssueFacts{}, oddFacts("the parent's repository name is not owner/name")
		}
		f.Parent = &IssueRef{Owner: owner, Name: name, Number: *p.Number}
	}

	if is.TimelineItems == nil {
		return IssueFacts{}, oddFacts("no timeline")
	}
	f.TitleChangedAt = f.Created
	cut, err := is.TimelineItems.tail("the timeline items", len(is.TimelineItems.Nodes), g.window)
	if err != nil {
		return IssueFacts{}, err
	}
	f.EventsCut = cut
	f.OldestEventAt = f.Created // when nothing happened since the creation
	seen := map[string]bool{}
	var prev time.Time
	for i, n := range is.TimelineItems.Nodes {
		if n == nil || n.ID == nil || *n.ID == "" || n.CreatedAt == nil {
			return IssueFacts{}, oddFacts("a timeline item with no id or time")
		}
		at, err := parseGQLTime(n.CreatedAt, "the time of a timeline item")
		if err != nil {
			return IssueFacts{}, err
		}
		if err := notInTheFuture(at, hostNow, "the time of a timeline item"); err != nil {
			return IssueFacts{}, err
		}
		if at.Before(prev) {
			return IssueFacts{}, oddFacts("timeline items out of order")
		}
		prev = at
		if i == 0 {
			f.OldestEventAt = at
		}
		if seen[*n.ID] {
			return IssueFacts{}, oddFacts("a timeline item twice")
		}
		seen[*n.ID] = true
		switch n.Typename {
		case "RenamedTitleEvent":
			f.TitleChanged, f.TitleChangedAt = true, at
		case "LabeledEvent", "UnlabeledEvent":
			ev := LabelEvent{ID: *n.ID, Added: n.Typename == "LabeledEvent", At: at}
			if n.Label != nil { // a deleted label leaves an event with no label
				if n.Label.Name == nil || *n.Label.Name == "" || n.Label.ID == nil || *n.Label.ID == "" {
					return IssueFacts{}, oddFacts("a label event with a label that has no id or name")
				}
				ev.LabelID, ev.Label, ev.LabelKnown = *n.Label.ID, *n.Label.Name, true
			}
			if n.Actor != nil { // a deleted user leaves an event with no actor
				who, kind, err := n.Actor.who("the actor of a label event")
				if err != nil {
					return IssueFacts{}, err
				}
				ev.Actor, ev.ActorKind, ev.ActorKnown = who, kind, true
			}
			f.LabelEvents = append(f.LabelEvents, ev)
		default:
			return IssueFacts{}, oddFacts("a timeline item of a kind that was not asked for")
		}
	}
	f.TitleChangeKnown = !f.EventsCut || f.TitleChanged
	if !f.TitleChangeKnown {
		f.TitleChangedAt = f.OldestEventAt
	}
	f.Complete = true
	return f, nil
}

// checkUserLogin allows only a login the host can have: 1 to 39 ASCII letters,
// digits and "-", not starting or ending with "-" and with no "--", or such a
// name with "[bot]" at the end. Nothing else is put in a request path.
func checkUserLogin(login string) error {
	base := strings.TrimSuffix(login, "[bot]")
	if !loginRE.MatchString(login) || base == "" || strings.HasSuffix(base, "-") || strings.Contains(login, "--") {
		return refuse("not a valid login")
	}
	return nil
}

func accountKindOf(typ string) (AccountKind, bool) {
	switch typ {
	case "User":
		return AccountUser, true
	case "Bot":
		return AccountBot, true
	case "Organization":
		return AccountOrganization, true
	}
	return 0, false
}

func (g *GitHub) User(ctx context.Context, login string) (Identity, AccountKind, error) {
	if err := checkUserLogin(login); err != nil {
		return Identity{}, 0, err
	}
	var u struct {
		Login *string `json:"login"`
		ID    *int64  `json:"id"`
		Type  string  `json:"type"`
	}
	_, status, _, err := g.doStatus(ctx, g.propose, http.MethodGet, g.base.String()+"/users/"+url.PathEscape(login), nil, &u, maxBody)
	if err != nil {
		return Identity{}, 0, err
	}
	if status != http.StatusOK {
		return Identity{}, 0, errOddAnswer
	}
	if u.Login == nil || u.ID == nil || *u.ID <= 0 {
		return Identity{}, 0, errors.New("githost: the host did not give a login and a numeric id for the user")
	}
	// A renamed account is answered with a redirect to the new one. The login
	// asked for is not the account that answered.
	if !asciiEqualFold(*u.Login, login) {
		return Identity{}, 0, errors.New("githost: the host answered for another login than the one asked")
	}
	kind, ok := accountKindOf(u.Type)
	if !ok {
		return Identity{}, 0, errors.New("githost: the host did not say what kind of account the user is")
	}
	return Identity{Login: *u.Login, ID: *u.ID}, kind, nil
}

// repoFacts is the repository read: the default branch, the full name, the
// visibility and the token user's permissions.
type repoFacts struct {
	DefaultBranch string  `json:"default_branch"`
	FullName      string  `json:"full_name"`
	Visibility    *string `json:"visibility"`
	Private       *bool   `json:"private"`
	Permissions   *struct {
		Push     *bool `json:"push"`
		Maintain *bool `json:"maintain"`
		Admin    *bool `json:"admin"`
	} `json:"permissions"`
}

// access reads the three permissions. One that is left out is an error.
func (r repoFacts) access() (Access, error) {
	p := r.Permissions
	if p == nil || p.Push == nil || p.Maintain == nil || p.Admin == nil {
		return Access{}, errors.New("githost: the host did not say what the token's user may do (push, maintain, admin)")
	}
	return Access{Push: *p.Push, Maintain: *p.Maintain, Admin: *p.Admin}, nil
}

func (g *GitHub) readRepo(ctx context.Context) (repoFacts, error) {
	var r repoFacts
	_, status, _, err := g.doStatus(ctx, g.propose, http.MethodGet, g.base.String()+g.path(""), nil, &r, maxBody)
	if err != nil {
		return repoFacts{}, err
	}
	if status != http.StatusOK {
		return repoFacts{}, errOddAnswer
	}
	if r.FullName == "" {
		return repoFacts{}, errors.New("githost: the host did not name the repository")
	}
	if !g.sameRepo(r.FullName) {
		return repoFacts{}, movedError("the repository answer", r.FullName)
	}
	return r, nil
}

func (g *GitHub) Access(ctx context.Context) (Access, error) {
	r, err := g.readRepo(ctx)
	if err != nil {
		return Access{}, err
	}
	return r.access()
}

func (g *GitHub) CanPush(ctx context.Context) (bool, error) {
	a, err := g.Access(ctx)
	return a.Push, err
}

func (g *GitHub) Visibility(ctx context.Context) (Visibility, error) {
	r, err := g.readRepo(ctx)
	if err != nil {
		return 0, err
	}
	var v Visibility
	if r.Visibility != nil {
		switch asciiLower(*r.Visibility) {
		case "public":
			v = VisibilityPublic
		case "private":
			v = VisibilityPrivate
		case "internal":
			v = VisibilityInternal
		default:
			return 0, errors.New("githost: the host gave a visibility that is not known")
		}
	}
	if r.Private != nil {
		// The two must agree. "internal" is private as far as this flag goes.
		if v != 0 && *r.Private == (v == VisibilityPublic) {
			return 0, errors.New("githost: the visibility and the private flag of the repository do not agree")
		}
		if v == 0 {
			v = VisibilityPublic
			if *r.Private {
				v = VisibilityPrivate
			}
		}
	}
	if v == 0 {
		return 0, errors.New("githost: the host did not say whether the repository is public")
	}
	return v, nil
}

func (g *GitHub) BranchProtection(ctx context.Context) (ProtectionFacts, error) {
	r, err := g.readRepo(ctx)
	if err != nil {
		return ProtectionFacts{}, err
	}
	acc, err := r.access()
	if err != nil {
		return ProtectionFacts{}, err
	}
	if r.DefaultBranch == "" {
		return ProtectionFacts{}, errors.New("githost: the host did not name the default branch")
	}
	if err := checkStagingPush(r.DefaultBranch); err != nil {
		return ProtectionFacts{}, err
	}
	if err := checkBranchName(r.DefaultBranch); err != nil {
		return ProtectionFacts{}, err
	}
	p, readable, err := g.classicProtection(ctx, r.DefaultBranch)
	if err != nil {
		return ProtectionFacts{}, err
	}
	if !readable {
		// A user without rights over the settings cannot read the classic
		// rules, but can read the active rules that apply to the branch.
		p, readable, err = g.rulesetProtection(ctx, r.DefaultBranch)
		if err != nil {
			return ProtectionFacts{}, err
		}
		if !readable {
			return ProtectionFacts{}, nil // never "protected"
		}
	}
	p.TokenAdmin = acc.Admin
	return p, nil
}

// unreadable says whether an error is the host's "no" to a read of rules: a
// 403 that is not a rate limit, or a 404.
func unreadable(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == 403 || ae.Status == 404)
}

func (g *GitHub) classicProtection(ctx context.Context, branch string) (ProtectionFacts, bool, error) {
	var b struct {
		Reviews *struct {
			Dismiss  *bool `json:"dismiss_stale_reviews"`
			Count    *int  `json:"required_approving_review_count"`
			LastPush *bool `json:"require_last_push_approval"`
			Bypass   *struct {
				Users []json.RawMessage `json:"users"`
				Teams []json.RawMessage `json:"teams"`
				Apps  []json.RawMessage `json:"apps"`
			} `json:"bypass_pull_request_allowances"`
		} `json:"required_pull_request_reviews"`
		Admins *struct {
			Enabled *bool `json:"enabled"`
		} `json:"enforce_admins"`
		ForcePushes *struct {
			Enabled *bool `json:"enabled"`
		} `json:"allow_force_pushes"`
		Deletions *struct {
			Enabled *bool `json:"enabled"`
		} `json:"allow_deletions"`
	}
	_, status, _, err := g.doStatus(ctx, g.propose, http.MethodGet,
		g.base.String()+g.path("/branches/"+url.PathEscape(branch)+"/protection"), nil, &b, maxBody)
	if unreadable(err) {
		return ProtectionFacts{}, false, nil
	}
	if err != nil {
		return ProtectionFacts{}, false, err
	}
	if status != http.StatusOK {
		return ProtectionFacts{}, false, errOddAnswer
	}
	if b.Admins == nil || b.Admins.Enabled == nil {
		return ProtectionFacts{}, false, errors.New("githost: the protection answer does not say whether administrators are held to the rules")
	}
	p := ProtectionFacts{Readable: true, Source: ProtectionClassic, Branch: branch, EnforceAdmins: *b.Admins.Enabled, BypassUnknown: true}
	// A value the answer leaves out reads as the strict one: not blocked.
	p.ForcePushesBlocked = b.ForcePushes != nil && b.ForcePushes.Enabled != nil && !*b.ForcePushes.Enabled
	p.DeletionBlocked = b.Deletions != nil && b.Deletions.Enabled != nil && !*b.Deletions.Enabled
	if rv := b.Reviews; rv != nil {
		if rv.Count == nil || *rv.Count < 0 {
			return ProtectionFacts{}, false, errors.New("githost: the protection answer does not say how many approvals are required")
		}
		p.ApprovalsRequired = *rv.Count
		p.DismissStale = rv.Dismiss != nil && *rv.Dismiss
		p.LastPushApproval = rv.LastPush != nil && *rv.LastPush
		// A missing list of bypass allowances is not "no bypass": it is not known.
		if rv.Bypass != nil {
			p.BypassUnknown = false
			p.ReviewBypass = len(rv.Bypass.Users)+len(rv.Bypass.Teams)+len(rv.Bypass.Apps) > 0
		}
	}
	return p, true, nil
}

func (g *GitHub) rulesetProtection(ctx context.Context, branch string) (ProtectionFacts, bool, error) {
	// The strictest of the rules counts: rules of several rulesets add up.
	p := ProtectionFacts{Readable: true, Source: ProtectionRulesets, Branch: branch, BypassUnknown: true}
	var ids []int
	seenID := map[int]bool{}
	noID := false
	err := g.getAll(ctx, g.path("/rules/branches/"+url.PathEscape(branch)), nil, func(raw json.RawMessage) error {
		var rule struct {
			Type       string `json:"type"`
			RulesetID  *int   `json:"ruleset_id"`
			Parameters *struct {
				Count    *int  `json:"required_approving_review_count"`
				Dismiss  *bool `json:"dismiss_stale_reviews_on_push"`
				LastPush *bool `json:"require_last_push_approval"`
			} `json:"parameters"`
		}
		if err := json.Unmarshal(raw, &rule); err != nil {
			return errors.New("githost: bad rule JSON")
		}
		switch {
		case rule.RulesetID == nil || *rule.RulesetID <= 0:
			noID = true // a rule of no known ruleset: who can bypass it is not known
		case !seenID[*rule.RulesetID]:
			seenID[*rule.RulesetID] = true
			ids = append(ids, *rule.RulesetID)
		}
		switch rule.Type {
		case "pull_request":
			if pr := rule.Parameters; pr != nil {
				if pr.Count != nil && *pr.Count > p.ApprovalsRequired {
					p.ApprovalsRequired = *pr.Count
				}
				p.DismissStale = p.DismissStale || (pr.Dismiss != nil && *pr.Dismiss)
				p.LastPushApproval = p.LastPushApproval || (pr.LastPush != nil && *pr.LastPush)
			}
		case "non_fast_forward":
			p.ForcePushesBlocked = true
		case "deletion":
			p.DeletionBlocked = true
		}
		return nil
	})
	if unreadable(err) {
		return ProtectionFacts{}, false, nil
	}
	if err != nil { // a cut list too: a short list of rules is never an answer
		return ProtectionFacts{}, false, err
	}
	p.SelfBypass = SelfBypassUnknown
	if len(ids) > 0 && !noID {
		sb, err := g.selfBypass(ctx, ids)
		if err != nil {
			return ProtectionFacts{}, false, err
		}
		p.SelfBypass = sb
	}
	return p, true, nil
}

// selfBypass reads each ruleset that gave a rule and says whether the token's
// own account can bypass any of them. The ruleset must be active and the host
// must say the current user can never bypass it. A read the host refuses (403,
// 404), a missing field and a value that is not known leave it unknown. Any
// other failure, a rate limit and a 5xx among them, is an error.
func (g *GitHub) selfBypass(ctx context.Context, ids []int) (SelfBypass, error) {
	result := SelfBypassNever
	for _, id := range ids {
		var rs struct {
			ID          *int    `json:"id"`
			Enforcement *string `json:"enforcement"`
			CanBypass   *string `json:"current_user_can_bypass"`
		}
		_, status, _, err := g.doStatus(ctx, g.propose, http.MethodGet, g.base.String()+g.path("/rulesets/"+strconv.Itoa(id)), nil, &rs, maxBody)
		one := SelfBypassUnknown
		switch {
		case unreadable(err):
		case err != nil:
			return 0, err
		case status != http.StatusOK:
			return 0, errOddAnswer
		case rs.ID == nil || *rs.ID != id: // an answer for another ruleset
		case rs.Enforcement == nil || rs.CanBypass == nil:
		default:
			switch *rs.CanBypass {
			case "never":
				if *rs.Enforcement == "active" {
					one = SelfBypassNever
				}
			case "always", "pull_requests_only", "exempt":
				one = SelfBypassPossible
			}
		}
		switch {
		case one == SelfBypassPossible:
			return SelfBypassPossible, nil
		case one == SelfBypassUnknown:
			result = SelfBypassUnknown
		}
	}
	return result, nil
}

// fixedLabelsQuery asks for each fixed label by name, with variables only.
func fixedLabelsQuery() string {
	var decl, sel strings.Builder
	for i := range FixedLabels() {
		fmt.Fprintf(&decl, ", $l%d: String!", i)
		fmt.Fprintf(&sel, " l%d: label(name: $l%d) { id name }", i, i)
	}
	return "query($owner: String!, $name: String!" + decl.String() + ") { repository(owner: $owner, name: $name) { nameWithOwner" + sel.String() + " } }"
}

func (g *GitHub) FixedLabelIDs(ctx context.Context) (map[string]string, error) {
	vars := map[string]any{"owner": g.repo.Owner, "name": g.repo.Name}
	for i, l := range FixedLabels() {
		vars[fmt.Sprintf("l%d", i)] = l
	}
	data, _, err := g.gqlQuery(ctx, fixedLabelsQuery(), vars)
	if err != nil {
		return nil, err
	}
	var d struct {
		Repository map[string]json.RawMessage `json:"repository"`
	}
	if err := json.Unmarshal(data, &d); err != nil || d.Repository == nil {
		return nil, oddFacts("the labels answer is not the expected shape")
	}
	var full string
	if json.Unmarshal(d.Repository["nameWithOwner"], &full) != nil || full == "" {
		return nil, oddFacts("no repository name")
	}
	if !g.sameRepo(full) {
		return nil, movedError("the labels read", full)
	}
	out := map[string]string{}
	seen := map[string]bool{}
	for i, l := range FixedLabels() {
		var lab *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(d.Repository[fmt.Sprintf("l%d", i)], &lab); err != nil || lab == nil || lab.ID == "" || !asciiEqualFold(lab.Name, l) {
			return nil, oddFacts("a fixed label is missing on the host")
		}
		if seen[lab.ID] {
			return nil, oddFacts("two fixed labels have one id")
		}
		seen[lab.ID] = true
		out[l] = lab.ID
	}
	return out, nil
}
