// Package config loads the factory configuration from one commit of the
// factory's own repository (record 0003, Configuration).
//
// Only fixed paths are read: .factory/factory.yaml, one file per known task
// name under .factory/tasks/, and the prompt file each task names. They are
// read from git objects at the commit the caller passes, through
// repo.ReadFile. The loader never reads a working copy, a branch name or a
// local path.
//
// Everything is checked before a value is returned. Any file that is present
// but not allowed or not valid stops the whole load, and so does a task or the
// factory file that names the stub harness when the stub is not in the set.
// A task file that is not in the commit means that task does not run (record
// 0003), so it is left out; a commit with no task file at all is an error.
//
// Two things do not stop the load but make one task not runnable here: it
// names a harness that is not installed on this machine, or it asks for
// something the engine does not serve yet. Runnable and NotRunnable say which,
// with a stored reason code.
//
// A file's text is untrusted. It may hold a prompt attack or a secret. An
// error from this package holds a fixed phrase and a fixed path, never a
// piece of a file.
package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/harness"
	"github.com/openagentix/factory/internal/repo"
)

// Size caps, in bytes, for each file.
const (
	MaxFactoryBytes = 64 << 10
	MaxTaskBytes    = 64 << 10
	MaxPromptBytes  = 256 << 10
)

// Fixed paths.
const (
	FactoryPath = api.FactoryDir + "/factory.yaml"
	tasksDir    = api.FactoryDir + "/tasks/"
)

// TaskNames is the fixed list of task names the loader looks for. There is
// no tree listing, so a task file with another name is never read.
var TaskNames = []string{
	api.TaskOnboard, api.TaskAcceptance, api.TaskImplement, api.TaskFixCI,
	api.TaskReview, api.TaskBrainstorm, api.TaskDecompose,
}

// Reason is a short code for why a load failed. A caller may store it. The
// codes do not change.
type Reason string

const (
	// ReasonRequest: the request is not complete (no harness set).
	ReasonRequest Reason = "request"
	// ReasonCommit: the commit is not a full lower case hex id.
	ReasonCommit Reason = "commit"
	// ReasonMissing: factory.yaml is not in the commit.
	ReasonMissing Reason = "missing"
	// ReasonRead: a file is there but cannot be read: a link, a directory,
	// over its size cap, or a failing read.
	ReasonRead Reason = "read"
	// ReasonParse: a file is not valid YAML, holds an unknown field or fails
	// validation.
	ReasonParse Reason = "parse"
	// ReasonInvalid: the files are valid alone but do not fit together.
	ReasonInvalid Reason = "invalid"
	// ReasonRepository: spec.repository is not the repository asked for.
	ReasonRepository Reason = "repository"
	// ReasonHarness: a worker names the stub harness and the stub is not in
	// the set. This stops the load.
	ReasonHarness Reason = "harness"
	// ReasonHarnessNotInstalled: the task names a harness that is not
	// installed on this machine. The task is not runnable here.
	ReasonHarnessNotInstalled Reason = "harness_not_installed"
	// ReasonCanceled: the context ended. The error wraps the context error.
	ReasonCanceled Reason = "canceled"
	// ReasonPrompt: the prompt file of a task is missing or empty.
	ReasonPrompt Reason = "prompt"
	// ReasonUnsupported: a task asks for something this build does not serve.
	ReasonUnsupported Reason = "unsupported"
	// ReasonNoTasks: the commit holds no task file.
	ReasonNoTasks Reason = "no-tasks"
)

var phrases = map[Reason]string{
	ReasonRequest:             "the request is not complete",
	ReasonCommit:              "the commit must be a full lower case hex id",
	ReasonMissing:             "the file is not in the commit",
	ReasonRead:                "the file cannot be read",
	ReasonParse:               "the file is not valid",
	ReasonInvalid:             "the files do not fit together",
	ReasonRepository:          "the repository is not the one asked for",
	ReasonHarness:             "a worker names a harness that may not run",
	ReasonHarnessNotInstalled: "the task names a harness that is not installed here",
	ReasonCanceled:            "the load was cancelled",
	ReasonPrompt:              "the prompt file is missing or empty",
	ReasonUnsupported:         "the task asks for something that is not supported",
	ReasonNoTasks:             "the commit holds no task file",
}

// Error is the one error type of this package. Path is a fixed path of this
// package, never a value read from a file. For a prompt it is the task file
// that names the prompt.
type Error struct {
	Reason Reason
	Path   string
	// cause is the context error for ReasonCanceled. It is never printed.
	cause error
}

// Unwrap returns the context error of a cancelled load.
func (e *Error) Unwrap() error { return e.cause }

func (e *Error) Error() string {
	p, ok := phrases[e.Reason]
	if !ok {
		p = "the load failed"
	}
	if e.Path == "" {
		return "config: " + p
	}
	return "config: " + p + " (" + e.Path + ")"
}

// ReasonOf returns the reason code of an error from Load, or "".
func ReasonOf(err error) Reason {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// Reader is the one read the loader needs. *repo.Repo has it.
type Reader interface {
	// Resolve turns a revision into a full commit id. The loader asks it
	// about the commit it was given and refuses unless the answer is the
	// same id, so an annotated tag or a tree id is not taken for a commit.
	Resolve(ctx context.Context, rev string) (string, error)
	ReadFile(ctx context.Context, commit, path string, maxBytes int64) ([]byte, error)
}

// Request says what to load.
type Request struct {
	// Commit is the commit to read, a full lower case hex id. In production
	// it is the commit at repo.MirrorRef.
	Commit string
	// Repository is the repository the factory works on, as owner/name.
	// spec.repository must equal it in ASCII lower case.
	Repository string
	// Harnesses is the set of harnesses that may run here. A worker that
	// names the stub when the set has none stops the load. A task that names
	// another harness that is not in the set is not runnable here. It is
	// required.
	Harnesses *harness.Set
}

// Prompt is a prompt file and its hash.
type Prompt struct {
	Bytes []byte
	// Hash is the SHA-256 of Bytes, in hex.
	Hash string
}

// Config is what one load returned. It does not change: each method returns
// a copy.
type Config struct {
	commit      string
	factoryRaw  []byte
	taskRaw     map[string][]byte
	prompts     map[string]Prompt
	taskOrdered []string
	blocked     map[string]Reason
}

// Blocked says that a loaded task cannot run on this machine, and why.
type Blocked struct {
	Task   string
	Reason Reason
}

var (
	fullID   = regexp.MustCompile(`\A(?:[0-9a-f]{40}|[0-9a-f]{64})\z`)
	repoName = regexp.MustCompile(`\A[A-Za-z0-9._-]+/[A-Za-z0-9._-]+\z`)
)

// Load reads and checks the configuration at one commit.
func Load(ctx context.Context, r Reader, req Request) (*Config, error) {
	if r == nil || req.Harnesses == nil {
		return nil, &Error{Reason: ReasonRequest}
	}
	if !fullID.MatchString(req.Commit) {
		return nil, &Error{Reason: ReasonCommit}
	}
	if err := ctx.Err(); err != nil {
		return nil, canceled("", err)
	}
	got, err := r.Resolve(ctx, req.Commit)
	if err != nil {
		if ctx.Err() != nil {
			return nil, canceled("", ctx.Err())
		}
		return nil, &Error{Reason: ReasonCommit}
	}
	if got != req.Commit {
		return nil, &Error{Reason: ReasonCommit}
	}
	if !repoName.MatchString(req.Repository) {
		return nil, &Error{Reason: ReasonRepository, Path: FactoryPath}
	}

	raw, err := read(ctx, r, req.Commit, FactoryPath, MaxFactoryBytes)
	if err != nil {
		return nil, err
	}
	factory, err := api.ParseFactory(raw)
	if err != nil {
		return nil, &Error{Reason: ReasonParse, Path: FactoryPath}
	}
	if asciiLower(factory.Spec.Repository) != asciiLower(req.Repository) {
		return nil, &Error{Reason: ReasonRepository, Path: FactoryPath}
	}
	if err := checkStub(req.Harnesses, factory.Spec.DefaultWorker.Harness); err != nil {
		return nil, &Error{Reason: ReasonHarness, Path: FactoryPath}
	}

	c := &Config{commit: req.Commit, factoryRaw: raw, taskRaw: map[string][]byte{}, prompts: map[string]Prompt{}, blocked: map[string]Reason{}}
	var tasks []*api.Task
	for _, name := range TaskNames {
		path := tasksDir + name + ".yaml"
		data, err := read(ctx, r, req.Commit, path, MaxTaskBytes)
		if err != nil {
			if ReasonOf(err) == ReasonMissing {
				continue
			}
			return nil, err
		}
		t, err := api.ParseTask(data)
		if err != nil {
			return nil, &Error{Reason: ReasonParse, Path: path}
		}
		if t.Metadata.Name != name {
			return nil, &Error{Reason: ReasonInvalid, Path: path}
		}
		if err := checkStub(req.Harnesses, t.Spec.Worker.Harness); err != nil {
			return nil, &Error{Reason: ReasonHarness, Path: path}
		}
		if why := blockedReason(req.Harnesses, name, t); why != "" {
			c.blocked[name] = why
		}
		pdata, err := read(ctx, r, req.Commit, api.FactoryDir+"/"+t.Spec.Prompt, MaxPromptBytes)
		if err != nil {
			switch ReasonOf(err) {
			case ReasonMissing:
				return nil, &Error{Reason: ReasonPrompt, Path: path}
			case ReasonCanceled:
				return nil, canceled(path, errors.Unwrap(err))
			}
			return nil, &Error{Reason: ReasonRead, Path: path}
		}
		if len(bytes.TrimSpace(pdata)) == 0 {
			return nil, &Error{Reason: ReasonPrompt, Path: path}
		}
		sum := sha256.Sum256(pdata)
		c.taskRaw[name] = data
		c.prompts[name] = Prompt{Bytes: pdata, Hash: hex.EncodeToString(sum[:])}
		c.taskOrdered = append(c.taskOrdered, name)
		tasks = append(tasks, t)
	}
	if len(tasks) == 0 {
		return nil, &Error{Reason: ReasonNoTasks}
	}
	if err := api.ValidateFactoryAndTasks(factory, tasks); err != nil {
		return nil, &Error{Reason: ReasonInvalid, Path: FactoryPath}
	}
	return c, nil
}

// read reads one fixed path. It never returns the reader's own error text,
// which can hold a path or a piece of an object.
func read(ctx context.Context, r Reader, commit, path string, max int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, canceled(path, err)
	}
	data, err := r.ReadFile(ctx, commit, path, max)
	// A context that ended is never a missing or a refused file.
	if cerr := ctx.Err(); cerr != nil {
		return nil, canceled(path, cerr)
	}
	switch {
	case err == nil:
		return data, nil
	case errors.Is(err, repo.ErrNoSuchFile):
		return nil, &Error{Reason: ReasonMissing, Path: path}
	default:
		return nil, &Error{Reason: ReasonRead, Path: path}
	}
}

// checkStub refuses the stub harness when the set does not hold it. The
// stub never runs outside demo mode.
func checkStub(set *harness.Set, name string) error {
	if name != api.HarnessStub {
		return nil
	}
	_, err := set.Get(name)
	return err
}

// blockedReason says why a task cannot run on this machine, or "". What the
// engine does not serve yet comes first, because it is true on every machine.
func blockedReason(set *harness.Set, name string, t *api.Task) Reason {
	switch {
	case name == api.TaskBrainstorm || name == api.TaskDecompose:
		return ReasonUnsupported
	case t.Spec.Trigger.Kind() == "schedule":
		return ReasonUnsupported
	case t.Spec.Method != api.MethodBuiltin:
		// A plugin or a prompt file as a method is not served yet.
		return ReasonUnsupported
	}
	if _, err := set.Get(t.Spec.Worker.Harness); err != nil {
		return ReasonHarnessNotInstalled
	}
	return ""
}

// canceled builds the error for a context that ended.
func canceled(path string, cause error) *Error {
	return &Error{Reason: ReasonCanceled, Path: path, cause: cause}
}

// asciiLower lowers only A to Z. Unicode folding is never used, so two names
// that differ by a character like the Kelvin sign stay different.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// Commit is the commit the configuration came from. A nil Config answers "".
func (c *Config) Commit() string {
	if c == nil {
		return ""
	}
	return c.commit
}

// Factory returns a copy of the factory file. A nil Config answers nil.
func (c *Config) Factory() *api.Factory {
	if c == nil || c.factoryRaw == nil {
		return nil
	}
	f, err := api.ParseFactory(c.factoryRaw)
	if err != nil {
		// Load checked these bytes. This cannot happen.
		panic(fmt.Sprintf("config: stored factory no longer parses: %v", err))
	}
	return f
}

// The accessors without "Loaded" or "All" in the name serve only the tasks
// that can run here. A caller that forgets to ask Runnable cannot get a task
// that looks usable and is not. The accessors with "Loaded" or "All" in the
// name serve every task that was loaded, for display only. Every method
// answers empty on a nil Config.

// TaskNames lists the runnable tasks, in the fixed order of TaskNames.
func (c *Config) TaskNames() []string { return c.names(true) }

// AllTaskNames lists every loaded task, runnable or not. For display only.
func (c *Config) AllTaskNames() []string { return c.names(false) }

func (c *Config) names(runnableOnly bool) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, n := range c.taskOrdered {
		if _, bad := c.blocked[n]; bad && runnableOnly {
			continue
		}
		out = append(out, n)
	}
	return out
}

// Task returns a copy of a runnable task. A task that is loaded but cannot
// run here is not served: see LoadedTask.
func (c *Config) Task(name string) (*api.Task, bool) {
	if ok, _ := c.Runnable(name); !ok {
		return nil, false
	}
	return c.LoadedTask(name)
}

// LoadedTask returns a copy of any loaded task, runnable or not. For display
// only: never start a run from it without asking Runnable.
func (c *Config) LoadedTask(name string) (*api.Task, bool) {
	if c == nil {
		return nil, false
	}
	raw, ok := c.taskRaw[name]
	if !ok {
		return nil, false
	}
	t, err := api.ParseTask(raw)
	if err != nil {
		panic(fmt.Sprintf("config: stored task no longer parses: %v", err))
	}
	return t, true
}

// Tasks returns a copy of every runnable task, in the order of TaskNames.
func (c *Config) Tasks() []*api.Task {
	var out []*api.Task
	for _, n := range c.TaskNames() {
		t, _ := c.Task(n)
		out = append(out, t)
	}
	return out
}

// Prompt returns a copy of the prompt of a runnable task. A task that cannot
// run here has none: see LoadedPrompt.
func (c *Config) Prompt(task string) (Prompt, bool) {
	if ok, _ := c.Runnable(task); !ok {
		return Prompt{}, false
	}
	return c.LoadedPrompt(task)
}

// LoadedPrompt returns a copy of the prompt of any loaded task. For display
// only.
func (c *Config) LoadedPrompt(task string) (Prompt, bool) {
	if c == nil {
		return Prompt{}, false
	}
	p, ok := c.prompts[task]
	if !ok {
		return Prompt{}, false
	}
	return Prompt{Bytes: append([]byte(nil), p.Bytes...), Hash: p.Hash}, true
}

// Runnable says whether a task can run on this machine. When it cannot, the
// reason is a stored code: ReasonUnsupported, ReasonHarnessNotInstalled, or
// ReasonMissing for a task that was not loaded.
func (c *Config) Runnable(task string) (bool, Reason) {
	if c == nil {
		return false, ReasonMissing
	}
	if _, ok := c.taskRaw[task]; !ok {
		return false, ReasonMissing
	}
	if why, bad := c.blocked[task]; bad {
		return false, why
	}
	return true, ""
}

// NotRunnable lists the loaded tasks that cannot run here, with the reason,
// in the order of TaskNames.
func (c *Config) NotRunnable() []Blocked {
	if c == nil {
		return nil
	}
	var out []Blocked
	for _, n := range c.taskOrdered {
		if why, bad := c.blocked[n]; bad {
			out = append(out, Blocked{Task: n, Reason: why})
		}
	}
	return out
}
