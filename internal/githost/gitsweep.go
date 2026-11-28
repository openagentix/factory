package githost

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// than olderThan is removed. Removing never follows a link. It returns how many
// directories it removed.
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
	n := 0
	for _, e := range ents {
		if !tempDirName.MatchString(e.Name()) {
			continue
		}
		full := filepath.Join(root, e.Name())
		fi, err := os.Lstat(full)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			continue
		}
		if fi.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0o700 || !ownedByMe(fi) {
			continue
		}
		if time.Since(fi.ModTime()) < olderThan {
			continue
		}
		removeTree(full)
		if _, err := os.Lstat(full); errors.Is(err, fs.ErrNotExist) {
			n++
		}
	}
	return n, nil
}

// removeTree removes a directory tree, also when a folder was made read-only.
func removeTree(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	_ = os.RemoveAll(dir)
}
