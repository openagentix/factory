package githost

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }
func contains(s, sub string) bool       { return strings.Contains(s, sub) }

// trust is the set of identities a test passes to a claim call: the client's
// own identity only.
func trust(t *testing.T, h interface {
	Self(context.Context) (Identity, error)
}) []Identity {
	t.Helper()
	me, err := h.Self(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return []Identity{me}
}
