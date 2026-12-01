package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openagentix/factory/internal/githost"
	"github.com/openagentix/factory/internal/redact"
	"github.com/openagentix/factory/internal/store/sqlite"
	"github.com/openagentix/factory/internal/tokens"
)

func wantRefusal(t *testing.T, r result, code int, want string) {
	t.Helper()
	if r.code != code || !strings.Contains(r.err, want) {
		t.Fatalf("code %d, wanted %d and %q\nstdout: %s\nstderr: %s", r.code, code, want, r.out, r.err)
	}
	if strings.Contains(r.all(), cmdToken) {
		t.Fatal("the token is in the output")
	}
}

func TestUsageErrors(t *testing.T) {
	w := newCW(t, cwOpts{})
	for _, args := range [][]string{nil, {"--once"}, {"--repo"}, {"--repo", "nope"}, {"--repo", "a/b", "--bogus"}, {"--repo", "a/b", "--repo", "c/d"}, {"--repo", "../x/y"}} {
		if r := w.runCmd(args...); r.code != 2 {
			t.Errorf("run %v: code %d", args, r.code)
		}
		if r := w.initCmd(args...); r.code != 2 && !(len(args) > 0 && args[0] == "--once") {
			t.Errorf("init %v: code %d", args, r.code)
		}
	}
}

func TestRunRefusesBeforeInit(t *testing.T) {
	w := newCW(t, cwOpts{})
	r := w.runCmd("--repo", "demo/demo", "--once")
	wantRefusal(t, r, 1, "Check 7 failed")
	if !strings.Contains(r.err, "oxf init --repo demo/demo") {
		t.Errorf("no hint: %s", r.err)
	}
}

func TestEachCheckFailsAlone(t *testing.T) {
	cases := []struct {
		name  string
		opts  cwOpts
		setup func(w *cw)
		check string
	}{
		{"no push", cwOpts{}, func(w *cw) { w.host.SetAccess(githost.Access{Push: false}) }, "Check 2 failed"},
		{"no factory files", cwOpts{noFactory: true}, nil, "Check 3 failed"},
		{"fetch fails", cwOpts{}, func(w *cw) { w.fetcher.err = errors.New("boom " + cmdToken) }, "Check 3 failed"},
		{"github path not protected", cwOpts{factoryEx: "  protectedPaths: [\"docs/**\"]\n"}, nil, "does not hold .github/**"},
		{"trusted id differs", cwOpts{}, func(w *cw) { w.host.SetUserID("alice", 4242) }, "Check 4 failed"},
		{"trusted login not a user", cwOpts{}, func(w *cw) { w.host.SetUserKind("alice", githost.AccountBot) }, "Check 4 failed"},
		{"token user not listed", cwOpts{}, func(w *cw) { w.host.SetUserID("factory-bot", 5555) }, "Check 4 failed"},
		{"protection unreadable", cwOpts{}, func(w *cw) { w.host.SetProtectionFacts(githost.ProtectionFacts{}) }, "Check 5 failed"},
		{"protection weak", cwOpts{}, func(w *cw) {
			w.host.SetProtectionFacts(githost.ProtectionFacts{Readable: true, Source: githost.ProtectionRulesets, ApprovalsRequired: 1, SelfBypass: githost.SelfBypassNever})
		}, "Check 5 failed"},
		{"public with lockTickets", cwOpts{}, func(w *cw) { w.host.SetVisibility(githost.VisibilityPublic) }, "Check 6 failed"},
		{"visibility unknown", cwOpts{}, func(w *cw) { w.host.SetVisibility(0) }, "Check 6 failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newCW(t, c.opts)
			w.ready() // everything is good, and levels and ids are stored
			if c.setup != nil {
				c.setup(w)
			}
			r := w.runCmd("--repo", "demo/demo", "--once")
			wantRefusal(t, r, 1, c.check)
			if strings.Contains(r.err, "boom") {
				t.Error("host error text in a refusal")
			}
		})
	}
}

func TestWrongRepositoryInConfigFailsCheck3(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	r := w.runCmd("--repo", "other/thing", "--once")
	// The data directory belongs to demo/demo, so another repository is refused.
	wantRefusal(t, r, 1, "belongs to another repository")
}

func TestPublicAllowedWithoutLockAndWarns(t *testing.T) {
	w := newCW(t, cwOpts{factoryEx: "  lockTickets: false\n"})
	w.host.SetVisibility(githost.VisibilityPublic)
	w.ready()
	r := w.runCmd("--repo", "demo/demo", "--once")
	if r.code != 0 || !strings.Contains(r.out, "Warning: demo/demo is public") {
		t.Fatalf("%d\n%s\n%s", r.code, r.out, r.err)
	}
}

func TestLabelIdsMissingRefuses(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.ready()
	// A fresh data directory has levels nowhere and no label ids.
	st, err := sqlite.Open(context.Background(), filepath.Join(w.data, "oxf.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Remove(filepath.Join(w.data, "oxf.db")); err != nil {
		t.Fatal(err)
	}
	r := w.runCmd("--repo", "demo/demo", "--once")
	wantRefusal(t, r, 1, "ids of the fixed labels are not stored")
	if !strings.Contains(r.err, "run oxf init") && !strings.Contains(r.err, "Run: oxf init") {
		t.Errorf("no hint: %s", r.err)
	}
}

func TestShortTokenIsRefused(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.tok.value = "short"
	for _, r := range []result{w.runCmd("--repo", "demo/demo", "--once"), w.initCmd("--repo", "demo/demo", "--yes")} {
		wantRefusal(t, r, 1, "shorter than 8")
	}
	if redact.MinSecretLen != 8 {
		t.Fatal("the message says 8")
	}
}

func TestTokenUnreadableAndNoFilterAreRefused(t *testing.T) {
	w := newCW(t, cwOpts{})
	w.tok.err = errors.New("tool failed " + cmdToken)
	wantRefusal(t, w.runCmd("--repo", "demo/demo", "--once"), 1, "cannot be read from the credential store")
	w.tok.err = nil
	w.env.Tokens = func(on func(string)) (tokens.Source, error) { return w.tok, nil } // never calls on
	r := w.runCmd("--repo", "demo/demo", "--once")
	wantRefusal(t, r, 1, "filter")
}

func TestSecondInstanceIsRefusedAndChangesNothing(t *testing.T) {
	w := newCW(t, cwOpts{})
	first, err := w.env.openMachine()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	before := dirListing(t, w.data)
	for _, r := range []result{w.runCmd("--repo", "demo/demo", "--once"), w.initCmd("--repo", "demo/demo", "--yes")} {
		wantRefusal(t, r, 1, "another oxf process is running")
	}
	if after := dirListing(t, w.data); after != before {
		t.Errorf("the data directory changed:\n%s\n%s", before, after)
	}
}

func dirListing(t *testing.T, dir string) string {
	t.Helper()
	var names []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && p != dir {
			names = append(names, strings.TrimPrefix(p, dir))
		}
		return nil
	})
	return strings.Join(names, "\n")
}

func TestStubHarnessIsRefusedOutsideDemo(t *testing.T) {
	// The files name the stub, and the machine has only claude-code.
	w := newCW(t, cwOpts{worker: "stub"})
	w.ready() // init reports the failed check, it does not write levels for it
	if err := writeBinding(w.data, "demo/demo"); err != nil {
		t.Fatal(err)
	}
	r := w.runCmd("--repo", "demo/demo", "--once")
	wantRefusal(t, r, 1, "Check 3 failed")
	// The settings file does not accept the stub either.
	cfgBase, _ := os.UserConfigDir()
	p := filepath.Join(cfgBase, "oxf", "settings.yaml")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "claude-code, path: /opt/oxf-test/claude", "stub, path: /opt/oxf-test/claude", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, w.runCmd("--repo", "demo/demo", "--once"), 1, "Check 1 failed")
}

func TestRepositoryNameIsParsedStrictly(t *testing.T) {
	for _, s := range []string{"a/b", "Open-Agentix/factory.go", "a/b_c"} {
		if _, ok := parseRepo(s); !ok {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", "a", "a/", "/b", "a/b/c", "-a/b", "a b/c", "a/..", "a/b?x", "a/b#"} {
		if _, ok := parseRepo(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestNoWorkOnlyInTheCommand(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "WorkOnly") {
			t.Errorf("%s names WorkOnly: the command must never set it", f)
		}
		for _, bad := range []string{"dangerously", "skip-permissions", "bypassPermissions"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s holds %q", f, bad)
			}
		}
	}
}
