package main

import (
	"io"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// cleanWriter is the last stage before the terminal. It removes control
// characters from everything that passes: the C0 characters (the escape
// character with them), the delete character, the C1 characters (also as a
// single raw byte), the line and paragraph separators and the characters that
// change the direction of text. A newline stays. A tab becomes a space.
// Bytes that are not valid UTF-8 are dropped. A character split across two
// writes is kept whole.
type cleanWriter struct {
	mu   sync.Mutex
	w    io.Writer
	pend []byte
}

func newCleanWriter(w io.Writer) *cleanWriter { return &cleanWriter{w: w} }

func (c *cleanWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	buf := append(c.pend, p...)
	c.pend = nil
	out := make([]byte, 0, len(buf))
	for len(buf) > 0 {
		if !utf8.FullRune(buf) {
			c.pend = append([]byte(nil), buf...)
			break
		}
		r, n := utf8.DecodeRune(buf)
		buf = buf[n:]
		switch {
		case r == utf8.RuneError && n == 1:
		case r == '\n':
			out = append(out, '\n')
		case r == '\t':
			out = append(out, ' ')
		case r < 0x20, r >= 0x7f && r <= 0x9f, r == 0x2028, r == 0x2029,
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
		default:
			out = utf8.AppendRune(out, r)
		}
	}
	if len(out) > 0 {
		if _, err := c.w.Write(out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Close drops what is left of a character that never ended.
func (c *cleanWriter) Close() error {
	c.mu.Lock()
	c.pend = nil
	c.mu.Unlock()
	return nil
}

var loginRE = regexp.MustCompile(`\A[A-Za-z0-9](?:[A-Za-z0-9]|-[A-Za-z0-9])*\z`)

// validLogin is the login rule of record 0003: 1 to 39 ASCII letters, digits
// and "-", with no "-" at either end and no "--".
func validLogin(s string) bool { return len(s) >= 1 && len(s) <= 39 && loginRE.MatchString(s) }

// cleanString is the cleaner for a whole text.
func cleanString(s string) string {
	var b strings.Builder
	c := newCleanWriter(&b)
	_, _ = c.Write([]byte(s))
	_ = c.Close()
	return b.String()
}

// lockedWriter makes one writer safe for several users, so that the lines of
// the main goroutine and of the signal goroutine do not mix.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
