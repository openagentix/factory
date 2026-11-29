package engine

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseGoalLinesReadsTheSection(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{"one line", "## How we will know it works\n1. A customer can move a booking.", []string{"A customer can move a booking."}},
		{"three lines with blanks", "## How we will know it works\n\n1. a\n\n2. b\n3. c\n\n", []string{"a", "b", "c"}},
		{"windows line ends", "## How we will know it works\r\n\r\n1. a\r\n2. b\r\n", []string{"a", "b"}},
		{"text before the heading", "Why we want this.\n\n## How we will know it works\n1. a\n", []string{"a"}},
		{"section ends at the next line starting with #", "## How we will know it works\n1. a\n# Other\nnot a line\n", []string{"a"}},
		{"section ends at a deeper heading", "## How we will know it works\n1. a\n### Notes\ntext\n", []string{"a"}},
		{"text after the next heading is not read", "## How we will know it works\n1. a\n## Later\n2. x\n9. y\nanything\n", []string{"a"}},
		{"200 characters", "## How we will know it works\n1. " + strings.Repeat("x", 200), []string{strings.Repeat("x", 200)}},
		{"line may hold a hash and a dot", "## How we will know it works\n1. See #12. Then 3. more", []string{"See #12. Then 3. more"}},
	}
	for _, c := range cases {
		got, code := ParseGoalLines(c.body)
		if code != ParseOK || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, %q; want %q", c.name, got, code, c.want)
		}
	}
}

func TestParseGoalLinesRefuses(t *testing.T) {
	h := "## How we will know it works\n"
	cases := []struct {
		name string
		body string
		code string
	}{
		{"empty body", "", ParseNoHeading},
		{"no heading", "1. a\n2. b", ParseNoHeading},
		{"heading with other case", "## how we will know it works\n1. a", ParseNoHeading},
		{"heading with a trailing space", "## How we will know it works \n1. a", ParseNoHeading},
		{"heading with one hash", "# How we will know it works\n1. a", ParseNoHeading},
		{"heading with a lone carriage return", "## How we will know it works\r1. a", ParseNoHeading},
		{"two headings", h + "1. a\n" + h + "2. b", ParseManyHeading},
		{"two headings even when the second is empty", h + "1. a\n\n" + h, ParseManyHeading},
		{"no lines", h, ParseEmpty},
		{"only blank lines", h + "\n\n\n", ParseEmpty},
		{"next heading at once", h + "## Later\n1. a", ParseEmpty},
		{"four lines", h + "1. a\n2. b\n3. c\n4. d", ParseTooMany},
		{"a line that is a space only", h + "1. a\n \n", ParseOther},
		{"a tab line", h + "1. a\n\t\n", ParseOther},
		{"other text", h + "1. a\nsome words\n", ParseOther},
		{"a bullet", h + "- a\n", ParseOther},
		{"start at 2", h + "2. a\n", ParseOutOfOrder},
		{"wrong order", h + "1. a\n3. b\n", ParseOutOfOrder},
		{"repeat number", h + "1. a\n1. b\n", ParseOutOfOrder},
		{"number with paren", h + "1) a\n", ParseOther},
		{"no space after the dot", h + "1.a\n", ParseOther},
		{"two spaces after the dot", h + "1.  a\n", ParseBadLine},
		{"empty text", h + "1. \n", ParseBadLine},
		{"trailing space", h + "1. a \n", ParseBadLine},
		{"201 characters", h + "1. " + strings.Repeat("x", 201) + "\n", ParseBadLine},
		{"comment opener", h + "1. a <!-- b\n", ParseBadLine},
		{"control character", h + "1. a\x01b\n", ParseBadLine},
		{"tab inside", h + "1. a\tb\n", ParseBadLine},
		{"zero width joiner", h + "1. a‍b\n", ParseBadLine},
		{"bidi override", h + "1. a‮b\n", ParseBadLine},
		{"line separator", h + "1. a b\n", ParseBadLine},
		{"lone carriage return inside a line", h + "1. a\rb\n", ParseBadLine},
		{"invalid utf8", h + "1. a\xffb\n", ParseBadLine},
		{"a fourth line wrongly numbered after three", h + "1. a\n2. b\n3. c\n3. d", ParseTooMany},
	}
	for _, c := range cases {
		got, code := ParseGoalLines(c.body)
		if code != c.code || got != nil {
			t.Errorf("%s: got %q, %q; want nil, %q", c.name, got, code, c.code)
		}
	}
}
