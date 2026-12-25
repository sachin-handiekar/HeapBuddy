package analysis

import (
	"cmp"
	"hash/maphash"
	"math/bits"
	"slices"
	"sort"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// topList keeps the first types.MaxListed of the added elements in sort order.
type topList[T any] struct {
	items   []T
	compare func(x, y *T) int
}

func (l *topList[T]) add(v T) {
	l.items = append(l.items, v)
	if len(l.items) >= 2*types.MaxListed {
		l.sorted()
	}
}

func (l *topList[T]) sorted() []T {
	slices.SortFunc(l.items, func(x, y T) int { return l.compare(&x, &y) })
	if len(l.items) > types.MaxListed {
		clear(l.items[types.MaxListed:]) // let go of what they point to
		l.items = l.items[:types.MaxListed]
	}
	return l.items
}

// hashed is an item to be grouped with others of equal hash. With 64-bit hashes
// an accidental match is less likely than a hardware error.
type hashed struct {
	hash uint64
	item int32
}

// groupEqual sorts items by hash and calls f for each group of two or more, with
// the items in ascending order. The slice passed to f is reused.
func (a *MemoryAnalyzer) groupEqual(items []hashed, f func(items []int32)) {
	offheap.Sort(a.graph().arena, items, func(x, y *hashed) bool {
		if x.hash != y.hash {
			return x.hash < y.hash
		}
		return x.item < y.item
	})
	var group []int32
	for i := 0; i < len(items); {
		group = group[:0]
		h := items[i].hash
		for ; i < len(items) && items[i].hash == h; i++ {
			group = append(group, items[i].item)
		}
		if len(group) > 1 {
			f(group)
		}
	}
}

// mix folds v into hash h.
func mix(h, v uint64) uint64 {
	hi, lo := bits.Mul64(h^0x9E3779B97F4A7C15, v|1<<63)
	return h ^ hi ^ bits.RotateLeft64(lo, 32) ^ v
}

// AnalyzeDuplicateStrings groups equal java.lang.String values. The waste of a
// group is everything but one String and one backing array; a backing array that
// several Strings already share is counted once.
func (a *MemoryAnalyzer) AnalyzeDuplicateStrings() *types.DuplicateStringReport {
	report := &types.DuplicateStringReport{}
	g := a.graph()

	isString := g.classesNamed("java.lang.String")
	for i, k := range g.kinds {
		if k == heap.Instance && isString[g.classIdx[i]] {
			report.TotalStrings++
		}
	}

	tmp := g.arena.Scope()
	defer tmp.Close()
	items := offheap.Alloc[hashed](tmp, len(g.strNode))
	seed := maphash.MakeSeed()
	offheap.Parallel(len(items), 1<<14, func(from, to int) {
		for k := from; k < to; k++ {
			data := g.strBlob[g.strOff[k] : g.strOff[k]+int64(g.strLen[k]&strLenMask)]
			items[k] = hashed{mix(maphash.Bytes(seed, data), uint64(g.strLen[k])), int32(k)}
		}
	})

	top := topList[types.DuplicateStringGroup]{compare: func(x, y *types.DuplicateStringGroup) int {
		return cmp.Or(cmp.Compare(y.WastedBytes, x.WastedBytes), cmp.Compare(x.Value, y.Value), cmp.Compare(x.Instances[0], y.Instances[0]))
	}}
	repeated := 0
	var arrays []int32
	a.groupEqual(items, func(group []int32) {
		repeated += len(group) - 1
		var total, largestArray int64
		arrays = arrays[:0]
		for _, k := range group {
			total += g.sizes[g.strNode[k]]
			if arr := g.strArr[k]; arr >= 0 {
				arrays = append(arrays, arr)
			}
		}
		slices.Sort(arrays)
		for i, arr := range arrays {
			if i == 0 || arr != arrays[i-1] {
				total += g.sizes[arr]
				largestArray = max(largestArray, g.sizes[arr])
			}
		}
		wasted := total - g.sizes[g.strNode[group[0]]] - largestArray
		report.DuplicateGroups++
		report.TotalWastedBytes += wasted
		dup := types.DuplicateStringGroup{
			Value:       truncateString(g.stringAt(int(group[0])), 100),
			Count:       len(group),
			WastedBytes: wasted,
		}
		for _, k := range group[:min(len(group), types.MaxListed)] {
			dup.Instances = append(dup.Instances, g.ids[g.strNode[k]])
		}
		top.add(dup)
	})
	// A string whose value could not be resolved is treated as unique.
	report.UniqueStrings = report.TotalStrings - repeated
	report.WastedPercent = percentOf(report.TotalWastedBytes, a.totalHeapSize())
	report.Groups = top.sorted()
	return report
}

// AnalyzeDuplicateArrays groups primitive arrays with equal content. Arrays that
// back a String or are mostly empty are left out: they are already reported as
// duplicate strings and sparse arrays.
func (a *MemoryAnalyzer) AnalyzeDuplicateArrays() *types.DuplicateObjectReport {
	g := a.graph()
	tmp := g.arena.Scope()
	defer tmp.Close()
	spool := offheap.NewSpool[hashed](tmp)
	for i, k := range g.kinds {
		if k == heap.Primitive && g.flags[i]&(heap.Sparse|flagStringBacking) == 0 {
			spool.Append(hashed{mix(g.aux[i], uint64(g.length[i])<<8|uint64(g.elems[i])), int32(i)})
		}
	}

	report := &types.DuplicateObjectReport{}
	top := topList[types.DuplicateObjectGroup]{compare: func(x, y *types.DuplicateObjectGroup) int {
		return cmp.Or(cmp.Compare(y.WastedBytes, x.WastedBytes), cmp.Compare(x.SampleIds[0], y.SampleIds[0]))
	}}
	a.groupEqual(spool.Finish(), func(group []int32) {
		first := group[0]
		wasted := g.sizes[first] * int64(len(group)-1)
		report.TotalDuplicateGroups++
		report.TotalWastedBytes += wasted
		top.add(types.DuplicateObjectGroup{
			ClassName:   g.classNameAt(first),
			ClassId:     g.classIDAt(first),
			Length:      int(g.length[first]),
			Count:       len(group),
			WastedBytes: wasted,
			SampleIds:   []uint64{g.ids[first]},
		})
	})
	report.WastedPercent = percentOf(report.TotalWastedBytes, a.totalHeapSize())
	report.Groups = top.sorted()
	return report
}

// collectionKind says where a collection class keeps its elements.
type collectionKind struct {
	field string // the backing Object[] field
	hash  bool   // a hash table, sized for a 0.75 load factor
}

// analyzedCollections are the classes whose fill ratio is measured. HashSet and
// LinkedHashSet are absent because each wraps a HashMap that is itself counted.
var analyzedCollections = map[string]collectionKind{
	"java.util.ArrayList":                    {field: "elementData"},
	"java.util.Vector":                       {field: "elementData"},
	"java.util.PriorityQueue":                {field: "queue"},
	"java.util.HashMap":                      {field: "table", hash: true},
	"java.util.Hashtable":                    {field: "table", hash: true},
	"java.util.concurrent.ConcurrentHashMap": {field: "table", hash: true},
}

// collectionKinds returns, per class index, the class's collection kind (an empty
// field if none), including subclasses (LinkedHashMap, Stack, and applications'
// own).
func (a *MemoryAnalyzer) collectionKinds() []collectionKind {
	g := a.graph()
	out := make([]collectionKind, len(g.classIDs))
	for i, c := range g.classIDs {
		for depth := 0; c != 0 && depth < 64; depth++ {
			ci, ok := a.heap.Classes[c]
			if !ok {
				break
			}
			if kind, ok := analyzedCollections[normalizeName(ci.ClassName)]; ok {
				out[i] = kind
				break
			}
			c = ci.SuperClassId
		}
	}
	return out
}

// AnalyzeCollectionWaste measures how full collections are, from their element
// count and the length of their backing array:
//
//   - "empty": no elements. The collection and its backing array are waste.
//   - "oversized": the backing array is at least twice as long as its contents
//     need (for a hash table, at the default 0.75 load factor). The surplus
//     slots are waste.
func (a *MemoryAnalyzer) AnalyzeCollectionWaste() *types.CollectionWasteReport {
	report := &types.CollectionWasteReport{}
	g := a.graph()
	kinds := a.collectionKinds()
	layout := a.heap.Layout.OrDefault()
	top := topList[types.CollectionWaste]{compare: func(x, y *types.CollectionWaste) int {
		return cmp.Or(cmp.Compare(y.WastedBytes, x.WastedBytes), cmp.Compare(x.ObjectId, y.ObjectId))
	}}
	type classKey struct{ class, wasteType string }
	byClass := make(map[classKey]*types.CollectionClassWaste)

	for i := range g.ids {
		kind := kinds[g.classIdx[i]]
		if kind.field == "" || g.kinds[i] != heap.Instance || g.flags[i]&heap.HasAux == 0 {
			continue // not a collection, or element count unknown: claim nothing
		}
		size := int64(g.aux[i])
		report.TotalCollections++

		var capacity, occupied int64
		var arraySize int64
		for e := g.outOff[i]; e < g.outOff[i+1]; e++ {
			j := g.outNode[e]
			if j >= 0 && g.kinds[j] == heap.Array && heap.Label(g.labels, g.outLabel[e]) == kind.field {
				capacity, occupied, arraySize = int64(g.length[j]), g.outOff[j+1]-g.outOff[j], g.sizes[j]
			}
		}
		// ConcurrentHashMap spreads its count over other cells under contention,
		// so occupied slots are a second lower bound on the element count.
		size = max(size, occupied)

		w := types.CollectionWaste{
			ObjectId:  g.ids[i],
			ClassName: a.heap.Classes[g.classIDAt(int32(i))].ClassName,
			Size:      g.sizes[i],
			Capacity:  int(capacity),
			Used:      int(size),
		}
		if capacity > 0 {
			w.LoadFactor = float64(size) / float64(capacity)
		}
		switch {
		case size == 0:
			w.WasteType = "empty"
			w.WastedBytes = g.sizes[i]
			if capacity > 0 { // zero-length arrays are shared constants
				w.WastedBytes += arraySize
			}
			report.EmptyCollections++
		default:
			needed := size
			if kind.hash {
				needed = tableSizeFor(size)
			}
			if capacity < 2*needed {
				continue
			}
			w.WasteType = "oversized"
			w.WastedBytes = arraySize - layout.ArraySize(needed, layout.RefSize)
			if w.WastedBytes <= 0 {
				continue
			}
			report.OversizedCollections++
		}
		report.TotalWastedBytes += w.WastedBytes
		top.add(w)
		k := classKey{w.ClassName, w.WasteType}
		if byClass[k] == nil {
			byClass[k] = &types.CollectionClassWaste{ClassName: w.ClassName, WasteType: w.WasteType}
		}
		byClass[k].Count++
		byClass[k].WastedBytes += w.WastedBytes
	}

	report.WastedPercent = percentOf(report.TotalWastedBytes, a.totalHeapSize())
	report.Collections = top.sorted()
	for _, c := range byClass {
		report.ByClass = append(report.ByClass, *c)
	}
	sort.Slice(report.ByClass, func(i, j int) bool {
		x, y := &report.ByClass[i], &report.ByClass[j]
		if x.WastedBytes != y.WastedBytes {
			return x.WastedBytes > y.WastedBytes
		}
		return x.ClassName+x.WasteType < y.ClassName+y.WasteType
	})
	return report
}

// tableSizeFor is the smallest power-of-two table that holds n entries at a load
// factor of 0.75.
func tableSizeFor(n int64) int64 {
	slots := (n*4 + 2) / 3 // ceil(n / 0.75)
	return 1 << bits.Len64(uint64(slots-1))
}

func percentOf(part, whole int64) float64 {
	if whole <= 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}
