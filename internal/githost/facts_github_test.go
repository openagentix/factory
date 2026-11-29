package githost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type m = map[string]any

func gqlActorJSON(login string, id any) m {
	return m{"__typename": "User", "login": login, "databaseId": id}
}

// baseIssue is a whole, good answer for issue 7. Tests change a copy.
func baseIssue() m {
	return m{"data": m{"repository": m{"nameWithOwner": "demo/demo", "issue": m{
		"number": 7, "state": "OPEN", "title": "T", "body": "B",
		"createdAt": "2026-11-26T09:00:00Z", "lastEditedAt": nil,
		"repository": m{"nameWithOwner": "demo/demo"},
		"author":     gqlActorJSON("repo-owner", 4001),
		"labels":     m{"totalCount": 1, "pageInfo": m{"hasNextPage": false}, "nodes": []any{m{"id": "LA_1", "name": LabelReady}}},
		"parent":     nil,
		"timelineItems": m{"totalCount": 2, "pageInfo": m{"hasPreviousPage": false}, "nodes": []any{
			m{"__typename": "LabeledEvent", "id": "E1", "createdAt": "2026-11-26T09:00:01Z", "actor": gqlActorJSON("alice", 1001), "label": m{"id": "LA_1", "name": LabelReady}},
			m{"__typename": "RenamedTitleEvent", "id": "E2", "createdAt": "2026-11-26T09:00:02Z"},
		}},
	}}}}
}

func issueOf(a m) m { return a["data"].(m)["repository"].(m)["issue"].(m) }

func deepCopy(a m) m {
	b, _ := json.Marshal(a)
	var out m
	_ = json.Unmarshal(b, &out)
	return out
}

func serveGQL(t *testing.T, answer func() (int, m)) *GitHub {
	t.Helper()
	g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) {
		status, body := answer()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	})
	return g
}

func TestIssueFactsReadsAWholeAnswer_GitHub(t *testing.T) {
	g := serveGQL(t, func() (int, m) { return 200, baseIssue() })
	f, err := g.IssueFacts(context.Background(), 7)
	must(t, err)
	if f.Number != 7 || f.Title != "T" || f.Body != "B" || f.Author != (Identity{"repo-owner", 4001}) || !f.Complete {
		t.Fatalf("facts = %+v", f)
	}
	if !f.TitleChanged || f.TitleChangedAt.Format("15:04:05") != "09:00:02" || f.BodyEdited || len(f.LabelEvents) != 1 {
		t.Fatalf("facts = %+v", f)
	}
}

// Every one of these answers is bad in one way. None may give facts.
func TestIssueFactsRefusesEveryBadAnswer_GitHub(t *testing.T) {
	cases := map[string]func(a m){
		"errors with data":                func(a m) { a["errors"] = []any{m{"type": "FORBIDDEN", "message": "x"}} },
		"data is null":                    func(a m) { a["data"] = nil },
		"no repository":                   func(a m) { a["data"] = m{"repository": nil} },
		"labels cut":                      func(a m) { issueOf(a)["labels"].(m)["pageInfo"] = m{"hasNextPage": true} },
		"timeline page info missing":      func(a m) { issueOf(a)["timelineItems"].(m)["pageInfo"] = m{} },
		"timeline total is more, not cut": func(a m) { issueOf(a)["timelineItems"].(m)["totalCount"] = 3 },
		"timeline cut, total is not more": func(a m) {
			issueOf(a)["timelineItems"].(m)["pageInfo"] = m{"hasPreviousPage": true}
		},
		"labels empty name": func(a m) { issueOf(a)["labels"].(m)["nodes"] = []any{m{"id": "LA_1", "name": ""}} },
		"labels no id":      func(a m) { issueOf(a)["labels"].(m)["nodes"] = []any{m{"name": "x"}} },
		"label event no id": func(a m) { issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["label"] = m{"name": "x"} },
		"label event empty name": func(a m) {
			issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["label"] = m{"id": "LA_1", "name": ""}
		},
		"creation far ahead of the host": func(a m) { issueOf(a)["createdAt"] = "2099-01-01T00:00:00Z" },
		"edit far ahead of the host":     func(a m) { issueOf(a)["lastEditedAt"] = "2099-01-01T00:00:00Z" },
		"event far ahead of the host": func(a m) {
			issueOf(a)["timelineItems"].(m)["nodes"].([]any)[1].(m)["createdAt"] = "2099-01-01T00:00:00Z"
		},
		"labels page info missing": func(a m) { issueOf(a)["labels"].(m)["pageInfo"] = nil },
		"labels total is more":     func(a m) { issueOf(a)["labels"].(m)["totalCount"] = 2 },
		"no totals":                func(a m) { delete(issueOf(a)["labels"].(m), "totalCount") },
		"no page info":             func(a m) { delete(issueOf(a)["timelineItems"].(m), "pageInfo") },
		"null timeline node":       func(a m) { issueOf(a)["timelineItems"].(m)["nodes"] = []any{nil, nil} },
		"null label node":          func(a m) { issueOf(a)["labels"].(m)["nodes"] = []any{nil} },
		"label with no name":       func(a m) { issueOf(a)["labels"].(m)["nodes"] = []any{m{}} },
		"labels is null":           func(a m) { issueOf(a)["labels"] = nil },
		"timeline is null":         func(a m) { issueOf(a)["timelineItems"] = nil },
		"actor with no id":         func(a m) { delete(issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["actor"].(m), "databaseId") },
		"actor id zero":            func(a m) { issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["actor"].(m)["databaseId"] = 0 },
		"actor with a bad login":   func(a m) { issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["actor"].(m)["login"] = "a b" },
		"actor of a strange kind": func(a m) {
			issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["actor"].(m)["__typename"] = "Mannequin"
		},
		"event with no time":    func(a m) { delete(issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m), "createdAt") },
		"event with a bad time": func(a m) { issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["createdAt"] = "yesterday" },
		"event with no id":      func(a m) { issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["id"] = "" },
		"events out of order": func(a m) {
			issueOf(a)["timelineItems"].(m)["nodes"].([]any)[1].(m)["createdAt"] = "2026-11-26T09:00:00Z"
		},
		"event id twice": func(a m) { issueOf(a)["timelineItems"].(m)["nodes"].([]any)[1].(m)["id"] = "E1" },
		"a kind not asked for": func(a m) {
			issueOf(a)["timelineItems"].(m)["nodes"].([]any)[1].(m)["__typename"] = "ClosedEvent"
		},
		"author is null":        func(a m) { issueOf(a)["author"] = nil },
		"author with no id":     func(a m) { delete(issueOf(a)["author"].(m), "databaseId") },
		"body is null":          func(a m) { issueOf(a)["body"] = nil },
		"title is null":         func(a m) { issueOf(a)["title"] = nil },
		"no creation time":      func(a m) { delete(issueOf(a), "createdAt") },
		"creation is not time":  func(a m) { issueOf(a)["createdAt"] = "" },
		"edit is not a time":    func(a m) { issueOf(a)["lastEditedAt"] = "later" },
		"edit before creation":  func(a m) { issueOf(a)["lastEditedAt"] = "2026-11-26T08:00:00Z" },
		"state unknown":         func(a m) { issueOf(a)["state"] = "MERGED" },
		"no state":              func(a m) { delete(issueOf(a), "state") },
		"another number":        func(a m) { issueOf(a)["number"] = 8 },
		"no issue repository":   func(a m) { delete(issueOf(a), "repository") },
		"parent without number": func(a m) { issueOf(a)["parent"] = m{"number": 0, "repository": m{"nameWithOwner": "demo/demo"}} },
		"parent without repository": func(a m) {
			issueOf(a)["parent"] = m{"number": 1, "repository": nil}
		},
		"parent with a bad repository": func(a m) {
			issueOf(a)["parent"] = m{"number": 1, "repository": m{"nameWithOwner": "demo"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			a := deepCopy(baseIssue())
			mutate(a)
			g := serveGQL(t, func() (int, m) { return 200, a })
			f, err := g.IssueFacts(context.Background(), 7)
			if err == nil || f.Complete || f.Number != 0 {
				t.Fatalf("facts = %+v, err = %v, want an error and no facts", f, err)
			}
		})
	}
}

func TestIssueFactsErrorTypes_GitHub(t *testing.T) {
	ctx := context.Background()
	cutErr := func(a m) m {
		a = deepCopy(a)
		issueOf(a)["labels"].(m)["pageInfo"] = m{"hasNextPage": true}
		return a
	}
	var tr *TruncatedError
	if _, err := serveGQL(t, func() (int, m) { return 200, cutErr(baseIssue()) }).IssueFacts(ctx, 7); !errors.As(err, &tr) {
		t.Errorf("a cut list: %v", err)
	}
	a := deepCopy(baseIssue())
	a["data"].(m)["repository"].(m)["nameWithOwner"] = "other/demo"
	if _, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(ctx, 7); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("another repository: %v", err)
	}
	a = deepCopy(baseIssue())
	issueOf(a)["repository"].(m)["nameWithOwner"] = "demo/renamed"
	if _, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(ctx, 7); !errors.Is(err, ErrRepositoryMoved) {
		t.Errorf("issue in another repository: %v", err)
	}
	a = m{"data": m{"repository": m{"nameWithOwner": "demo/demo", "issue": nil}}, "errors": []any{m{"type": "NOT_FOUND", "message": "Could not resolve"}}}
	if _, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("not found: %v", err)
	}
	a = m{"data": m{"repository": m{"nameWithOwner": "demo/demo", "issue": nil}}}
	if _, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("issue null with no error: %v", err)
	}
	a = m{"data": nil, "errors": []any{m{"type": "RATE_LIMITED", "message": "API rate limit exceeded"}}}
	var rl *RateLimitError
	if _, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(ctx, 7); !errors.As(err, &rl) {
		t.Errorf("rate limited in the body: %v", err)
	}
	// Not a 200: a 500, a 304, a 202 with a good body.
	for _, st := range []int{500, 304, 202} {
		if f, err := serveGQL(t, func() (int, m) { return st, baseIssue() }).IssueFacts(ctx, 7); err == nil || f.Complete {
			t.Errorf("status %d: %+v %v", st, f, err)
		}
	}
	// A 403 that says the limit is used up.
	g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(403)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	})
	if _, err := g.IssueFacts(ctx, 7); !errors.As(err, &rl) {
		t.Errorf("403 rate limit: %v", err)
	}
	// An answer that is not JSON, and an empty one.
	for _, body := range []string{"<html>", ""} {
		g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if f, err := g.IssueFacts(ctx, 7); err == nil || f.Complete {
			t.Errorf("body %q: %+v %v", body, f, err)
		}
	}
	if _, err := serveGQL(t, func() (int, m) { return 200, baseIssue() }).IssueFacts(ctx, 0); !errors.Is(err, ErrRefused) {
		t.Errorf("number 0: %v", err)
	}
}

func TestIssueFactsParentInAnotherRepositoryIsReturned_GitHub(t *testing.T) {
	a := deepCopy(baseIssue())
	issueOf(a)["parent"] = m{"number": 3, "repository": m{"nameWithOwner": "other/thing"}}
	f, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(context.Background(), 7)
	must(t, err)
	if f.Parent == nil || *f.Parent != (IssueRef{"other", "thing", 3}) || f.Parent.SameRepository(Repo{"demo", "demo"}) {
		t.Fatalf("parent = %+v", f.Parent)
	}
}

// Every label event is returned with its id and the name now. A look-alike
// name is not a factory label, and is not told from another label by name.
func TestIssueFactsReturnsEveryLabelEvent_GitHub(t *testing.T) {
	a := deepCopy(baseIssue())
	nodes := issueOf(a)["timelineItems"].(m)["nodes"].([]any)
	nodes = append(nodes, m{"__typename": "UnlabeledEvent", "id": "E3", "createdAt": "2026-11-26T09:00:03Z", "actor": gqlActorJSON("x", 1), "label": m{"id": "LA_9", "name": "bug"}},
		m{"__typename": "LabeledEvent", "id": "E4", "createdAt": "2026-11-26T09:00:04Z", "actor": gqlActorJSON("x", 1), "label": m{"id": "LA_8", "name": "factory:r\u0435ady"}}) // a look-alike
	issueOf(a)["timelineItems"].(m)["nodes"] = nodes
	issueOf(a)["timelineItems"].(m)["totalCount"] = len(nodes)
	f, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(context.Background(), 7)
	must(t, err)
	if len(f.LabelEvents) != 3 || f.LabelEvents[1].LabelID != "LA_9" || f.LabelEvents[1].Added || f.LabelEvents[2].LabelID != "LA_8" {
		t.Fatalf("events = %+v", f.LabelEvents)
	}
}

// A cut timeline is not an error: it is said, with the oldest time read. A
// cut answer holds exactly the window.
func TestIssueFactsCutTimelineIsSaid_GitHub(t *testing.T) {
	cut := func(n int) m {
		a := deepCopy(baseIssue())
		var nodes []any
		for i := 0; i < n; i++ {
			nodes = append(nodes, m{"__typename": "LabeledEvent", "id": fmt.Sprintf("E%d", i), "createdAt": "2026-11-26T09:00:01Z", "actor": gqlActorJSON("alice", 1001), "label": m{"id": "LA_9", "name": "bug"}})
		}
		issueOf(a)["timelineItems"] = m{"totalCount": 250, "pageInfo": m{"hasPreviousPage": true}, "nodes": nodes}
		return a
	}
	f, err := serveGQL(t, func() (int, m) { return 200, cut(timelineWindow) }).IssueFacts(context.Background(), 7)
	must(t, err)
	if !f.EventsCut || f.OldestEventAt.Format("15:04:05") != "09:00:01" || f.TitleChangeKnown || f.TitleChanged || !f.TitleChangedAt.Equal(f.OldestEventAt) || len(f.LabelEvents) != timelineWindow {
		t.Fatalf("facts = %+v", f)
	}
	for _, n := range []int{0, 1, timelineWindow - 1} {
		if f, err := serveGQL(t, func() (int, m) { return 200, cut(n) }).IssueFacts(context.Background(), 7); err == nil || f.Complete {
			t.Errorf("a cut answer with %d items: %+v %v", n, f, err)
		}
	}
}

// With no events at all and nothing cut, the times are the creation time.
func TestIssueFactsNoEventsGiveCreationTimes_GitHub(t *testing.T) {
	a := deepCopy(baseIssue())
	issueOf(a)["timelineItems"] = m{"totalCount": 0, "pageInfo": m{"hasPreviousPage": false}, "nodes": []any{}}
	f, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(context.Background(), 7)
	must(t, err)
	if f.OldestEventAt.IsZero() || !f.OldestEventAt.Equal(f.Created) || !f.TitleChangedAt.Equal(f.Created) || !f.TitleChangeKnown || f.EventsCut {
		t.Fatalf("facts = %+v", f)
	}
}

// A deleted user and a deleted label leave events that are returned, marked.
func TestIssueFactsUnknownActorAndLabel_GitHub(t *testing.T) {
	a := deepCopy(baseIssue())
	nodes := issueOf(a)["timelineItems"].(m)["nodes"].([]any)
	nodes[0].(m)["actor"] = nil
	nodes = append(nodes, m{"__typename": "UnlabeledEvent", "id": "E3", "createdAt": "2026-11-26T09:00:03Z", "actor": gqlActorJSON("x", 1), "label": nil})
	issueOf(a)["timelineItems"].(m)["nodes"] = nodes
	issueOf(a)["timelineItems"].(m)["totalCount"] = len(nodes)
	f, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(context.Background(), 7)
	must(t, err)
	if len(f.LabelEvents) != 2 {
		t.Fatalf("events = %+v", f.LabelEvents)
	}
	e0, e1 := f.LabelEvents[0], f.LabelEvents[1]
	if e0.ActorKnown || e0.Actor != (Identity{}) || e0.ActorKind != 0 || !e0.LabelKnown || e0.LabelID != "LA_1" {
		t.Errorf("unknown actor: %+v", e0)
	}
	if !e1.ActorKnown || e1.Actor.ID != 1 || e1.LabelKnown || e1.LabelID != "" || e1.Label != "" || e1.Added {
		t.Errorf("unknown label: %+v", e1)
	}
	// An actor that is there but has no numeric id still fails the read, and so
	// does a label that the issue carries now with no id.
	b := deepCopy(baseIssue())
	delete(issueOf(b)["timelineItems"].(m)["nodes"].([]any)[0].(m)["actor"].(m), "databaseId")
	if _, err := serveGQL(t, func() (int, m) { return 200, b }).IssueFacts(context.Background(), 7); err == nil {
		t.Error("an actor with no id was accepted")
	}
}

// The host's Date is needed to judge the times of the answer.
func TestIssueFactsNeedsTheDateOfTheAnswer_GitHub(t *testing.T) {
	g, _ := testGH(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Date"] = nil
		_ = json.NewEncoder(w).Encode(baseIssue())
	})
	if f, err := g.IssueFacts(context.Background(), 7); err == nil || f.Complete {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestFixedLabelIDsReadsOneAnswer_GitHub(t *testing.T) {
	ctx := context.Background()
	repo := func(mutate func(m)) *GitHub {
		r := m{"nameWithOwner": "demo/demo"}
		for i, l := range FixedLabels() {
			r[fmt.Sprintf("l%d", i)] = m{"id": fmt.Sprintf("LA_%d", i), "name": l}
		}
		if mutate != nil {
			mutate(r)
		}
		return serveGQL(t, func() (int, m) { return 200, m{"data": m{"repository": r}} })
	}
	ids, err := repo(nil).FixedLabelIDs(ctx)
	must(t, err)
	if len(ids) != len(FixedLabels()) || ids[LabelReady] == "" {
		t.Fatalf("ids = %v", ids)
	}
	for name, mutate := range map[string]func(r m){
		"one missing":        func(r m) { r["l2"] = nil },
		"no id":              func(r m) { r["l2"] = m{"name": FixedLabels()[2]} },
		"another name":       func(r m) { r["l2"] = m{"id": "LA_X", "name": "bug"} },
		"one id twice":       func(r m) { r["l3"] = m{"id": "LA_2", "name": FixedLabels()[3]} },
		"another repository": func(r m) { r["nameWithOwner"] = "other/demo" },
		"no name":            func(r m) { delete(r, "nameWithOwner") },
	} {
		if ids, err := repo(mutate).FixedLabelIDs(ctx); err == nil || ids != nil {
			t.Errorf("%s: %v %v", name, ids, err)
		}
	}
	// Variables only: the query holds no label name.
	for _, l := range FixedLabels() {
		if strings.Contains(fixedLabelsQuery(), l) {
			t.Errorf("the query holds %q", l)
		}
	}
}

func TestIssueFactsCanonicalLabelSpelling_GitHub(t *testing.T) {
	a := deepCopy(baseIssue())
	issueOf(a)["labels"].(m)["nodes"] = []any{m{"id": "LA_1", "name": "Factory:Ready"}}
	issueOf(a)["timelineItems"].(m)["nodes"].([]any)[0].(m)["label"] = m{"id": "LA_1", "name": "FACTORY:READY"}
	f, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(context.Background(), 7)
	must(t, err)
	if f.Labels[0].Name != "Factory:Ready" || f.LabelEvents[0].Label != "FACTORY:READY" || !f.HasLabel(LabelReady) || !f.HasLabelID("LA_1") {
		t.Fatalf("facts = %+v", f)
	}
}

// The request holds the query and variables only. The token is in the header,
// no text of the issue or repository is pasted into the query, and the
// enterprise base path is kept.
func TestIssueFactsRequest_GitHub(t *testing.T) {
	var path, auth, features string
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, features = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("GraphQL-Features")
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		raw, _ = io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(baseIssue())
	}))
	defer srv.Close()
	for base, want := range map[string]string{srv.URL: "/graphql", srv.URL + "/api/v3": "/api/graphql", srv.URL + "/x/api/v3/": "/x/api/graphql", srv.URL + "/ghe": "/ghe/graphql"} {
		g := newGitHubClient(t, base, "github.com", newTestClock().Now, false)
		if _, err := g.IssueFacts(context.Background(), 7); err != nil {
			t.Fatalf("base %s: %v", base, err)
		}
		if path != want {
			t.Errorf("base %s: path = %q, want %q", base, path, want)
		}
	}
	if auth != "Bearer "+testToken {
		t.Errorf("authorization = %q", auth)
	}
	if features == "" {
		t.Errorf("no GraphQL-Features header")
	}
	body := string(raw)
	if strings.Contains(body, testToken) {
		t.Error("the token is in the request body")
	}
	var in struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	must(t, json.Unmarshal(raw, &in))
	if in.Variables["owner"] != "demo" || in.Variables["name"] != "demo" || in.Variables["number"] != float64(7) {
		t.Errorf("variables = %v", in.Variables)
	}
	for _, lit := range []string{`"demo"`, "demo/", "7)", ": 7"} {
		if strings.Contains(in.Query, lit) {
			t.Errorf("the query holds the literal %q", lit)
		}
	}
}

// Host text in an error is cut and has no secret and no control character.
func TestIssueFactsErrorTextIsSafe_GitHub(t *testing.T) {
	msg := "line one\nline two " + testToken + strings.Repeat("x", 500)
	a := m{"data": nil, "errors": []any{m{"type": "BAD\nTYPE", "message": msg}}}
	_, err := serveGQL(t, func() (int, m) { return 200, a }).IssueFacts(context.Background(), 7)
	if err == nil {
		t.Fatal("no error")
	}
	text := err.Error()
	if strings.Contains(text, testToken) || strings.ContainsAny(text, "\n\r") || len(text) > 400 {
		t.Fatalf("error text = %q", text)
	}
}

func TestIssueFactsTooLargeAnswerIsCut_GitHub(t *testing.T) {
	g := serveGQL(t, func() (int, m) { return 200, baseIssue() })
	g.maxBytes = 100
	var tr *TruncatedError
	if f, err := g.IssueFacts(context.Background(), 7); !errors.As(err, &tr) || f.Complete {
		t.Fatalf("%+v %v", f, err)
	}
}
