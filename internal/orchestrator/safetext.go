package orchestrator

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Text from a worker, a check, a review or a ticket must never reach the git
// host as it is. Two things in it can act there: an HTML comment can forge a
// factory marker, and "@name" notifies a person or a team. Characters that
// hide text (bidi controls, zero width and other format characters) can make
// either of them invisible to a reader. CleanText removes them. The rule is
// to keep only what is known to be plain: printable characters, new lines
// and tabs.

// CleanText makes text safe to show on the git host. It keeps printable
// characters, new lines and tabs, turns every line end into a new line, and
// removes every control, format, line separator, private use and unassigned
// character. It then breaks every comment opener and closer, and every "@".
// The "@" becomes the full width sign, which notifies nobody.
func CleanText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == ' ' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	// Removing characters can join the parts of an opener, so this runs after.
	for strings.Contains(s, "<!--") || strings.Contains(s, "-->") {
		s = strings.ReplaceAll(s, "<!--", "&lt;!--")
		s = strings.ReplaceAll(s, "-->", "--&gt;")
	}
	return strings.ReplaceAll(s, "@", "＠")
}

// Fence shows text as a code block. The text is cleaned and cut at maxBytes
// (on a character boundary, with a note). The fence is longer than any run of
// backticks in the text, so the text cannot close it. Text with nothing in it
// gives an empty string.
func Fence(s string, maxBytes int) string {
	s = strings.TrimSpace(CleanText(s))
	if s == "" {
		return ""
	}
	if cut, was := cutUTF8(s, maxBytes); was {
		s = strings.TrimRight(cut, " \t\n") + "\n(cut)"
	}
	run, longest := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + "text\n" + s + "\n" + fence
}

// cutUTF8 cuts s to at most n bytes, never inside a character. It says
// whether it cut. Invalid UTF-8 must have been replaced before.
func cutUTF8(s string, n int) (string, bool) {
	if n < 0 {
		n = 0
	}
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}
