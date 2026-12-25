package analysis

import (
	"sort"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

const (
	// leakThresholdPercent is the share of the heap that something must
	// exclusively retain to be called a leak suspect. A group of same-class
	// objects needs a larger share: small JDK objects (strings, reflection
	// caches) add up to a good part of any small, healthy heap.
	leakThresholdPercent  = 10.0
	groupThresholdPercent = 20.0
	maxLeakSuspects       = 8

	// accumulationShare is how much of its parent's retained size a child must
	// hold for the search for the accumulation point to continue into it.
	accumulationShare = 0.7
)

// LeakSuspects finds what keeps a disproportionate part of the heap alive. It
// looks only at objects nothing else dominates, so suspects never overlap:
//
//   - a single object retaining at least leakThresholdPercent of the heap, or
//   - many objects of one class, none a suspect alone, that together retain at
//     least groupThresholdPercent (for example thousands of leaked sessions).
//
// A class with many instances is not in itself suspicious: byte[] tops most
// healthy heaps, but it is the owners of the arrays that explain why.
func (dt *DominatorTree) LeakSuspects() []types.LeakSuspect {
	if dt.totalHeap <= 0 {
		return nil
	}
	var out []types.LeakSuspect

	type group struct {
		largest  int32
		count    int
		retained int64
	}
	groups := make(map[string]*group)
	for _, i := range dt.childrenAt(0) { // largest first
		if percentOf(dt.retained[i], dt.totalHeap) >= leakThresholdPercent {
			out = append(out, dt.suspect(i, 1, dt.retained[i]))
			continue
		}
		if dt.g.kinds[i-1] == heap.Static {
			continue // distinct classes that happen to share a kind, not a group
		}
		name := dt.g.classNameAt(i - 1)
		g := groups[name]
		if g == nil {
			g = &group{largest: i}
			groups[name] = g
		}
		g.count++
		g.retained += dt.retained[i]
	}
	for _, g := range groups {
		if g.count > 1 && percentOf(g.retained, dt.totalHeap) >= groupThresholdPercent {
			out = append(out, dt.suspect(g.largest, g.count, g.retained))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RetainedBytes != out[j].RetainedBytes {
			return out[i].RetainedBytes > out[j].RetainedBytes
		}
		return out[i].ObjectID < out[j].ObjectID
	})
	if len(out) > maxLeakSuspects {
		out = out[:maxLeakSuspects]
	}
	return out
}

func (dt *DominatorTree) suspect(i int32, count int, retained int64) types.LeakSuspect {
	acc := i
	for {
		kids := dt.childrenAt(acc)
		if len(kids) == 0 || float64(dt.retained[kids[0]]) < accumulationShare*float64(dt.retained[acc]) {
			break
		}
		acc = kids[0]
	}
	return types.LeakSuspect{
		ObjectID:             dt.g.ids[i-1],
		ClassName:            dt.g.classNameAt(i - 1),
		IsClass:              dt.g.kinds[i-1] == heap.Static,
		Count:                count,
		RetainedBytes:        retained,
		Percent:              percentOf(retained, dt.totalHeap),
		AccumulationID:       dt.g.ids[acc-1],
		AccumulationClass:    dt.g.classNameAt(acc - 1),
		AccumulationRetained: dt.retained[acc],
		AccumulationChildren: len(dt.childrenAt(acc)),
	}
}
