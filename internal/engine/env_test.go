package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/store"
	"github.com/openagentix/factory/internal/store/sqlite"
)

// stepClock gives each call a time ten seconds after the one before, so every
// host event has its own second.
type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *stepClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(10 * time.Second)
	return c.t
}

const defaultCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// newHost is a fake host with made-up people: alice 1001 and bob 1002 may
// write, and the factory's own account is factory-bot 9001.
func newHost(t *testing.T) *githost.Fake {
	t.Helper()
	clock := &stepClock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	h := githost.NewFake(githost.Fixture{
		DefaultBranch: "main", DefaultCommit: defaultCommit,
		FactoryLogin: "factory-bot", AcceptLogin: "repo-owner",
		Permissions: map[string]string{"alice": "write", "bob": "write", "factory-bot": "write", "repo-owner": "admin"},
	}, clock.now)
	h.SetUserID("factory-bot", 9001)
	h.SetUserID("alice", 1001)
	h.SetUserID("bob", 1002)
	h.SetUserID("mallory", 6666)
	return h
}

func newStore(t *testing.T) store.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "oxf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// storeLabels stores the ids the host has now, as setup does.
func storeLabels(t *testing.T, s store.Store, h *githost.Fake) map[string]string {
	t.Helper()
	ids, err := h.FixedLabelIDs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetFixedLabelIDs(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func noSecrets(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if strings.ContainsAny(s, " \n") && len(s) > 40 {
			t.Errorf("a code or error looks like host text: %q", s)
		}
	}
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
