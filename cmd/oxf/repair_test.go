package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func noTempMirror(t *testing.T) {
	t.Helper()
	ents, _ := os.ReadDir(os.Getenv("TMPDIR"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "oxf-init-") {
			t.Errorf("a temporary store or mirror was made: %s", e.Name())
		}
	}
}

func TestRunRefusesATiedDirectoryThatLostItsMirrorOrStore(t *testing.T) {
	for _, gone := range []string{"factory.git", "oxf.db"} {
		t.Run(gone, func(t *testing.T) {
			w := newCW(t, cwOpts{stub: true})
			w.ready()
			w.ticket()
			if err := os.RemoveAll(filepath.Join(w.data, gone)); err != nil {
				t.Fatal(err)
			}
			r := w.runCmd("--repo", "demo/demo")
			wantRefusal(t, r, 1, "oxf init --repo demo/demo")
			if strings.Contains(r.out, "Running on") || len(w.prs(t)) != 0 {
				t.Error("it started")
			}
			if _, err := os.Lstat(filepath.Join(w.data, gone)); err == nil {
				t.Errorf("run made %s", gone)
			}
			noTempMirror(t)
		})
	}
	// Something that is not what is expected counts as missing.
	t.Run("mirror is a file", func(t *testing.T) {
		w := newCW(t, cwOpts{stub: true})
		w.ready()
		_ = os.RemoveAll(filepath.Join(w.data, "factory.git"))
		if err := os.WriteFile(filepath.Join(w.data, "factory.git"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		wantRefusal(t, w.runCmd("--repo", "demo/demo", "--once"), 1, "oxf init --repo demo/demo")
	})
}

func TestInitRepairsAMissingMirrorAndKeepsLevelsAndLabelIds(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	if err := os.RemoveAll(filepath.Join(w.data, "factory.git")); err != nil {
		t.Fatal(err)
	}
	if r := w.initCmd("--repo", "demo/demo", "--yes"); r.code != 0 || !strings.Contains(r.out, "make the store and the local copy") {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	if fi, err := os.Stat(filepath.Join(w.data, "factory.git")); err != nil || !fi.IsDir() {
		t.Fatalf("the mirror was not rebuilt: %v", err)
	}
	st := w.openStore(t)
	if lv, set, _ := st.GetLevel(context.Background(), "implement"); !set || lv != 2 {
		t.Errorf("level lost: %v %v", lv, set)
	}
	st.Close()
	w.ticket()
	if r := w.runCmd("--repo", "demo/demo", "--once"); r.code != 0 {
		t.Fatalf("run after repair: %d\n%s", r.code, r.all())
	}
}

func TestInitRepairsAMissingStore(t *testing.T) {
	w := newCW(t, cwOpts{stub: true})
	w.ready()
	if err := os.Remove(filepath.Join(w.data, "oxf.db")); err != nil {
		t.Fatal(err)
	}
	if r := w.initCmd("--repo", "demo/demo", "--yes"); r.code != 0 {
		t.Fatalf("%d\n%s", r.code, r.all())
	}
	if _, err := os.Stat(filepath.Join(w.data, "oxf.db")); err != nil {
		t.Fatal(err)
	}
	if r := w.runCmd("--repo", "demo/demo", "--once"); r.code != 0 {
		t.Fatalf("run after repair: %d\n%s", r.code, r.all())
	}
}

func TestRunNeverMakesATemporaryStoreOrMirror(t *testing.T) {
	b, err := os.ReadFile("runrepo.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"MkdirTemp", "tmpStore", "tmpMirror", "materialize"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("runrepo.go names %s", bad)
		}
	}
}
