package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/engine"
	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/redact"
	"github.com/openagentix/factory/internal/repo"
	"github.com/openagentix/factory/internal/runner"
	"github.com/openagentix/factory/internal/settings"
	"github.com/openagentix/factory/internal/store"
	"github.com/openagentix/factory/internal/store/sqlite"
	"github.com/openagentix/factory/internal/tokens"
)

// This file holds what "oxf init --repo" and "oxf run --repo" share: the
// parts that are made once at start, in the order of record 0003 (locks,
// settings, token, redaction filter, host, store, mirror).

// world is what the command talks to on the git host: the host and the fetch
// of the default branch. Production gives the GitHub client for both. Tests
// give the fake host and a fetcher of a local repository.
type world struct {
	Host    githost.Proposer
	Fetcher engine.Fetcher
}

// realEnv is for tests. The command line has no flag for any of it, and a zero
// value is production.
type realEnv struct {
	// OpenMachine takes the two locks and reads the settings. Nil means
	// settings.Open.
	OpenMachine func() (*settings.Machine, error)
	// Tokens makes the token source. onSecret must be called with every token
	// value the source reads. Nil means tokens.NewSystem.
	Tokens func(onSecret func(string)) (tokens.Source, error)
	// NewWorld makes the host. Nil means the GitHub client.
	NewWorld func(ctx context.Context, r githost.Repo, tok githost.ProposeToken) (world, error)

	// Stdin is read by oxf init for its yes. StdinTerminal says whether it is
	// a terminal. Nil Stdin means os.Stdin.
	Stdin         io.Reader
	StdinTerminal func() bool

	// Signals gives the stop signals. Nil means the interrupt and terminate
	// signals of the system.
	Signals <-chan os.Signal
	// Interval is the wait between two cycles. Zero means the poll interval of
	// factory.yaml, never less than minInterval.
	Interval time.Duration

	// After gives the wait between two cycles. Nil means time.After. Tests
	// record the wait and answer at once.
	After func(d time.Duration) <-chan time.Time
	// OnDriverConfig is told of the DriverConfig the command built, before
	// the driver is made.
	OnDriverConfig func(engine.DriverConfig)

	// The four below let a test run a stub harness. They exist only here, in
	// code: nothing outside a test can set them. Without Harnesses the set
	// comes from the machine settings and the stub is never in it.
	Harnesses  *harness.Set
	Demo       bool
	Programs   map[string]string
	StubScript func(runID string) (string, error)
	// Runner and ReadVersion replace the local runner and the version call.
	Runner      runner.Runner
	ReadVersion func(ctx context.Context, program string) (string, error)
	// Environ is the environment the driver passes on, in part. Nil means the
	// environment of the process.
	Environ []string
}

func (e realEnv) openMachine() (*settings.Machine, error) {
	if e.OpenMachine != nil {
		return e.OpenMachine()
	}
	return settings.Open()
}

func (e realEnv) stdin() io.Reader {
	if e.Stdin != nil {
		return e.Stdin
	}
	return os.Stdin
}

func (e realEnv) stdinIsTerminal() bool {
	if e.StdinTerminal != nil {
		return e.StdinTerminal()
	}
	if e.Stdin != nil {
		return false
	}
	return isTerminal(os.Stdin)
}

// Fixed values of the command.
const (
	// defaultInterval is the wait between cycles when factory.yaml has none.
	defaultInterval = 60 * time.Second
	// minInterval is the shortest wait the command accepts from factory.yaml.
	// The driver counts its own-side failures in cycles, so a wait of a few
	// seconds would make that bound a few seconds long.
	minInterval = 30 * time.Second

	repositoryFile = "repository"
	factoryAuthor  = "oxf factory"
	// The address is not a real one. The host takes it as it is.
	factoryEmail = "oxf-factory@users.noreply.invalid"
)

var (
	ownerRE = regexp.MustCompile(`\A[A-Za-z0-9][A-Za-z0-9-]{0,38}\z`)
	nameRE  = regexp.MustCompile(`\A[A-Za-z0-9._][A-Za-z0-9._-]{0,99}\z`)
)

// parseRepo splits owner/name. It accepts nothing else.
func parseRepo(s string) (githost.Repo, bool) {
	owner, name, ok := strings.Cut(s, "/")
	if !ok || !ownerRE.MatchString(owner) || !nameRE.MatchString(name) || name == "." || name == ".." {
		return githost.Repo{}, false
	}
	return githost.Repo{Owner: owner, Name: name}, true
}

// session is what "init" and "run" hold after a good start: the locks, the
// filter, the host, the store and the mirror. Close gives them back.
type session struct {
	env      realEnv
	machine  *settings.Machine
	filter   *redact.Filter
	out, err io.Writer // behind the filter
	world    world
	repo     githost.Repo
	name     string // owner/name as given
	st       store.Store
	mirror   *repo.Repo
	harness  *harness.Set
	programs map[string]string
	closers  []func()
	bound    bool
}

func (s *session) Close() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

// openSession does the start in the order of record 0003 and records 1 and 2.
// It returns a fixed sentence on a refusal. The sentence holds no token and no
// text of the host. The caller prints it and exits 1.
func openSession(ctx context.Context, env realEnv, name string, repoName githost.Repo, stdout, stderr io.Writer) (*session, string) {
	s := &session{env: env, repo: repoName, name: name}
	fail := func(sentence string) (*session, string) {
		s.Close()
		return nil, sentence
	}
	// 1. The two locks come first, before the store or anything else.
	m, err := env.openMachine()
	if err != nil {
		// The text of the settings package names a file or a field of this
		// machine. It never holds a token or the text of a host.
		return fail("Check 1 failed: the machine settings or the locks are not ready. " + oneLine(err.Error()) + " Fix that, then start again.")
	}
	s.machine = m
	s.closers = append(s.closers, func() { _ = m.Close() })

	// 2. The propose token, and the filter that holds it.
	var secrets []string
	src, err := s.tokenSource(&secrets)
	if err != nil {
		return fail("Check 2 failed: the credential store cannot be used on this system. Only macOS and Linux with a desktop secret service are supported.")
	}
	tok, err := src.Propose(ctx, name)
	if err != nil {
		return fail("Check 2 failed: the propose token for " + name + " cannot be read from the credential store. Store it with the tool of your system, then start again.")
	}
	if len(secrets) == 0 {
		// A token that no filter knows is a token that could be printed.
		return fail("Check 2 failed: the propose token for " + name + " was read, but the filter that removes it from the output could not be made. Nothing was started.")
	}
	f, err := redact.New(secrets...)
	if err != nil {
		return fail(fmt.Sprintf("Check 2 failed: the propose token for %s is shorter than %d characters. The factory could not remove it from its own output, so it refuses to use it.", name, redact.MinSecretLen))
	}
	s.filter = f
	wo, we := f.NewWriter(stdout), f.NewWriter(stderr)
	s.out, s.err = wo, we
	s.closers = append(s.closers, func() { _ = wo.Close(); _ = we.Close() })

	// 3. The host.
	mk := env.NewWorld
	if mk == nil {
		mk = realWorld
	}
	w, err := mk(ctx, repoName, tok)
	if err != nil || w.Host == nil || w.Fetcher == nil {
		return fail("Check 2 failed: the client of the git host could not be made.")
	}
	s.world = w

	// 4. The harnesses of this machine.
	if env.Harnesses != nil {
		s.harness, s.programs = env.Harnesses, env.Programs
	} else {
		set, err := harness.Adapters(m.Settings.Harnesses, false, "")
		if err != nil {
			return fail("Check 1 failed: the harness programs in the machine settings cannot be used. Use claude-code or codex with an absolute path.")
		}
		s.harness = set
		s.programs = map[string]string{}
		for _, h := range m.Settings.Harnesses {
			s.programs[h.Name] = h.Path
		}
	}

	// 5. The data directory: the store and the mirror, for this repository only.
	data := m.Settings.DataDir
	if sentence := s.checkBinding(data); sentence != "" {
		return fail(sentence)
	}
	st, err := sqlite.Open(ctx, filepath.Join(data, "oxf.db"))
	if err != nil {
		return fail("Check 1 failed: the database in the data directory cannot be opened.")
	}
	s.st = st
	s.closers = append(s.closers, func() { _ = st.Close() })
	mirror, err := openMirror(filepath.Join(data, "factory.git"))
	if err != nil {
		return fail("Check 1 failed: the repository of the factory in the data directory cannot be opened.")
	}
	s.mirror = mirror
	return s, ""
}

func (s *session) tokenSource(secrets *[]string) (tokens.Source, error) {
	on := func(v string) { *secrets = append(*secrets, v) }
	if s.env.Tokens != nil {
		return s.env.Tokens(on)
	}
	return tokens.NewSystem(on)
}

// checkBinding reads the binding of the data directory. It writes nothing. A
// directory that belongs to another repository, or whose file is damaged, is
// refused. A directory with no file is fine: the file is written by bind,
// after the checks.
func (s *session) checkBinding(data string) string {
	switch readBinding(data, s.name) {
	case bindMatches:
		s.bound = true
	case bindOther:
		return "Check 1 failed: this data directory already belongs to another repository. Use a data directory of its own for " + s.name + "."
	case bindDamaged:
		return "Check 1 failed: the file " + repositoryFile + " in the data directory is damaged. It must be a plain file with one line, owner/name. Delete it only if you are sure which repository this directory belongs to."
	}
	return ""
}

// bind writes the binding file when there is none.
func (s *session) bind() error {
	if s.bound {
		return nil
	}
	if err := writeBinding(s.machine.Settings.DataDir, s.name); err != nil {
		return err
	}
	s.bound = true
	return nil
}

func openMirror(dir string) (*repo.Repo, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := repo.Init(dir); err != nil {
			return nil, err
		}
	}
	return repo.Open(dir)
}

// oneLine puts a message on one line and cuts it.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// realWorld is the GitHub client and its fetch.
func realWorld(_ context.Context, r githost.Repo, tok githost.ProposeToken) (world, error) {
	gh, err := githost.NewGitHub(githost.GitHubConfig{Repo: r, Propose: tok})
	if err != nil {
		return world{}, err
	}
	return world{Host: gh, Fetcher: engine.GitHubFetcher{Host: gh}}, nil
}

// loadDefaultConfig fetches the default branch, copies it into the mirror and
// loads the configuration from exactly that commit, as a cycle does. The
// reason is a fixed code. It is "" when the configuration loaded.
func (s *session) loadDefaultConfig(ctx context.Context) (*config.Config, string) {
	fb, err := s.world.Fetcher.Fetch(ctx)
	if err != nil || fb == nil {
		return nil, "fetch"
	}
	defer fb.Close()
	commit := fb.Commit()
	old, err := s.mirror.MirrorHead(ctx)
	if err != nil {
		return nil, "mirror"
	}
	if err := s.mirror.AdoptMirror(ctx, fb.GitDir(), commit, old, repo.Limits{}); err != nil {
		return nil, "adopt"
	}
	cfg, err := config.Load(ctx, s.mirror, config.Request{Commit: commit, Repository: s.name, Harnesses: s.harness})
	if err != nil {
		code := string(config.ReasonOf(err))
		if !regexp.MustCompile(`\A[a-z0-9_]{1,40}\z`).MatchString(code) {
			code = "config"
		}
		return nil, code
	}
	return cfg, ""
}
