package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A history of deltas is small as a pack and huge as loose objects. The limit
// is about what lands on disk in the factory repository.
func TestAdoptMirrorWhatIsWrittenStaysWithinTheLimit(t *testing.T) {
	h := deltaHistory(t)
	const limit = 8 << 20
	if n := treeSize(h.src.dir); n > limit {
		t.Fatalf("the fixture is %d bytes: it is not delta heavy", n)
	}
	d, r := newFactory(t)
	empty := treeSize(d.dir)
	ctx := context.Background()
	if err := r.AdoptMirror(ctx, h.src.dir, h.head, ZeroID, Limits{MaxTotalBytes: limit}); err != nil {
		t.Fatal(err)
	}
	if grown := treeSize(d.dir) - empty; grown > limit {
		t.Fatalf("the factory repository grew by %d bytes, over the limit of %d", grown, limit)
	}
	if got, _ := r.MirrorHead(ctx); got != h.head {
		t.Fatalf("mirror = %s", got)
	}
	if out := d.git("fsck", "--strict", "--no-dangling"); strings.Contains(out, "error") || strings.Contains(out, "missing") {
		t.Fatalf("fsck: %s", out)
	}
	if b, err := r.ReadFile(ctx, h.commit[0], "big.bin", 5<<20); err != nil || len(b) != 4<<20 {
		t.Fatalf("first version: %d bytes, %v", len(b), err)
	}
	if _, err := Open(d.dir); err != nil {
		t.Fatalf("not trusted after the copy: %v", err)
	}
}

func TestAdoptMirrorARefusedCopyLeavesNoLargeResidue(t *testing.T) {
	h := deltaHistory(t)
	d, r := newFactory(t)
	empty := treeSize(d.dir)
	// The pack is about 4 MiB. With 2 MiB allowed it is refused, and what was
	// written on the way is gone.
	err := r.AdoptMirror(context.Background(), h.src.dir, h.head, ZeroID, Limits{MaxTotalBytes: 2 << 20})
	var big *TooBigError
	if !errors.As(err, &big) {
		t.Fatalf("err = %v, want *TooBigError", err)
	}
	if grown := treeSize(d.dir) - empty; grown > 16<<10 {
		t.Fatalf("a refused copy left %d bytes", grown)
	}
	ents, _ := os.ReadDir(filepath.Join(d.dir, "objects"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), quarantinePrefix) {
			t.Fatalf("quarantine directory %s left behind", e.Name())
		}
	}
	if got, _ := r.MirrorHead(context.Background()); got != ZeroID {
		t.Fatalf("mirror = %s", got)
	}
}

// A lost swap leaves no pack behind: the pack that was moved in is taken out
// again, because git prune does not remove packed objects.
func TestAdoptMirrorALostSwapTakesTheNewPackBackOut(t *testing.T) {
	h := bigHistory(t)
	d, r := newFactory(t)
	other := bigHistory(t).commit[0]
	if err := r.AdoptMirror(context.Background(), h.src.dir, other, ZeroID, Limits{}); err != nil {
		t.Fatal(err)
	}
	before := treeSize(filepath.Join(d.dir, "objects", "pack"))
	err := r.AdoptMirror(context.Background(), h.src.dir, h.head, ZeroID, Limits{}) // stale old value
	var conflict *RefConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("err = %v", err)
	}
	if after := treeSize(filepath.Join(d.dir, "objects", "pack")); after != before {
		t.Fatalf("pack directory: %d bytes before, %d after a lost swap", before, after)
	}
	if got, _ := r.MirrorHead(context.Background()); got != other {
		t.Fatalf("mirror = %s", got)
	}
}

// What a crash leaves in the quarantine is bounded and old ones are removed by
// Prune. A leftover does not stop the guard.
func TestPruneRemovesOldQuarantinesAndTheGuardAllowsOne(t *testing.T) {
	d, r := newFactory(t)
	old := filepath.Join(d.dir, "objects", quarantinePrefix+"1111")
	young := filepath.Join(d.dir, "objects", quarantinePrefix+"2222")
	for _, p := range []string{old, young} {
		if err := os.MkdirAll(filepath.Join(p, "pack"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "pack", "tmp_pack_x"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tOld := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(old, tOld, tOld); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(d.dir); err != nil {
		t.Fatalf("the guard refuses a quarantine directory: %v", err)
	}
	if err := r.Prune(context.Background(), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the old quarantine was not removed")
	}
	if _, err := os.Stat(young); err != nil {
		t.Errorf("a young quarantine was removed: %v", err)
	}
}
