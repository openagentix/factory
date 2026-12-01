package githost

import (
	"regexp"
	"strings"
)

// Text an agent wrote reaches issue, pull request and comment text. Two
// things in it can act on the host: a closing keyword followed by a reference
// ("Fixes #1") closes an issue when a pull request merges, and "@name"
// notifies a person or a team. This file makes such text inert. The factory's
// own markers are added after it, so they keep working.

const zwsp = "​"

// closingRE matches GitHub's closing keywords, in any letter case, when a
// reference follows: #1, GH-1, owner/repo#1 or a URL.
var closingRE = regexp.MustCompile("(?i)\\b(close|closes|closed|fix|fixes|fixed|resolve|resolves|resolved)\\b([\\s:*_`]*)(#|GH-|[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#|https?://)")

// breakActive puts a zero width space inside every closing keyword that has
// a reference, and after every "@".
func breakActive(s string) string {
	s = closingRE.ReplaceAllStringFunc(s, func(m string) string { return m[:1] + zwsp + m[1:] })
	return strings.ReplaceAll(s, "@", "@"+zwsp)
}

// safeTitle makes a title from agent text: one line, nothing active.
func safeTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return clip(breakActive(neutralise(s)), 250)
}

// safeComment makes comment text from agent text, with no marker.
func safeComment(s string) string {
	return breakActive(neutralise(strings.TrimRight(s, "\n")))
}

// codeBlock shows agent text as code, so the host does not interpret it.
// Anything active in it is also broken, as a second guard.
func codeBlock(s string) string {
	s = strings.TrimRight(breakActive(neutralise(s)), "\n")
	if strings.TrimSpace(s) == "" {
		return ""
	}
	run, longest := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + "text\n" + s + "\n" + fence
}

// safeBody makes an issue or pull request body from agent text.
func safeBody(s string) string { return codeBlock(s) }

// safeMarkdown makes a pull request body from markdown the factory wrote
// itself (PRSpec.Markdown). The caller keeps every untrusted piece inside a
// code span or a fenced block, so markdown has no effect on it. This is the
// second guard: comment openers are broken, closing keywords and at signs
// are broken, and a "<" outside a code span becomes "&lt;", so no raw HTML
// can start. A run of backticks with no run of the same length after it is
// plain text, so a "<" after it is still turned into text.
func safeMarkdown(s string) string {
	return strings.TrimRight(breakActive(neutralise(escapeAngleOutsideCode(s))), "\n")
}

// escapeAngleOutsideCode replaces "<" with "&lt;" everywhere except inside a
// code span. A span opens with a run of backticks and closes at the next run
// of exactly the same length.
func escapeAngleOutsideCode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '`':
			n := 0
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			end := closingRun(s, i+n, n)
			if end < 0 {
				b.WriteString(s[i : i+n])
				i += n
				continue
			}
			b.WriteString(s[i:end])
			i = end
		case '<':
			b.WriteString("&lt;")
			i++
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// closingRun finds the end (just after the closing run) of a span whose
// opening run of n backticks ends at from. It returns -1 when no run of
// exactly n backticks follows.
func closingRun(s string, from, n int) int {
	for j := from; j < len(s); {
		if s[j] != '`' {
			j++
			continue
		}
		k := 0
		for j+k < len(s) && s[j+k] == '`' {
			k++
		}
		if k == n {
			return j + k
		}
		j += k
	}
	return -1
}

// safeBodyFor picks the body rule of a pull request.
func safeBodyFor(spec PRSpec) string {
	if spec.Markdown {
		return safeMarkdown(spec.Body)
	}
	return safeBody(spec.Body)
}
