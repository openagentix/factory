package orchestrator

import (
	"slices"

	"github.com/openagentix/factory/internal/api"
	"github.com/openagentix/factory/internal/config"
	"github.com/openagentix/factory/internal/harness"
)

// This file is the only one that imports code that can read files or start
// programs, and it holds no decision. It turns what the driver already has
// into the pure types of this package.

// FromConfig turns a loaded configuration into the facts the decision needs.
// A nil configuration is a failed read.
func FromConfig(c *config.Config) Read[ConfigFacts] {
	f := c.Factory()
	if c == nil || f == nil || c.Commit() == "" {
		return Failed[ConfigFacts]("config")
	}
	facts := ConfigFacts{
		Commit:                   c.Commit(),
		Repository:               f.Spec.Repository,
		MaxOpenAgentPullRequests: f.Spec.MaxOpenAgentPullRequests,
	}
	for _, name := range c.AllTaskNames() {
		t, ok := c.LoadedTask(name)
		if !ok {
			return Failed[ConfigFacts]("config")
		}
		run, _ := c.Runnable(name)
		facts.Tasks = append(facts.Tasks, TaskFacts{Name: name, Runnable: run, Task: t})
	}
	return Ok(facts)
}

// PromptParts builds the parts for harness.RenderPrompt. The ticket text
// goes only in Trigger, which the renderer quotes inside its marked block.
// The task prompt and the method text are trusted: they come from the
// default branch and the binary. The trigger input is checked first, so a
// run with a bad input gets no prompt.
func PromptParts(task *api.Task, methodText, taskPrompt, outDir string, in TriggerInput) (harness.PromptParts, error) {
	if _, err := TriggerJSON(in); err != nil {
		return harness.PromptParts{}, err
	}
	return harness.PromptParts{
		Commands:   slices.Clone(task.Spec.Permissions.Commands),
		OutDir:     outDir,
		Method:     task.Spec.Method,
		MethodText: methodText,
		TaskPrompt: taskPrompt,
		Trigger:    TriggerText(in),
	}, nil
}
