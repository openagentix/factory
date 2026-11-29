package githost

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAcceptToken = "test-accept-not-real"
	srvPageSize     = 2 // small, so every list in the suite is paged
)

// ghServer is a small stateful stand-in for the GitHub REST API. It answers
// with the same JSON shapes GitHub uses. It is test code only.
type ghServer struct {
	t     *testing.T
	mu    sync.Mutex
	srv   *httptest.Server
	git   gitFixture
	clock *testClock

	items       map[int]*srvItem
	next        int
	nextComment int64
	statuses    map[string]map[string]any
	protected   bool
	perms       map[string]string
	permCalls   int
	// defBranch is the default branch the server reports. Empty means main.
	defBranch string
	// isFork makes the repository a fork: its own pull requests say fork true.
	isFork    bool
	nextEvent int64

	// dateMode controls the Date header: "" is the host clock, "none" sends
	// no header, any other text is sent as it is.
	dateMode string
	// failList makes every comment list answer 500.
	failList bool
	// hidden lists comment ids the comment list leaves out.
	hidden map[int64]bool

	// kinds maps a login to its GraphQL type name. Default User.
	kinds map[string]string
	// gqlRequests holds the raw body of every GraphQL request.
	gqlRequests []string
	// gqlCap cuts the labels (first) and the timeline (last) of a GraphQL
	// answer to this many items and says there are more. 0 means no cut.
	gqlCap int
	// labelIDs maps a label name in ASCII lower case to its node id.
	labelIDs   map[string]string
	labelNames map[string]string // node id -> the name now
	// repoVisibility and repoPush are what the repository read says.
	repoVisibility string
	repoAccess     *Access
	// rules is what the active rules read answers with; nil means 404.
	rules []any
	// rulesets maps a ruleset id to what the read of that ruleset answers; a
	// ruleset not listed answers 404.
	rulesets map[int]map[string]any
	// protection is the body the protection read answers with, and
	// protectionStatus its status (0 means 200).
	protection       map[string]any
	protectionStatus int
	// users maps a login to its user record; a login not listed is 404.
	users map[string]map[string]any

	// Requests that used a token for something it must not do.
	mergesByPropose int
	requests        []string
}

type srvItem struct {
	number       int
	id           int64
	title, body  string
	state        string
	labels       []string
	login, assoc string
	comments     []map[string]any
	events       []map[string]any
	pr           bool
	head, base   string
	draft        bool
	merged       bool
	mergedBy     string
	parent       int
	headRepo     string
	created      time.Time
	lastEdited   string // "" = never edited
	parentRepo   string // "" means the same repository
}

func loginFor(auth string) string {
	switch auth {
	case "Bearer " + testToken:
		return "factory-bot"
	case "Bearer " + testAcceptToken:
		return "repo-owner"
	}
	return ""
}

func newGHServer(t *testing.T, git gitFixture, clock *testClock, fx Fixture) *ghServer {
	s := &ghServer{t: t, git: git, clock: clock, items: map[int]*srvItem{}, statuses: map[string]map[string]any{}, perms: map[string]string{},
		kinds: map[string]string{}, users: map[string]map[string]any{}, labelIDs: map[string]string{}, labelNames: map[string]string{}}
	for _, l := range FixedLabels() {
		s.labelID(l)
	}
	for k, v := range fx.Permissions {
		s.perms[k] = v
	}
	for _, fi := range fx.Issues {
		it := s.newItem(fi.Title, fi.Body, fi.Author, fi.Association)
		for _, l := range fi.Labels {
			s.setLabel(it, l, fi.Author, true)
		}
		for _, c := range fi.Comments {
			s.addComment(it, c.Author, c.Association, c.Body)
		}
	}
	mux := http.NewServeMux()
	const R = "/repos/{owner}/{repo}"
	h := func(pattern string, f func(w http.ResponseWriter, r *http.Request, login string)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.requests = append(s.requests, r.Method+" "+r.URL.Path)
			switch s.dateMode {
			case "":
				w.Header().Set("Date", s.clock.Now().UTC().Format(http.TimeFormat))
			case "none":
				w.Header()["Date"] = nil // a nil entry stops the server adding its own
			default:
				w.Header().Set("Date", s.dateMode)
			}
			login := loginFor(r.Header.Get("Authorization"))
			if login == "" {
				writeJSON(w, 401, map[string]any{"message": "Bad credentials"})
				return
			}
			f(w, r, login)
		})
	}
	h("GET /user", func(w http.ResponseWriter, r *http.Request, login string) {
		writeJSON(w, 200, map[string]any{"login": login, "id": srvUserID(login)})
	})
	h("GET "+R, func(w http.ResponseWriter, r *http.Request, _ string) {
		m := map[string]any{"default_branch": s.defaultName(), "full_name": "demo/demo"}
		if s.repoVisibility != "" {
			m["visibility"] = s.repoVisibility
			m["private"] = s.repoVisibility != "public"
		}
		if s.repoAccess != nil {
			m["permissions"] = map[string]any{"admin": s.repoAccess.Admin, "maintain": s.repoAccess.Maintain, "push": s.repoAccess.Push, "triage": s.repoAccess.Push, "pull": true}
		}
		writeJSON(w, 200, m)
	})
	h("GET /users/{user}", func(w http.ResponseWriter, r *http.Request, _ string) {
		var u map[string]any
		ok := false
		for k, v := range s.users { // the host finds logins in any ASCII letter case
			if asciiEqualFold(k, r.PathValue("user")) {
				u, ok = v, true
			}
		}
		if !ok {
			writeJSON(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		writeJSON(w, 200, u)
	})
	h("GET "+R+"/branches/{branch}/protection", func(w http.ResponseWriter, r *http.Request, _ string) {
		if s.protection == nil && s.protectionStatus == 0 {
			writeJSON(w, 404, map[string]any{"message": "Branch not protected"})
			return
		}
		if s.protectionStatus != 0 {
			writeJSON(w, s.protectionStatus, map[string]any{"message": "Not Found"})
			return
		}
		writeJSON(w, 200, s.protection)
	})
	h("GET "+R+"/rules/branches/{branch}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if s.rules == nil {
			writeJSON(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		s.paginate(w, r, s.rules)
	})
	h("GET "+R+"/rulesets/{id}", func(w http.ResponseWriter, r *http.Request, _ string) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		rs, ok := s.rulesets[id]
		if !ok {
			writeJSON(w, 404, map[string]any{"message": "Not Found"})
			return
		}
		writeJSON(w, 200, rs)
	})
	h("POST /graphql", s.graphql)
	h("GET "+R+"/branches/{branch}", func(w http.ResponseWriter, r *http.Request, _ string) {
		sha := s.git.head(r.PathValue("branch"))
		if sha == "" {
			writeJSON(w, 404, map[string]any{"message": "Branch not found"})
			return
		}
		writeJSON(w, 200, map[string]any{"name": r.PathValue("branch"), "protected": s.protected, "commit": map[string]any{"sha": sha}})
	})
	h("GET "+R+"/collaborators/{user}/permission", func(w http.ResponseWriter, r *http.Request, _ string) {
		s.permCalls++
		role := s.perms[r.PathValue("user")]
		if role == "" {
			role = "none"
		}
		legacy := map[string]string{"admin": "admin", "maintain": "write", "write": "write", "triage": "read", "read": "read", "none": "none"}[role]
		writeJSON(w, 200, map[string]any{"permission": legacy, "role_name": role, "user": map[string]any{"login": r.PathValue("user")}})
	})
	h("GET "+R+"/issues", s.listIssues)
	h("POST "+R+"/issues", func(w http.ResponseWriter, r *http.Request, login string) {
		var in struct{ Title, Body string }
		decode(r, &in)
		it := s.newItem(in.Title, in.Body, login, "NONE")
		writeJSON(w, 201, s.issueJSON(it))
	})
	h("GET "+R+"/issues/{n}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if it := s.find(w, r); it != nil {
			writeJSON(w, 200, s.issueJSON(it))
		}
	})
	h("GET "+R+"/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request, _ string) {
		if s.failList {
			writeJSON(w, 500, map[string]any{"message": "Server Error"})
			return
		}
		if it := s.find(w, r); it != nil {
			var all []any
			since := r.URL.Query().Get("since")
			for _, c := range it.comments {
				if s.hidden[c["id"].(int64)] {
					continue
				}
				if since == "" || c["updated_at"].(string) >= since {
					all = append(all, c)
				}
			}
			s.paginate(w, r, all)
		}
	})
	h("POST "+R+"/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request, login string) {
		if it := s.find(w, r); it != nil {
			var in struct{ Body string }
			decode(r, &in)
			writeJSON(w, 201, s.addComment(it, login, "NONE", in.Body))
		}
	})
	h("POST "+R+"/issues/{n}/labels", func(w http.ResponseWriter, r *http.Request, login string) {
		if it := s.find(w, r); it != nil {
			var in struct{ Labels []string }
			decode(r, &in)
			for _, l := range in.Labels {
				s.setLabel(it, l, login, true)
			}
			writeJSON(w, 200, s.issueJSON(it)["labels"])
		}
	})
	h("DELETE "+R+"/issues/{n}/labels/{label}", func(w http.ResponseWriter, r *http.Request, login string) {
		if it := s.find(w, r); it != nil {
			s.setLabel(it, r.PathValue("label"), login, false)
			writeJSON(w, 200, s.issueJSON(it)["labels"])
		}
	})
	h("GET "+R+"/issues/{n}/events", func(w http.ResponseWriter, r *http.Request, _ string) {
		if it := s.find(w, r); it != nil {
			all := []any{}
			for _, e := range it.events {
				all = append(all, e)
			}
			s.paginate(w, r, all)
		}
	})
	h("POST "+R+"/issues/{n}/sub_issues", func(w http.ResponseWriter, r *http.Request, _ string) {
		if it := s.find(w, r); it != nil {
			var in struct {
				SubIssueID int64 `json:"sub_issue_id"`
			}
			decode(r, &in)
			for _, c := range s.items {
				if c.id == in.SubIssueID {
					c.parent = it.number
					writeJSON(w, 201, s.issueJSON(it))
					return
				}
			}
			writeJSON(w, 404, map[string]any{"message": "Not Found"})
		}
	})
	h("GET "+R+"/pulls", func(w http.ResponseWriter, r *http.Request, _ string) {
		q := r.URL.Query()
		var out []any
		for _, it := range s.sorted() {
			if it.pr && (q.Get("state") == "all" || it.state == q.Get("state")) &&
				(q.Get("head") == "" || q.Get("head") == "demo:"+it.head) && (q.Get("base") == "" || q.Get("base") == it.base) {
				out = append(out, s.prJSON(it))
			}
		}
		s.paginate(w, r, out)
	})
	h("POST "+R+"/pulls", func(w http.ResponseWriter, r *http.Request, login string) {
		var in struct {
			Title, Body, Head, Base string
			Draft                   bool
		}
		decode(r, &in)
		if s.git.head(in.Head) == "" {
			writeJSON(w, 422, map[string]any{"message": "Validation Failed", "errors": []any{map[string]any{"message": "head branch does not exist"}}})
			return
		}
		if s.git.head(in.Base) == "" {
			writeJSON(w, 422, map[string]any{"message": "Validation Failed", "errors": []any{map[string]any{"message": "base branch does not exist"}}})
			return
		}
		it := s.newItem(in.Title, in.Body, login, "NONE")
		it.pr, it.head, it.base, it.draft = true, in.Head, in.Base, in.Draft
		it.headRepo = "demo/demo"
		writeJSON(w, 201, s.prJSON(it))
	})
	h("GET "+R+"/pulls/{n}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if it := s.find(w, r); it != nil && it.pr {
			writeJSON(w, 200, s.prJSON(it))
		} else if it != nil {
			writeJSON(w, 404, map[string]any{"message": "Not Found"})
		}
	})
	h("PATCH "+R+"/pulls/{n}", func(w http.ResponseWriter, r *http.Request, _ string) {
		if it := s.find(w, r); it != nil && it.pr {
			var in struct{ Title, Body string }
			decode(r, &in)
			it.title, it.body = in.Title, in.Body
			writeJSON(w, 200, s.prJSON(it))
		}
	})
	h("PUT "+R+"/pulls/{n}/merge", func(w http.ResponseWriter, r *http.Request, login string) {
		it := s.find(w, r)
		if it == nil || !it.pr {
			return
		}
		if login != "repo-owner" { // branch protection: only the accept user may update main
			s.mergesByPropose++
			writeJSON(w, 403, map[string]any{"message": "Protected branch rules not configured for this user"})
			return
		}
		var in struct {
			SHA         string `json:"sha"`
			MergeMethod string `json:"merge_method"`
		}
		decode(r, &in)
		head := s.git.head(it.head)
		if it.state != "open" || in.SHA != head {
			writeJSON(w, 409, map[string]any{"message": "Head branch was modified. Review and try the merge again."})
			return
		}
		runGit(s.t, s.git.bare, "update-ref", "refs/heads/"+it.base, head)
		it.merged, it.state, it.mergedBy = true, "closed", login
		writeJSON(w, 200, map[string]any{"merged": true, "sha": head})
	})
	h("POST "+R+"/statuses/{sha}", func(w http.ResponseWriter, r *http.Request, _ string) {
		var in map[string]any
		decode(r, &in)
		s.statuses[r.PathValue("sha")] = in
		writeJSON(w, 201, in)
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func (s *ghServer) defaultName() string {
	if s.defBranch == "" {
		return "main"
	}
	return s.defBranch
}

// setLabel adds or removes a label as actor and records the event, as GitHub
// does. Label names that differ only in ASCII letter case are one label. A
// repeat add (in any case) or a removal of a label that is not there does
// nothing and records no event. An empty actor writes an event with no actor.
func (s *ghServer) setLabel(it *srvItem, label, actor string, add bool) {
	s.setLabelID(it, label, actor, srvUserID(actor), add)
}

// setLabelID is setLabel with the numeric id of the actor given.
func (s *ghServer) setLabelID(it *srvItem, label, actor string, actorID int64, add bool) {
	has := hasLabelFold(it.labels, label)
	if has == add {
		return
	}
	if add {
		it.labels = append(it.labels, label)
	} else {
		var keep []string
		for _, l := range it.labels {
			if !asciiEqualFold(l, label) {
				keep = append(keep, l)
			}
		}
		it.labels = keep
	}
	s.nextEvent++
	kind := "labeled"
	if !add {
		kind = "unlabeled"
	}
	var who any
	if actor != "" {
		who = map[string]any{"login": actor, "id": actorID}
	}
	it.events = append(it.events, map[string]any{
		"id": s.nextEvent, "event": kind, "actor": who, "label": map[string]any{"name": s.labelNames[s.labelID(label)], "id": s.labelID(label)},
		"created_at": s.clock.Now().UTC().Format(time.RFC3339),
	})
}

func decode(r *http.Request, v any) { _ = json.NewDecoder(r.Body).Decode(v) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *ghServer) newItem(title, body, login, assoc string) *srvItem {
	s.next++
	it := &srvItem{number: s.next, id: int64(1000 + s.next), title: title, body: body, state: "open", login: login, assoc: assoc, created: s.clock.Now().UTC()}
	s.items[it.number] = it
	return it
}

func (s *ghServer) sorted() []*srvItem {
	var out []*srvItem
	for _, it := range s.items {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].number < out[j].number })
	return out
}

func (s *ghServer) find(w http.ResponseWriter, r *http.Request) *srvItem {
	n, _ := strconv.Atoi(r.PathValue("n"))
	it := s.items[n]
	if it == nil {
		writeJSON(w, 404, map[string]any{"message": "Not Found"})
	}
	return it
}

func (s *ghServer) addComment(it *srvItem, login, assoc, body string) map[string]any {
	s.nextComment++
	c := map[string]any{
		"id": s.nextComment, "body": body, "author_association": assoc,
		"user":       map[string]any{"login": login, "id": srvUserID(login)},
		"created_at": s.clock.Now().UTC().Format(time.RFC3339),
		"updated_at": s.clock.Now().UTC().Format(time.RFC3339),
	}
	it.comments = append(it.comments, c)
	return c
}

func (s *ghServer) issueJSON(it *srvItem) map[string]any {
	labels := []any{}
	for _, l := range it.labels {
		labels = append(labels, map[string]any{"name": l})
	}
	m := map[string]any{
		"number": it.number, "id": it.id, "title": it.title, "state": it.state, "labels": labels,
		"user": map[string]any{"login": it.login}, "author_association": it.assoc,
		"repository_url": "https://api.github.com/repos/demo/demo",
	}
	if it.body != "" {
		m["body"] = it.body // GitHub sends null for an empty body
	} else {
		m["body"] = nil
	}
	if it.pr {
		m["pull_request"] = map[string]any{"url": "x"}
	}
	return m
}

func (s *ghServer) prJSON(it *srvItem) map[string]any {
	state := it.state
	m := map[string]any{
		"number": it.number, "state": state, "title": it.title, "body": it.body, "draft": it.draft, "merged": it.merged,
		"html_url": "https://example.invalid/pull/" + strconv.Itoa(it.number),
		"user":     map[string]any{"login": it.login, "id": srvUserID(it.login)},
		"head": map[string]any{"ref": it.head, "sha": s.git.head(it.head),
			"repo": map[string]any{"full_name": it.headRepo, "fork": it.headRepo != "demo/demo" || s.isFork}},
		"base": map[string]any{"ref": it.base},
	}
	if it.merged {
		m["merged_by"] = map[string]any{"login": it.mergedBy}
		m["merged_at"] = "2026-11-26T09:00:00Z"
	}
	return m
}

func (s *ghServer) listIssues(w http.ResponseWriter, r *http.Request, _ string) {
	want := r.URL.Query().Get("labels")
	var out []any
	for _, it := range s.sorted() {
		if st := r.URL.Query().Get("state"); st != "" && st != "all" && it.state != st {
			continue
		}
		if want == "" || contains("\n"+strings.Join(it.labels, "\n")+"\n", "\n"+want+"\n") {
			out = append(out, s.issueJSON(it))
		}
	}
	s.paginate(w, r, out)
}

func (s *ghServer) paginate(w http.ResponseWriter, r *http.Request, all []any) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	lo, hi := (page-1)*srvPageSize, page*srvPageSize
	if lo > len(all) {
		lo = len(all)
	}
	if hi > len(all) {
		hi = len(all)
	}
	if hi < len(all) {
		q := r.URL.Query()
		q.Set("page", strconv.Itoa(page+1))
		next := (&url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawQuery: q.Encode()}).String()
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next", <%s>; rel="last"`, next, next))
	}
	page2 := all[lo:hi]
	if page2 == nil {
		page2 = []any{}
	}
	writeJSON(w, 200, page2)
}

// srvUserID is a made-up numeric id for a login: the same login always gets
// the same id, and two logins never share one in these tests.
func srvUserID(login string) int64 {
	var n int64 = 4000
	for _, r := range login {
		n = (n*31 + int64(r)) % 1000000007
	}
	return n
}

// rename records a title change, as the host does: an event on the timeline.
func (s *ghServer) rename(it *srvItem, title string) {
	it.title = title
	s.nextEvent++
	it.events = append(it.events, map[string]any{
		"id": s.nextEvent, "event": "renamed", "actor": map[string]any{"login": it.login, "id": srvUserID(it.login)},
		"created_at": s.clock.Now().UTC().Format(time.RFC3339),
	})
}

func (s *ghServer) gqlActor(who any) any {
	m, ok := who.(map[string]any)
	if !ok {
		return nil
	}
	login, _ := m["login"].(string)
	kind := s.kinds[login]
	if kind == "" {
		kind = "User"
	}
	if kind == "Bot" { // the host spells a bot's login without the suffix
		login = strings.TrimSuffix(login, "[bot]")
	}
	return map[string]any{"__typename": kind, "login": login, "databaseId": m["id"]}
}

func (s *ghServer) gqlConn(nodes []any, tail bool) map[string]any {
	if nodes == nil {
		nodes = []any{}
	}
	total := len(nodes)
	cut := false
	if s.gqlCap > 0 && len(nodes) > s.gqlCap {
		cut = true
		if tail {
			nodes = nodes[len(nodes)-s.gqlCap:]
		} else {
			nodes = nodes[:s.gqlCap]
		}
	}
	info := map[string]any{"hasNextPage": cut && !tail, "hasPreviousPage": cut && tail}
	return map[string]any{"totalCount": total, "pageInfo": info, "nodes": nodes}
}

// graphql answers the one issue read of the factory with the shapes GitHub's
// GraphQL API uses. Like the real one, it answers 200 with an errors list for
// an issue that is not there.
func (s *ghServer) graphql(w http.ResponseWriter, r *http.Request, _ string) {
	raw, _ := io.ReadAll(r.Body)
	s.gqlRequests = append(s.gqlRequests, string(raw))
	var in struct {
		Query     string `json:"query"`
		Variables struct {
			Owner  string `json:"owner"`
			Name   string `json:"name"`
			Number int    `json:"number"`
		} `json:"variables"`
	}
	_ = json.Unmarshal(raw, &in)
	if strings.Contains(in.Query, "label(name") {
		var vars struct {
			Variables map[string]any `json:"variables"`
		}
		_ = json.Unmarshal(raw, &vars)
		repo := map[string]any{"nameWithOwner": "demo/demo"}
		for i := 0; i < len(FixedLabels()); i++ {
			name, _ := vars.Variables["l"+strconv.Itoa(i)].(string)
			if id, ok := s.labelIDs[asciiLower(name)]; ok {
				repo["l"+strconv.Itoa(i)] = map[string]any{"id": id, "name": s.labelName(id)}
			} else {
				repo["l"+strconv.Itoa(i)] = nil
			}
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"repository": repo}})
		return
	}
	it := s.items[in.Variables.Number]
	if in.Variables.Owner != "demo" || in.Variables.Name != "demo" || it == nil || it.pr {
		writeJSON(w, 200, map[string]any{
			"data":   map[string]any{"repository": map[string]any{"nameWithOwner": "demo/demo", "issue": nil}},
			"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "Could not resolve to an Issue with the number " + strconv.Itoa(in.Variables.Number) + "."}},
		})
		return
	}
	var labels, timeline []any
	for _, l := range it.labels {
		labels = append(labels, map[string]any{"id": s.labelID(l), "name": l})
	}
	for _, e := range it.events {
		at := e["created_at"]
		id := "EV_" + strconv.FormatInt(e["id"].(int64), 10)
		switch e["event"] {
		case "labeled", "unlabeled":
			var label any
			if lb, ok := e["label"].(map[string]any); ok {
				if name := s.labelNames[lb["id"].(string)]; name != "" && s.labelIDs[asciiLower(name)] == lb["id"] {
					label = map[string]any{"id": lb["id"], "name": name}
				}
			}
			t := "LabeledEvent"
			if e["event"] == "unlabeled" {
				t = "UnlabeledEvent"
			}
			timeline = append(timeline, map[string]any{"__typename": t, "id": id, "createdAt": at, "actor": s.gqlActor(e["actor"]), "label": label})
		case "renamed":
			timeline = append(timeline, map[string]any{"__typename": "RenamedTitleEvent", "id": id, "createdAt": at})
		}
	}
	var body any
	if it.body != "" {
		body = it.body
	} else {
		body = ""
	}
	var lastEdited any
	if it.lastEdited != "" {
		lastEdited = it.lastEdited
	}
	var parent any
	if it.parent != 0 {
		repo := it.parentRepo
		if repo == "" {
			repo = "demo/demo"
		}
		parent = map[string]any{"number": it.parent, "repository": map[string]any{"nameWithOwner": repo}}
	}
	state := "OPEN"
	if it.state == "closed" {
		state = "CLOSED"
	}
	issue := map[string]any{
		"number": it.number, "state": state, "title": it.title, "body": body,
		"createdAt": it.created.Format(time.RFC3339), "lastEditedAt": lastEdited,
		"repository": map[string]any{"nameWithOwner": "demo/demo"},
		"author":     s.gqlActor(map[string]any{"login": it.login, "id": srvUserID(it.login)}),
		"labels":     s.gqlConn(labels, false), "timelineItems": s.gqlConn(timeline, true), "parent": parent,
	}
	writeJSON(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"nameWithOwner": "demo/demo", "issue": issue}}})
}

// labelID is the node id of the label with this name. A new name gets a new id.
func (s *ghServer) labelID(name string) string {
	k := asciiLower(name)
	id, ok := s.labelIDs[k]
	if !ok {
		id = "LA_" + strconv.Itoa(len(s.labelIDs)+1)
		s.labelIDs[k] = id
		s.labelNames[id] = name
	}
	return id
}

// renameLabel gives a label another name. Its id stays, and the host shows the
// new name everywhere, in the events of the past too.
func (s *ghServer) renameLabel(oldName, newName string) {
	id := s.labelIDs[asciiLower(oldName)]
	delete(s.labelIDs, asciiLower(oldName))
	s.labelIDs[asciiLower(newName)] = id
	s.labelNames[id] = newName
	for _, it := range s.items {
		for i, l := range it.labels {
			if asciiEqualFold(l, oldName) {
				it.labels[i] = newName
			}
		}
		for _, e := range it.events {
			if lb, ok := e["label"].(map[string]any); ok && lb["id"] == id {
				lb["name"] = newName
			}
		}
	}
}

// labelName is the current name of the label with this id.
func (s *ghServer) labelName(id string) string { return s.labelNames[id] }

// deleteLabel takes a label off the repository and off every issue. The events
// stay, with no label.
func (s *ghServer) deleteLabel(name string) {
	delete(s.labelIDs, asciiLower(name))
	for _, it := range s.items {
		var keep []string
		for _, l := range it.labels {
			if !asciiEqualFold(l, name) {
				keep = append(keep, l)
			}
		}
		it.labels = keep
	}
}
