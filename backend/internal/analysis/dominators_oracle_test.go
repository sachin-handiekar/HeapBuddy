package analysis

import (
	"math/rand"
	"testing"

	"github.com/sachin-handiekar/HeapBuddy/internal/hproftest"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// TestRetainedSizeMatchesDefinition compares retained sizes on random graphs
// with their definition: what becomes unreachable when an object is removed.
func TestRetainedSizeMatchesDefinition(t *testing.T) {
	for seed := int64(0); seed < 300; seed++ {
		rng := rand.New(rand.NewSource(seed))
		n := 2 + rng.Intn(30)
		h := &hproftest.Heap{
			Objects: map[uint64]*hproftest.HeapObject{},
			GCRoots: map[uint64]string{},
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
		reachable := func(removed uint64) (total int64) {
			seen := map[uint64]bool{removed: true}
			var visit func(uint64)
			visit = func(id uint64) {
				if seen[id] {
					return
				}
				seen[id] = true
				total += h.Objects[id].Size
				for _, r := range h.Objects[id].References {
					visit(r.TargetId)
				}
			}
			for i := uint64(1); i <= uint64(n); i++ {
				if _, root := h.GCRoots[i]; root || !hasHolder[i] {
					visit(i)
				}
			}
			return total
		}

		dt := NewDominatorTree(NewReferenceGraph(h.Build()), 1)
		all := reachable(0)
		for i := uint64(1); i <= uint64(n); i++ {
			if got, want := dt.Retained(i), all-reachable(i); got != want {
				t.Fatalf("seed %d: Retained(%d) = %d, want %d", seed, i, got, want)
			}
		}
	}
}
