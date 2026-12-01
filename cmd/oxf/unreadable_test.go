package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/githost"
)

// brokenHost fails one read, with host text that holds the token.
type brokenHost struct {
	*githost.Fake
	op string
}

func (b *brokenHost) boom() error { return errors.New("host said: " + cmdToken) }

func (b *brokenHost) Access(ctx context.Context) (githost.Access, error) {
	if b.op == "Access" {
		return githost.Access{}, b.boom()
	}
	return b.Fake.Access(ctx)
}
func (b *brokenHost) Self(ctx context.Context) (githost.Identity, error) {
	if b.op == "Self" {
		return githost.Identity{}, b.boom()
	}
	return b.Fake.Self(ctx)
}
func (b *brokenHost) User(ctx context.Context, l string) (githost.Identity, githost.AccountKind, error) {
	if b.op == "User" {
		return githost.Identity{}, 0, b.boom()
	}
	return b.Fake.User(ctx, l)
}
func (b *brokenHost) BranchProtection(ctx context.Context) (githost.ProtectionFacts, error) {
	if b.op == "BranchProtection" {
		return githost.ProtectionFacts{}, b.boom()
	}
	return b.Fake.BranchProtection(ctx)
}
func (b *brokenHost) Visibility(ctx context.Context) (githost.Visibility, error) {
	if b.op == "Visibility" {
		return 0, b.boom()
	}
	return b.Fake.Visibility(ctx)
}

func TestEachUnreadableCheckFailsAndShowsNoHostText(t *testing.T) {
	for op, check := range map[string]string{"Access": "Check 2", "Self": "Check 4", "User": "Check 4", "BranchProtection": "Check 5", "Visibility": "Check 6"} {
		t.Run(op, func(t *testing.T) {
			w := newCW(t, cwOpts{})
			w.ready()
			b := &brokenHost{Fake: w.host, op: op}
			w.env.NewWorld = func(context.Context, githost.Repo, githost.ProposeToken) (world, error) {
				return world{Host: b, Fetcher: w.fetcher}, nil
			}
			r := w.runCmd("--repo", "demo/demo", "--once")
			wantRefusal(t, r, 1, check+" failed")
			if strings.Contains(r.all(), "host said") {
				t.Error("host text in the refusal")
			}
		})
	}
}

func TestOutputIsFilteredWhateverIsPrinted(t *testing.T) {
	w := newCW(t, cwOpts{})
	var out, errb strings.Builder
	s, sentence := openSession(context.Background(), w.env, "demo/demo", githost.Repo{Owner: "demo", Name: "demo"}, &out, &errb)
	if s == nil {
		t.Fatal(sentence)
	}
	s.out.Write([]byte("a line with " + cmdToken + " inside\n"))
	s.err.Write([]byte("and " + cmdToken[:20]))
	s.err.Write([]byte(cmdToken[20:] + "\n"))
	s.Close()
	if strings.Contains(out.String()+errb.String(), cmdToken) || !strings.Contains(out.String(), "[redacted]") {
		t.Errorf("out %q err %q", out.String(), errb.String())
	}
}
