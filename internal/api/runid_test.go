package api

import (
	"bytes"
	"crypto/rand"
	"errors"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"
)

var runIDShape = regexp.MustCompile(`^r_[0-9A-HJKMNP-TV-Z]{26}$`)

// markerIDShape is the id rule of the run marker in githost. A run id must
// match it.
var markerIDShape = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func TestNewRunIDShape(t *testing.T) {
	id, err := NewRunID()
	if err != nil {
		t.Fatal(err)
	}
	if !runIDShape.MatchString(id) || !markerIDShape.MatchString(id) {
		t.Errorf("id %q has the wrong shape", id)
	}
}

func TestRunIDsAreTimeOrdered(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	g := newRunIDGen(rand.Reader, func() time.Time { return now })
	var ids []string
	for i := 0; i < 50; i++ {
		id, err := g.next()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		if i%10 == 9 {
			now = now.Add(time.Millisecond) // new millisecond now and then
		}
	}
	if !sort.StringsAreSorted(ids) {
		t.Errorf("ids are not in time order: %v", ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

func TestRunIDsStayOrderedWhenTheClockGoesBack(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	g := newRunIDGen(rand.Reader, func() time.Time { return now })
	a, _ := g.next()
	now = now.Add(-time.Hour)
	b, _ := g.next()
	if b <= a {
		t.Errorf("an id made after a clock step back must still sort after: %q then %q", a, b)
	}
}

func TestRunIDTimePartIsTheTime(t *testing.T) {
	early := newRunIDGen(rand.Reader, func() time.Time { return time.UnixMilli(1_700_000_000_000) })
	late := newRunIDGen(rand.Reader, func() time.Time { return time.UnixMilli(1_700_000_000_001) })
	a, _ := early.next()
	b, _ := late.next()
	if a >= b {
		t.Errorf("%q must sort before %q", a, b)
	}
}

func TestRunIDsAreUniqueUnderConcurrency(t *testing.T) {
	g := newRunIDGen(rand.Reader, time.Now)
	var (
		mu   sync.Mutex
		seen = map[string]bool{}
		wg   sync.WaitGroup
	)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				id, err := g.next()
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				if seen[id] {
					t.Errorf("duplicate id %q", id)
				}
				seen[id] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}

func TestRunIDFailsWhenRandomnessFails(t *testing.T) {
	now := func() time.Time { return time.UnixMilli(1_700_000_000_000) }
	for name, r := range map[string]*bytes.Reader{"empty": bytes.NewReader(nil), "short": bytes.NewReader([]byte{1, 2, 3})} {
		g := newRunIDGen(r, now)
		if id, err := g.next(); err == nil || id != "" {
			t.Errorf("%s reader: got %q, %v; want an error and no id", name, id, err)
		}
	}
	g := newRunIDGen(errReader{}, now)
	if id, err := g.next(); err == nil || id != "" {
		t.Errorf("failing reader: got %q, %v", id, err)
	}
}

func TestRunIDRefusesATimeBeforeTheEpoch(t *testing.T) {
	g := newRunIDGen(rand.Reader, func() time.Time { return time.UnixMilli(-5) })
	if id, err := g.next(); err == nil || id != "" {
		t.Errorf("got %q, %v; want an error", id, err)
	}
}

func TestRunIDRefusesATimeTooFarAhead(t *testing.T) {
	g := newRunIDGen(rand.Reader, func() time.Time { return time.UnixMilli(1 << 48) })
	if id, err := g.next(); err == nil || id != "" {
		t.Errorf("got %q, %v; want an error", id, err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("no randomness") }
