package githost

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// Limits of one fetch of the default branch. A zero field means the default.
const (
	DefaultFetchMaxBytes    = 1 << 30
	DefaultFetchMaxDuration = 5 * time.Minute
)

// FetchLimits bound one fetch. Both come from the caller, never from the
// remote.
type FetchLimits struct {
	// MaxBytes is the most the temporary repository may grow to.
	MaxBytes int64
	// MaxDuration is how long git may run. On expiry git and the programs it
	// started are killed: they run in one process group, and the group gets
	// the kill.
	MaxDuration time.Duration
}

func (l FetchLimits) withDefaults() FetchLimits {
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultFetchMaxBytes
	}
	if l.MaxDuration <= 0 {
		l.MaxDuration = DefaultFetchMaxDuration
	}
	return l
}

// HeadMovedError says that the head the host reported through its API is not
// the head git fetched: the branch moved between the two reads, or the two
// answers do not agree. Nothing was kept. The caller may try again in a later
// cycle.
type HeadMovedError struct {
	Reported string
	Fetched  string
}

func (e *HeadMovedError) Error() string {
	return fmt.Sprintf("githost: the default branch moved: the host reported %s and git fetched %s", e.Reported, e.Fetched)
}

// FetchTooBigError says that a fetch grew past FetchLimits.MaxBytes.
type FetchTooBigError struct{ Limit int64 }

func (e *FetchTooBigError) Error() string {
	return fmt.Sprintf("githost: the fetch of the default branch grew past %d bytes and was stopped", e.Limit)
}

// FetchTimeoutError says that a fetch used up FetchLimits.MaxDuration.
type FetchTimeoutError struct{ After time.Duration }

func (e *FetchTimeoutError) Error() string {
	return fmt.Sprintf("githost: the fetch of the default branch stopped after the time limit of %v", e.After)
}

// FetchedBranch is the head of the default branch, in a temporary bare
// repository that this value owns. The repository holds one ref and the
// objects reachable from it, and nothing else. No token is in it or in its
// configuration. The caller copies the objects out (repo.AdoptMirror) and
// then calls Close.
type FetchedBranch struct {
	// Name is the default branch, as the host reported it.
	Name string
	// Commit is the full id of the head. It equals the head the host's API
	// reported, which FetchDefaultBranch checks.
	Commit string

	tmp, dir string
	once     sync.Once
	err      error
}

// GitDir is the path of the temporary bare repository.
func (f *FetchedBranch) GitDir() string { return f.dir }

// Close removes the temporary repository. It may be called more than once.
func (f *FetchedBranch) Close() error {
	f.once.Do(func() { f.err = os.RemoveAll(f.tmp) })
	return f.err
}

const fetchRef = "refs/oxf/fetch"

// Limits that a fetch does not have:
//   - Memory. index-pack --strict inflates objects to check them, and a small
//     pack can hold one object that inflates to a huge size. FetchLimits.MaxBytes
//     counts bytes on disk, not that. Only MaxDuration stops it.
//   - A kill of this process. The children of git run in their own process
//     group, which this process kills when a limit or a cancel comes. If this
//     process itself is killed with SIGKILL, nothing kills them. They live on
//     with the token in their environment until the server closes the
//     connection or the low-speed stall ends the transfer: http.lowSpeedTime
//     is 120 seconds, so about two minutes.
//   - The bytes of the size watcher are counted every 25 ms, so a fast remote
//     can write a little over the limit before git is killed.
//
// fetchBranch fetches exactly one branch, with the token, into a fresh
// temporary bare repository, and checks that the head is the one in info. On
// any error the temporary repository is removed.
func (p *pusher) fetchBranch(ctx context.Context, info DefaultBranchInfo, lim FetchLimits) (fb *FetchedBranch, err error) {
	if err := checkBranchName(info.Name); err != nil {
		return nil, err
	}
	if info.Name == StagingBranch {
		return nil, refuse("the staging branch is not the default branch")
	}
	if err := checkCommit(info.Commit); err != nil {
		return nil, err
	}
	lim = lim.withDefaults()
	tmp, err := os.MkdirTemp("", "oxf-fetch-")
	if err != nil {
		return nil, fmt.Errorf("githost: cannot make a work directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()
	if err := os.Chmod(tmp, 0o700); err != nil {
		return nil, err
	}
	dir := filepath.Join(tmp, "repo")
	fctx, cancel := context.WithTimeout(ctx, lim.MaxDuration)
	defer cancel()
	wctx, wcancel := context.WithCancel(fctx)
	defer wcancel()

	if _, err := p.git(fctx, tmp, gitCall{quiet: true, args: []string{"init", "--bare", "--quiet", "--template=", "--object-format=sha1", dir}}); err != nil {
		return nil, p.fetchFailure(ctx, fctx, lim, false, err)
	}

	// Watch the size while git runs: the remote chooses how much it sends.
	var exceeded atomic.Bool
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if dirSize(dir) > lim.MaxBytes {
					exceeded.Store(true)
					wcancel()
					return
				}
			}
		}
	}()
	cfg := append(p.pushConfig(),
		"-c", "protocol.version=2",
		"-c", "submodule.recurse=false", "-c", "fetch.recurseSubmodules=false",
		"-c", "fetch.unpackLimit=1", "-c", "transfer.unpackLimit=1",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=120",
	)
	_, fetchErr := p.git(wctx, tmp, gitCall{
		dir: dir, cfg: cfg, token: true, quiet: true,
		args: []string{"fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-gc", "--no-show-forced-updates",
			"--", p.remote, "+refs/heads/" + info.Name + ":" + fetchRef},
	})
	close(done)
	wg.Wait()
	if fetchErr != nil || exceeded.Load() || dirSize(dir) > lim.MaxBytes {
		if fetchErr == nil {
			exceeded.Store(true)
		}
		return nil, p.fetchFailure(ctx, fctx, lim, exceeded.Load(), fetchErr)
	}

	got, err := p.git(fctx, tmp, gitCall{dir: dir, quiet: true, args: []string{"rev-parse", "--verify", "--quiet", fetchRef + "^{commit}"}})
	if err != nil || checkCommit(got) != nil {
		return nil, errors.New("githost: the fetch did not bring a commit")
	}
	if got != info.Commit {
		return nil, &HeadMovedError{Reported: info.Commit, Fetched: got}
	}
	return &FetchedBranch{Name: info.Name, Commit: got, tmp: tmp, dir: dir}, nil
}

// fetchFailure turns a git failure into a typed error with fixed text. It
// never holds output of the remote.
func (p *pusher) fetchFailure(parent, limited context.Context, lim FetchLimits, exceeded bool, err error) error {
	switch {
	case exceeded:
		return &FetchTooBigError{Limit: lim.MaxBytes}
	case parent.Err() != nil:
		return fmt.Errorf("githost: the fetch of the default branch was stopped: %w", parent.Err())
	case limited.Err() != nil:
		return &FetchTimeoutError{After: lim.MaxDuration}
	case err == nil:
		return errors.New("githost: the fetch of the default branch failed")
	}
	return err
}

// dirSize adds the sizes of the regular files below dir. Errors count as zero:
// the files may be moving.
func dirSize(dir string) int64 {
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

// FetchDefaultBranch reads the default branch name and head from the API,
// fetches that one branch over the network with the propose token, and checks
// that the fetched head is the head the API reported. If not, it returns a
// *HeadMovedError and keeps nothing. The result owns a temporary repository:
// the caller must Close it.
func (g *GitHub) FetchDefaultBranch(ctx context.Context, lim FetchLimits) (*FetchedBranch, error) {
	info, err := g.DefaultBranch(ctx)
	if err != nil {
		return nil, err
	}
	return g.push.fetchBranch(ctx, info, lim)
}
