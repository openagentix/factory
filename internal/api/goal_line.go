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
// characters, valid UTF-8, no leading or trailing space, no control or format
// character (so no newline, tab, zero-width or direction-override character),
// no line or paragraph separator, and no "<!--". The line is only checked,
// never changed.
func ValidGoalLine(s string) bool {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < 1 || n > MaxGoalLineRune || strings.Contains(s, "<!--") {
		return false
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}
