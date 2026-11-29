package githost

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// claimWorld is what the claim tests need from an implementation. The fixture
// is DemoFixture: host acts as factory-bot, other acts as repo-owner (another
// user with its own id and its own claims). Issue 3 is the ticket.
type claimWorld struct {
	host, other Host
	// seed adds a comment as any user. A zero created time means host now.
	seed func(n int, author, body string, created time.Time)
	// edit changes a comment by id, as a person editing it would.
	edit func(n int, id int64, body string)
	// advance moves the host's time.
	advance func(d time.Duration)
	// setHook sets what runs at the claim settle time.
	setHook func(f func())
	// bodies lists every raw comment body of an issue, oldest first.
	bodies func(n int) []string
	// seedID adds a comment as a login with an explicit numeric id.
	seedID func(n int, author string, id int64, body string)
	// idOf is the numeric id of a login.
	idOf func(login string) int64
	// failReads makes every comment read fail (GitHub: a 500; fake: a cut list).
	failReads func(n int, on bool)
	// permCalls counts writer-permission calls the host received. Nil for the fake.
	permCalls func() int
	// skewLocal moves only the local clock. Nil when the fake has none.
	skewLocal func(d time.Duration)
}

// set is the trusted set of the given logins, with their ids.
func (w *claimWorld) set(logins ...string) []Identity {
	var out []Identity
	for _, l := range logins {
		out = append(out, Identity{Login: l, ID: w.idOf(l)})
	}
	return out
}
func (w *claimWorld) fb() []Identity   { return w.set("factory-bot") }
func (w *claimWorld) ro() []Identity   { return w.set("repo-owner") }
func (w *claimWorld) both() []Identity { return w.set("factory-bot", "repo-owner") }

func (w *claimWorld) count(n int, marker string) int {
	c := 0
	for _, b := range w.bodies(n) {
		if strings.HasSuffix(b, marker) {
			c++
		}
	}
	return c
}

func claimTests() []struct {
	name string
	fn   func(t *testing.T, w *claimWorld)
} {
	ctx := context.Background()
	const exp = time.Hour
	const tk = 3
	claimM := func(m, r string) string { s, _ := ClaimMarkerText(m, r); return s }
	claimB := func(m, r string) string { return claimBody(ClaimMarker{m, r}) }
	relB := func(m, r string) string { return releaseBody(ClaimMarker{m, r}) }
	relM := func(m, r string) string { s, _ := ReleaseMarkerText(m, r); return s }
	return []struct {
		name string
		fn   func(t *testing.T, w *claimWorld)
	}{
		{"a claim wins and says which comment it is", func(t *testing.T, w *claimWorld) {
			r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !r.Won || r.Winner != (ClaimMarker{"m1", "run-a"}) {
				t.Fatalf("claim = %+v %v", r, err)
			}
			cs, _ := w.host.ListComments(ctx, tk, time.Time{})
			last := cs[len(cs)-1]
			if r.Comment <= 0 || r.Comment != last.ID || r.WinnerComment != r.Comment || last.Claim == nil {
				t.Fatalf("result %+v, last comment %+v", r, last)
			}
			if is, _ := w.host.GetIssue(ctx, tk); !is.HasLabel(LabelClaimed) {
				t.Fatalf("labels = %v", is.Labels)
			}
		}},
		{"a bad id or expiry is refused", func(t *testing.T, w *claimWorld) {
			for _, f := range []func() error{
				func() error { _, err := w.host.Claim(ctx, tk, "bad id", "r", exp, w.fb()); return err },
				func() error { _, err := w.host.Claim(ctx, tk, "m", "r", 0, w.fb()); return err },
				func() error { _, err := w.host.Claim(ctx, tk, "m", "r", -time.Hour, w.fb()); return err },
				func() error { return w.host.Release(ctx, tk, "m", "bad id", exp, w.fb()) },
				func() error { _, err := w.host.CheckClaim(ctx, tk, "m", "r", 0, w.fb()); return err },
			} {
				if err := f(); err == nil {
					t.Fatal("a bad argument was accepted")
				}
			}
			if n := len(w.bodies(tk)); n != 0 {
				t.Fatalf("%d comments were posted", n)
			}
		}},
		{"the second claimer loses and releases at once", func(t *testing.T, w *claimWorld) {
			a, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !a.Won {
				t.Fatalf("first = %+v %v", a, err)
			}
			b, err := w.host.Claim(ctx, tk, "m2", "run-b", exp, w.fb())
			if err != nil || b.Won || b.Winner != (ClaimMarker{"m1", "run-a"}) || b.WinnerComment != a.Comment || b.Comment <= a.Comment {
				t.Fatalf("second = %+v %v", b, err)
			}
			if w.count(tk, relM("m2", "run-b")) != 1 || w.count(tk, relM("m1", "run-a")) != 0 {
				t.Fatalf("bodies: %q", w.bodies(tk))
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimHeld {
				t.Fatalf("the winner = %v %v", st, err)
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m2", "run-b", exp, w.fb()); err != nil || st != ClaimLost {
				t.Fatalf("the loser = %v %v", st, err)
			}
		}},
		{"the lowest comment id wins, not the earliest time", func(t *testing.T, w *claimWorld) {
			now, _ := w.host.HostTime(ctx)
			w.seed(tk, "factory-bot", claimB("m9", "run-z"), now.Add(-10*time.Minute)) // low id, later time
			w.seed(tk, "factory-bot", claimB("m8", "run-y"), now.Add(-50*time.Minute)) // high id, earlier time
			if st, err := w.host.CheckClaim(ctx, tk, "m9", "run-z", exp, w.fb()); err != nil || st != ClaimHeld {
				t.Fatalf("m9 = %v %v", st, err)
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m8", "run-y", exp, w.fb()); err != nil || st != ClaimLost {
				t.Fatalf("m8 = %v %v", st, err)
			}
			r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || r.Won || r.Winner != (ClaimMarker{"m9", "run-z"}) {
				t.Fatalf("claim = %+v %v", r, err)
			}
		}},
		{"look-alikes and other people's markers never count", func(t *testing.T, w *claimWorld) {
			for _, b := range []string{
				"x\n<!-- oxf:claim  machine=evil run=r1 -->",     // two spaces
				"x\n<!-- oxf:claim\tmachine=evil run=r1 -->",     // a tab
				"x\n<!-- oxf:claim machine=evil run=r1 at=5 -->", // an extra field
				"x\n<!-- oxf:CLAIM machine=evil run=r1 -->",      // capitals
				claimM("evil", "r1") + "\nmore text after it",    // not the last line
				"quoted: `" + claimM("evil", "r1") + "` in text", // inside text
			} {
				w.seed(tk, "factory-bot", b, time.Time{}) // even from the factory's own user
			}
			w.seed(tk, "repo-owner", claimB("evil", "r2"), time.Time{}) // another user with write access
			w.seed(tk, "stranger", claimB("evil", "r3"), time.Time{})
			r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !r.Won {
				t.Fatalf("claim = %+v %v", r, err)
			}
		}},
		{"an edited claim does not count", func(t *testing.T, w *claimWorld) {
			now, _ := w.host.HostTime(ctx)
			w.seed(tk, "factory-bot", claimB("m9", "run-z"), now)
			cs, _ := w.host.ListComments(ctx, tk, time.Time{})
			w.advance(time.Minute)
			w.edit(tk, cs[0].ID, claimB("m9", "run-z")) // saved again: edited
			r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !r.Won {
				t.Fatalf("claim = %+v %v", r, err)
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m9", "run-z", exp, w.fb()); err != nil || st != ClaimLost {
				t.Fatalf("edited = %v %v", st, err)
			}
		}},
		{"a claim edited while it settles is an error", func(t *testing.T, w *claimWorld) {
			w.setHook(func() {
				cs, _ := w.host.ListComments(ctx, tk, time.Time{})
				w.edit(tk, cs[len(cs)-1].ID, "gone")
			})
			if r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb()); err == nil || r.Won {
				t.Fatalf("claim = %+v %v, want an error", r, err)
			}
		}},
		{"both reads must agree", func(t *testing.T, w *claimWorld) {
			w.seed(tk, "factory-bot", claimB("m1", "run-a"), time.Time{})
			w.setHook(func() { // the first claimer lets go while the second settles
				if err := w.host.Release(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil {
					t.Error(err)
				}
			})
			r, err := w.host.Claim(ctx, tk, "m2", "run-b", exp, w.fb())
			if err != nil || r.Won {
				t.Fatalf("claim = %+v %v, want not won", r, err)
			}
			if w.count(tk, relM("m2", "run-b")) != 1 {
				t.Fatalf("the unsure claim was not released: %q", w.bodies(tk))
			}
		}},
		{"another claim during the settle does not take it", func(t *testing.T, w *claimWorld) {
			w.setHook(func() {
				w.seed(tk, "factory-bot", claimB("m7", "run-q"), time.Time{})
			})
			r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !r.Won {
				t.Fatalf("claim = %+v %v", r, err)
			}
		}},
		{"expiry follows the host's time", func(t *testing.T, w *claimWorld) {
			a, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !a.Won {
				t.Fatal(a, err)
			}
			w.advance(59 * time.Minute)
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimHeld {
				t.Fatalf("just inside = %v %v", st, err)
			}
			w.advance(2 * time.Minute)
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimExpired {
				t.Fatalf("just outside = %v %v", st, err)
			}
			c, err := w.host.Claim(ctx, tk, "m2", "run-c", exp, w.fb())
			if err != nil || !c.Won {
				t.Fatalf("claim after expiry = %+v %v", c, err)
			}
			w.advance(10 * time.Minute) // beyond expiry plus the five minutes: not in the read
			if _, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); !errors.Is(err, ErrClaimMissing) {
				t.Fatalf("a claim out of the window = %v", err)
			}
		}},
		{"the local clock is never used", func(t *testing.T, w *claimWorld) {
			if w.skewLocal == nil {
				t.Skip("the fake has no local clock")
			}
			w.skewLocal(5 * time.Hour)
			a, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !a.Won {
				t.Fatal(a, err)
			}
			w.skewLocal(-12 * time.Hour)
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimHeld {
				t.Fatalf("local clock behind = %v %v", st, err)
			}
		}},
		{"a release frees the ticket, and a second release posts nothing", func(t *testing.T, w *claimWorld) {
			a, _ := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if !a.Won {
				t.Fatal("not won")
			}
			must(t, w.host.Release(ctx, tk, "m1", "run-a", exp, w.fb()))
			before := len(w.bodies(tk))
			must(t, w.host.Release(ctx, tk, "m1", "run-a", exp, w.fb()))
			if len(w.bodies(tk)) != before || w.count(tk, relM("m1", "run-a")) != 1 {
				t.Fatalf("bodies: %q", w.bodies(tk))
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimLost {
				t.Fatalf("after release = %v %v", st, err)
			}
			b, err := w.host.Claim(ctx, tk, "m2", "run-b", exp, w.fb())
			if err != nil || !b.Won {
				t.Fatalf("claim after release = %+v %v", b, err)
			}
		}},
		{"a release by another user or in text frees nothing", func(t *testing.T, w *claimWorld) {
			a, _ := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			w.seed(tk, "repo-owner", relB("m1", "run-a"), time.Time{})
			w.seed(tk, "stranger", relB("m1", "run-a"), time.Time{})
			w.seed(tk, "factory-bot", "x\n<!-- oxf:release  machine=m1 run=run-a -->", time.Time{})
			w.seed(tk, "factory-bot", relB("m2", "run-a"), time.Time{}) // another machine
			w.seed(tk, "factory-bot", relB("m1", "run-b"), time.Time{}) // another run
			if !a.Won {
				t.Fatal("not won")
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimHeld {
				t.Fatalf("held = %v %v", st, err)
			}
		}},
		{"an edited release frees nothing", func(t *testing.T, w *claimWorld) {
			w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			must(t, w.host.Release(ctx, tk, "m1", "run-a", exp, w.fb()))
			cs, _ := w.host.ListComments(ctx, tk, time.Time{})
			w.advance(time.Minute)
			w.edit(tk, cs[len(cs)-1].ID, "sneaky\n"+relM("m1", "run-a"))
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimHeld {
				t.Fatalf("with the release edited = %v %v", st, err)
			}
		}},
		{"a release is not a claim, and an earlier release does not cancel a later claim", func(t *testing.T, w *claimWorld) {
			w.seed(tk, "factory-bot", relB("m1", "run-a"), time.Time{}) // an old release comes first
			a, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb())
			if err != nil || !a.Won {
				t.Fatalf("claim = %+v %v", a, err)
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); err != nil || st != ClaimHeld {
				t.Fatalf("held = %v %v", st, err)
			}
		}},
		{"checking a claim that is not there is an error", func(t *testing.T, w *claimWorld) {
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.fb()); !errors.Is(err, ErrClaimMissing) || st != 0 {
				t.Fatalf("= %v %v", st, err)
			}
		}},
		{"two trusted users cannot both win one ticket", func(t *testing.T, w *claimWorld) {
			a, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.both())
			if err != nil || !a.Won {
				t.Fatalf("first = %+v %v", a, err)
			}
			o, err := w.other.Claim(ctx, tk, "m5", "run-o", exp, w.both())
			if err != nil || o.Won || o.Winner != (ClaimMarker{"m1", "run-a"}) || o.WinnerComment != a.Comment {
				t.Fatalf("second = %+v %v, want it lost to the first", o, err)
			}
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.both()); err != nil || st != ClaimHeld {
				t.Fatalf("first = %v %v", st, err)
			}
			if st, err := w.other.CheckClaim(ctx, tk, "m5", "run-o", exp, w.both()); err != nil || st != ClaimLost {
				t.Fatalf("second = %v %v", st, err)
			}
			// The other user's release of the first claim frees nothing.
			must(t, w.other.Release(ctx, tk, "m1", "run-a", exp, w.both()))
			if st, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, w.both()); err != nil || st != ClaimHeld {
				t.Fatalf("after a release by the other user = %v %v", st, err)
			}
		}},
		{"the set decides whose claims count", func(t *testing.T, w *claimWorld) {
			o, err := w.other.Claim(ctx, tk, "m5", "run-o", exp, w.ro())
			if err != nil || !o.Won {
				t.Fatalf("other's claim = %+v %v", o, err)
			}
			a, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.fb()) // this one does not trust the other
			if err != nil || !a.Won {
				t.Fatalf("this claim = %+v %v", a, err)
			}
			if _, err := w.host.CheckClaim(ctx, tk, "m5", "run-o", exp, w.fb()); !errors.Is(err, ErrClaimMissing) {
				t.Fatalf("the other's claim seen as ours: %v", err)
			}
		}},
		{"the set must hold the client's own identity", func(t *testing.T, w *claimWorld) {
			wrongID := []Identity{{"factory-bot", w.idOf("factory-bot") + 1}}
			wrongLogin := []Identity{{"someone-else", w.idOf("factory-bot")}}
			for name, set := range map[string][]Identity{"empty": nil, "other only": w.ro(), "wrong id": wrongID, "wrong login": wrongLogin,
				"bad entry": {{"factory-bot", w.idOf("factory-bot")}, {"bad login!", 5}}, "zero id": {{"factory-bot", w.idOf("factory-bot")}, {"x", 0}}} {
				if _, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, set); err == nil {
					t.Fatalf("%s: Claim accepted the set", name)
				}
				if err := w.host.Release(ctx, tk, "m1", "run-a", exp, set); err == nil {
					t.Fatalf("%s: Release accepted the set", name)
				}
				if _, err := w.host.CheckClaim(ctx, tk, "m1", "run-a", exp, set); err == nil {
					t.Fatalf("%s: CheckClaim accepted the set", name)
				}
			}
			if n := len(w.bodies(tk)); n != 0 {
				t.Fatalf("%d comments were posted", n)
			}
		}},
		{"the same login with another id never counts", func(t *testing.T, w *claimWorld) {
			w.seedID(tk, "factory-bot", w.idOf("factory-bot")+1, "Claimed by a factory run.\n\n"+claimM("m9", "run-z"))
			w.seedID(tk, "stranger", w.idOf("repo-owner"), "Claimed by a factory run.\n\n"+claimM("m8", "run-y")) // right id, wrong login
			r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.both())
			if err != nil || !r.Won {
				t.Fatalf("claim = %+v %v", r, err)
			}
		}},
		{"a claim by a user outside the set never counts", func(t *testing.T, w *claimWorld) {
			w.seed(tk, "stranger", "Claimed by a factory run.\n\n"+claimM("m9", "run-z"), time.Time{})
			r, err := w.host.Claim(ctx, tk, "m1", "run-a", exp, w.both())
			if err != nil || !r.Won {
				t.Fatalf("claim = %+v %v", r, err)
			}
		}},
		{"a claim or release needs the exact body", func(t *testing.T, w *claimWorld) {
			good := "Claimed by a factory run.\n\n" + claimM("m9", "run-z")
			for name, body := range map[string]string{
				"text above":      "hello\n\n" + claimM("m9", "run-z"),
				"other text":      "Claimed by a factory run!\n\n" + claimM("m9", "run-z"),
				"marker alone":    claimM("m9", "run-z"),
				"in a fence":      "Claimed by a factory run.\n\n```\n" + claimM("m9", "run-z") + "\n```",
				"trailing space":  good + " ",
				"trailing tab":    good + "\t",
				"trailing nbsp":   good + "\u00a0",
				"two newlines":    good + "\n\n",
				"leading newline": "\n" + good,
				"one blank line":  "Claimed by a factory run.\n" + claimM("m9", "run-z"),
				"text after":      good + "\nmore",
				"a release body":  "Claim released by a factory run.\n\n" + claimM("m9", "run-z"),
			} {
				w.seed(tk, "factory-bot", body, time.Time{})
				if _, err := w.host.CheckClaim(ctx, tk, "m9", "run-z", exp, w.fb()); !errors.Is(err, ErrClaimMissing) {
					t.Fatalf("%s: counted as a claim (%v)", name, err)
				}
			}
			// One trailing newline, in either form, is fine.
			for i, tail := range []string{"", "\n", "\r\n"} {
				run := "run-t" + string(rune('0'+i))
				w.seed(tk, "factory-bot", "Claimed by a factory run.\n\n"+claimM("m9", run)+tail, time.Time{})
				if _, err := w.host.CheckClaim(ctx, tk, "m9", run, exp, w.fb()); err != nil {
					t.Fatalf("tail %q: %v", tail, err)
				}
			}
			// A host that rewrites every line end to CRLF changes nothing.
			crlf := strings.ReplaceAll(good, "\n", "\r\n")
			w.seed(tk, "factory-bot", strings.ReplaceAll("Claimed by a factory run.\n\n"+claimM("m9", "run-c"), "\n", "\r\n")+"\r\n", time.Time{})
			if _, err := w.host.CheckClaim(ctx, tk, "m9", "run-c", exp, w.fb()); err != nil {
				t.Fatalf("a body with CRLF line ends: %v", err)
			}
			_ = crlf
			// Only CRLF is turned into LF. Nothing else is repaired.
			for name, body := range map[string]string{
				"a lone CR":           strings.ReplaceAll("Claimed by a factory run.\n\n"+claimM("m9", "run-d"), "\n", "\r"),
				"a leading space":     " Claimed by a factory run.\n\n" + claimM("m9", "run-d"),
				"two trailing CRLF":   strings.ReplaceAll("Claimed by a factory run.\n\n"+claimM("m9", "run-d")+"\n\n", "\n", "\r\n"),
				"a CR before the end": "Claimed by a factory run.\n\n" + claimM("m9", "run-d") + "\r",
				"a no-break space":    "Claimed by a factory run.\n\n" + claimM("m9", "run-d") + "\n\u00a0",
			} {
				w.seed(tk, "factory-bot", body, time.Time{})
				if _, err := w.host.CheckClaim(ctx, tk, "m9", "run-d", exp, w.fb()); !errors.Is(err, ErrClaimMissing) {
					t.Fatalf("%s: counted as a claim (%v)", name, err)
				}
			}
			// A release with a bad body does not free the claim.
			for name, body := range map[string]string{
				"text above": "hello\n\n" + relM("m9", "run-t0"), "trailing space": "Claim released by a factory run.\n\n" + relM("m9", "run-t0") + " ",
				"in a fence": "```\n" + relM("m9", "run-t0") + "\n```", "wrong text": "Claimed by a factory run.\n\n" + relM("m9", "run-t0"),
			} {
				w.seed(tk, "factory-bot", body, time.Time{})
				if st, err := w.host.CheckClaim(ctx, tk, "m9", "run-t0", exp, w.fb()); err != nil || st != ClaimHeld {
					t.Fatalf("%s: released by a bad body (%v %v)", name, st, err)
				}
			}
			w.seed(tk, "factory-bot", "Claim released by a factory run.\n\n"+relM("m9", "run-t0")+"\r\n", time.Time{})
			if st, err := w.host.CheckClaim(ctx, tk, "m9", "run-t0", exp, w.fb()); err != nil || st != ClaimLost {
				t.Fatalf("a good release = %v %v", st, err)
			}
		}},
		{"every error after the claim is posted still says which comment", func(t *testing.T, w *claimWorld) {
			cases := map[string]func(cancel func()){
				"the second read fails":    func(func()) { w.failReads(tk, true) },
				"the context is cancelled": func(cancel func()) { cancel() },
			}
			for name, hook := range cases {
				func() {
					ctxc, cancel := context.WithCancel(ctx)
					defer cancel()
					w.setHook(func() { hook(cancel) })
					r, err := w.host.Claim(ctxc, tk, "m1", "run-"+strings.ReplaceAll(name, " ", ""), exp, w.fb())
					w.failReads(tk, false)
					if err == nil || r.Won || r.Comment <= 0 {
						t.Fatalf("%s: %+v %v, want an error and the comment id", name, r, err)
					}
					cs, _ := w.host.ListComments(ctx, tk, time.Time{})
					if last := cs[len(cs)-1]; last.ID != r.Comment || last.Claim == nil {
						t.Fatalf("%s: the id %d is not the claim comment %+v", name, r.Comment, last)
					}
				}()
			}
		}},
		{"a factory marker by the same login with another id is plain text", func(t *testing.T, w *claimWorld) {
			other := w.idOf("factory-bot") + 1
			run, _ := RunMarker("run-9")
			for _, body := range []string{"x\n\n" + run, AnswerBody("blue"), claimBody(ClaimMarker{"m9", "run-z"}), releaseBody(ClaimMarker{"m9", "run-z"})} {
				w.seedID(tk, "factory-bot", other, body)
			}
			cs, err := w.host.ListComments(ctx, tk, time.Time{})
			if err != nil || len(cs) != 4 {
				t.Fatalf("%d comments, %v", len(cs), err)
			}
			for _, c := range cs {
				if c.Kind != KindPerson || c.RunID != "" || c.Claim != nil || c.Release != nil {
					t.Fatalf("a marker by another id counted: %+v", c)
				}
			}
			// The same text with the right id is the factory's.
			w.seedID(tk, "factory-bot", w.idOf("factory-bot"), "x\n\n"+run)
			cs, _ = w.host.ListComments(ctx, tk, time.Time{})
			if last := cs[len(cs)-1]; last.Kind != KindFactory || last.RunID != "run-9" {
				t.Fatalf("own marker = %+v", last)
			}
		}},
		{"a failed post gives no comment id", func(t *testing.T, w *claimWorld) {
			if r, err := w.host.Claim(ctx, 999, "m1", "run-a", exp, w.fb()); err == nil || r.Comment != 0 {
				t.Fatalf("%+v %v", r, err)
			}
		}},
		{"comments carry the numeric id of the author", func(t *testing.T, w *claimWorld) {
			w.host.PostComment(ctx, tk, "run-1", "mine")
			w.other.PostComment(ctx, tk, "run-2", "theirs")
			w.host.PostComment(ctx, tk, "run-3", "mine again")
			cs, err := w.host.ListComments(ctx, tk, time.Time{})
			if err != nil || len(cs) != 3 {
				t.Fatalf("%v %v", cs, err)
			}
			if cs[0].AuthorID <= 0 || cs[1].AuthorID <= 0 || cs[0].AuthorID != cs[2].AuthorID || cs[0].AuthorID == cs[1].AuthorID {
				t.Fatalf("ids = %d %d %d", cs[0].AuthorID, cs[1].AuthorID, cs[2].AuthorID)
			}
		}},
	}
}

func runClaimSuite(t *testing.T, mk func(t *testing.T) *claimWorld) {
	for _, tc := range claimTests() {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, mk(t)) })
	}
}

func newFakeClaimWorld(t *testing.T) *claimWorld {
	clock := newTestClock()
	f := NewFake(DemoFixture(), clock.Now)
	f.SetUserID("factory-bot", 11)
	return &claimWorld{
		host: f, other: f.AsUser("repo-owner", 22),
		seed: func(n int, author, body string, created time.Time) {
			if created.IsZero() {
				f.SeedComment(n, author, "OWNER", body)
				return
			}
			f.SeedCommentAt(n, author, "OWNER", body, created)
		},
		edit: func(n int, id int64, body string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			for i, c := range f.items[n].comments {
				if c.ID == id {
					f.items[n].comments[i].Body = body
					f.items[n].comments[i].Updated = f.hostNow()
				}
			}
		},
		idOf: func(l string) int64 { f.mu.Lock(); defer f.mu.Unlock(); return f.idFor(l) },
		seedID: func(n int, author string, id int64, body string) {
			f.SeedComment(n, author, "OWNER", body)
			f.mu.Lock()
			defer f.mu.Unlock()
			cs := f.items[n].comments
			cs[len(cs)-1].AuthorID = id
		},
		failReads: func(n int, on bool) {
			if on {
				f.SimulateTruncatedComments(n, 0)
			} else {
				f.SimulateTruncatedComments(n, -1)
			}
		},
		advance: clock.Advance,
		setHook: f.SetClaimSettleHook,
		bodies: func(n int) []string {
			f.mu.Lock()
			defer f.mu.Unlock()
			var out []string
			for _, c := range f.items[n].comments {
				out = append(out, c.Body)
			}
			return out
		},
	}
}

func TestFakeClaims(t *testing.T) { runClaimSuite(t, newFakeClaimWorld) }

// ghClaimWorld builds the GitHub side. The local clock is separate from the
// host's, so a test can move one and not the other.
func ghClaimWorld(t *testing.T, tweak func(*GitHubConfig)) (*claimWorld, *ghServer, *testClock) {
	host, local := newTestClock(), newTestClock()
	srv := newGHServer(t, gitFixture{}, host, DemoFixture())
	var hook func()
	mk := func(token, login string) *GitHub {
		pt, err := NewProposeToken(token)
		must(t, err)
		cfg := GitHubConfig{BaseURL: srv.srv.URL, Repo: Repo{"demo", "demo"}, Propose: pt, Clock: local.Now,
			FactoryLogin: login, AllowLoopbackHTTP: true,
			Sleep: func(context.Context, time.Duration) error {
				if hook != nil {
					hook()
				}
				return nil
			}}
		if tweak != nil {
			tweak(&cfg)
		}
		g, err := NewGitHub(cfg)
		must(t, err)
		return g
	}
	w := &claimWorld{
		host: mk(testToken, "factory-bot"), other: mk(testAcceptToken, "repo-owner"),
		seed: func(n int, author, body string, created time.Time) {
			srv.mu.Lock()
			defer srv.mu.Unlock()
			c := srv.addComment(srv.items[n], author, "OWNER", body)
			if !created.IsZero() {
				c["created_at"], c["updated_at"] = created.UTC().Format(time.RFC3339), created.UTC().Format(time.RFC3339)
			}
		},
		edit: func(n int, id int64, body string) {
			srv.mu.Lock()
			defer srv.mu.Unlock()
			for _, c := range srv.items[n].comments {
				if c["id"].(int64) == id {
					c["body"], c["updated_at"] = body, host.Now().UTC().Format(time.RFC3339)
				}
			}
		},
		idOf: srvUserID,
		seedID: func(n int, author string, id int64, body string) {
			srv.mu.Lock()
			defer srv.mu.Unlock()
			c := srv.addComment(srv.items[n], author, "OWNER", body)
			c["user"] = map[string]any{"login": author, "id": id}
		},
		failReads: func(n int, on bool) { srv.mu.Lock(); srv.failList = on; srv.mu.Unlock() },
		permCalls: func() int { srv.mu.Lock(); defer srv.mu.Unlock(); return srv.permCalls },
		advance:   host.Advance,
		setHook:   func(f func()) { hook = f },
		bodies: func(n int) []string {
			srv.mu.Lock()
			defer srv.mu.Unlock()
			var out []string
			for _, c := range srv.items[n].comments {
				out = append(out, c["body"].(string))
			}
			return out
		},
		skewLocal: local.Advance,
	}
	return w, srv, local
}

func TestGitHubClaims(t *testing.T) {
	runClaimSuite(t, func(t *testing.T) *claimWorld { w, _, _ := ghClaimWorld(t, nil); return w })
}

func TestGitHubHostTimeIsTheDateHeader(t *testing.T) {
	ctx := context.Background()
	w, srv, local := ghClaimWorld(t, nil)
	local.Advance(48 * time.Hour) // the local clock is wrong; the host's answer must win
	got, err := w.host.HostTime(ctx)
	want := srv.clock.Now().UTC().Truncate(time.Second)
	if err != nil || !got.Equal(want) {
		t.Fatalf("HostTime = %v %v, want %v", got, err, want)
	}
	for _, mode := range []string{"none", "yesterday", "Mon, 32 Nov 2026 09:00:00 GMT", "0001-01-01T00:00:00Z"} {
		srv.mu.Lock()
		srv.dateMode = mode
		srv.mu.Unlock()
		if got, err := w.host.HostTime(ctx); err == nil || !got.IsZero() {
			t.Fatalf("Date %q: HostTime = %v %v, want an error", mode, got, err)
		}
		if r, err := w.host.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); err == nil || r.Won {
			t.Fatalf("Date %q: Claim = %+v %v, want an error", mode, r, err)
		}
		if _, err := w.host.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); err == nil {
			t.Fatalf("Date %q: CheckClaim gave no error", mode)
		}
		if n := len(w.bodies(3)); n != 0 {
			t.Fatalf("Date %q: %d comments were posted before the host's time was known", mode, n)
		}
	}
}

func TestGitHubClaimNeedsTheDateOfTheListToo(t *testing.T) {
	ctx := context.Background()
	_, srv, _ := ghClaimWorld(t, nil)
	// A handler in front of the server drops Date on comment lists only.
	front := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, srv.srv.URL+r.URL.RequestURI(), r.Body)
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			rw.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			rw.Header()[k] = v
		}
		if strings.HasSuffix(r.URL.Path, "/comments") && r.Method == http.MethodGet {
			rw.Header()["Date"] = nil
		}
		rw.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(rw, resp.Body)
	}))
	defer front.Close()
	pt, _ := NewProposeToken(testToken)
	g, err := NewGitHub(GitHubConfig{BaseURL: front.URL, Repo: Repo{"demo", "demo"}, Propose: pt, FactoryLogin: "factory-bot",
		AllowLoopbackHTTP: true, Sleep: func(context.Context, time.Duration) error { return nil }})
	must(t, err)
	me := []Identity{{"factory-bot", srvUserID("factory-bot")}}
	if r, err := g.Claim(ctx, 3, "m1", "run-a", time.Hour, me); err == nil || r.Won {
		t.Fatalf("Claim = %+v %v, want an error", r, err)
	}
	if st, err := g.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, me); err == nil || st == ClaimHeld {
		t.Fatalf("CheckClaim = %v %v, want an error", st, err)
	}
}

func TestGitHubClaimWaitsTheSettleTime(t *testing.T) {
	ctx := context.Background()
	var waits []time.Duration
	w, _, _ := ghClaimWorld(t, func(c *GitHubConfig) {
		c.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	})
	if r, err := w.host.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); err != nil || !r.Won {
		t.Fatalf("claim = %+v %v", r, err)
	}
	if len(waits) != 1 || waits[0] != 5*time.Second {
		t.Fatalf("waits = %v, want one of 5s", waits)
	}
	// A wait that fails is a failed claim.
	w, _, _ = ghClaimWorld(t, func(c *GitHubConfig) {
		c.Sleep = func(context.Context, time.Duration) error { return errors.New("stopped") }
	})
	if r, err := w.host.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); err == nil || r.Won {
		t.Fatalf("claim = %+v %v, want an error", r, err)
	}
}

func TestGitHubClaimWithMissingOwnCommentIsAnError(t *testing.T) {
	ctx := context.Background()
	w, srv, _ := ghClaimWorld(t, nil)
	srv.mu.Lock()
	srv.hidden = map[int64]bool{srv.nextComment + 1: true} // the host will not list the new claim
	srv.mu.Unlock()
	if r, err := w.host.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); err == nil || r.Won {
		t.Fatalf("claim = %+v %v, want an error", r, err)
	}
}

func TestGitHubClaimWithATruncatedListIsAnError(t *testing.T) {
	ctx := context.Background()
	w, _, _ := ghClaimWorld(t, func(c *GitHubConfig) { c.MaxListPages = 1 })
	for i := 0; i < 4; i++ {
		w.seed(3, "repo-owner", "chatter", time.Time{})
	}
	var trunc *TruncatedError
	if r, err := w.host.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); !errors.As(err, &trunc) || r.Won {
		t.Fatalf("claim = %+v %v, want a truncated error", r, err)
	}
	before := len(w.bodies(3))
	if st, err := w.host.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); !errors.As(err, &trunc) || st == ClaimHeld {
		t.Fatalf("check = %v %v, want a truncated error", st, err)
	}
	if err := w.host.Release(ctx, 3, "m1", "run-a", time.Hour, w.fb()); !errors.As(err, &trunc) {
		t.Fatalf("release = %v, want a truncated error", err)
	}
	if len(w.bodies(3)) != before {
		t.Fatal("a release was posted after a cut-short read")
	}
}

func TestGitHubCommentsCarryTheAuthorID(t *testing.T) {
	w, _, _ := ghClaimWorld(t, nil)
	w.seed(3, "repo-owner", "hello", time.Time{})
	cs, err := w.host.ListComments(context.Background(), 3, time.Time{})
	if err != nil || len(cs) != 1 || cs[0].AuthorID != srvUserID("repo-owner") {
		t.Fatalf("%+v %v", cs, err)
	}
	// A comment whose author has no id reads as 0, never as another id.
	g, _ := testGH(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = rw.Write([]byte(`{"login":"factory-bot","id":5}`))
			return
		}
		_, _ = rw.Write([]byte(`[{"id":5,"body":"x","author_association":"OWNER","created_at":"2026-11-26T09:00:00Z","updated_at":"2026-11-26T09:00:00Z","user":{"login":"factory-bot"}}]`))
	})
	cs, err = g.ListComments(context.Background(), 3, time.Time{})
	if err != nil || len(cs) != 1 || cs[0].AuthorID != 0 {
		t.Fatalf("%+v %v", cs, err)
	}
}

func TestFakeFailureAfterTheWriteKeepsTheClaim(t *testing.T) {
	ctx := context.Background()
	w := newFakeClaimWorld(t)
	f := w.host.(*Fake)
	f.FailNext("Claim", true)
	if r, err := f.Claim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); err == nil || r.Won || r.Comment != 0 {
		t.Fatalf("claim = %+v %v, want an error", r, err)
	}
	// The claim is on the host. A later check finds it, so a caller can recover.
	if st, err := f.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); err != nil || st != ClaimHeld {
		t.Fatalf("check = %v %v", st, err)
	}
	f.FailNext("PostComment", true)
	id, err := f.PostComment(ctx, 3, "run-a", "text")
	if err == nil || id != 0 {
		t.Fatalf("PostComment = %d %v, want 0 and an error", id, err)
	}
	cs, _ := f.ListComments(ctx, 3, time.Time{})
	if len(cs) != 2 || cs[1].RunID != "run-a" {
		t.Fatalf("the comment was not written: %+v", cs)
	}
	f.FailNext("Release", true)
	if err := f.Release(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); err == nil {
		t.Fatal("no error")
	}
	must(t, f.Release(ctx, 3, "m1", "run-a", time.Hour, trust(t, f))) // the retry finds the release and posts nothing
	if st, _ := f.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); st != ClaimLost {
		t.Fatalf("state = %v", st)
	}
	cs, _ = f.ListComments(ctx, 3, time.Time{})
	if len(cs) != 3 {
		t.Fatalf("%d comments, want 3", len(cs))
	}
}

func TestFakeTruncatedCommentList(t *testing.T) {
	ctx := context.Background()
	w := newFakeClaimWorld(t)
	f := w.host.(*Fake)
	for i := 0; i < 3; i++ {
		w.seed(3, "repo-owner", "chatter", time.Time{})
	}
	f.SimulateTruncatedComments(3, 2)
	var trunc *TruncatedError
	if cs, err := f.ListComments(ctx, 3, time.Time{}); !errors.As(err, &trunc) || len(cs) != 2 {
		t.Fatalf("%d %v", len(cs), err)
	}
	if r, err := f.Claim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); !errors.As(err, &trunc) || r.Won {
		t.Fatalf("claim = %+v %v", r, err)
	}
	if st, err := f.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); !errors.As(err, &trunc) || st == ClaimHeld {
		t.Fatalf("check = %v %v", st, err)
	}
	f.SimulateTruncatedComments(3, -1)
	if _, err := f.ListComments(ctx, 3, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestFakeHostTimeFollowsTheHostNotTheClock(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	f := NewFake(DemoFixture(), clock.Now)
	if got, err := f.HostTime(ctx); err != nil || !got.Equal(clock.Now()) {
		t.Fatalf("%v %v", got, err)
	}
	f.SetHostOffset(3 * time.Hour)
	if got, _ := f.HostTime(ctx); !got.Equal(clock.Now().Add(3 * time.Hour)) {
		t.Fatalf("with an offset: %v", got)
	}
	r, err := f.Claim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f))
	if err != nil || !r.Won {
		t.Fatalf("claim = %+v %v", r, err)
	}
	clock.Advance(30 * time.Minute)
	if st, err := f.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); err != nil || st != ClaimHeld {
		t.Fatalf("%v %v", st, err)
	}
	clock.Advance(31 * time.Minute)
	if st, err := f.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, trust(t, f)); err != nil || st != ClaimExpired {
		t.Fatalf("%v %v", st, err)
	}
}

func TestGitHubClaimReadsMakeNoPermissionCalls(t *testing.T) {
	ctx := context.Background()
	w, srv, _ := ghClaimWorld(t, nil)
	for i := 0; i < 40; i++ {
		w.seed(3, "stranger"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('a'+i/26)), "noise", time.Time{})
	}
	me := w.both()
	if r, err := w.host.Claim(ctx, 3, "m1", "run-a", time.Hour, me); err != nil || !r.Won {
		t.Fatalf("claim = %+v %v", r, err)
	}
	if st, err := w.host.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, me); err != nil || st != ClaimHeld {
		t.Fatalf("check = %v %v", st, err)
	}
	must(t, w.host.Release(ctx, 3, "m1", "run-a", time.Hour, me))
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.permCalls != 0 {
		t.Fatalf("%d permission calls during claim reads, want 0", srv.permCalls)
	}
}

func TestGitHubClaimWithADateThatBreaksAfterThePostKeepsTheComment(t *testing.T) {
	ctx := context.Background()
	w, srv, _ := ghClaimWorld(t, nil)
	w.setHook(func() { srv.mu.Lock(); srv.dateMode = "none"; srv.mu.Unlock() })
	r, err := w.host.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb())
	if err == nil || r.Won || r.Comment <= 0 {
		t.Fatalf("claim = %+v %v, want an error and the comment id", r, err)
	}
}

func TestGitHubSelfReadsLoginAndID(t *testing.T) {
	ctx := context.Background()
	w, _, _ := ghClaimWorld(t, nil)
	got, err := w.host.Self(ctx)
	if err != nil || got != (Identity{"factory-bot", srvUserID("factory-bot")}) {
		t.Fatalf("%+v %v", got, err)
	}
	// A host that answers with no id, or another login than the configured one, is an error.
	for name, body := range map[string]string{"no id": `{"login":"factory-bot"}`, "zero id": `{"login":"factory-bot","id":0}`,
		"other login": `{"login":"someone","id":5}`, "no login": `{"id":5}`} {
		g, _ := testGH(t, func(rw http.ResponseWriter, r *http.Request) { _, _ = rw.Write([]byte(body)) })
		if got, err := g.Self(ctx); err == nil {
			t.Fatalf("%s: %+v accepted", name, got)
		}
	}
}

func TestFakeAStrangerFloodCutsTheListAndClaimsFail(t *testing.T) {
	ctx := context.Background()
	w := newFakeClaimWorld(t)
	f := w.host.(*Fake)
	// The claim is first, then strangers flood the ticket. The cap counts every comment.
	r, err := f.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb())
	if err != nil || !r.Won {
		t.Fatalf("claim = %+v %v", r, err)
	}
	for i := 0; i < 5; i++ {
		w.seed(3, "stranger", "noise", time.Time{})
	}
	f.SimulateTruncatedComments(3, 1)
	var trunc *TruncatedError
	if st, err := f.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, w.fb()); !errors.As(err, &trunc) || st == ClaimHeld {
		t.Fatalf("check = %v %v", st, err)
	}
	// Strangers first: the cap hits before the claim is reached.
	f2 := newFakeClaimWorld(t)
	for i := 0; i < 5; i++ {
		f2.seed(3, "stranger", "noise", time.Time{})
	}
	f2.host.(*Fake).SimulateTruncatedComments(3, 2)
	if r, err := f2.host.Claim(ctx, 3, "m1", "run-a", time.Hour, f2.fb()); !errors.As(err, &trunc) || r.Won {
		t.Fatalf("claim = %+v %v", r, err)
	}
	// The raw list is cut, and a cut list is never returned with fewer raw comments than the cap.
	cs, err := f2.host.ListComments(ctx, 3, time.Time{})
	if !errors.As(err, &trunc) || len(cs) != 0 {
		t.Fatalf("ListComments = %d comments, %v; the cap counts strangers too, and they are not shown", len(cs), err)
	}
}

func TestFakeAnyErrorFromClaimIsFollowedByARelease(t *testing.T) {
	ctx := context.Background()
	w := newFakeClaimWorld(t)
	f := w.host.(*Fake)
	f.FailNext("Claim", true) // the claim is written, the call fails, no id comes back
	r, err := f.Claim(ctx, 3, "m1", "run-a", time.Hour, w.fb())
	if err == nil || r.Won || r.Comment != 0 {
		t.Fatalf("claim = %+v %v", r, err)
	}
	// The claim is on the host and blocks the ticket.
	if c, err := f.Claim(ctx, 3, "m2", "run-b", time.Hour, w.fb()); err != nil || c.Won {
		t.Fatalf("a second machine = %+v %v, want it to lose to the stray claim", c, err)
	}
	must(t, f.Release(ctx, 3, "m1", "run-a", time.Hour, w.fb()))
	c, err := f.Claim(ctx, 3, "m3", "run-c", time.Hour, w.fb())
	if err != nil || !c.Won {
		t.Fatalf("after the release = %+v %v", c, err)
	}
}

func TestGitHubReadsRefuseOddAnswers(t *testing.T) {
	ctx := context.Background()
	me := []Identity{{"factory-bot", 5}}
	user := `{"login":"factory-bot","id":5}`
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"304 with no body":     {304, ""},
		"202 with a list":      {202, "[]"},
		"200 with no body":     {200, ""},
		"200 with spaces only": {200, "  \n"},
	} {
		t.Run(name, func(t *testing.T) {
			g, _ := testGH(t, func(rw http.ResponseWriter, r *http.Request) {
				rw.Header().Set("Date", newTestClock().Now().UTC().Format(http.TimeFormat))
				if r.URL.Path == "/user" {
					_, _ = rw.Write([]byte(user))
					return
				}
				rw.WriteHeader(tc.status)
				_, _ = rw.Write([]byte(tc.body))
			})
			if cs, err := g.ListComments(ctx, 3, time.Time{}); err == nil {
				t.Fatalf("ListComments = %v, want an error", cs)
			}
			if r, err := g.Claim(ctx, 3, "m1", "run-a", time.Hour, me); err == nil || r.Won {
				t.Fatalf("Claim = %+v %v", r, err)
			}
			if st, err := g.CheckClaim(ctx, 3, "m1", "run-a", time.Hour, me); err == nil || st == ClaimHeld || st == ClaimLost {
				t.Fatalf("CheckClaim = %v %v", st, err)
			}
		})
	}
	// The user read has the same rule.
	for name, tc := range map[string]struct {
		status int
		body   string
	}{"304": {304, ""}, "203 with a body": {203, user}, "200 empty": {200, ""}} {
		g, _ := testGH(t, func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Date", newTestClock().Now().UTC().Format(http.TimeFormat))
			rw.WriteHeader(tc.status)
			_, _ = rw.Write([]byte(tc.body))
		})
		if _, err := g.Self(ctx); err == nil {
			t.Fatalf("%s: Self accepted the answer", name)
		}
		if _, err := g.HostTime(ctx); err == nil {
			t.Fatalf("%s: HostTime accepted the answer", name)
		}
	}
}
