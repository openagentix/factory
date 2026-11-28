package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	out, code, err := runGitCode(ctx, r.dir, nil, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", MirrorRef+"^{commit}")
	if err != nil {
		return "", err
	}
	switch code {
	case 0:
		sha := strings.TrimSpace(string(out))
		if !isFullID(sha) {
			return "", errors.New("the mirror is not a commit id")
		}
		return sha, nil
	case 1:
		return ZeroID, nil
	}
	return "", fmt.Errorf("git rev-parse stopped with code %d", code)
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
// The objects are read out of srcGitDir with git pack-objects and written
// here with git unpack-objects --strict, which checks every object the way
// git fsck does and writes none that fails. No ref is written until all of the
// objects are here and the history of the commit is complete. If anything
// fails before that, the mirror and every other ref are as they were. The
// objects that were already written stay as loose files that no ref names,
// like those of an import that was not used, and Prune removes them.
//
// This package never sees a token: the fetch from the network is made in
// githost, and this is a copy between two directories on this machine.
// Limits.MaxTotalBytes bounds the size of the copied pack and
// Limits.MaxDuration the time. On expiry git is killed.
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
	defer func() { err = timeoutOr(ctx, tctx, "adopt", lim.MaxDuration, err) }()

	got, err := runGit(tctx, src, "rev-parse", "--verify", "--quiet", "--end-of-options", commit+"^{commit}")
	if err != nil || strings.TrimSpace(string(got)) != commit {
		if tctx.Err() != nil {
			return tctx.Err()
		}
		return errors.New("the commit is not a commit in the source repository")
	}
	if err := copyObjects(tctx, cancel, src, r.dir, commit, lim.MaxTotalBytes); err != nil {
		return err
	}
	// The history must be complete here. A walk of every object it names
	// fails on a missing one.
	if _, err := runGit(tctx, r.dir, "rev-list", "--objects", "--quiet", "--end-of-options", commit); err != nil {
		return fmt.Errorf("the copied history is not complete: %w", err)
	}
	return r.SetDefaultMirror(tctx, commit, old)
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

// copyObjects runs `git pack-objects` in src and `git unpack-objects --strict`
// in dst, joined by one operating system pipe. This process never reads the
// pipe: git writes into one end and git reads the other, so there is no copy
// loop here that could be cut short, and no Wait that could close the pipe
// while data is still in it. When one side ends, the other sees it at once:
// the reader gets end of file, and the writer gets a broken pipe. When ctx
// ends, both process groups are killed. Both exit codes are checked.
func copyObjects(ctx context.Context, cancel context.CancelFunc, src, dst, commit string, max int64) error {
	pack, c1, err := buildGit(ctx, src, nil, []string{"pack-objects", "--revs", "--stdout", "--quiet"})
	if err != nil {
		return err
	}
	defer c1()
	unpack, c2, err := buildGit(ctx, dst, nil, []string{"unpack-objects", "--strict", "-q", "--max-input-size=" + strconv.FormatInt(max, 10)})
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
	var packErr, unpackErr bytes.Buffer
	pack.Stdin = strings.NewReader(commit + "\n")
	pack.Stdout = pw
	pack.Stderr = &packErr
	unpack.Stdin = pr
	unpack.Stderr = &unpackErr
	if err := unpack.Start(); err != nil {
		return gitError([]string{"unpack-objects"}, err, "")
	}
	if err := pack.Start(); err != nil {
		cancel()
		_ = unpack.Wait()
		return gitError([]string{"pack-objects"}, err, "")
	}
	// The children hold their own ends now.
	_ = pw.Close()
	_ = pr.Close()
	// Wait for both at once. When one fails, stop the other: a sender that is
	// stuck would not notice a receiver that has gone.
	var waitPack, waitUnpack error
	var failed atomic.Bool // a process failed on its own, before ctx ended
	stop := func() {
		if ctx.Err() == nil {
			failed.Store(true)
		}
		cancel()
	}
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
		if waitUnpack = unpack.Wait(); waitUnpack != nil {
			stop()
		}
	}()
	wg.Wait()
	switch {
	case strings.Contains(unpackErr.String(), "exceeds maximum allowed size"):
		return &TooBigError{Limit: max}
	case ctx.Err() != nil && !failed.Load():
		return ctx.Err()
	case waitUnpack != nil && (waitPack == nil || signaled(waitPack)):
		return gitError([]string{"unpack-objects"}, waitUnpack, unpackErr.String())
	case waitPack != nil:
		return gitError([]string{"pack-objects"}, waitPack, packErr.String())
	case waitUnpack != nil:
		return gitError([]string{"unpack-objects"}, waitUnpack, unpackErr.String())
	}
	return nil
}

// signaled says whether a process was ended by a signal, such as the broken
// pipe that follows when the reader of its output has gone.
func signaled(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() < 0
}
