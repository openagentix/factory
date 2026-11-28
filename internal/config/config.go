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
// but not allowed, not valid or not served by this build stops the whole load.
// A task file that is not in the commit means that task does not run (record
// 0003), so it is left out; a commit with no task file at all is an error.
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
	"strings"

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
	// ReasonHarness: a worker names a harness that is not in the set.
	ReasonHarness Reason = "harness"
	// ReasonPrompt: the prompt file of a task is missing or empty.
	ReasonPrompt Reason = "prompt"
	// ReasonUnsupported: a task asks for something this build does not serve.
	ReasonUnsupported Reason = "unsupported"
	// ReasonNoTasks: the commit holds no task file.
	ReasonNoTasks Reason = "no-tasks"
)

var phrases = map[Reason]string{
	ReasonRequest:     "the request is not complete",
	ReasonCommit:      "the commit must be a full lower case hex id",
	ReasonMissing:     "the file is not in the commit",
	ReasonRead:        "the file cannot be read",
	ReasonParse:       "the file is not valid",
	ReasonInvalid:     "the files do not fit together",
	ReasonRepository:  "the repository is not the one asked for",
	ReasonHarness:     "a worker names a harness that may not run",
	ReasonPrompt:      "the prompt file is missing or empty",
	ReasonUnsupported: "the task asks for something that is not supported",
	ReasonNoTasks:     "the commit holds no task file",
}

// Error is the one error type of this package. Path is a fixed path of this
// package, never a value read from a file. For a prompt it is the task file
// that names the prompt.
type Error struct {
	Reason Reason
	Path   string
}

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
	// Harnesses is the set of harnesses that may run. A worker that names
	// another one stops the load. It is required.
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
	if _, err := req.Harnesses.Get(factory.Spec.DefaultWorker.Harness); err != nil {
		return nil, &Error{Reason: ReasonHarness, Path: FactoryPath}
	}

	c := &Config{commit: req.Commit, factoryRaw: raw, taskRaw: map[string][]byte{}, prompts: map[string]Prompt{}}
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
		if t.Spec.Method != api.MethodBuiltin && !isPlugin(t.Spec.Method) {
			// A prompt file as a method is not served yet.
			return nil, &Error{Reason: ReasonUnsupported, Path: path}
		}
		if _, err := req.Harnesses.Get(t.Spec.Worker.Harness); err != nil {
			return nil, &Error{Reason: ReasonHarness, Path: path}
		}
		pdata, err := read(ctx, r, req.Commit, api.FactoryDir+"/"+t.Spec.Prompt, MaxPromptBytes)
		if err != nil {
			if ReasonOf(err) == ReasonMissing {
				return nil, &Error{Reason: ReasonPrompt, Path: path}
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
	data, err := r.ReadFile(ctx, commit, path, max)
	switch {
	case err == nil:
		return data, nil
	case errors.Is(err, repo.ErrNoSuchFile):
		return nil, &Error{Reason: ReasonMissing, Path: path}
	default:
		return nil, &Error{Reason: ReasonRead, Path: path}
	}
}

func isPlugin(m string) bool {
	return strings.HasPrefix(m, api.MethodPluginPrefix)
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

// Commit is the commit the configuration came from.
func (c *Config) Commit() string { return c.commit }

// Factory returns a copy of the factory file.
func (c *Config) Factory() *api.Factory {
	f, err := api.ParseFactory(c.factoryRaw)
	if err != nil {
		// Load checked these bytes. This cannot happen.
		panic(fmt.Sprintf("config: stored factory no longer parses: %v", err))
	}
	return f
}

// TaskNames lists the loaded tasks, in the fixed order of TaskNames.
func (c *Config) TaskNames() []string { return append([]string(nil), c.taskOrdered...) }

// Task returns a copy of a loaded task.
func (c *Config) Task(name string) (*api.Task, bool) {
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

// Tasks returns a copy of every loaded task, in the order of TaskNames.
func (c *Config) Tasks() []*api.Task {
	out := make([]*api.Task, 0, len(c.taskOrdered))
	for _, n := range c.taskOrdered {
		t, _ := c.Task(n)
		out = append(out, t)
	}
	return out
}

// Prompt returns a copy of the prompt a task names.
func (c *Config) Prompt(task string) (Prompt, bool) {
	p, ok := c.prompts[task]
	if !ok {
		return Prompt{}, false
	}
	return Prompt{Bytes: append([]byte(nil), p.Bytes...), Hash: p.Hash}, true
}
