package analysis

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/hproftest"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// TestRetainedSizeMatchesDefinition compares retained sizes on random graphs
// with their definition: what becomes unreachable when an object is removed.
func TestRetainedSizeMatchesDefinition(t *testing.T) {
	for seed := int64(0); seed < 1000; seed++ {
		rng := rand.New(rand.NewSource(seed))
		n := 2 + rng.Intn(30)
		h := &hproftest.Heap{
			Objects: map[uint64]*hproftest.HeapObject{},
			GCRoots: map[uint64]string{}, StaticHolders: map[uint64]*hproftest.HeapObject{},
			Classes: map[uint64]types.ClassInfo{100: {ClassName: "N"}},
		}
		hasHolder := make([]bool, n+1)
		for i := 1; i <= n; i++ {
			var targets []uint64
			for k := rng.Intn(4); k > 0; k-- {
				target := 1 + rng.Intn(n)
				targets = append(targets, uint64(target))
				hasHolder[target] = true
			}
			h.Objects[uint64(i)] = obj(uint64(i), 100, 1+rng.Int63n(100), targets...)
			if rng.Intn(6) == 0 {
				h.GCRoots[uint64(i)] = "thread"
			}
		}
		// Some objects belong to classes that are nodes too, and are held by them,
		// by statics, or as class loaders.
		for c := uint64(1000); c < 1003; c++ {
			var refs []types.Reference
			for _, label := range []string{"static", heap.LabelLoader}[:rng.Intn(3)] {
				target := 1 + rng.Intn(n)
				refs = append(refs, types.Reference{SourceId: c, TargetId: uint64(target), RefType: label})
				hasHolder[target] = true
			}
			h.Classes[c] = types.ClassInfo{ClassName: fmt.Sprint("C", c)}
			h.StaticHolders[c] = &hproftest.HeapObject{ObjectId: c, ClassId: c, References: refs}
		}
		usesClass := map[uint64]bool{}
		for i := uint64(1); i <= uint64(n); i++ {
			if rng.Intn(3) == 0 {
				h.Objects[i].ClassId = 1000 + uint64(rng.Intn(3))
				usesClass[h.Objects[i].ClassId] = true
			}
		}
		// What the GC roots reach is live. References to it from the rest, which
		// stands for garbage, don't count.
		var roots []uint64
		live := map[uint64]bool{}
		reachable := func(removed uint64) (seen map[uint64]bool, total int64) {
			seen = map[uint64]bool{removed: true}
			fromLive := true
			var visit func(uint64)
			visit = func(id uint64) {
				if seen[id] || !fromLive && live[id] {
					return
				}
				seen[id] = true
				o := h.Objects[id]
				if o == nil {
					o = h.StaticHolders[id]
				} else if o.ClassId >= 1000 {
					visit(o.ClassId)
				}
				total += o.Size
				for _, r := range o.References {
					visit(r.TargetId)
				}
			}
			for _, id := range roots {
				if _, fromLive = h.GCRoots[id]; fromLive {
					visit(id)
				}
			}
			for _, id := range roots {
				if _, fromLive = h.GCRoots[id]; !fromLive {
					visit(id)
				}
			}
			return seen, total
		}
		for id := range h.GCRoots {
			roots = append(roots, id)
		}
		live, _ = reachable(0)
		roots = nil
		for i := uint64(1); i <= uint64(n); i++ {
			if _, root := h.GCRoots[i]; root || !hasHolder[i] {
				roots = append(roots, i)
			}
		}
		for c := uint64(1000); c < 1003; c++ {
			if !usesClass[c] {
				roots = append(roots, c)
			}
		}
		// Loaders that nothing else leads to count as roots.
		for c := uint64(1000); c < 1003; c++ {
			for _, r := range h.StaticHolders[c].References {
				if seen, _ := reachable(0); r.RefType == heap.LabelLoader && !seen[r.TargetId] {
					roots = append(roots, r.TargetId)
				}
			}
		}

		g := NewReferenceGraph(h.Build())
		var garbage int64
		for id, o := range h.Objects {
			if !live[id] && len(h.GCRoots) > 0 { // without roots, nobody can tell
				garbage += o.Size
			}
		}
		if _, got := g.Unreachable(); got != garbage {
			t.Fatalf("seed %d: %d unreachable bytes, want %d", seed, got, garbage)
		}
		dt := NewDominatorTree(g, 1)
		_, all := reachable(0)
		for i := uint64(1); i <= uint64(n); i++ {
			_, without := reachable(i)
			if got, want := dt.Retained(i), all-without; got != want {
				t.Fatalf("seed %d: Retained(%d) = %d, want %d", seed, i, got, want)
			}
		}
	}
}
