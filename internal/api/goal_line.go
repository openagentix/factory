package api

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounds of one acceptance line of a goal (record 0003, "Approving a
// quick-lane goal").
const (
	MaxGoalLines    = 3
	MaxGoalLineRune = 200
)

// ValidGoalLine reports whether s is a line the record accepts: 1 to 200
// characters, valid UTF-8, no leading or trailing space, and only printable
// characters (letters, marks, numbers, punctuation, symbols and the plain
// space U+0020). So it refuses every control, format, private-use, surrogate,
// unassigned and noncharacter code point, every space other than U+0020 (a
// no-break space, a line or paragraph separator), every variation selector,
// "<!--" and "-->". The line is only checked, never changed.
//
// Why so strict: the line is echoed on the git host through a text rule that
// removes what is not printable and breaks comment markers. A line that passes
// here is shown byte for byte, except that "@" is shown as the full width
// sign (U+FF20) so that it notifies nobody. The test in internal/engine keeps
// the two rules in step.
func ValidGoalLine(s string) bool {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < 1 || n > MaxGoalLineRune || strings.Contains(s, "<!--") || strings.Contains(s, "-->") {
		return false
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || variationSelector(r) {
			return false
		}
	}
	return true
}

// variationSelector reports whether r is a variation selector, in any range.
func variationSelector(r rune) bool {
	return (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) ||
		(r >= 0x180B && r <= 0x180D) || r == 0x180F
}
