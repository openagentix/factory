package githost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// holdingServer answers no request until the test ends, like a remote that
// accepted the connection and then went silent.
func holdingServer(t *testing.T) (hostPort string) {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	return strings.TrimPrefix(srv.URL, "http://")
}

// processesWith lists the processes whose command line holds marker. It skips
// the test where pgrep is missing.
func processesWith(t *testing.T, marker string) []string {
	t.Helper()
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("pgrep is not installed")
	}
	out, _ := exec.Command("pgrep", "-f", marker).Output()
	return strings.Fields(string(out))
}

func waitNoProcesses(t *testing.T, marker string) {
	t.Helper()
	var left []string
	for i := 0; i < 40; i++ {
		if left = processesWith(t, marker); len(left) == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, pid := range left { // do not leave them for the next test
		_ = exec.Command("kill", "-9", pid).Run()
	}
	t.Fatalf("processes survived the time limit: %v", left)
}

func TestFetchBranchTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	fx := newGitFixture(t)
	tmpRoot := fetchTmp(t)
	hp := holdingServer(t)
	p, err := newPusher(hp, Repo{"o", "r"}, "", testToken, true)
	must(t, err)
	start := time.Now()
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: fx.base}, FetchLimits{MaxDuration: time.Second})
	if err == nil {
		f.Close()
		t.Fatal("fetch from a silent server succeeded")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("returned after %v, want close to the limit of 1s", d)
	}
	waitNoProcesses(t, hp)
	assertEmptyDir(t, tmpRoot)
}

func TestPushCancelKillsTheWholeProcessGroup(t *testing.T) {
	fx := newGitFixture(t)
	fetchTmp(t)
	hp := holdingServer(t)
	p, err := newPusher(hp, Repo{"o", "r"}, "", testToken, true)
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if err := p.push(ctx, fx.work, fx.c1, "factory/run-1", false); err == nil {
		t.Fatal("push to a silent server succeeded")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("returned after %v, want close to the limit of 1s", d)
	}
	waitNoProcesses(t, hp)
}
