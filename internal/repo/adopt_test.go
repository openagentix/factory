package repo

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// adoptFixture is a factory repository and a separate bare repository that
// stands for the temporary one a fetch makes. Both are made with Init.
type adoptFixture struct {
	t       *testing.T
	dst     *testRepo
	src     *testRepo
	dstRepo *Repo
	c1, c2  string // c2 is a child of c1, in src
}

func newAdoptFixture(t *testing.T) *adoptFixture {
	t.Helper()
	f := &adoptFixture{t: t, dst: newTestRepo(t), src: newTestRepo(t)}
	f.src.write("a.txt", "one\n")
	f.c1 = f.src.commit("one")
	f.src.write("b.txt", "two\n")
	f.c2 = f.src.commit("two")
	var err error
	f.dstRepo, err = Open(f.dst.dir)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// refs lists every ref of the factory repository with its value.
func (f *adoptFixture) refs() string {
	f.t.Helper()
	return f.dst.git("for-each-ref", "--format=%(refname) %(objectname)")
}

func (f *adoptFixture) has(oid string) bool {
	return exec.Command("git", "--git-dir="+f.dst.dir, "cat-file", "-e", oid).Run() == nil
}

func TestAdoptMirrorCopiesTheHistoryAndMovesTheMirror(t *testing.T) {
	f := newAdoptFixture(t)
	ctx := context.Background()
	head, err := f.dstRepo.MirrorHead(ctx)
	if err != nil || head != ZeroID {
		t.Fatalf("MirrorHead on a new repository = %q, %v", head, err)
	}
	if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c2, ZeroID, Limits{}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.dstRepo.MirrorHead(ctx); err != nil || got != f.c2 {
		t.Fatalf("MirrorHead = %q, %v", got, err)
	}
	if got, err := f.dstRepo.Resolve(ctx, MirrorRef); err != nil || got != f.c2 {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
	if !f.has(f.c1) {
		t.Fatal("the parent commit was not copied")
	}
	b, err := f.dstRepo.ReadFile(ctx, f.c2, "a.txt", 100)
	if err != nil || string(b) != "one\n" {
		t.Fatalf("ReadFile = %q, %v", b, err)
	}
	// The only ref written is the mirror. The factory repository is still
	// trusted, and git's own check finds no broken object.
	if got := f.refs(); got != MirrorRef+" "+f.c2 {
		t.Fatalf("refs = %q", got)
	}
	if _, err := Open(f.dst.dir); err != nil {
		t.Fatalf("the repository is not trusted after the copy: %v", err)
	}
	if out := f.dst.git("fsck", "--strict", "--no-dangling"); strings.Contains(out, "error") {
		t.Fatalf("fsck: %s", out)
	}
	// The mirror moves on, from the old value.
	if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c1, f.c2, Limits{}); err != nil {
		t.Fatalf("a mirror that moves back: %v", err)
	}
	// Adopting the same commit again is fine.
	if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c1, f.c1, Limits{}); err != nil {
		t.Fatal(err)
	}
	// The source is left as it was.
	if _, err := os.Stat(f.src.dir); err != nil {
		t.Fatal(err)
	}
}

func TestAdoptMirrorLostSwapIsAConflictAndChangesNothing(t *testing.T) {
	f := newAdoptFixture(t)
	ctx := context.Background()
	if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c1, ZeroID, Limits{}); err != nil {
		t.Fatal(err)
	}
	before := f.refs()
	// The caller read ZeroID, but another cycle moved the mirror first.
	err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c2, ZeroID, Limits{})
	var conflict *RefConflictError
	if !errors.As(err, &conflict) || conflict.Actual != f.c1 {
		t.Fatalf("err = %v, want *RefConflictError with actual %s", err, f.c1)
	}
	if f.refs() != before {
		t.Fatalf("refs changed: %q -> %q", before, f.refs())
	}
	// A wrong old value that is not a full id is refused too.
	for _, old := range []string{"", "HEAD", f.c1[:10], strings.ToUpper(f.c1)} {
		if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c2, old, Limits{}); err == nil {
			t.Errorf("accepted old %q", old)
		}
	}
	if f.refs() != before {
		t.Fatal("refs changed")
	}
}

func TestAdoptMirrorRefusesBadInputsAndLeavesTheMirror(t *testing.T) {
	f := newAdoptFixture(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c1, ZeroID, Limits{}))
	before := f.refs()
	// A blob and a tree id are not commits.
	blob := f.src.git("rev-parse", f.c2+":a.txt")
	tree := f.src.git("rev-parse", f.c2+"^{tree}")
	missing := strings.Repeat("e", 40)
	srcFile := filepath.Join(t.TempDir(), "file")
	must(os.WriteFile(srcFile, []byte("x"), 0o600))
	cases := map[string]struct{ src, commit string }{
		"blob":             {f.src.dir, blob},
		"tree":             {f.src.dir, tree},
		"missing":          {f.src.dir, missing},
		"short":            {f.src.dir, f.c2[:12]},
		"name":             {f.src.dir, "HEAD"},
		"option":           {f.src.dir, "--all"},
		"empty":            {f.src.dir, ""},
		"upper":            {f.src.dir, strings.ToUpper(f.c2)},
		"source is a file": {srcFile, f.c2},
		"source is absent": {filepath.Join(t.TempDir(), "none"), f.c2},
		"source is empty":  {"", f.c2},
		"source is dest":   {f.dst.dir, f.c1},
		"source not git":   {t.TempDir(), f.c2},
	}
	for name, c := range cases {
		if err := f.dstRepo.AdoptMirror(ctx, c.src, c.commit, f.c1, Limits{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if f.refs() != before {
		t.Fatalf("refs changed: %q", f.refs())
	}
	// A handle that is not open.
	var nilRepo *Repo
	if err := nilRepo.AdoptMirror(ctx, f.src.dir, f.c1, ZeroID, Limits{}); err == nil {
		t.Error("a nil handle was accepted")
	}
	if err := (&Repo{}).AdoptMirror(ctx, f.src.dir, f.c1, ZeroID, Limits{}); err == nil {
		t.Error("a zero handle was accepted")
	}
}

func TestAdoptMirrorRefusesAnUntrustedSource(t *testing.T) {
	f := newAdoptFixture(t)
	// A source whose configuration names a program to run.
	f.src.git("config", "core.fsmonitor", "touch "+filepath.Join(t.TempDir(), "ran"))
	if err := f.dstRepo.AdoptMirror(context.Background(), f.src.dir, f.c2, ZeroID, Limits{}); err == nil {
		t.Fatal("an untrusted source was used")
	}
	if got, _ := f.dstRepo.MirrorHead(context.Background()); got != ZeroID {
		t.Fatalf("mirror = %s", got)
	}
}

func TestAdoptMirrorRefusesAnUntrustedDestination(t *testing.T) {
	f := newAdoptFixture(t)
	f.dst.git("config", "core.fsmonitor", "true")
	if err := f.dstRepo.AdoptMirror(context.Background(), f.src.dir, f.c2, ZeroID, Limits{}); err == nil {
		t.Fatal("an untrusted factory repository was written")
	}
}

// literalObject writes an object of any shape, without git's own checks.
func literalObject(t *testing.T, r *testRepo, typ, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "obj")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return r.git("hash-object", "-t", typ, "-w", "--literally", file)
}

func TestAdoptMirrorRejectsHostileObjectsAndLeavesTheMirror(t *testing.T) {
	f := newAdoptFixture(t)
	ctx := context.Background()
	if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c1, ZeroID, Limits{}); err != nil {
		t.Fatal(err)
	}
	before := f.refs()
	blob := f.src.git("rev-parse", f.c2+":a.txt")
	emptyTree := literalObject(t, f.src, "tree", "")
	ident := "author A <a@example.invalid> 1 +0000\ncommitter A <a@example.invalid> 1 +0000\n\nmsg\n"
	hexRaw := func(h string) string {
		out := make([]byte, 0, 20)
		for i := 0; i < len(h); i += 2 {
			var b byte
			for _, c := range h[i : i+2] {
				b <<= 4
				if c >= 'a' {
					b |= byte(c-'a') + 10
				} else {
					b |= byte(c - '0')
				}
			}
			out = append(out, b)
		}
		return string(out)
	}
	dotgit := literalObject(t, f.src, "tree", "100644 .git\x00"+hexRaw(blob))
	cases := map[string]string{
		"missing parent":         literalObject(t, f.src, "commit", "tree "+emptyTree+"\nparent "+strings.Repeat("d", 40)+"\n"+ident),
		"tree with .git":         literalObject(t, f.src, "commit", "tree "+dotgit+"\n"+ident),
		"tree with missing blob": literalObject(t, f.src, "commit", "tree "+literalObject(t, f.src, "tree", "100644 x\x00"+hexRaw(strings.Repeat("c", 40)))+"\n"+ident),
		"commit with no author":  literalObject(t, f.src, "commit", "tree "+emptyTree+"\n\nmsg\n"),
	}
	for name, commit := range cases {
		err := f.dstRepo.AdoptMirror(ctx, f.src.dir, commit, f.c1, Limits{})
		if err == nil {
			t.Errorf("%s: adopted", name)
			continue
		}
		if f.refs() != before {
			t.Errorf("%s: refs changed", name)
		}
	}
	if _, err := Open(f.dst.dir); err != nil {
		t.Fatalf("the repository is not trusted after refusals: %v", err)
	}
}

func TestAdoptMirrorStopsAtTheSizeLimit(t *testing.T) {
	f := newAdoptFixture(t)
	big := make([]byte, 2<<20)
	_, _ = rand.Read(big)
	if err := os.WriteFile(filepath.Join(f.src.wt, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	c3 := f.src.commit("big")
	ctx := context.Background()
	err := f.dstRepo.AdoptMirror(ctx, f.src.dir, c3, ZeroID, Limits{MaxTotalBytes: 64 << 10})
	var tooBig *TooBigError
	if !errors.As(err, &tooBig) {
		t.Fatalf("err = %v, want *TooBigError", err)
	}
	if got, _ := f.dstRepo.MirrorHead(ctx); got != ZeroID {
		t.Fatalf("mirror = %s", got)
	}
	if f.has(c3) {
		t.Fatal("the commit that was too big is in the repository")
	}
	if err := f.dstRepo.AdoptMirror(ctx, f.src.dir, c3, ZeroID, Limits{MaxTotalBytes: 16 << 20}); err != nil {
		t.Fatalf("within the limit: %v", err)
	}
}

func TestAdoptMirrorStopsAtTheTimeLimitAndForACancelledContext(t *testing.T) {
	f := newAdoptFixture(t)
	err := f.dstRepo.AdoptMirror(context.Background(), f.src.dir, f.c2, ZeroID, Limits{MaxDuration: time.Nanosecond})
	var to *TimeoutError
	if !errors.As(err, &to) {
		t.Fatalf("err = %v, want *TimeoutError", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = f.dstRepo.AdoptMirror(ctx, f.src.dir, f.c2, ZeroID, Limits{})
	if err == nil || errors.As(err, &to) {
		t.Fatalf("cancelled: %v", err)
	}
	if got, _ := f.dstRepo.MirrorHead(context.Background()); got != ZeroID {
		t.Fatalf("mirror = %s", got)
	}
}

func TestAdoptMirrorKeepsTheProcessEnvironmentOut(t *testing.T) {
	f := newAdoptFixture(t)
	marker := filepath.Join(t.TempDir(), "env")
	t.Setenv("GITHUB_TOKEN", "ambient-token-not-real")
	t.Setenv("OXF_GIT_TOKEN", "ambient-token-not-real")
	// A fake git in front on PATH records its environment.
	real, _ := exec.LookPath("git")
	bin := t.TempDir()
	script := "#!/bin/sh\nenv >> '" + marker + "'\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := f.dstRepo.AdoptMirror(context.Background(), f.src.dir, f.c2, ZeroID, Limits{}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(marker)
	if len(b) == 0 {
		t.Fatal("the wrapper was not used")
	}
	if strings.Contains(string(b), "ambient-token") {
		t.Fatal("a token reached a git process")
	}
}

func TestMirrorHeadRefusesAnUntrustedRepository(t *testing.T) {
	f := newAdoptFixture(t)
	f.dst.git("config", "core.fsmonitor", "true")
	if _, err := f.dstRepo.MirrorHead(context.Background()); err == nil {
		t.Fatal("read from an untrusted repository")
	}
	var nilRepo *Repo
	if _, err := nilRepo.MirrorHead(context.Background()); err == nil {
		t.Fatal("nil handle")
	}
}
