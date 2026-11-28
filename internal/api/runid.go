package api

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// A run id is "r_" and a 26 character ULID: 48 bits of time in milliseconds,
// then 80 bits of randomness, in Crockford base32. Ids sort in time order and
// are unique across machines (record 0003). The id matches the run marker
// rule of the git host: letters, digits, dot, dash and underscore.

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

type runIDGen struct {
	mu     sync.Mutex
	rand   io.Reader
	now    func() time.Time
	lastMS uint64
	last   [10]byte
	used   bool
}

func newRunIDGen(r io.Reader, now func() time.Time) *runIDGen {
	return &runIDGen{rand: r, now: now}
}

var defaultRunIDGen = newRunIDGen(rand.Reader, time.Now)

// NewRunID returns a new run id. It fails when the system's randomness
// fails. There is no fallback.
func NewRunID() (string, error) { return defaultRunIDGen.next() }

func (g *runIDGen) next() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ms := g.now().UnixMilli()
	if ms < 0 || ms >= 1<<48 {
		return "", errors.New("run id: the time is outside the range of an id")
	}
	t := uint64(ms)
	var ent [10]byte
	if g.used && t <= g.lastMS {
		// The same millisecond, or a clock that went back: keep the order by
		// counting up from the last randomness.
		t = g.lastMS
		ent = g.last
		i := len(ent) - 1
		for ; i >= 0; i-- {
			ent[i]++
			if ent[i] != 0 {
				break
			}
		}
		if i < 0 {
			return "", errors.New("run id: too many ids in one millisecond")
		}
	} else if _, err := io.ReadFull(g.rand, ent[:]); err != nil {
		return "", fmt.Errorf("run id: randomness failed: %w", err)
	}
	g.lastMS, g.last, g.used = t, ent, true
	var raw [16]byte
	raw[0], raw[1], raw[2] = byte(t>>40), byte(t>>32), byte(t>>24)
	raw[3], raw[4], raw[5] = byte(t>>16), byte(t>>8), byte(t)
	copy(raw[6:], ent[:])
	return "r_" + encodeULID(raw), nil
}

// encodeULID writes 128 bits as 26 base32 characters, the first holding the
// top 3 bits.
func encodeULID(b [16]byte) string {
	var out [26]byte
	var acc uint32
	bits := 0
	pos := 25
	for i := 15; i >= 0; i-- {
		acc |= uint32(b[i]) << bits
		bits += 8
		for bits >= 5 && pos >= 0 {
			out[pos] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			pos--
		}
	}
	if pos >= 0 {
		out[pos] = crockford[acc&31]
	}
	return string(out[:])
}
