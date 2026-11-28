package verify

import (
	"fmt"
	"strings"

	"github.com/openagentix/factory/internal/api"
)

// EvidenceInput is everything the verify stage knows when it builds the
// bundle. The caller supplies the run facts, and the parts come from the
// other functions in this package.
type EvidenceInput struct {
	Run     string
	Task    *api.Task
	Factory *api.Factory

	Goal, Ticket, Attempt int
	Mode                  string
	Method, MethodUsed    string
	Trigger               api.TriggerRef
	// Base and Commit are the commit ids to show.
	Base, Commit string

	// Changes is the change from ChangedFiles. Use an empty set for a run
	// that made no change.
	Changes *ChangeSet
	// Result is the worker's parsed result.json.
	Result  *api.Result
	Denials []api.Denial
	// Checks are the outcomes of RunChecks.
	Checks []CheckOutcome
	// TestPatterns replaces DefaultTestPatterns when not nil.
	TestPatterns []string
	// Worker and Usage are facts the orchestrator knows, never the worker's
	// own words. Worker holds the adapter name and the version read from the
	// program. The model comes from the task file. Usage is what the adapter
	// read from the harness event stream. Result.Harness and Result.Usage
	// are never read.
	Worker WorkerFacts
	Usage  api.Usage
	Limits api.RunLimits
}

// WorkerFacts is what the caller knows about the program that ran.
type WorkerFacts struct {
	// Name is the adapter name. It must equal the harness the task names.
	Name string
	// Version is the version read from the program. It is required.
	Version string
}

// UsageSourceHarness is the source of usage counted from the event stream.
const UsageSourceHarness = "harness"

// Built is the bundle and the facts that later stages and the engineering
// view need and the bundle has no field for.
type Built struct {
	Evidence *api.Evidence
	// Uncovered lists changed files that no claim covers.
	Uncovered []string
}

// BuildEvidence builds the evidence bundle from the parts and validates it.
// It leaves empty what later stages fill: the review, the gate and the
// acceptance states.
//
// Risk is set only when rules 1 and 2 decide it, because they read only
// paths and test files and come first. For every other change, risk stays
// empty until the review ends and ComputeRisk can read all its inputs.
func BuildEvidence(in EvidenceInput) (*Built, error) {
	b, err := buildEvidence(in)
	if err != nil {
		// A zero value, so a caller that skips the error check does not crash.
		return &Built{Evidence: &api.Evidence{}, Uncovered: []string{}}, err
	}
	return b, nil
}

func buildEvidence(in EvidenceInput) (*Built, error) {
	if in.Result == nil || in.Task == nil || in.Factory == nil || in.Changes == nil {
		return nil, fmt.Errorf("evidence: result, task, factory and changes are required")
	}
	if err := checkWorkerFacts(in); err != nil {
		return nil, err
	}
	cs := in.Changes
	paths := cs.Paths()
	tests, err := ClassifyTestFiles(cs, in.TestPatterns)
	if err != nil {
		return nil, fmt.Errorf("evidence: %w", err)
	}
	protected, err := CheckProtected(in.Factory, in.Task, cs)
	if err != nil {
		return nil, fmt.Errorf("evidence: %w", err)
	}
	ev := &api.Evidence{
		SchemaVersion:    api.SchemaVersion,
		Run:              in.Run,
		Task:             in.Task.Metadata.Name,
		Goal:             in.Goal,
		Ticket:           in.Ticket,
		Attempt:          in.Attempt,
		Mode:             in.Mode,
		Method:           in.Method,
		MethodUsed:       in.MethodUsed,
		Trigger:          in.Trigger,
		Worker:           api.HarnessInfo{Name: in.Worker.Name, Version: in.Worker.Version, Model: in.Task.Spec.Worker.Model},
		Base:             in.Base,
		Commit:           in.Commit,
		Diff:             api.DiffSummary{Files: len(paths), Added: cs.Added, Removed: cs.Removed, Paths: nonNil(paths)},
		Claims:           in.Result.Claims,
		Rulings:          in.Result.Rulings,
		Denials:          in.Denials,
		ProtectedPaths:   protected,
		TestFilesChanged: tests.Changed,
		TestFilesAdded:   tests.Added,
		Acceptance:       []api.AcceptanceEntry{},
		Usage:            in.Usage,
		Limits:           in.Limits,
	}
	// Locally the harness counts and nothing enforces a limit.
	ev.Usage.Source, ev.Usage.Enforced = UsageSourceHarness, false
	if ev.Claims == nil {
		ev.Claims = []api.Claim{}
	}
	if ev.Rulings == nil {
		ev.Rulings = []api.Ruling{}
	}
	if ev.Denials == nil {
		ev.Denials = []api.Denial{}
	}
	ev.Checks = []api.CheckResult{}
	for _, c := range in.Checks {
		ev.Checks = append(ev.Checks, c.Result)
	}
	if len(paths) > 0 {
		r, ok, err := PreliminaryRisk(RiskInput{
			Changes:              cs,
			RiskPaths:            in.Factory.Spec.RiskPaths,
			ExistingTestsChanged: tests.Changed,
		})
		if err != nil {
			return nil, fmt.Errorf("evidence: %w", err)
		}
		if ok {
			ev.Risk = r
		}
	}
	if err := ev.Validate(); err != nil {
		return nil, fmt.Errorf("evidence: %w", err)
	}
	return &Built{Evidence: ev, Uncovered: UncoveredFiles(cs, in.Result.Claims)}, nil
}

// checkWorkerFacts refuses missing or mismatched worker facts. There is no
// default: a bundle with a guessed worker would be a false record.
func checkWorkerFacts(in EvidenceInput) error {
	switch {
	case strings.TrimSpace(in.Worker.Name) == "":
		return fmt.Errorf("evidence: the worker name is required from the caller")
	case strings.TrimSpace(in.Worker.Version) == "":
		return fmt.Errorf("evidence: the worker version is required from the caller")
	case in.Worker.Name != in.Task.Spec.Worker.Harness:
		return fmt.Errorf("evidence: the harness that ran is not the harness the task names")
	case in.Usage.Billing == "":
		return fmt.Errorf("evidence: the usage is required from the caller")
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
