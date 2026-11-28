package repo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TooBigError says that the objects to copy grew past Limits.MaxTotalBytes.
type TooBigError struct{ Limit int64 }

func (e *TooBigError) Error() string {
	return fmt.Sprintf("the objects to copy are larger than the limit of %d bytes", e.Limit)
}

// MirrorHead returns the commit MirrorRef points at, or ZeroID if the mirror
// has not been set.
func (r *Repo) MirrorHead(ctx context.Context) (string, error) {
	if err := r.check(ctx); err != nil {
		return "", err
	}
	id, err := readRef(ctx, r.dir, MirrorRef)
	if err != nil || id == ZeroID {
		return id, err
	}
	// The ref exists. Its commit must exist too: a ref without its objects is
	// damage, and must not read as "not set".
	sha, err := resolveCommit(ctx, r.dir, id)
	if err != nil || sha != id {
		return "", fmt.Errorf("the mirror names %s, which is not a commit in this repository", id)
	}
	return id, nil
}

// AdoptMirror copies a commit and everything it reaches from another bare
// repository into this one, and then moves MirrorRef to it. srcGitDir is the
// temporary repository that a fetch of the default branch made. It must pass
// the same guard as this repository, so its configuration and layout are ones
// the factory wrote. The commit must be a commit in it. old is the value the
// mirror must have now (a full id, or ZeroID if it is not set), as in SetRef:
// if the mirror has moved, nothing is changed and the error is a
// *RefConflictError.
//
// The objects travel as a pack. `git pack-objects` in the source writes it
// and `git index-pack --strict --stdin` reads it, into a quarantine directory
// objects/oxf-incoming-<random> of this repository, not into the object store
// itself. The pack stays a pack, so a history of deltas does not grow into
// loose objects: what lands on disk is the size of the pack and its index,
// and the limit bounds exactly that. index-pack checks every object as git
// fsck does and the link of every object to the next. Then a walk of the whole
// history, reading the quarantine only, shows that the pack holds all of it.
// Only then, under the repository lock, are the pack files moved into
// objects/pack (the index last), and the mirror is moved with a compare and
// swap. If the swap is lost or fails, the files that were moved in are taken
// out again, because git prune does not remove packed objects. On every way
// out the quarantine is removed. So a failure leaves the object store exactly
// as it was. Only a crash can leave a quarantine directory, of at most the
// limit in size, and Prune removes the old ones.
//
// If the time limit or a cancel ends git after it wrote the mirror ref, the
// ref is read again with a fresh context. When it names the commit, the call
// succeeds and the packs stay: the mirror is where the caller asked, and an
// error would say that nothing changed. When it does not, the packs are
// removed. When it cannot be read, the error is a *RefStateUnknownError and
// the packs stay.
//
// This package never sees a token: the fetch from the network is made in
// githost, and this is a copy between two directories on this machine.
// Limits.MaxTotalBytes bounds the bytes on disk, and Limits.MaxDuration the
// time. On expiry git is killed.
//
// Limits that this call does not have:
//   - Memory. index-pack --strict inflates objects to check them, and a small
//     pack can hold one object that inflates to a huge size. The byte limit
//     counts the pack, not that. Only the time limit stops it.
//   - Each adopt adds one pack to objects/pack, and nothing repacks them
//     (gc.auto is 0). Many adopts make many packs. A repack job is a separate
//     piece of work.
func (r *Repo) AdoptMirror(ctx context.Context, srcGitDir, commit, old string, lim Limits) (err error) {
	if err := r.check(ctx); err != nil {
		return err
	}
	if !isFullID(commit) {
		return fmt.Errorf("the commit must be a full lower case id, not %q", Visible(commit, 50))
	}
	if !isFullID(old) {
		return fmt.Errorf("the old value of the mirror must be a full lower case id or ZeroID, not %q", Visible(old, 50))
	}
	src, err := checkAdoptSource(ctx, r.dir, srcGitDir)
	if err != nil {
		return err
	}
	lim = lim.WithDefaults()
	tctx, cancel := context.WithTimeout(ctx, lim.MaxDuration)
	defer cancel()
	defer func() {
		// An answer about the ref is the truth and is kept as it is. A time
		// limit must not hide that the state of the mirror is unknown.
		var unknown *RefStateUnknownError
		var conflict *RefConflictError
		if !errors.As(err, &unknown) && !errors.As(err, &conflict) {
			err = timeoutOr(ctx, tctx, "adopt", lim.MaxDuration, err)
		}
	}()

	got, err := runGit(tctx, src, "rev-parse", "--verify", "--quiet", "--end-of-options", commit+"^{commit}")
	if err != nil || strings.TrimSpace(string(got)) != commit {
		if tctx.Err() != nil {
			return tctx.Err()
		}
		return errors.New("the commit is not a commit in the source repository")
	}

	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	qrel := "objects/" + quarantinePrefix + hex.EncodeToString(rnd[:])
	if err := root.Mkdir(qrel, 0o700); err != nil {
		return err
	}
	defer func() { _ = root.RemoveAll(qrel) }()
	if err := root.Mkdir(qrel+"/pack", 0o700); err != nil {
		return err
	}
	q := filepath.Join(r.dir, filepath.FromSlash(qrel))

	if err := copyObjects(tctx, cancel, src, r.dir, q, commit, lim.MaxTotalBytes); err != nil {
		return err
	}
	// The history must be complete in the quarantine alone. A walk of every
	// object it names fails on a missing one.
	if _, err := runGitIn(tctx, r.dir, nil, []string{objectDirEnv + "=" + q}, "rev-list", "--objects", "--quiet", "--end-of-options", commit); err != nil {
		return fmt.Errorf("the copied history is not complete: %w", err)
	}

	unlock, err := lockRepo(tctx, r)
	if err != nil {
		return err
	}
	defer unlock()
	installed, err := installPacks(root, qrel)
	if err != nil {
		removeFiles(root, installed)
		return err
	}
	if err := r.updateRefLocked(tctx, MirrorRef, commit, old); err != nil {
		// A pack with no ref is harmless. A ref with no pack is damage. So
		// the packs go only when the ref is known not to name the commit.
		// updateRefLocked has read the ref again: a nil return means that it
		// names the commit, a conflict or the plain error that it does not,
		// and an unknown state that nobody knows.
		var unknown *RefStateUnknownError
		if !errors.As(err, &unknown) {
			removeFiles(root, installed)
		}
		return err
	}
	// Success also when the time limit ended git after it wrote the ref: the
	// mirror is at the commit and its objects are in place. An error would
	// tell the caller that nothing changed, and its next call with the old
	// value would conflict.
	return nil
}

var packFileName = regexp.MustCompile(`^(pack-[0-9a-f]{40})\.(pack|idx|rev)$`)

// installPacks moves the pack files of the quarantine into objects/pack, the
// index last, so that git never finds an index without its pack. A pack that
// is already there (same name, same content) is left alone. It returns the
// paths it made. Any file in the quarantine with another name is refused.
func installPacks(root *os.Root, qrel string) ([]string, error) {
	d, err := root.Open(qrel + "/pack")
	if err != nil {
		return nil, err
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, err
	}
	groups := map[string]map[string]bool{}
	for _, e := range ents {
		m := packFileName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			return nil, fmt.Errorf("the copy holds an unexpected file %q", Visible(e.Name(), 100))
		}
		if groups[m[1]] == nil {
			groups[m[1]] = map[string]bool{}
		}
		groups[m[1]][m[2]] = true
	}
	if len(groups) == 0 {
		return nil, errors.New("the copy holds no pack")
	}
	if err := root.Mkdir("objects/pack", 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	var installed []string
	for base, kinds := range groups {
		if !kinds["pack"] || !kinds["idx"] {
			return installed, errors.New("the copy holds a pack without its index, or an index without its pack")
		}
		if _, err := root.Lstat("objects/pack/" + base + ".idx"); err == nil {
			continue // the same pack is here already
		}
		for _, ext := range []string{"pack", "rev", "idx"} {
			if !kinds[ext] {
				continue
			}
			to := "objects/pack/" + base + "." + ext
			if err := root.Rename(qrel+"/pack/"+base+"."+ext, to); err != nil {
				return installed, err
			}
			installed = append(installed, to)
		}
	}
	return installed, nil
}

// removeFiles removes files that installPacks made, the index first.
func removeFiles(root *os.Root, files []string) {
	for i := len(files) - 1; i >= 0; i-- {
		_ = root.Remove(files[i])
	}
}

// removeQuarantines removes the quarantine directories older than age.
func removeQuarantines(root *os.Root, dir string, age time.Duration) {
	d, err := root.Open("objects")
	if err != nil {
		return
	}
	ents, _ := d.ReadDir(-1)
	d.Close()
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), quarantinePrefix) || !e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			continue
		}
		fi, err := root.Lstat("objects/" + e.Name())
		if err != nil || time.Since(fi.ModTime()) < age {
			continue
		}
		_ = root.RemoveAll("objects/" + e.Name())
	}
}

// checkAdoptSource makes the source an absolute path and runs the guard on it.
func checkAdoptSource(ctx context.Context, dstDir, srcGitDir string) (string, error) {
	if srcGitDir == "" {
		return "", errors.New("no source repository")
	}
	abs, err := filepath.Abs(srcGitDir)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(abs)
	if err != nil || !fi.IsDir() {
		return "", errors.New("the source is not a directory")
	}
	a, errA := filepath.EvalSymlinks(abs)
	b, errB := filepath.EvalSymlinks(dstDir)
	if errA != nil || errB != nil || a == b {
		return "", errors.New("the source is this repository, or cannot be read")
	}
	if err := checkTrusted(ctx, abs); err != nil {
		return "", fmt.Errorf("the source repository: %w", err)
	}
	return abs, nil
}

// copyObjects runs `git pack-objects` in src and `git index-pack --strict
// --stdin` for dst, which writes into the object directory objDir. The two are
// joined by one operating system pipe. This process never reads the pipe: git
// writes into one end and git reads the other, so there is no copy loop here
// that could be cut short, and no Wait that could close the pipe while data is
// still in it. When one side ends, the other sees it at once: the reader gets
// end of file, and the writer gets a broken pipe. When ctx ends, both process
// groups are killed. Both exit codes are checked. A watcher stops both if
// objDir grows past max: that measures what is on disk, including the
// temporary files of index-pack.
func copyObjects(ctx context.Context, cancel context.CancelFunc, src, dst, objDir, commit string, max int64) error {
	pack, c1, err := buildGit(ctx, src, nil, []string{"pack-objects", "--revs", "--stdout", "--quiet"})
	if err != nil {
		return err
	}
	defer c1()
	index, c2, err := buildGit(ctx, dst, []string{objectDirEnv + "=" + objDir},
		[]string{"index-pack", "--stdin", "--strict", "--max-input-size=" + strconv.FormatInt(max, 10)})
	if err != nil {
		return err
	}
	defer c2()
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()
	defer pw.Close()
	var packErr, indexErr, indexOut bytes.Buffer
	pack.Stdin = strings.NewReader(commit + "\n")
	pack.Stdout = pw
	pack.Stderr = &packErr
	index.Stdin = pr
	index.Stdout = &indexOut
	index.Stderr = &indexErr
	if err := index.Start(); err != nil {
		return gitError([]string{"index-pack"}, err, "")
	}
	if err := pack.Start(); err != nil {
		cancel()
		_ = index.Wait()
		return gitError([]string{"pack-objects"}, err, "")
	}
	// The children hold their own ends now.
	_ = pw.Close()
	_ = pr.Close()

	var exceeded, failed atomic.Bool
	stop := func() {
		if ctx.Err() == nil {
			failed.Store(true)
		}
		cancel()
	}
	done := make(chan struct{})
	var watch sync.WaitGroup
	watch.Add(1)
	go func() {
		defer watch.Done()
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if dirBytes(objDir) > max {
					exceeded.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	// Wait for both at once. When one fails, stop the other: a sender that is
	// stuck would not notice a receiver that has gone.
	var waitPack, waitIndex error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if waitPack = pack.Wait(); waitPack != nil && !signaled(waitPack) {
			stop()
		}
	}()
	go func() {
		defer wg.Done()
		if waitIndex = index.Wait(); waitIndex != nil {
			stop()
		}
	}()
	wg.Wait()
	close(done)
	watch.Wait()
	switch {
	case exceeded.Load() || strings.Contains(indexErr.String(), "exceeds maximum allowed size") || dirBytes(objDir) > max:
		return &TooBigError{Limit: max}
	case ctx.Err() != nil && !failed.Load():
		return ctx.Err()
	case waitIndex != nil && (waitPack == nil || signaled(waitPack)):
		return gitError([]string{"index-pack"}, waitIndex, indexErr.String())
	case waitPack != nil:
		return gitError([]string{"pack-objects"}, waitPack, packErr.String())
	case waitIndex != nil:
		return gitError([]string{"index-pack"}, waitIndex, indexErr.String())
	}
	return nil
}

// dirBytes adds the sizes of the regular files below dir.
func dirBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// signaled says whether a process was ended by a signal, such as the broken
// pipe that follows when the reader of its output has gone.
func signaled(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() < 0
}

const quarantinePrefix = "oxf-incoming-"
