package orchestrator

import "github.com/openagentix/factory/internal/api"

// ConfigFacts is what the decision needs from the loaded configuration. The
// driver fills it from internal/config with FromConfig. The facts must come
// from the commit in Commit, which must be the fetched default branch head.
type ConfigFacts struct {
	// Commit is the commit the configuration was read from.
	Commit string
	// Repository is spec.repository of factory.yaml.
	Repository string
	// MaxOpenAgentPullRequests is spec.maxOpenAgentPullRequests.
	MaxOpenAgentPullRequests int
	// Tasks are every loaded task, in a fixed order.
	Tasks []TaskFacts
}

// TaskFacts is one loaded task.
type TaskFacts struct {
	Name string
	// Runnable is false when the task cannot run on this machine.
	Runnable bool
	Task     *api.Task
}

func (c ConfigFacts) task(name string) (TaskFacts, bool) {
	for _, t := range c.Tasks {
		if t.Name == name {
			return t, true
		}
	}
	return TaskFacts{}, false
}
