package api

import (
	"strings"
	"testing"
)

const structureWord = "yaml structure"

// factoryBase is a valid factory file the cases change one line of.
const factoryBase = "apiVersion: " + APIVersion + `
kind: Factory
metadata: { name: main }
spec:
  repository: acme/widgets
  defaultWorker: { harness: claude-code }
  trustedLogins:
    - login: alice
      id: 1001
  lockTickets: false
`

func TestFactoryStructureIsPlain(t *testing.T) {
	if _, err := ParseFactory([]byte(factoryBase)); err != nil {
		t.Fatalf("base must parse: %v", err)
	}
	cases := map[string]func(string) string{
		"binary key for id": func(s string) string {
			return strings.Replace(s, "      id: 1001", "      !!binary aWQ=: 1.5", 1)
		},
		"binary key for trustedLogins": func(s string) string {
			return strings.Replace(s, "  trustedLogins:", "  !!binary dHJ1c3RlZExvZ2lucw==:", 1)
		},
		"binary key for lockTickets": func(s string) string {
			return strings.Replace(s, "  lockTickets: false", "  !!binary bG9ja1RpY2tldHM=: no", 1)
		},
		"binary key for spec": func(s string) string { return strings.Replace(s, "\nspec:", "\n!!binary c3BlYw==:", 1) },
		"binary login":        func(s string) string { return strings.Replace(s, "login: alice", "login: !!binary YWxpY2U=", 1) },
		"tagged value": func(s string) string {
			return strings.Replace(s, "repository: acme/widgets", "repository: !!str acme/widgets", 1)
		},
		"tagged int in quotes": func(s string) string {
			return strings.Replace(s, "id: 1001", `id: !!int "1001"`, 1)
		},
		"str tagged key":    func(s string) string { return strings.Replace(s, "\nspec:", "\n!!str spec:", 1) },
		"mapping as key":    func(s string) string { return strings.Replace(s, "  lockTickets: false", "  ? { a: 1 }\n  : x", 1) },
		"sequence as key":   func(s string) string { return strings.Replace(s, "  lockTickets: false", "  ? [a]\n  : x", 1) },
		"null key":          func(s string) string { return s + "  null: x\n" },
		"tilde key":         func(s string) string { return s + "  ~: x\n" },
		"int key":           func(s string) string { return s + "  1: x\n" },
		"bool key":          func(s string) string { return s + "  true: x\n" },
		"quoted key":        func(s string) string { return strings.Replace(s, "\nspec:", "\n\"spec\":", 1) },
		"single quoted key": func(s string) string { return strings.Replace(s, "  lockTickets: false", "  'lockTickets': false", 1) },
		"anchor":            func(s string) string { return strings.Replace(s, "lockTickets: false", "lockTickets: &a false", 1) },
		"alias": func(s string) string {
			return strings.Replace(s, "kind: Factory", "kind: &k Factory", 1) + "  claimExpiry: *k\n"
		},
		"merge key":       func(s string) string { return s + "  <<: { claimExpiry: 3h }\n" },
		"tagged document": func(s string) string { return "--- !!map\n" + s },
	}
	for name, mod := range cases {
		_, err := ParseFactory([]byte(mod(factoryBase)))
		if err == nil || !strings.Contains(err.Error(), structureWord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestTaskStructureIsPlain(t *testing.T) {
	if _, err := ParseTask([]byte(validTaskYAML)); err != nil {
		t.Fatalf("base must parse: %v", err)
	}
	cases := map[string]func(string) string{
		"binary key":     func(s string) string { return strings.Replace(s, "\nkind: Task", "\n!!binary a2luZA==: Task", 1) },
		"tagged value":   func(s string) string { return strings.Replace(s, "kind: Task", "kind: !!str Task", 1) },
		"str tagged key": func(s string) string { return strings.Replace(s, "\nkind:", "\n!!str kind:", 1) },
		"mapping key":    func(s string) string { return s + "? { a: 1 }\n: x\n" },
		"null key":       func(s string) string { return s + "null: x\n" },
		"int key":        func(s string) string { return s + "1: x\n" },
		"quoted key":     func(s string) string { return strings.Replace(s, "\nkind:", "\n\"kind\":", 1) },
		"anchor":         func(s string) string { return strings.Replace(s, "harness: claude-code", "harness: &h claude-code", 1) },
		"alias": func(s string) string {
			return strings.Replace(s, "name: implement", "name: &n implement", 1) + "x: *n\n"
		},
		"merge key":       func(s string) string { return s + "<<: { a: 1 }\n" },
		"binary spec key": func(s string) string { return strings.Replace(s, "\nspec:", "\n!!binary c3BlYw==:", 1) },
	}
	for name, mod := range cases {
		_, err := ParseTask([]byte(mod(validTaskYAML)))
		if err == nil || !strings.Contains(err.Error(), structureWord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
