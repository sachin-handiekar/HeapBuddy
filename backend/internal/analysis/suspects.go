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

	// baselineBytes is added to both thresholds. It allows for what a JVM and a
	// framework hold in any healthy process (half a megabyte of preloaded strings,
	// an application context), which is a large share of a small heap.
	baselineBytes = 2 << 20

	// dominantPercent is the share of the heap that makes a single owner a suspect
	// whatever its size, so that a leak shows up in a small heap too.
	dominantPercent = 100.0 / 3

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
// In a small heap it takes more than that; see baselineBytes and dominantPercent.
//
// A class with many instances is not in itself suspicious: byte[] tops most
// healthy heaps, but it is the owners of the arrays that explain why. The same
// goes for class loaders: an application's loader retains all its static data. So
// a loader is a suspect only if loaders (see AnalyzeClassLoaders) says it leaked;
// otherwise what it retains is examined in its place.
func (dt *DominatorTree) LeakSuspects(loaders []types.ClassLoaderInfo) []types.LeakSuspect {
	if dt.totalHeap <= 0 {
		return nil
	}
	var out []types.LeakSuspect

	leaked := make(map[int32]*types.ClassLoaderInfo)
	healthy := make(map[int32]bool)
	for i := range loaders {
		l, ok := dt.dtIndexOf(loaders[i].ObjectId)
		switch {
		case !ok:
		case loaders[i].Leak != "":
			leaked[l] = &loaders[i]
		default:
			healthy[l] = true
		}
	}

	type group struct {
		largest  int32
		count    int
		retained int64
	}
	groups := make(map[string]*group)
	var examine func(siblings []int32)
	examine = func(siblings []int32) {
		for _, i := range siblings {
			if dt.g.reach[i-1] == reachNone {
				continue // garbage is no leak: the next collection frees it
			}
			if healthy[i] {
				examine(dt.childrenAt(i)) // recursion is as deep as loaders are nested
				continue
			}
			if percentOf(dt.retained[i], dt.totalHeap) >= leakThresholdPercent {
				// If the memory is that of a leaked loader, name the loader rather than
				// what holds it, such as a pooled thread: its path shows both.
				node := i
				for leaked[node] == nil {
					if node = dt.mainChild(node); node == 0 {
						break
					}
				}
				if l := leaked[node]; l != nil && percentOf(dt.retained[node], dt.totalHeap) >= leakThresholdPercent {
					s := dt.suspect(node, 1, dt.retained[node])
					s.IsLoader, s.Path = true, l.Path
					out = append(out, s)
					continue
				}
			}
			if dt.exceeds(dt.retained[i], leakThresholdPercent) || percentOf(dt.retained[i], dt.totalHeap) >= dominantPercent {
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
			if dt.retained[i] > dt.retained[g.largest] {
				g.largest = i
			}
			g.count++
			g.retained += dt.retained[i]
		}
	}
	examine(dt.childrenAt(0))
	for _, g := range groups {
		if g.count > 1 && dt.exceeds(g.retained, groupThresholdPercent) {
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

// exceeds tells whether bytes is at least percent of the heap plus the baseline.
func (dt *DominatorTree) exceeds(bytes int64, percent float64) bool {
	return percentOf(bytes-baselineBytes, dt.totalHeap) >= percent
}

// mainChild returns the child holding most of what i retains, or 0 if the memory
// is spread over several.
func (dt *DominatorTree) mainChild(i int32) int32 {
	kids := dt.childrenAt(i)
	if len(kids) == 0 || float64(dt.retained[kids[0]]) < accumulationShare*float64(dt.retained[i]) {
		return 0
	}
	return kids[0]
}

func (dt *DominatorTree) suspect(i int32, count int, retained int64) types.LeakSuspect {
	acc := i
	for next := dt.mainChild(acc); next != 0; next = dt.mainChild(acc) {
		acc = next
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
