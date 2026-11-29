package api

import (
	"strings"
	"testing"
)

func TestValidGoalLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"plain", "A customer can move a booking to another day.", true},
		{"inner spaces", "a  b c", true},
		{"one char", "x", true},
		{"200 runes", strings.Repeat("é", 200), true},
		{"201 runes", strings.Repeat("é", 201), false},
		{"empty", "", false},
		{"leading space", " a", false},
		{"trailing space", "a ", false},
		{"only space", " ", false},
		{"newline", "a\nb", false},
		{"carriage return", "a\rb", false},
		{"tab", "a\tb", false},
		{"nul", "a\x00b", false},
		{"del", "a\x7fb", false},
		{"zero width space", "a​b", false},
		{"zero width joiner", "a‍b", false},
		{"bidi override", "a‮b", false},
		{"bidi isolate", "a⁦b", false},
		{"byte order mark", "\xef\xbb\xbfa", false},
		{"line separator", "a b", false},
		{"paragraph separator", "a b", false},
		{"trailing nbsp", "a ", false},
		{"comment open", "a <!-- b", false},
		{"comment open alone", "<!--", false},
		{"bad utf8", "a\xffb", false},
		{"html is text", "a <b>x</b> & c", true},
	}
	for _, tc := range tests {
		if got := ValidGoalLine(tc.in); got != tc.want {
			t.Errorf("%s: ValidGoalLine = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A line is echoed to the git host through a function that removes what is not
// printable. ValidGoalLine must refuse what that function would drop.
func TestValidGoalLineRefusesWhatSafeTextWouldChange(t *testing.T) {
	refused := map[string]string{
		"no-break space":           "a b",
		"en space":                 "a b",
		"ideographic space":        "a　b",
		"narrow no-break space":    "a b",
		"private use":              "ab",
		"private use plane 15":     "a\U000f0000b",
		"unassigned":               "a͸b",
		"unassigned high":          "a\U000e0fffb",
		"noncharacter":             "a﷐b",
		"noncharacter plane end":   "a\U0010ffffb",
		"variation selector 1":     "a︀b",
		"variation selector 16":    "a️b",
		"variation selector sup":   "a\U000e0100b",
		"variation selector sup 2": "a\U000e01efb",
		"mongolian vs":             "a᠋b",
		"mongolian vs 4":           "a᠏b",
		"soft hyphen":              "a­b",
		"tag character":            "a\U000e0041b",
		"comment closer":           "a --> b",
		"comment closer alone":     "-->",
		"comment opener":           "a <!-- b",
		"object replacement":       "a￼b͸",
		"surrogate as bytes":       "a\xed\xa0\x80b",
		"invalid byte":             "a\xffb",
	}
	for name, s := range refused {
		if ValidGoalLine(s) {
			t.Errorf("%s: %q was accepted", name, s)
		}
	}
	for _, s := range []string{"café", "naïve résumé", "日本語のテキスト", "é combining", "plain 🙂 emoji", "mail @alice", "a -- b", "a > b", "<b>x</b>", "Zürich 1.2"} {
		if !ValidGoalLine(s) {
			t.Errorf("%q was refused", s)
		}
	}
}
