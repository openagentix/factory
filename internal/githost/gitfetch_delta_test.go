package githost

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

var (
	deltaOnce sync.Once
	deltaDir  string
	deltaBare string
	deltaHead string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if deltaDir != "" {
		_ = os.RemoveAll(deltaDir)
	}
	os.Exit(code)
}

// deltaRemote is a bare remote with one random file of 4 MiB committed 30
// times with one byte changed and repacked into deltas. It is built once for
// the whole test binary. Its pack is about 4 MiB. As loose objects it would be
// about 120 MiB.
func deltaRemote(t *testing.T) (bare, head string) {
	t.Helper()
	deltaOnce.Do(func() {
		root, err := os.MkdirTemp("", "oxf-githosttest-")
		must(t, err)
		deltaDir = root
		deltaBare = filepath.Join(root, "remote.git")
		work := filepath.Join(root, "work")
		runGit(t, root, "init", "--bare", "-b", "main", deltaBare)
		runGit(t, root, "init", "-b", "main", work)
		b := make([]byte, 4<<20)
		_, _ = rand.Read(b)
		for c := 0; c < 30; c++ {
			b[c*1000]++
			must(t, os.WriteFile(filepath.Join(work, "big.bin"), b, 0o644))
			runGit(t, work, "add", "-A")
			runGit(t, work, "commit", "-m", sprintf("v%d", c))
		}
		deltaHead = runGit(t, work, "rev-parse", "HEAD")
		runGit(t, work, "push", deltaBare, deltaHead+":refs/heads/main")
		runGit(t, deltaBare, "repack", "-adqn", "--window=50", "--depth=50")
	})
	if deltaHead == "" {
		t.Fatal("the delta remote could not be built")
	}
	return deltaBare, deltaHead
}

// The temporary repository of a fetch keeps the pack as a pack, so the bytes
// on disk are about the size of the pack, and the limit applies to them.
func TestFetchBranchOfADeltaHeavyHistoryStaysWithinTheLimit(t *testing.T) {
	bare, head := deltaRemote(t)
	tmpRoot := fetchTmp(t)
	p, err := newPusher("github.com", Repo{"demo", "demo"}, "", testToken, false)
	must(t, err)
	toBare(p, bare)
	const limit = 8 << 20
	f, err := p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: head}, FetchLimits{MaxBytes: limit})
	must(t, err)
	if n := dirSize(f.GitDir()); n > limit {
		t.Fatalf("the temporary repository is %d bytes, over the limit of %d", n, limit)
	}
	f.Close()
	assertEmptyDir(t, tmpRoot)

	// 2 MiB is below the pack: it is stopped, and nothing is left.
	f, err = p.fetchBranch(context.Background(), DefaultBranchInfo{Name: "main", Commit: head}, FetchLimits{MaxBytes: 2 << 20})
	var big *FetchTooBigError
	if !errors.As(err, &big) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("err = %v, want *FetchTooBigError", err)
	}
	assertEmptyDir(t, tmpRoot)
}
