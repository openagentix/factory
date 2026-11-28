package githost

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mkTemp(t *testing.T, root, name string, mode os.FileMode, age time.Duration) string {
	t.Helper()
	p := filepath.Join(root, name)
	must(t, os.Mkdir(p, 0o700))
	must(t, os.MkdirAll(filepath.Join(p, "repo", "objects", "pack"), 0o755))
	must(t, os.WriteFile(filepath.Join(p, "repo", "objects", "pack", "x.pack"), []byte("data"), 0o444))
	must(t, os.Chmod(p, mode))
	old := time.Now().Add(-age)
	must(t, os.Chtimes(p, old, old))
	return p
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestSweepTempDirsRemovesOnlyWhatItMade(t *testing.T) {
	root := t.TempDir()
	const old = 3 * time.Hour
	stale1 := mkTemp(t, root, "oxf-fetch-123456", 0o700, old)
	stale2 := mkTemp(t, root, "oxf-push-9", 0o700, old)
	young := mkTemp(t, root, "oxf-fetch-777", 0o700, 5*time.Minute)
	wrongMode := mkTemp(t, root, "oxf-fetch-444", 0o755, old)
	groupMode := mkTemp(t, root, "oxf-fetch-445", 0o770, old)
	badName1 := mkTemp(t, root, "oxf-fetch-abc", 0o700, old)
	badName2 := mkTemp(t, root, "oxf-fetchx-1", 0o700, old)
	badName3 := mkTemp(t, root, "oxf-demo-111", 0o700, old)
	badName4 := mkTemp(t, root, "my-oxf-fetch-1", 0o700, old)
	badName5 := mkTemp(t, root, "oxf-fetch-", 0o700, old)
	// A link with the right name, to a directory that must not be touched.
	target := mkTemp(t, root, "target-dir", 0o700, old)
	link := filepath.Join(root, "oxf-fetch-555")
	must(t, os.Symlink(target, link))
	// A plain file with the right name.
	file := filepath.Join(root, "oxf-fetch-666")
	must(t, os.WriteFile(file, []byte("x"), 0o600))
	must(t, os.Chtimes(file, time.Now().Add(-old), time.Now().Add(-old)))

	n, err := SweepTempDirs(root, time.Hour)
	must(t, err)
	if n != 2 {
		t.Errorf("removed %d, want 2", n)
	}
	for _, p := range []string{stale1, stale2} {
		if exists(p) {
			t.Errorf("%s was not removed", p)
		}
	}
	for name, p := range map[string]string{"young": young, "mode 0755": wrongMode, "mode 0770": groupMode,
		"name": badName1, "name2": badName2, "name3": badName3, "name4": badName4, "name5": badName5,
		"link": link, "link target": filepath.Join(target, "repo", "objects", "pack", "x.pack"), "file": file} {
		if !exists(p) {
			t.Errorf("%s was removed", name)
		}
	}
}

func TestSweepTempDirsRefusesAShortAgeAndAMissingRoot(t *testing.T) {
	root := t.TempDir()
	d := mkTemp(t, root, "oxf-fetch-1", 0o700, 2*time.Minute)
	for _, age := range []time.Duration{0, -time.Hour, time.Minute, MinTempSweepAge - time.Second} {
		if n, err := SweepTempDirs(root, age); err == nil || n != 0 {
			t.Errorf("age %v accepted: %d %v", age, n, err)
		}
	}
	if !exists(d) {
		t.Fatal("a directory was removed")
	}
	if n, err := SweepTempDirs(filepath.Join(root, "none"), time.Hour); err == nil || n != 0 {
		t.Errorf("a missing root was accepted: %d %v", n, err)
	}
}

// The sweep looks in the directory the fetch and the push use.
func TestSweepTempDirsDefaultsToTheTemporaryDirectoryOfTheFetch(t *testing.T) {
	root := fetchTmp(t)
	stale := mkTemp(t, root, "oxf-push-31337", 0o700, 3*time.Hour)
	n, err := SweepTempDirs("", time.Hour)
	must(t, err)
	if n != 1 || exists(stale) {
		t.Fatalf("removed %d, stale still there: %v", n, exists(stale))
	}
}

// A link inside a directory that is swept points at a directory outside it.
// The sweep removes the link, and never changes or removes what it points at.
func TestSweepTempDirsNeverFollowsALinkInsideTheDirectory(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	must(t, os.MkdirAll(filepath.Join(outside, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(outside, "sub", "keep.txt"), []byte("keep"), 0o644))
	must(t, os.Chmod(filepath.Join(outside, "sub"), 0o500))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(outside, "sub"), 0o700) })
	stale := mkTemp(t, root, "oxf-fetch-42", 0o700, 3*time.Hour)
	must(t, os.Symlink(outside, filepath.Join(stale, "repo", "link-to-outside")))
	must(t, os.Symlink(filepath.Join(outside, "sub"), filepath.Join(stale, "link-to-sub")))
	// A read-only folder inside is made writable and removed.
	must(t, os.Chmod(filepath.Join(stale, "repo", "objects"), 0o500))
	old := time.Now().Add(-3 * time.Hour)
	must(t, os.Chtimes(stale, old, old)) // the links changed its time
	n, err := SweepTempDirs(root, time.Hour)
	must(t, err)
	if n != 1 || exists(stale) {
		t.Fatalf("removed %d, stale there: %v", n, exists(stale))
	}
	fi, err := os.Stat(filepath.Join(outside, "sub"))
	must(t, err)
	if fi.Mode().Perm() != 0o500 {
		t.Fatalf("the mode of the target changed to %v", fi.Mode().Perm())
	}
	if !exists(filepath.Join(outside, "sub", "keep.txt")) {
		t.Fatal("the target lost a file")
	}
}
