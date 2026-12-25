package analysis

import (
	"math/bits"
	"sort"

	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// AnalyzeDuplicateStrings groups equal java.lang.String values. The waste of a
// group is everything but one String and one backing array; a backing array that
// several Strings already share is counted once.
func (a *MemoryAnalyzer) AnalyzeDuplicateStrings() *types.DuplicateStringReport {
	report := &types.DuplicateStringReport{}

	isString := make(map[uint64]bool)
	for cid, ci := range a.heap.Classes {
		if normalizeName(ci.ClassName) == "java.lang.String" {
			isString[cid] = true
		}
	}
	byValue := make(map[string][]uint64)
	resolved := 0
	for id, obj := range a.heap.Objects {
		if !isString[obj.ClassId] {
			continue
		}
		report.TotalStrings++
		if v, ok := a.heap.Strings[id]; ok {
			resolved++
			byValue[v] = append(byValue[v], id)
		}
	}
	// A string whose value could not be resolved is treated as unique.
	report.UniqueStrings = len(byValue) + (report.TotalStrings - resolved)

	// Only duplicated strings' arrays are needed, so look up just those.
	arraySize := make(map[uint64]int64)
	for _, ids := range byValue {
		if len(ids) > 1 {
			for _, id := range ids {
				arraySize[a.heap.StringBacking[id]] = 0
			}
		}
	}
	for _, arr := range a.heap.PrimArrays {
		if _, ok := arraySize[arr.ID]; ok {
			arraySize[arr.ID] = a.heap.primArraySize(arr)
		}
	}

	for value, ids := range byValue {
		if len(ids) < 2 {
			continue
		}
		var total, largestArray int64
		seen := make(map[uint64]bool, len(ids))
		for _, id := range ids {
			total += a.heap.Objects[id].Size
			if arr := a.heap.StringBacking[id]; !seen[arr] {
				seen[arr] = true
				total += arraySize[arr]
				largestArray = max(largestArray, arraySize[arr])
			}
		}
		wasted := total - a.heap.Objects[ids[0]].Size - largestArray
		report.DuplicateGroups++
		report.TotalWastedBytes += wasted
		report.Groups = append(report.Groups, types.DuplicateStringGroup{
			Value:       truncateString(value, 100),
			Count:       len(ids),
			WastedBytes: wasted,
			Instances:   ids,
		})
	}
	report.WastedPercent = percentOf(report.TotalWastedBytes, a.totalHeapSize())
	sort.Slice(report.Groups, func(i, j int) bool {
		x, y := &report.Groups[i], &report.Groups[j]
		if x.WastedBytes != y.WastedBytes {
			return x.WastedBytes > y.WastedBytes
		}
		return x.Value < y.Value
	})
	return report
}

// AnalyzeDuplicateArrays groups primitive arrays with equal content. Arrays that
// back a String or are mostly empty are left out: they are already reported as
// duplicate strings and sparse arrays.
func (a *MemoryAnalyzer) AnalyzeDuplicateArrays() *types.DuplicateObjectReport {
	type key struct {
		hash   uint64
		length uint32
		typ    uint8
	}
	type group struct {
		first uint64
		count int
	}
	backing := make(map[uint64]bool, len(a.heap.StringBacking))
	for _, arr := range a.heap.StringBacking {
		backing[arr] = true
	}
	groups := make(map[key]group)
	for _, arr := range a.heap.PrimArrays {
		if arr.Sparse || backing[arr.ID] {
			continue
		}
		k := key{arr.Hash, arr.Length, arr.Type}
		g := groups[k]
		if g.count == 0 {
			g.first = arr.ID
		}
		g.count++
		groups[k] = g
	}

	report := &types.DuplicateObjectReport{}
	for k, g := range groups {
		if g.count < 2 {
			continue
		}
		cid := types.PrimitiveArrayClassID(k.typ)
		size := a.heap.primArraySize(types.PrimitiveArray{Length: k.length, Type: k.typ})
		wasted := size * int64(g.count-1)
		report.TotalDuplicateGroups++
		report.TotalWastedBytes += wasted
		report.Groups = append(report.Groups, types.DuplicateObjectGroup{
			ClassName:   a.heap.Classes[cid].ClassName,
			ClassId:     cid,
			Length:      int(k.length),
			Count:       g.count,
			WastedBytes: wasted,
			SampleIds:   []uint64{g.first},
		})
	}
	report.WastedPercent = percentOf(report.TotalWastedBytes, a.totalHeapSize())
	sort.Slice(report.Groups, func(i, j int) bool {
		x, y := &report.Groups[i], &report.Groups[j]
		if x.WastedBytes != y.WastedBytes {
			return x.WastedBytes > y.WastedBytes
		}
		return x.SampleIds[0] < y.SampleIds[0]
	})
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

// collectionKinds maps class ids to their collection kind, including subclasses
// (LinkedHashMap, Stack, and applications' own).
func (a *MemoryAnalyzer) collectionKinds() map[uint64]collectionKind {
	out := make(map[uint64]collectionKind)
	for id := range a.heap.Classes {
		for c, depth := id, 0; c != 0 && depth < 64; depth++ {
			ci, ok := a.heap.Classes[c]
			if !ok {
				break
			}
			if kind, ok := analyzedCollections[normalizeName(ci.ClassName)]; ok {
				out[id] = kind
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
	kinds := a.collectionKinds()
	layout := a.heap.Layout.OrDefault()

	for id, obj := range a.heap.Objects {
		kind, ok := kinds[obj.ClassId]
		if !ok {
			continue
		}
		size, ok := a.heap.CollectionSizes[id]
		if !ok {
			continue // element count unknown: claim nothing
		}
		report.TotalCollections++

		var capacity, occupied int64
		var arraySize int64
		for _, ref := range obj.References {
			if ref.RefType != kind.field {
				continue
			}
			if arr, ok := a.heap.ArrayObjects[ref.TargetId]; ok {
				capacity, occupied, arraySize = int64(arr.Length), int64(len(arr.References)), arr.Size
			}
		}
		// ConcurrentHashMap spreads its count over other cells under contention,
		// so occupied slots are a second lower bound on the element count.
		size = max(size, occupied)

		w := types.CollectionWaste{
			ObjectId:  id,
			ClassName: a.heap.Classes[obj.ClassId].ClassName,
			Size:      obj.Size,
			Capacity:  int(capacity),
			Used:      int(size),
		}
		if capacity > 0 {
			w.LoadFactor = float64(size) / float64(capacity)
		}
		switch {
		case size == 0:
			w.WasteType = "empty"
			w.WastedBytes = obj.Size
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
		report.Collections = append(report.Collections, w)
	}

	report.WastedPercent = percentOf(report.TotalWastedBytes, a.totalHeapSize())
	sort.Slice(report.Collections, func(i, j int) bool {
		x, y := &report.Collections[i], &report.Collections[j]
		if x.WastedBytes != y.WastedBytes {
			return x.WastedBytes > y.WastedBytes
		}
		return x.ObjectId < y.ObjectId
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
