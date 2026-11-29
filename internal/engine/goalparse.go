package engine

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/openagentix/factory/internal/api"
)

// Codes that ParseGoalLines returns. ParseOK ("") means the lines were read.
const (
	ParseOK          = ""
	ParseNoHeading   = "no_heading"
	ParseManyHeading = "many_headings"
	ParseEmpty       = "no_lines"
	ParseTooMany     = "too_many_lines"
	ParseBadLine     = "bad_line"
	ParseOutOfOrder  = "out_of_order"
	ParseOther       = "other_text"
)

// GoalHeading is the one heading line of the section.
const GoalHeading = "## How we will know it works"

var numberedRE = regexp.MustCompile(`\A[0-9]+\. `)

// ParseGoalLines reads the acceptance lines from a goal issue body (record
// 0003, "Approving a quick-lane goal"). It is pure.
//
//   - "\r\n" and "\n" are line ends. Nothing else is changed first, so a lone
//     "\r" stays in its line and then fails the line check.
//   - Exactly one line equals GoalHeading, byte for byte. The section runs to
//     the next line that starts with "#", or to the end.
//   - The section holds only empty lines and one to three lines that start
//     "1. ", "2. ", "3. " in order. The text after that prefix must pass
//     api.ValidGoalLine. A line of spaces is not an empty line.
//
// On success it returns the texts in order and ParseOK. On any other case it
// returns nil and a code. The code names the first problem found and is for
// tests and records, never for a person.
func ParseGoalLines(body string) ([]string, string) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	heading := -1
	for i, l := range lines {
		if l == GoalHeading {
			if heading >= 0 {
				return nil, ParseManyHeading
			}
			heading = i
		}
	}
	if heading < 0 {
		return nil, ParseNoHeading
	}
	var out []string
	for _, l := range lines[heading+1:] {
		if strings.HasPrefix(l, "#") {
			break
		}
		if l == "" {
			continue
		}
		if !numberedRE.MatchString(l) {
			return nil, ParseOther
		}
		want := strconv.Itoa(len(out)+1) + ". "
		if len(out) >= api.MaxGoalLines {
			return nil, ParseTooMany
		}
		if !strings.HasPrefix(l, want) {
			return nil, ParseOutOfOrder
		}
		text := l[len(want):]
		if !api.ValidGoalLine(text) {
			return nil, ParseBadLine
		}
		out = append(out, text)
	}
	if len(out) == 0 {
		return nil, ParseEmpty
	}
	return out, ParseOK
}
