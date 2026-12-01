package orchestrator

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/openagentix/factory/internal/api"
)

// Every text the factory writes to the git host after a run is built here.
// Each is a fixed phrase, then the run id and the attempt in code spans, then
// the run marker line. The builders take codes and numbers, never worker
// text, check output, error text or ticket text.
//
// Which path posts them: none yet. These texts END WITH their marker line.
// githost's PostComment adds a marker of its own and breaks every comment
// opener in the text it is given, so a text from FailureComment,
// NeedsHumanComment, QuestionComment or NoAnswerComment must not go through
// PostComment as it is: the marker would be broken and a second one added.
// The driver that posts them must keep the line or strip it and pass the id.
// The goal comments at the end of this file hold no marker line for that
// reason, and the goal executor in internal/engine refuses a text with one. The one exception is
// a list of paths or questions, which goes only through Fence.

var slotRE = regexp.MustCompile(`\A[A-Za-z0-9_-]{1,32}\z`)

var failurePhrases = map[string]string{
	"check_failed":         "The checks did not pass, so nothing was published for this attempt.",
	"protected_path":       "A protected path was changed, so nothing was published for this attempt.",
	"acceptance_regressed": "A working acceptance check stopped working, so nothing was published for this attempt.",
	"review_disagrees":     "The independent review did not agree, so nothing was published for this attempt.",
	"person_said_no":       "A person said no to the consequence, so this attempt was taken back.",
	"no_change":            "The run made no change, so nothing was published for this attempt.",
	"bad_result":           "The run did not leave a result the factory could read, so nothing was published for this attempt.",
	"deadline":             "The run did not finish in time, so nothing was published for this attempt.",
	"pull_request_closed":  "The pull request of this change was closed, so this attempt ended.",
	api.EndClaimLost:       "The claim on this ticket was lost, so the run stopped. No attempt was used.",
	api.EndGoalNotApproved: "The goal is no longer approved, so the run stopped. No attempt was used.",
	api.EndCutOff:          "The run was cut off. No attempt was used.",
	api.EndNoProcess:       "The run had no process, so it ended. An attempt was used.",
}

var needsHumanPhrases = map[string]string{
	WhyAttempts:  "This ticket used all its attempts. It needs a person.",
	WhyCutOffs:   "This ticket was cut off three times. It needs a person.",
	WhyClaimLost: "This ticket lost its claim three times. It needs a person.",
}

const (
	maxPaths     = 10
	maxPathBytes = 200
	maxFenceText = 4000
)

// FailureInput is everything a failure comment may hold.
type FailureInput struct {
	// Reason is an end reason: a rework reason, claim_lost,
	// goal_not_approved, cut_off or no_process.
	Reason  string
	Run     string
	Attempt int
	// Slot is the publish step slot of the comment.
	Slot string
	// Paths are optional. They come from the change, so they are shown only
	// in a fenced block, at most ten.
	Paths []string
}

// RunMarkerLine is the last line of every factory comment:
// <!-- oxf:run id=<run id>.<slot> -->. The run id and the slot are checked.
func RunMarkerLine(run, slot string) (string, error) {
	if !api.ValidRunID(run) {
		return "", errors.New("orchestrator: not a run id")
	}
	if !slotRE.MatchString(slot) {
		return "", errors.New("orchestrator: not a slot")
	}
	return "<!-- oxf:run id=" + run + "." + slot + " -->", nil
}

func runLine(run string, attempt int) (string, error) {
	if !api.ValidRunID(run) {
		return "", errors.New("orchestrator: not a run id")
	}
	if attempt < 1 {
		return "", errors.New("orchestrator: attempt must be 1 or more")
	}
	return "Run `" + run + "`, attempt `" + strconv.Itoa(attempt) + "`.", nil
}

// FailureComment builds the comment of a failed run. An unknown reason is an
// error: there is no generic text.
func FailureComment(in FailureInput) (string, error) {
	phrase, ok := failurePhrases[in.Reason]
	if !ok {
		return "", errors.New("orchestrator: no text for this end reason")
	}
	parts, err := commentParts(phrase, in.Run, in.Attempt, in.Slot)
	if err != nil {
		return "", err
	}
	if len(in.Paths) > 0 {
		var lines []string
		for i, p := range in.Paths {
			if i == maxPaths {
				break
			}
			p, _ = cutUTF8(strings.Join(strings.Fields(CleanText(p)), " "), maxPathBytes)
			if p != "" {
				lines = append(lines, p)
			}
		}
		if block := Fence(strings.Join(lines, "\n"), maxFenceText); block != "" {
			parts = append(parts[:2], block, parts[2])
		}
	}
	return strings.Join(parts, "\n\n"), nil
}

// commentParts returns the phrase, the run line and the marker line.
func commentParts(phrase, run string, attempt int, slot string) ([]string, error) {
	line, err := runLine(run, attempt)
	if err != nil {
		return nil, err
	}
	marker, err := RunMarkerLine(run, slot)
	if err != nil {
		return nil, err
	}
	return []string{phrase, line, marker}, nil
}

// NeedsHumanComment builds the comment that goes with the label
// factory:needs-human. why is WhyAttempts, WhyCutOffs or WhyClaimLost.
func NeedsHumanComment(why, run string, attempt int, slot string) (string, error) {
	phrase, ok := needsHumanPhrases[why]
	if !ok {
		return "", errors.New("orchestrator: no text for this reason")
	}
	parts, err := commentParts(phrase+"\n\nRemove the label `factory:needs-human` when the ticket is ready to try again.", run, attempt, slot)
	if err != nil {
		return "", err
	}
	return strings.Join(parts, "\n\n"), nil
}

const maxQuestions = 10

// QuestionComment builds the comment for a run that ended with questions.
// The questions are the worker's words, so they go in one fenced block. At
// least one must hold text.
func QuestionComment(run string, attempt int, slot string, questions []string) (string, error) {
	var lines []string
	for _, q := range questions {
		if len(lines) == maxQuestions {
			break
		}
		q, _ = cutUTF8(strings.TrimSpace(CleanText(q)), 1000)
		if q != "" {
			lines = append(lines, fmt.Sprintf("%d. %s", len(lines)+1, q))
		}
	}
	block := Fence(strings.Join(lines, "\n"), maxFenceText)
	if block == "" {
		return "", errors.New("orchestrator: a question comment needs at least one question")
	}
	parts, err := commentParts("The run ended with a question for a person. Answer it in a comment on this ticket, then remove the label `factory:needs-human`.", run, attempt, slot)
	if err != nil {
		return "", err
	}
	parts = append(parts[:2], block, parts[2])
	return strings.Join(parts, "\n\n"), nil
}

// NoAnswerComment is the comment that goes with the label put back on a
// ticket whose question has no answer (record 0003).
func NoAnswerComment(run string, attempt int, slot string) (string, error) {
	p, err := commentParts("No answer was found, so the ticket stays stopped.\n\nAnswer the question in a comment on this ticket, then remove the label `factory:needs-human` again.", run, attempt, slot)
	if err != nil {
		return "", err
	}
	return strings.Join(p, "\n\n"), nil
}

// Comments on a goal issue (record 0003, "Approving a quick-lane goal"). They
// are text only. The git host adds the marker line when the comment is posted
// with the id from GoalMarkerID, so these builders write none.

// GoalMarkerID is the id for a marker on a goal issue, like "goal-40.echo".
// The git host puts it in a run marker line.
func GoalMarkerID(goal int, slot string) (string, error) {
	if goal < 1 {
		return "", errors.New("orchestrator: a goal number must be 1 or more")
	}
	if !slotRE.MatchString(slot) || strings.Contains(slot, ".") {
		return "", errors.New("orchestrator: not a slot")
	}
	id := "goal-" + strconv.Itoa(goal) + "." + slot
	if len(id) > 64 {
		return "", errors.New("orchestrator: the marker id is too long")
	}
	return id, nil
}

// GoalEchoComment repeats the recorded lines of an approved goal, then says
// that no check exists for them yet (record 0003, the first version on a real
// repository). The lines are untrusted text: each must pass api.ValidGoalLine
// and goes through CleanText. api.ValidGoalLine refuses every character that
// CleanText would remove or break, so for a valid line CleanText changes one
// thing only: an at sign becomes the full width sign (U+FF20), which notifies
// nobody. A line that is empty after cleaning is still an error, so a line is
// never echoed as something else. A test in internal/engine keeps the two
// rules in step.
func GoalEchoComment(lines []string) (string, error) {
	if len(lines) < 1 || len(lines) > api.MaxGoalLines {
		return "", errors.New("orchestrator: a goal has 1 to 3 lines")
	}
	var b strings.Builder
	b.WriteString("These are the lines the factory will build to:\n")
	for i, l := range lines {
		if !api.ValidGoalLine(l) {
			return "", errors.New("orchestrator: a goal line is not valid")
		}
		c := CleanText(l)
		if strings.TrimSpace(c) == "" {
			return "", errors.New("orchestrator: a goal line has no text left after cleaning")
		}
		b.WriteString("\n" + strconv.Itoa(i+1) + ". " + c)
	}
	b.WriteString("\n\nThe factory has no checks for these lines yet. It will build, and it could not confirm any of them.")
	return b.String(), nil
}

// GoalUnreadableComment is the one fixed comment for an add of the approval
// label whose lines could not be read.
func GoalUnreadableComment() string {
	return "These lines could not be read, so the goal is not approved."
}

// GoalChangedLinesComment is the one fixed comment for an add of the approval
// label whose lines differ from the recorded ones.
func GoalChangedLinesComment() string {
	return "The lines were changed after the goal was approved, so this approval is refused. Changed lines need a new goal."
}

// PassComment builds the comment of a run that opened a draft pull request:
// a fixed phrase, the pull request number, the run line and the run marker
// line. The number is the host's own and is written as an integer.
func PassComment(run string, attempt int, slot string, pullRequest int) (string, error) {
	if pullRequest < 1 {
		return "", errors.New("orchestrator: a pull request number must be 1 or more")
	}
	parts, err := commentParts("A draft pull request was opened for this ticket: #"+strconv.Itoa(pullRequest)+".\n\n"+
		"A person marks it ready, approves it and merges it. The factory merges nothing.", run, attempt, slot)
	if err != nil {
		return "", err
	}
	return strings.Join(parts, "\n\n"), nil
}
