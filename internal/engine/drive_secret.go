package engine

import (
	"unicode"

	"github.com/openagentix/factory/internal/redact"
)

// secretIn says whether text still holds a value the redaction filter knows.
// It looks at the text as it is, and again with every character that is not
// printable, and every space, taken out: a value that was split by a zero
// width or a no-break character is joined again by a later cleaning step, or
// by a reader. Invalid bytes are taken out too, so a value in the middle of a
// binary file is found.
func secretIn(f *redact.Filter, s string) bool {
	if f == nil || s == "" {
		return f == nil
	}
	if f.Redact(s) != s {
		return true
	}
	stripped := make([]rune, 0, len(s))
	for i, r := range s {
		if r == unicode.ReplacementChar && len(s) > i && s[i] != 0xEF {
			continue
		}
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			continue
		}
		stripped = append(stripped, r)
	}
	t := string(stripped)
	return f.Redact(t) != t
}

// finalText is the last step before text leaves the machine. It passes the
// text through the redaction filter once more, after every cleaning and
// rendering step, and refuses text that still holds a known value, also one
// that a later step could join. The bool is false when the text must not be
// sent.
func (d *Driver) finalText(s string) (string, bool) {
	out := d.cfg.Filter.Redact(s)
	if secretIn(d.cfg.Filter, out) {
		return "", false
	}
	return out, true
}
