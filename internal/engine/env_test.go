package engine

import (
	"context"
	"errors"
	"fmt"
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
	// frozen stops the clock, so several host events share one second.
	frozen bool
}

func (c *stepClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.frozen {
		c.t = c.t.Add(10 * time.Second)
	}
	return c.t
}

func (c *stepClock) freeze(on bool) {
	c.mu.Lock()
	c.frozen = on
	c.mu.Unlock()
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

// storePaths remembers where each test store lives, so a test can read the
// bytes of the database file.
var storePaths sync.Map

func newStore(t *testing.T) store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "oxf.db")
	s, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	storePaths.Store(s, path)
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

// testToken is the made-up token the failing fakes put in their errors. A
// code, an error, a comment or a report that holds it, or the text the host
// gave with it, leaks host text.
const testToken = "ghp_TESTONLY0123456789abcdefghijklmnopqrstuv"

var errBoom = errors.New("boom: secret host text " + testToken)

// leaks reports whether the printed form of any part holds the token or the
// host's error text.
func leaks(parts ...any) bool {
	for _, p := range parts {
		s := fmt.Sprintf("%+v", p)
		if err, ok := p.(error); ok && err != nil {
			s = err.Error()
		}
		if strings.Contains(s, testToken) || strings.Contains(s, "secret host text") {
			return true
		}
	}
	return false
}

func noSecrets(t *testing.T, parts ...any) {
	t.Helper()
	if leaks(parts...) {
		t.Errorf("the token or host text appears in %+v", parts)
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
