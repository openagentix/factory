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
