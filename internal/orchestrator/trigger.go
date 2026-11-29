package orchestrator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/openagentix/factory/internal/api"
)

// Limits of trigger.json (record 0003). Stricter caps are marked.
const (
	// MaxBodyBytes is where a ticket body is cut.
	MaxBodyBytes = 32 * 1024
	// MaxAnswers and MaxAnswerBytes bound the answers. The record gives no
	// bound, so these are a stricter reading.
	MaxAnswers     = 20
	MaxAnswerBytes = 8 * 1024
	maxTextBytes   = 1024
	maxPoints      = 50
	maxPointBytes  = 2000
	maxChecks      = 20
)

// Criterion is one acceptance line of the goal.
type Criterion struct {
	ID   int
	Text string
}

// Answer is a question and the answer that counts for it.
type Answer struct {
	Question, Answer string
	// ID is the id of the comment the answer came from.
	ID int64
}

// ReviewPoint is one point of a review of the earlier attempt.
type ReviewPoint struct{ Severity, Text, File string }

// CheckSummary is the outcome of one check. It has no field for output.
type CheckSummary struct {
	Name     string
	ExitCode int
	TimedOut bool
}

// Rework is the brief for an attempt after a failed one.
type Rework struct {
	PreviousRun  string
	Reason       string
	Checks       []CheckSummary
	ReviewPoints []ReviewPoint
}

// TriggerInput is what trigger.json is made from. Every text field of it is
// untrusted: title, body, criteria text, questions, answers, review points.
type TriggerInput struct {
	Run     string
	Task    string
	Attempt int
	// Kind and Ref are the trigger of the run record.
	Kind, Ref      string
	GoalNumber     int
	GoalCriteria   []Criterion
	TicketNumber   int
	Title, Body    string
	TicketCriteria []int
	Answers        []Answer
	Rework         *Rework
}

var reworkReasons = []string{"check_failed", "protected_path", "acceptance_regressed", "review_disagrees",
	"person_said_no", "no_change", "bad_result", "deadline", "pull_request_closed"}

type (
	triggerFile struct {
		SchemaVersion int          `json:"schemaVersion"`
		Run           string       `json:"run"`
		Task          string       `json:"task"`
		Attempt       int          `json:"attempt"`
		Trigger       triggerRef   `json:"trigger"`
		Goal          goalFile     `json:"goal"`
		Ticket        ticketFile   `json:"ticket"`
		Answers       []answerFile `json:"answers"`
		Rework        *reworkFile  `json:"rework"`
	}
	triggerRef struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	}
	goalFile struct {
		Number   int        `json:"number"`
		Criteria []critFile `json:"criteria"`
	}
	critFile struct {
		ID   int    `json:"id"`
		Text string `json:"text"`
	}
	ticketFile struct {
		Number    int    `json:"number"`
		Title     string `json:"title"`
		Body      string `json:"body"`
		Truncated bool   `json:"truncated"`
		Criteria  []int  `json:"criteria"`
	}
	answerFile struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	}
	reworkFile struct {
		PreviousRun  string      `json:"previousRun"`
		Reason       string      `json:"reason"`
		Checks       []checkFile `json:"checks"`
		ReviewPoints []pointFile `json:"reviewPoints"`
	}
	checkFile struct {
		Name     string `json:"name"`
		ExitCode int    `json:"exitCode"`
		TimedOut bool   `json:"timedOut"`
	}
	pointFile struct {
		Severity string `json:"severity"`
		Text     string `json:"text"`
		File     string `json:"file"`
	}
)

// clip makes s valid UTF-8 and cuts it at n bytes on a character boundary.
func clip(s string, n int) string {
	s, _ = cutUTF8(strings.ToValidUTF8(s, "�"), n)
	return s
}

// build checks the input and makes the file. Only the implement task and the
// issueLabeled trigger are served.
func build(in TriggerInput) (triggerFile, error) {
	var f triggerFile
	switch {
	case in.Task != TaskImplement:
		return f, errors.New("trigger.json: only the implement task is served")
	case in.Kind != "issueLabeled":
		return f, errors.New("trigger.json: only the issueLabeled trigger is served")
	case !api.ValidRunID(in.Run):
		return f, errors.New("trigger.json: run is not a run id")
	case in.Attempt < 1:
		return f, errors.New("trigger.json: attempt must be 1 or more")
	case in.GoalNumber < 1 || in.TicketNumber < 1:
		return f, errors.New("trigger.json: goal and ticket numbers must be 1 or more")
	case in.Ref != "#"+strconv.Itoa(in.TicketNumber):
		return f, errors.New("trigger.json: the reference must name the ticket")
	}
	f.SchemaVersion, f.Run, f.Task, f.Attempt = 1, in.Run, in.Task, in.Attempt
	f.Trigger = triggerRef{Kind: in.Kind, Ref: in.Ref}
	f.Goal = goalFile{Number: in.GoalNumber, Criteria: []critFile{}}
	for _, c := range in.GoalCriteria {
		if c.ID < 1 || strings.TrimSpace(c.Text) == "" {
			return f, errors.New("trigger.json: a goal criterion needs an id and text")
		}
		f.Goal.Criteria = append(f.Goal.Criteria, critFile{ID: c.ID, Text: clip(c.Text, maxTextBytes)})
	}
	body := strings.ToValidUTF8(in.Body, "�")
	body, cut := cutUTF8(body, MaxBodyBytes)
	f.Ticket = ticketFile{Number: in.TicketNumber, Title: clip(in.Title, maxTextBytes), Body: body, Truncated: cut, Criteria: []int{}}
	for _, c := range in.TicketCriteria {
		if c < 1 {
			return f, errors.New("trigger.json: a ticket criterion must be 1 or more")
		}
		f.Ticket.Criteria = append(f.Ticket.Criteria, c)
	}
	f.Answers = []answerFile{}
	for i, a := range in.Answers {
		if i == MaxAnswers {
			break
		}
		f.Answers = append(f.Answers, answerFile{Question: clip(a.Question, MaxAnswerBytes), Answer: clip(a.Answer, MaxAnswerBytes)})
	}
	if in.Rework == nil {
		return f, nil
	}
	rw := in.Rework
	switch {
	case in.Attempt == 1:
		return f, errors.New("trigger.json: a first attempt has no rework")
	case !api.ValidRunID(rw.PreviousRun):
		return f, errors.New("trigger.json: rework needs the previous run")
	case !contains(reworkReasons, rw.Reason):
		return f, errors.New("trigger.json: rework reason is not one of the fixed reasons")
	}
	out := &reworkFile{PreviousRun: rw.PreviousRun, Reason: rw.Reason, Checks: []checkFile{}, ReviewPoints: []pointFile{}}
	for i, c := range rw.Checks {
		if i == maxChecks {
			break
		}
		out.Checks = append(out.Checks, checkFile{Name: clip(c.Name, 100), ExitCode: c.ExitCode, TimedOut: c.TimedOut})
	}
	for i, p := range rw.ReviewPoints {
		if i == maxPoints {
			break
		}
		if !contains([]string{"minor", "major", "blocking"}, p.Severity) {
			return f, fmt.Errorf("trigger.json: review point %d has no valid severity", i+1)
		}
		out.ReviewPoints = append(out.ReviewPoints, pointFile{Severity: p.Severity, Text: clip(p.Text, maxPointBytes), File: clip(p.File, 300)})
	}
	f.Rework = out
	return f, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TriggerJSON makes the content of /factory/in/trigger.json for an implement
// run, as record 0003 defines it. The output is the same for the same input.
// The body is cut at 32 KiB. A first attempt has "rework": null. The file
// holds no check output and no error text: its types have no place for them.
// It is never read back.
func TriggerJSON(in TriggerInput) ([]byte, error) {
	f, err := build(in)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// TriggerText is the trigger data for the prompt, as plain lines. All of it is
// untrusted ticket data. The caller puts it in PromptParts.Trigger, and the
// prompt renderer quotes it inside its marked block. Nothing here is a
// fact the factory needs the agent to believe: the facts are in trigger.json.
func TriggerText(in TriggerInput) string {
	f, err := build(in)
	if err != nil {
		// Show what can be shown. The caller checks the input with
		// TriggerJSON first.
		f = triggerFile{Ticket: ticketFile{Number: in.TicketNumber, Title: clip(in.Title, maxTextBytes), Body: clip(in.Body, MaxBodyBytes)}}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Trigger: %s %s\nRun: %s, task %s, attempt %d\n", in.Kind, in.Ref, in.Run, in.Task, in.Attempt)
	fmt.Fprintf(&b, "\nGoal #%d. How we will know it works:\n", f.Goal.Number)
	for _, c := range f.Goal.Criteria {
		fmt.Fprintf(&b, "%d. %s\n", c.ID, c.Text)
	}
	fmt.Fprintf(&b, "\nTicket #%d: %s\n", f.Ticket.Number, f.Ticket.Title)
	if len(f.Ticket.Criteria) > 0 {
		var ids []string
		for _, c := range f.Ticket.Criteria {
			ids = append(ids, strconv.Itoa(c))
		}
		fmt.Fprintf(&b, "This ticket serves lines: %s\n", strings.Join(ids, ", "))
	}
	b.WriteString("\n" + f.Ticket.Body + "\n")
	if f.Ticket.Truncated {
		b.WriteString("(The body was cut.)\n")
	}
	if len(f.Answers) > 0 {
		b.WriteString("\nAnswers from a person:\n")
		for _, a := range f.Answers {
			fmt.Fprintf(&b, "Question: %s\nAnswer: %s\n", a.Question, a.Answer)
		}
	}
	if rw := f.Rework; rw != nil {
		fmt.Fprintf(&b, "\nThis is another try. The run %s ended with: %s\n", rw.PreviousRun, rw.Reason)
		for _, c := range rw.Checks {
			fmt.Fprintf(&b, "Check %s: exit code %d, timed out %t\n", c.Name, c.ExitCode, c.TimedOut)
		}
		for _, p := range rw.ReviewPoints {
			fmt.Fprintf(&b, "Review point (%s): %s %s\n", p.Severity, p.Text, p.File)
		}
	}
	return b.String()
}

// AnswerCandidate is a ticket comment after the question comment. The caller
// fills the verdicts from the host and the trusted list.
type AnswerCandidate struct {
	ID   int64
	Body string
	// Edited is true when the comment was edited. An edited comment never
	// counts.
	Edited bool
	// AuthorTrusted is true when the author is a trusted person.
	AuthorTrusted bool
	// BeforeRemoval is true when the comment was posted before
	// factory:needs-human was removed.
	BeforeRemoval bool
}

const answerMarker = "<!-- oxf:answer -->"

// SelectAnswers picks the answers that count (record 0003): comments by a
// trusted person, not edited, after the question comment and before the label
// was removed. A comment whose last line is an oxf marker is never an answer,
// except the answer marker of the web app, which is cut from the text. A
// question id below 1 gives nothing. At most MaxAnswers are kept, the latest
// ones, in the order they were posted.
func SelectAnswers(questionID int64, question string, cands []AnswerCandidate) []Answer {
	if questionID < 1 {
		return nil
	}
	cs := append([]AnswerCandidate(nil), cands...)
	sort.Slice(cs, func(i, j int) bool { return cs[i].ID < cs[j].ID })
	q := clip(question, MaxAnswerBytes)
	var out []Answer
	for _, c := range cs {
		if c.ID <= questionID || !c.AuthorTrusted || c.Edited || !c.BeforeRemoval {
			continue
		}
		body := strings.TrimRight(c.Body, " \t\r\n")
		line := body
		if i := strings.LastIndex(body, "\n"); i >= 0 {
			line = body[i+1:]
		}
		line = strings.TrimSpace(line)
		if looksLikeMarker(line) {
			if line != answerMarker {
				continue
			}
			body = strings.TrimRight(strings.TrimSuffix(strings.TrimRight(body, " \t"), answerMarker), " \t\r\n")
		}
		text := strings.TrimSpace(body)
		if text == "" {
			continue
		}
		out = append(out, Answer{Question: q, Answer: clip(text, MaxAnswerBytes), ID: c.ID})
	}
	if len(out) > MaxAnswers {
		out = out[len(out)-MaxAnswers:]
	}
	return out
}

// looksLikeMarker is true for a last line that is, or tries to be, an oxf
// marker. Spaces are ignored, so "<!--oxf:run-->" counts too (the stricter
// reading).
func looksLikeMarker(line string) bool {
	c := strings.ToLower(strings.Join(strings.Fields(line), ""))
	return strings.HasPrefix(c, "<!--") && strings.Contains(c, "oxf:")
}
