package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const trustedBlock = "  trustedLogins:\n    - { login: alice, id: 1001 }\n"

const noLoginsYAML = "apiVersion: " + APIVersion + `
kind: Factory
metadata: { name: main }
spec:
  repository: acme/widgets
  defaultWorker: { harness: claude-code }
`

func factoryWith(extra string) string { return noLoginsYAML + extra }

func loginsYAML(entries ...string) string {
	var b strings.Builder
	b.WriteString("  trustedLogins:\n")
	for _, e := range entries {
		b.WriteString("    - " + e + "\n")
	}
	return b.String()
}

func TestTrustedLogins(t *testing.T) {
	many := func(n int) []string {
		var out []string
		for i := 1; i <= n; i++ {
			out = append(out, fmt.Sprintf("{ login: user%d, id: %d }", i, 1000+i))
		}
		return out
	}
	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{"one login", trustedBlock, ""},
		{"two logins", loginsYAML("{ login: alice, id: 1 }", "{ login: Bob-2, id: 2 }"), ""},
		{"twenty", loginsYAML(many(20)...), ""},
		{"max length", loginsYAML(fmt.Sprintf("{ login: %s, id: 5 }", strings.Repeat("a", 39))), ""},
		{"absent", "", "spec.trustedLogins: "},
		{"empty list", "  trustedLogins: []\n", "spec.trustedLogins: "},
		{"twenty one", loginsYAML(many(21)...), "spec.trustedLogins: "},
		{"too long", loginsYAML(fmt.Sprintf("{ login: %s, id: 5 }", strings.Repeat("a", 40))), "spec.trustedLogins[0].login: "},
		{"empty login", loginsYAML("{ login: \"\", id: 5 }"), "spec.trustedLogins[0].login: "},
		{"leading dash", loginsYAML("{ login: -a, id: 5 }"), "spec.trustedLogins[0].login: "},
		{"trailing dash", loginsYAML("{ login: a-, id: 5 }"), "spec.trustedLogins[0].login: "},
		{"double dash", loginsYAML("{ login: a--b, id: 5 }"), "spec.trustedLogins[0].login: "},
		{"underscore", loginsYAML("{ login: a_b, id: 5 }"), "spec.trustedLogins[0].login: "},
		{"unicode letter", loginsYAML("{ login: \"éa\", id: 5 }"), "spec.trustedLogins[0].login: "},
		{"newline", loginsYAML("{ login: \"a\\nb\", id: 5 }"), "spec.trustedLogins[0].login: "},
		{"bot", loginsYAML("{ login: \"some-app[bot]\", id: 5 }"), "spec.trustedLogins[0].login: "},
		{"ghost", loginsYAML("{ login: ghost, id: 5 }"), "spec.trustedLogins[0].login: "},
		{"ghost upper", loginsYAML("{ login: GHOST, id: 5 }"), "spec.trustedLogins[0].login: "},
		{"zero id", loginsYAML("{ login: a, id: 0 }"), "spec.trustedLogins[0].id: "},
		{"negative id", loginsYAML("{ login: a, id: -4 }"), "spec.trustedLogins[0].id: "},
		{"missing id", loginsYAML("{ login: a }"), "spec.trustedLogins[0].id: "},
		{"duplicate login", loginsYAML("{ login: a, id: 1 }", "{ login: a, id: 2 }"), "duplicate login"},
		{"duplicate login by case", loginsYAML("{ login: Alice, id: 1 }", "{ login: aLICE, id: 2 }"), "duplicate login"},
		{"duplicate id", loginsYAML("{ login: a, id: 1 }", "{ login: b, id: 1 }"), "duplicate id"},
		{"unknown field", loginsYAML("{ login: a, id: 1, role: admin }"), "role"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseFactory([]byte(factoryWith(tt.extra)))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestKelvinSignIsNotALogin(t *testing.T) {
	// Unicode folding would make the Kelvin sign equal to k.
	_, err := ParseFactory([]byte(factoryWith(loginsYAML("{ login: \"K\", id: 5 }"))))
	if err == nil {
		t.Error("a non-ASCII login must be refused")
	}
}

func TestLockTickets(t *testing.T) {
	for _, tt := range []struct {
		extra string
		want  bool
	}{
		{"", true},
		{"  lockTickets: true\n", true},
		{"  lockTickets: false\n", false},
	} {
		f, err := ParseFactory([]byte(factoryWith(trustedBlock + tt.extra)))
		if err != nil {
			t.Fatal(err)
		}
		if f.Spec.LockTickets == nil || *f.Spec.LockTickets != tt.want {
			t.Errorf("%q: lockTickets = %v, want %v", tt.extra, f.Spec.LockTickets, tt.want)
		}
		// A value that went through YAML and JSON reads the same.
		y, _ := yaml.Marshal(f)
		back, err := ParseFactory(y)
		if err != nil || *back.Spec.LockTickets != tt.want {
			t.Errorf("%q: yaml round trip %v %v\n%s", tt.extra, back, err, y)
		}
		j, _ := json.Marshal(f)
		var fromJSON Factory
		if err := decodeJSONStrict(j, &fromJSON); err != nil || fromJSON.Spec.LockTickets == nil || *fromJSON.Spec.LockTickets != tt.want {
			t.Errorf("%q: json round trip %v\n%s", tt.extra, err, j)
		}
	}
	if _, err := ParseFactory([]byte(factoryWith(trustedBlock + "  lockTickets: maybe\n"))); err == nil {
		t.Error("a non-boolean must be refused")
	}
}

func TestClaimExpiry(t *testing.T) {
	f, err := ParseFactory([]byte(factoryWith(trustedBlock)))
	if err != nil {
		t.Fatal(err)
	}
	if f.Spec.ClaimExpiry != "2h" {
		t.Errorf("default claimExpiry = %q", f.Spec.ClaimExpiry)
	}
	for _, bad := range []string{"0s", "-1h", "soon", "2"} {
		if _, err := ParseFactory([]byte(factoryWith(trustedBlock + "  claimExpiry: " + bad + "\n"))); err == nil || !strings.Contains(err.Error(), "spec.claimExpiry: ") {
			t.Errorf("claimExpiry %q: %v", bad, err)
		}
	}
	task := func(deadline string) *Task {
		x := validTask()
		x.Metadata.Name = "implement"
		x.Spec.Limits.Deadline = deadline
		return x
	}
	check := func(expiry string, deadlines ...string) error {
		ff, err := ParseFactory([]byte(factoryWith(trustedBlock + "  claimExpiry: " + expiry + "\n")))
		if err != nil {
			t.Fatal(err)
		}
		var ts []*Task
		for i, d := range deadlines {
			x := task(d)
			x.Metadata.Name = fmt.Sprintf("t%d", i)
			ts = append(ts, x)
		}
		return ValidateFactoryAndTasks(ff, ts)
	}
	// The expiry must be more than the longest deadline plus 30 minutes.
	if err := check("2h", "1h29m", "10m"); err != nil {
		t.Errorf("2h is more than 1h29m + 30m: %v", err)
	}
	for _, c := range []struct{ expiry, deadline string }{{"2h", "1h30m"}, {"2h", "2h"}, {"1h", "45m"}} {
		err := check(c.expiry, c.deadline)
		if err == nil || !strings.Contains(err.Error(), "spec.claimExpiry: ") {
			t.Errorf("expiry %s with deadline %s: %v", c.expiry, c.deadline, err)
		}
	}
	// The default deadline is 30m and the default expiry is 2h.
	if err := ValidateFactoryAndTasks(f, []*Task{task(DefaultDeadline)}); err != nil {
		t.Errorf("defaults: %v", err)
	}
}

func TestTrustedLoginIDMustBeAPlainInteger(t *testing.T) {
	bad := []string{"1.5", "1.0", "0x10", "0o17", "010", "1_000", "+5", `"7"`, "5e1", ".inf", "null", "~", "true", "07", "99999999999999999999"}
	for _, id := range bad {
		if _, err := ParseFactory([]byte(factoryWith(loginsYAML("{ login: a, id: " + id + " }")))); err == nil {
			t.Errorf("id %s must be refused", id)
		}
	}
	for id, want := range map[string]int64{"7": 7, "1001": 1001, "9223372036854775807": 9223372036854775807} {
		f, err := ParseFactory([]byte(factoryWith(loginsYAML("{ login: a, id: " + id + " }"))))
		if err != nil || f.Spec.TrustedLogins[0].ID != want {
			t.Errorf("id %s: %v %v", id, f, err)
		}
	}
}

func TestTrustedLoginTextIsKeptAsWritten(t *testing.T) {
	for _, login := range []string{"0123", "1e3", "12345", "true", "007"} {
		f, err := ParseFactory([]byte(factoryWith(loginsYAML("{ login: " + login + ", id: 5 }"))))
		if err != nil {
			t.Errorf("login %s: %v", login, err)
			continue
		}
		if got := f.Spec.TrustedLogins[0].Login; got != login {
			t.Errorf("login %s was read as %q", login, got)
		}
	}
	for _, login := range []string{"null", "~", `""`} {
		if _, err := ParseFactory([]byte(factoryWith(loginsYAML("{ login: " + login + ", id: 5 }")))); err == nil {
			t.Errorf("login %s must be refused", login)
		}
	}
}

func TestLockTicketsAndClaimExpiryAreStrict(t *testing.T) {
	for _, v := range []string{"no", "yes", "on", "off", "null", "~", `"true"`, "True", "FALSE", "1", "y", `""`} {
		if _, err := ParseFactory([]byte(factoryWith(trustedBlock + "  lockTickets: " + v + "\n"))); err == nil {
			t.Errorf("lockTickets %s must be refused", v)
		}
	}
	for _, v := range []string{"null", "~", `""`, "2", "true"} {
		if _, err := ParseFactory([]byte(factoryWith(trustedBlock + "  claimExpiry: " + v + "\n"))); err == nil {
			t.Errorf("claimExpiry %s must be refused", v)
		}
	}
	if _, err := ParseFactory([]byte(factoryWith(trustedBlock + "  claimExpiry: \"3h\"\n"))); err != nil {
		t.Errorf("a quoted duration is a string: %v", err)
	}
}

func TestTrustedLoginIDFromJSONIsAnInteger(t *testing.T) {
	f, err := ParseFactory([]byte(factoryWith(trustedBlock)))
	if err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(f)
	if !strings.Contains(string(j), `"id":1001`) {
		t.Fatalf("test setup: %s", j)
	}
	for _, id := range []string{"1001.0", "1.001e3", `"1001"`, "1e3", "01001", "1001.5", "null", "true"} {
		var back Factory
		bad := strings.Replace(string(j), `"id":1001`, `"id":`+id, 1)
		if err := decodeJSONStrict([]byte(bad), &back); err == nil {
			t.Errorf("id %s must be refused: %+v", id, back.Spec.TrustedLogins)
		}
	}
	var back Factory
	if err := decodeJSONStrict(j, &back); err != nil || back.Spec.TrustedLogins[0].ID != 1001 {
		t.Errorf("plain integer: %v", err)
	}
	var tl Factory
	if err := decodeJSONStrict([]byte(strings.Replace(string(j), `"login":"alice"`, `"login":12`, 1)), &tl); err == nil {
		t.Error("a JSON login must be a string")
	}
}

func TestFactoryRefusesAliasesInTheTrustedFields(t *testing.T) {
	for name, y := range map[string]string{
		"alias for spec lockTickets": noLoginsYAML + trustedBlock + "  lockTickets: &a no\n  claimExpiry: 3h\n",
		"alias value":                noLoginsYAML + loginsYAML("{ login: a, id: &x 5 }"),
		"merge key":                  noLoginsYAML + "  trustedLogins:\n    - <<: { login: a, id: 5 }\n",
	} {
		if _, err := ParseFactory([]byte(y)); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
}
