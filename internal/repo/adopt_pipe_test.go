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

func newFactory(t *testing.T) (*testRepo, *Repo) {
	t.Helper()
	d := newTestRepo(t)
	r, err := Open(d.dir)
	if err != nil {
		t.Fatal(err)
	}
	return d, r
}

// A pack of megabytes is read through a pipe. The copy must not close the
// pipe before the last byte is read.
func TestAdoptMirrorACopyLargerThanThePipeWorksEveryTime(t *testing.T) {
	h := bigHistory(t)
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		d, r := newFactory(t)
		if err := r.AdoptMirror(ctx, h.src.dir, h.head, ZeroID, Limits{}); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if got, err := r.MirrorHead(ctx); err != nil || got != h.head {
			t.Fatalf("attempt %d: mirror %q %v", i, got, err)
		}
		if out := d.git("fsck", "--strict", "--no-dangling"); strings.Contains(out, "error") || strings.Contains(out, "missing") {
			t.Fatalf("fsck: %s", out)
		}
		if _, err := r.ReadFile(ctx, h.commit[0], "dir0/f0-0.bin", 5000); err != nil {
			t.Fatalf("a file of the first commit: %v", err)
		}
	}
}

// gitWrapper puts a git in front on PATH. body is shell text run for the
// command; $REAL is the real git and $SUB is the first git command word.
func gitWrapper(t *testing.T, body string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nREAL='" + real + "'\nSUB=\nfor a in \"$@\"; do case \"$a\" in pack-objects|index-pack|unpack-objects|rev-list|update-ref|rev-parse) SUB=$a; break;; esac; done\n" + body + "\nexec \"$REAL\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func adoptWithin(t *testing.T, r *Repo, src, commit string, lim Limits, max time.Duration) error {
	t.Helper()
	start := time.Now()
	err := r.AdoptMirror(context.Background(), src, commit, ZeroID, lim)
	if d := time.Since(start); d > max {
		t.Fatalf("took %v, want under %v", d, max)
	}
	return err
}

func TestAdoptMirrorTheReceiverDyingMidwayEndsTheSenderAndChangesNothing(t *testing.T) {
	h := bigHistory(t)
	d, r := newFactory(t)
	// The program that stores the pack reads a little and fails.
	gitWrapper(t, `case "$SUB" in index-pack|unpack-objects) head -c 100000 >/dev/null; exit 7;; esac`)
	before := d.git("for-each-ref")
	err := adoptWithin(t, r, h.src.dir, h.head, Limits{}, 15*time.Second)
	if err == nil {
		t.Fatal("adopted although the receiver failed")
	}
	if got, _ := r.MirrorHead(context.Background()); got != ZeroID {
		t.Fatalf("mirror = %s", got)
	}
	if d.git("for-each-ref") != before {
		t.Fatal("refs changed")
	}
	if !strings.Contains(err.Error(), "7") && !strings.Contains(err.Error(), "exit") {
		t.Logf("error: %v", err)
	}
}

func TestAdoptMirrorTheSenderDyingMidwayEndsTheReceiverAndChangesNothing(t *testing.T) {
	h := bigHistory(t)
	d, r := newFactory(t)
	gitWrapper(t, `if [ "$SUB" = pack-objects ]; then "$REAL" "$@" | head -c 100000; exit 3; fi`)
	err := adoptWithin(t, r, h.src.dir, h.head, Limits{}, 15*time.Second)
	if err == nil {
		t.Fatal("adopted although the sender failed")
	}
	if got, _ := r.MirrorHead(context.Background()); got != ZeroID {
		t.Fatalf("mirror = %s", got)
	}
	if d.git("for-each-ref") != "" {
		t.Fatal("a ref was written")
	}
}

func TestAdoptMirrorAStuckSenderIsKilledAtTheTimeLimit(t *testing.T) {
	h := bigHistory(t)
	_, r := newFactory(t)
	gitWrapper(t, `if [ "$SUB" = pack-objects ]; then sleep 60; fi`)
	err := adoptWithin(t, r, h.src.dir, h.head, Limits{MaxDuration: 700 * time.Millisecond}, 10*time.Second)
	var to *TimeoutError
	if !errors.As(err, &to) {
		t.Fatalf("err = %v, want *TimeoutError", err)
	}
	if got, _ := r.MirrorHead(context.Background()); got != ZeroID {
		t.Fatalf("mirror = %s", got)
	}
}

func TestAdoptMirrorTheLimitErrorWinsOverThePipeError(t *testing.T) {
	h := bigHistory(t)
	_, r := newFactory(t)
	err := adoptWithin(t, r, h.src.dir, h.head, Limits{MaxTotalBytes: 100 << 10}, 15*time.Second)
	var big *TooBigError
	if !errors.As(err, &big) {
		t.Fatalf("err = %v, want *TooBigError", err)
	}
}
