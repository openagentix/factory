package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// recordBlocks returns the fenced yaml blocks of a decision record.
func recordBlocks(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "decisions", file))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	parts := strings.Split(string(data), "```yaml\n")
	for _, p := range parts[1:] {
		if end := strings.Index(p, "```"); end >= 0 {
			out = append(out, p[:end])
		}
	}
	return out
}

// The examples in record 0001 must load word for word.
func TestRecord0001ExamplesLoad(t *testing.T) {
	var factory, task string
	for _, b := range recordBlocks(t, "0001-core-contracts.md") {
		switch {
		case strings.Contains(b, "kind: Factory"):
			factory = b
		case strings.Contains(b, "kind: Task") && strings.Contains(b, "name: implement"):
			task = b
		}
	}
	if factory == "" || task == "" {
		t.Fatal("the record's factory or task example was not found")
	}
	f, err := ParseFactory([]byte(factory))
	if err != nil {
		t.Fatalf("the record's factory example: %v", err)
	}
	tk, err := ParseTask([]byte(task))
	if err != nil {
		t.Fatalf("the record's task example: %v", err)
	}
	if err := ValidateFactoryAndTasks(f, []*Task{tk}); err != nil {
		t.Fatalf("the record's examples together: %v", err)
	}
	if len(f.Spec.TrustedLogins) != 1 || f.Spec.TrustedLogins[0].Login != "alice" || f.Spec.TrustedLogins[0].ID != 1001 ||
		f.Spec.ClaimExpiry != "2h" || f.Spec.LockTickets == nil || !*f.Spec.LockTickets {
		t.Errorf("spec = %+v", f.Spec)
	}
}
