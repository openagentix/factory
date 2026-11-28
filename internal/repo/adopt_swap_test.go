package repo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func packBytes(d *testRepo) int64 { return treeSize(filepath.Join(d.dir, "objects", "pack")) }

func (f *adoptFixture) commitPresent(oid string) bool { return f.has(oid) }

// The time limit lands after update-ref wrote the ref but before it exited.
// The mirror then names the commit, so the packs must stay and the call must
// not say that nothing changed.
func TestAdoptMirrorADeadlineAfterTheRefWasWrittenKeepsThePacks(t *testing.T) {
	f := newAdoptFixture(t)
	ctx := context.Background()
	orig := os.Getenv("PATH")
	gitWrapper(t, `if [ "$SUB" = update-ref ]; then "$REAL" "$@"; sleep 30; exit 0; fi`)
	err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c2, ZeroID, Limits{MaxDuration: 3 * time.Second})
	t.Setenv("PATH", orig)
	if err != nil {
		t.Fatalf("the ref was written, but err = %v", err)
	}
	if got, err := f.dstRepo.MirrorHead(ctx); err != nil || got != f.c2 {
		t.Fatalf("MirrorHead = %q, %v; want %s", got, err, f.c2)
	}
	if !f.commitPresent(f.c2) || !f.commitPresent(f.c1) {
		t.Fatal("the objects of the mirror are gone")
	}
	if b, err := f.dstRepo.ReadFile(ctx, MirrorRef, "b.txt", 100); err != nil || string(b) != "two\n" {
		t.Fatalf("ReadFile = %q, %v", b, err)
	}
	// The next adopt, from the value that now stands, works.
	if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c1, f.c2, Limits{}); err != nil {
		t.Fatalf("next adopt: %v", err)
	}
}

// The time limit lands before update-ref wrote anything: nothing changed, and
// the packs that were moved in are taken out again.
func TestAdoptMirrorADeadlineBeforeTheRefWasWrittenRemovesThePacks(t *testing.T) {
	f := newAdoptFixture(t)
	ctx := context.Background()
	before := packBytes(f.dst)
	gitWrapper(t, `if [ "$SUB" = update-ref ]; then sleep 30; fi`)
	err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c2, ZeroID, Limits{MaxDuration: 3 * time.Second})
	var to *TimeoutError
	if !errors.As(err, &to) {
		t.Fatalf("err = %v, want *TimeoutError", err)
	}
	if got, err := f.dstRepo.MirrorHead(ctx); err != nil || got != ZeroID {
		t.Fatalf("MirrorHead = %q, %v", got, err)
	}
	if after := packBytes(f.dst); after != before {
		t.Fatalf("pack directory: %d bytes before, %d after", before, after)
	}
}

// The ref was written, and the read that follows fails too. The state is
// unknown, so the packs stay: a pack without a ref is harmless, a ref without
// its objects is not.
func TestAdoptMirrorWhenTheRefCannotBeReadAgainTheStateIsUnknownAndPacksStay(t *testing.T) {
	f := newAdoptFixture(t)
	ctx := context.Background()
	orig := os.Getenv("PATH")
	mark := filepath.Join(t.TempDir(), "written")
	gitWrapper(t, `case "$SUB" in
update-ref) "$REAL" "$@"; : > '`+mark+`'; sleep 30; exit 0;;
rev-parse) if [ -e '`+mark+`' ]; then exit 9; fi;;
esac`)
	err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c2, ZeroID, Limits{MaxDuration: 3 * time.Second})
	t.Setenv("PATH", orig)
	var unknown *RefStateUnknownError
	if !errors.As(err, &unknown) {
		t.Fatalf("err = %v, want *RefStateUnknownError", err)
	}
	var conflict *RefConflictError
	if errors.As(err, &conflict) {
		t.Fatalf("a failed read was reported as a conflict: %v", err)
	}
	if !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("the text does not say the state is unknown: %v", err)
	}
	if !f.commitPresent(f.c2) {
		t.Fatal("the packs were removed although the ref may name them")
	}
	if got, err := f.dstRepo.MirrorHead(ctx); err != nil || got != f.c2 {
		t.Fatalf("MirrorHead = %q, %v", got, err)
	}
}

// Every other caller of the ref update has the same hole.
func TestSetRefAFailedReadIsNeverReportedAsZeroOrAConflict(t *testing.T) {
	d := newTestRepo(t)
	d.write("a.txt", "x")
	c := d.commit("one")
	r, err := Open(d.dir)
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Getenv("PATH")
	mark := filepath.Join(t.TempDir(), "written")
	gitWrapper(t, `case "$SUB" in
update-ref) "$REAL" "$@"; : > '`+mark+`'; sleep 30; exit 0;;
rev-parse) if [ -e '`+mark+`' ]; then exit 9; fi;;
esac`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = r.SetRef(ctx, "refs/heads/factory/x", c, ZeroID)
	t.Setenv("PATH", orig)
	var unknown *RefStateUnknownError
	if !errors.As(err, &unknown) {
		t.Fatalf("err = %v, want *RefStateUnknownError", err)
	}
	var conflict *RefConflictError
	if errors.As(err, &conflict) {
		t.Fatalf("reported as a conflict: %v", err)
	}
}

func TestSetRefADeadlineAfterTheWriteReportsTheTruth(t *testing.T) {
	d := newTestRepo(t)
	d.write("a.txt", "x")
	c := d.commit("one")
	r, err := Open(d.dir)
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Getenv("PATH")
	gitWrapper(t, `if [ "$SUB" = update-ref ]; then "$REAL" "$@"; sleep 30; exit 0; fi`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = r.SetRef(ctx, "refs/heads/factory/x", c, ZeroID)
	t.Setenv("PATH", orig)
	if err != nil {
		t.Fatalf("the ref was written, err = %v", err)
	}
	if got, err := r.Resolve(context.Background(), "refs/heads/factory/x"); err != nil || got != c {
		t.Fatalf("ref = %q %v", got, err)
	}
}

// A ref that exists but names a commit that is not in the repository is an
// error, never "not set".
func TestMirrorHeadARefWhoseCommitIsMissingIsAnError(t *testing.T) {
	d, r := newFactory(t)
	missing := strings.Repeat("a", 40)
	if err := os.MkdirAll(filepath.Join(d.dir, "refs", "mirror"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.dir, "refs", "mirror", "default"), []byte(missing+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := r.MirrorHead(context.Background()); err == nil {
		t.Fatalf("MirrorHead = %q, nil for a ref without its commit", got)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
}
