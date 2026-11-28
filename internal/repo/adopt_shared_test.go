package repo

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

// Two histories are built once for the whole test binary, because making them
// takes a while. Tests only read them: AdoptMirror never writes its source.
var (
	sharedMu   sync.Mutex
	sharedDirs []string
	bigOnce    sync.Once
	bigHist    *sharedHistory
	deltaOnce  sync.Once
	deltaHist  *sharedHistory
)

type sharedHistory struct {
	src    *testRepo
	head   string
	commit []string
}

func cleanupShared() {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	for _, d := range sharedDirs {
		_ = os.RemoveAll(d)
	}
}

// sharedRepo makes a trusted bare repository and a work tree in directories
// that live until the end of the test binary.
func sharedRepo(t *testing.T) *testRepo {
	t.Helper()
	root, err := os.MkdirTemp("", "oxf-repotest-")
	if err != nil {
		t.Fatal(err)
	}
	sharedMu.Lock()
	sharedDirs = append(sharedDirs, root)
	sharedMu.Unlock()
	r := &testRepo{t: t, dir: filepath.Join(root, "repo.git"), wt: filepath.Join(root, "wt"), index: filepath.Join(root, "index")}
	if err := os.MkdirAll(r.wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Init(r.dir); err != nil {
		t.Fatal(err)
	}
	return r
}

// bigHistory is a realistic history: three commits of 200 new files of 4 KB of
// random bytes each. Its pack is far larger than a pipe buffer.
func bigHistory(t *testing.T) *sharedHistory {
	t.Helper()
	bigOnce.Do(func() {
		r := sharedRepo(t)
		h := &sharedHistory{src: r}
		for c := 0; c < 3; c++ {
			for i := 0; i < 200; i++ {
				b := make([]byte, 4096)
				_, _ = rand.Read(b)
				r.write("dir"+strconv.Itoa(i%10)+"/f"+strconv.Itoa(c)+"-"+strconv.Itoa(i)+".bin", string(b))
			}
			h.commit = append(h.commit, r.commit("commit "+strconv.Itoa(c)))
		}
		h.head = h.commit[len(h.commit)-1]
		bigHist = h
	})
	if bigHist == nil {
		t.Fatal("the shared history could not be built")
	}
	return bigHist
}

// deltaHistory is one random file of 4 MiB, committed 30 times with one byte
// changed, and repacked so that git stores each version as a small delta. The
// source is about 4 MiB. Written out as loose objects it would be 120 MiB.
func deltaHistory(t *testing.T) *sharedHistory {
	t.Helper()
	deltaOnce.Do(func() {
		r := sharedRepo(t)
		h := &sharedHistory{src: r}
		b := make([]byte, 4<<20)
		_, _ = rand.Read(b)
		for c := 0; c < 30; c++ {
			b[c*1000]++
			r.write("big.bin", string(b))
			h.commit = append(h.commit, r.commit("version "+strconv.Itoa(c)))
		}
		h.head = h.commit[len(h.commit)-1]
		r.git("repack", "-adqn", "--window=50", "--depth=50")
		deltaHist = h
	})
	if deltaHist == nil {
		t.Fatal("the shared delta history could not be built")
	}
	return deltaHist
}

// treeSize adds the sizes of all regular files below dir.
func treeSize(dir string) int64 {
	var n int64
	_ = filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return nil
	})
	return n
}
