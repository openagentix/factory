package githost

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"time"
)

// MinTempSweepAge is the youngest a temporary directory may be and still be
// swept. A fetch is stopped by FetchLimits.MaxDuration, which is 5 minutes by
// default, and a push by the context of its caller. An hour is longer than any
// run that is still in flight, so another process of this user that is
// fetching or pushing right now never loses its directory. The age is that of
// the directory itself, which is made when the run starts.
const MinTempSweepAge = time.Hour

// tempDirName is the name that MkdirTemp gives: the prefix and a number.
var tempDirName = regexp.MustCompile(`^oxf-(fetch|push)-[0-9]+$`)

// SweepTempDirs removes the temporary directories that a fetch or a push left
// behind when the process was killed or a Close was missed. They hold no token,
// but they hold a copy of the objects. A caller runs it once at start. root is
// the directory the fetch uses, and "" means the system temporary directory.
// olderThan must be at least MinTempSweepAge.
//
// Only an entry that Lstat says is a real directory (never a link), owned by
// this user, with mode 0700 exactly, with a name this package makes, and older
// than olderThan is removed. Looking, changing modes and removing all go
// through an os.Root on root and on each directory, so nothing follows a link. It returns how many
// directories it removed.
//
// A limit: a push has no time limit of its own, only the context of its
// caller. A push that runs longer than the age can have its directory swept by
// another oxf that starts meanwhile. That push then fails cleanly, because git
// cannot read its source, and the caller may try again.
func SweepTempDirs(root string, olderThan time.Duration) (int, error) {
	if olderThan < MinTempSweepAge {
		return 0, fmt.Errorf("githost: the age %v is shorter than %v", olderThan, MinTempSweepAge)
	}
	if root == "" {
		root = os.TempDir()
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		return 0, fmt.Errorf("githost: cannot read the temporary directory: %w", err)
	}
	parent, err := os.OpenRoot(root)
	if err != nil {
		return 0, fmt.Errorf("githost: cannot open the temporary directory: %w", err)
	}
	defer parent.Close()
	n := 0
	for _, e := range ents {
		if !tempDirName.MatchString(e.Name()) {
			continue
		}
		fi, err := parent.Lstat(e.Name())
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		if fi.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0o700 || !ownedByMe(fi) {
			continue
		}
		if time.Since(fi.ModTime()) < olderThan {
			continue
		}
		removeTree(parent, e.Name(), fi)
		if _, err := parent.Lstat(e.Name()); errors.Is(err, fs.ErrNotExist) {
			n++
		}
	}
	return n, nil
}

// removeTree removes the directory name below parent, also when a folder was
// made read-only. Every step goes through an os.Root, which refuses a path
// that leaves it, so a link that is put in place while the removal runs
// cannot send a chmod or a remove outside the directory. The directory that is
// opened must be the one that was checked.
func removeTree(parent *os.Root, name string, checked os.FileInfo) {
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return
	}
	if fi, err := sub.Stat("."); err != nil || !os.SameFile(fi, checked) {
		sub.Close()
		return
	}
	makeWritable(sub)
	sub.Close()
	_ = parent.RemoveAll(name)
}

// makeWritable sets mode 0700 on every real directory below r.
func makeWritable(r *os.Root) {
	d, err := r.Open(".")
	if err != nil {
		return
	}
	ents, _ := d.ReadDir(-1)
	d.Close()
	for _, e := range ents {
		if fi, err := r.Lstat(e.Name()); err != nil || !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		_ = r.Chmod(e.Name(), 0o700)
		child, err := r.OpenRoot(e.Name())
		if err != nil {
			continue
		}
		makeWritable(child)
		child.Close()
	}
}
