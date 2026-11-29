package engine

import (
	"testing"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/githost"
)

var (
	alice   = githost.Identity{Login: "alice", ID: 1001}
	bob     = githost.Identity{Login: "bob", ID: 1002}
	factory = githost.Identity{Login: "factory-bot", ID: 9001}
)

func list(ids ...githost.Identity) []api.TrustedLogin {
	var out []api.TrustedLogin
	for _, i := range ids {
		out = append(out, api.TrustedLogin{Login: i.Login, ID: i.ID})
	}
	return out
}

func mustTrust(t *testing.T) *Trust {
	t.Helper()
	tr, err := NewTrust(list(alice, bob, factory), factory)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestTrustIsPerson(t *testing.T) {
	tr := mustTrust(t)
	user := githost.AccountUser
	cases := []struct {
		name  string
		actor githost.Identity
		kind  githost.AccountKind
		want  bool
	}{
		{"listed person", alice, user, true},
		{"login in another letter case", githost.Identity{Login: "ALICE", ID: 1001}, user, true},
		{"second person", bob, user, true},
		{"same login, other id", githost.Identity{Login: "alice", ID: 5555}, user, false},
		{"same id, other login", githost.Identity{Login: "mallory", ID: 1001}, user, false},
		{"listed id and login but a bot", alice, githost.AccountBot, false},
		{"listed id and login but an organization", alice, githost.AccountOrganization, false},
		{"kind not known", alice, 0, false},
		{"the factory's own account", factory, user, false},
		{"the factory's login with another id", githost.Identity{Login: "factory-bot", ID: 1}, user, false},
		{"unknown actor", githost.Identity{Login: "carol", ID: 4444}, user, false},
		{"id 0", githost.Identity{Login: "alice", ID: 0}, user, false},
		{"empty identity", githost.Identity{}, user, false},
		{"negative id", githost.Identity{Login: "alice", ID: -1001}, user, false},
		{"unicode look alike login", githost.Identity{Login: "alıce", ID: 1001}, user, false},
		{"login with a space", githost.Identity{Login: "alice ", ID: 1001}, user, false},
	}
	for _, c := range cases {
		if got := tr.IsPerson(c.actor, c.kind); got != c.want {
			t.Errorf("%s: IsPerson = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTrustIsFactory(t *testing.T) {
	tr := mustTrust(t)
	user := githost.AccountUser
	if !tr.IsFactory(factory, user) {
		t.Error("the factory's own account is not the factory")
	}
	if !tr.IsFactory(githost.Identity{Login: "Factory-Bot", ID: 9001}, user) {
		t.Error("letter case of the login must not matter")
	}
	for name, c := range map[string]struct {
		a githost.Identity
		k githost.AccountKind
	}{
		"person":         {alice, user},
		"other id":       {githost.Identity{Login: "factory-bot", ID: 9002}, user},
		"other login":    {githost.Identity{Login: "other", ID: 9001}, user},
		"bot of that id": {factory, githost.AccountBot},
		"id 0":           {githost.Identity{Login: "factory-bot"}, user},
		"empty":          {githost.Identity{}, user},
		"kind not known": {factory, 0},
	} {
		if tr.IsFactory(c.a, c.k) {
			t.Errorf("%s counted as the factory", name)
		}
	}
}

func TestTrustNilSaysNo(t *testing.T) {
	var tr *Trust
	if tr.IsPerson(alice, githost.AccountUser) || tr.IsFactory(factory, githost.AccountUser) {
		t.Fatal("a nil Trust said yes")
	}
	if len(tr.Identities()) != 0 {
		t.Fatal("a nil Trust has identities")
	}
}

func TestTrustIdentitiesAreTheWholeListAndACopy(t *testing.T) {
	tr := mustTrust(t)
	got := tr.Identities()
	if len(got) != 3 || got[0] != alice || got[1] != bob || got[2] != factory {
		t.Fatalf("got %v", got)
	}
	got[0].ID = 7
	if tr.Identities()[0] != alice {
		t.Fatal("the list can be changed from outside")
	}
	if tr.Self() != factory {
		t.Fatalf("self = %v", tr.Self())
	}
}

func TestNewTrustRefuses(t *testing.T) {
	cases := map[string]struct {
		logins []api.TrustedLogin
		self   githost.Identity
	}{
		"empty list":                {nil, factory},
		"self not listed":           {list(alice, bob), factory},
		"self listed by id only":    {[]api.TrustedLogin{{Login: "other", ID: 9001}, {Login: "alice", ID: 1001}}, factory},
		"self listed by login only": {[]api.TrustedLogin{{Login: "factory-bot", ID: 5}}, factory},
		"self id 0":                 {list(alice, githost.Identity{Login: "factory-bot"}), githost.Identity{Login: "factory-bot"}},
		"self no login":             {list(alice, githost.Identity{ID: 9001}), githost.Identity{ID: 9001}},
		"entry id 0":                {[]api.TrustedLogin{{Login: "alice", ID: 0}, {Login: "factory-bot", ID: 9001}}, factory},
		"entry no login":            {[]api.TrustedLogin{{Login: "", ID: 3}, {Login: "factory-bot", ID: 9001}}, factory},
		"duplicate login":           {[]api.TrustedLogin{{Login: "alice", ID: 1}, {Login: "ALICE", ID: 2}, {Login: "factory-bot", ID: 9001}}, factory},
		"duplicate id":              {[]api.TrustedLogin{{Login: "alice", ID: 1}, {Login: "bob", ID: 1}, {Login: "factory-bot", ID: 9001}}, factory},
	}
	for name, c := range cases {
		if tr, err := NewTrust(c.logins, c.self); err == nil || tr != nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A list that holds only the factory is allowed: no person acts.
	tr, err := NewTrust(list(factory), factory)
	if err != nil {
		t.Fatal(err)
	}
	if tr.IsPerson(factory, githost.AccountUser) {
		t.Fatal("the factory became a person")
	}
}
