package analysis

import (
	"sort"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// RunFullAnalysis performs all JXRay-style analyses and returns a combined report
func (a *MemoryAnalyzer) RunFullAnalysis() *types.FullAnalysisReport {
	report := &types.FullAnalysisReport{
		TotalHeapUsed: a.totalHeapSize(),
	}

	report.UnreachableObjects, report.UnreachableBytes = a.graph().Unreachable()

	report.DuplicateStrings = a.AnalyzeDuplicateStrings()
	report.DuplicateObjects = a.AnalyzeDuplicateArrays()
	report.CollectionWaste = a.AnalyzeCollectionWaste()
	report.MemoryByClass = a.AnalyzeMemoryByClass()
	report.BoxedNumbers = a.AnalyzeBoxedNumbers()
	report.ObjectHeaders = a.AnalyzeObjectHeaders()
	report.ArrayWaste = a.AnalyzeArrayWaste()
	report.TopIssues = a.buildTopIssues(report) // after the per-category reports
	report.Recommendations = a.GenerateRecommendations(report)
	report.Threads = a.AnalyzeThreads()
	report.ClassLoaders = a.AnalyzeClassLoaders()
	report.LeakSuspects = a.Dominators().LeakSuspects(report.ClassLoaders)
	report.Snapshot = a.Dominators().Snapshot(report.ClassLoaders)

	retained := a.Dominators().RetainedByClass()
	for i := range report.MemoryByClass.Entries {
		e := &report.MemoryByClass.Entries[i]
		e.RetainedBytes = retained[normalizeName(e.ClassName)]
	}

	return report
}

// AnalyzeArrayWaste summarizes wasteful primitive arrays detected during parsing:
// sparse (mostly-zero, reclaimable empty capacity) and humongous single arrays.
func (a *MemoryAnalyzer) AnalyzeArrayWaste() *types.ArrayWasteReport {
	totalHeap := a.totalHeapSize()
	r := &types.ArrayWasteReport{
		SparseCount:       a.heap.SparseArrayCount,
		SparseBytes:       a.heap.SparseArrayBytes,
		HumongousCount:    a.heap.HumongousCount,
		HumongousBytes:    a.heap.HumongousBytes,
		LargestArrayBytes: a.heap.LargestArrayBytes,
	}
	if totalHeap > 0 {
		r.SparsePercent = float64(r.SparseBytes) / float64(totalHeap) * 100
	}
	if r.SparseCount == 0 {
		return r
	}

	g := a.graph()
	byClass := make(map[int32]*types.SparseArrayType)
	for i, k := range g.kinds {
		if k != heap.Primitive || g.flags[i]&heap.Sparse == 0 {
			continue
		}
		t := byClass[g.classIdx[i]]
		if t == nil {
			t = &types.SparseArrayType{ClassName: g.classNameAt(int32(i))}
			byClass[g.classIdx[i]] = t
		}
		t.Count++
		t.Bytes += int64(g.length[i]) * types.PrimitiveSize(g.elems[i])
		if g.sizes[i] > t.LargestBytes {
			t.LargestID, t.LargestBytes = g.ids[i], g.sizes[i]
		}
	}
	for _, t := range byClass {
		r.SparseByType = append(r.SparseByType, *t)
	}
	sort.Slice(r.SparseByType, func(i, j int) bool {
		x, y := &r.SparseByType[i], &r.SparseByType[j]
		if x.Bytes != y.Bytes {
			return x.Bytes > y.Bytes
		}
		return x.ClassName < y.ClassName
	})
	return r
}

// issueSeverity buckets a heap percentage into high/medium/low.
func issueSeverity(pct float64) string {
	switch {
	case pct >= 10:
		return "high"
	case pct >= 3:
		return "medium"
	default:
		return "low"
	}
}

// buildTopIssues ranks the detected problems by reclaimable size and sums the
// non-overlapping reclaimable ones into a single headline. Per-object header
// overhead is structural (and overlaps every other category), so it is listed
// but not added to the reclaimable total.
func (a *MemoryAnalyzer) buildTopIssues(report *types.FullAnalysisReport) *types.TopIssuesReport {
	totalHeap := report.TotalHeapUsed
	r := &types.TopIssuesReport{}

	add := func(category, title string, bytes int64, reclaimable bool) {
		if bytes <= 0 {
			return
		}
		var pct float64
		if totalHeap > 0 {
			pct = float64(bytes) / float64(totalHeap) * 100
		}
		r.Issues = append(r.Issues, types.TopIssue{
			Category:    category,
			Title:       title,
			Bytes:       bytes,
			Percent:     pct,
			Severity:    issueSeverity(pct),
			Reclaimable: reclaimable,
		})
		if reclaimable {
			r.ReclaimableBytes += bytes
		}
	}

	if report.ArrayWaste != nil {
		add("sparse-arrays", "Empty / sparse arrays", report.ArrayWaste.SparseBytes, true)
		// Humongous overlaps the sparse buffer above, so it's informational only.
		add("humongous", "Humongous objects", report.ArrayWaste.HumongousBytes, false)
	}
	if report.ObjectHeaders != nil {
		add("object-headers", "Per-object header overhead", report.ObjectHeaders.OverheadBytes, false)
	}
	if report.CollectionWaste != nil {
		add("collections", "Wasted collection capacity", report.CollectionWaste.TotalWastedBytes, true)
	}
	if report.DuplicateStrings != nil {
		add("duplicate-strings", "Duplicate strings", report.DuplicateStrings.TotalWastedBytes, true)
	}
	if report.DuplicateObjects != nil {
		add("duplicate-arrays", "Duplicate primitive arrays", report.DuplicateObjects.TotalWastedBytes, true)
	}
	if report.BoxedNumbers != nil {
		add("boxed-numbers", "Boxed primitives", report.BoxedNumbers.WastedBytes, true)
	}

	sort.Slice(r.Issues, func(i, j int) bool { return r.Issues[i].Bytes > r.Issues[j].Bytes })
	if totalHeap > 0 {
		r.ReclaimablePercent = float64(r.ReclaimableBytes) / float64(totalHeap) * 100
	}
	return r
}

// isArrayClassName reports whether a class name denotes an array — either the
// JVM internal form ("[B", "[Ljava/lang/Object;") or the display form ("byte[]").
func isArrayClassName(name string) bool {
	return strings.HasPrefix(name, "[") || strings.HasSuffix(name, "[]")
}

// AnalyzeObjectHeaders quantifies memory spent purely on per-object JVM headers.
// When a heap holds a very large number of small objects, header bytes alone can
// be a big fraction of it (JXRay's "Fixed per-object overhead"). The only way to
// reduce it is to have fewer objects.
func (a *MemoryAnalyzer) AnalyzeObjectHeaders() *types.ObjectHeaderReport {
	totalHeap := a.totalHeapSize()
	layout := a.heap.Layout.OrDefault()
	objH, arrH := layout.ObjectHeader, layout.ArrayHeader
	if objH == 0 {
		objH = 8 // ART: header words are dumped as java.lang.Object fields
	}
	rep := &types.ObjectHeaderReport{ObjectHeader: objH, ArrayHeader: arrH}

	for _, ci := range a.heap.Classes {
		n := int64(ci.InstanceCount)
		if n <= 0 {
			continue
		}
		h := objH
		if isArrayClassName(ci.ClassName) {
			h = arrH
		}
		overhead := n * h
		rep.TotalObjects += n
		rep.OverheadBytes += overhead
		rep.Entries = append(rep.Entries, types.ObjectHeaderEntry{
			ClassName:     ci.ClassName,
			ObjectCount:   n,
			OverheadBytes: overhead,
		})
	}

	if totalHeap > 0 {
		rep.Percent = float64(rep.OverheadBytes) / float64(totalHeap) * 100
		for i := range rep.Entries {
			rep.Entries[i].Percent = float64(rep.Entries[i].OverheadBytes) / float64(totalHeap) * 100
		}
	}
	sort.Slice(rep.Entries, func(i, j int) bool {
		x, y := &rep.Entries[i], &rep.Entries[j]
		if x.OverheadBytes != y.OverheadBytes {
			return x.OverheadBytes > y.OverheadBytes
		}
		return x.ClassName < y.ClassName
	})
	if len(rep.Entries) > 12 {
		rep.Entries = rep.Entries[:12]
	}
	return rep
}

// totalHeapSize returns total shallow bytes across the whole heap: instances
// plus object arrays plus primitive arrays. It sums per-class
// (InstanceSize + ArrayBytes); the per-class totals are kept by the parser.
func (a *MemoryAnalyzer) totalHeapSize() int64 {
	var total int64
	for _, ci := range a.heap.Classes {
		total += ci.InstanceSize + ci.ArrayBytes
	}
	return total
}

// liveHeapSize is totalHeapSize without the unreachable objects.
func (a *MemoryAnalyzer) liveHeapSize() int64 {
	_, garbage := a.graph().Unreachable()
	return a.totalHeapSize() - garbage
}

// AnalyzeMemoryByClass computes a "where memory goes" breakdown by class
func (a *MemoryAnalyzer) AnalyzeMemoryByClass() *types.MemoryByClassReport {
	totalHeap := a.totalHeapSize()

	// Aggregate per class straight from class stats so the breakdown includes
	// instances (InstanceSize), object arrays AND primitive arrays (ArrayBytes) —
	// all of which are part of the percentages' base.
	entries := make([]types.ClassMemoryEntry, 0, len(a.heap.Classes))
	for _, ci := range a.heap.Classes {
		shallow := ci.InstanceSize + ci.ArrayBytes
		if shallow <= 0 {
			continue
		}
		name := ci.ClassName
		if name == "" {
			name = "unknown"
		}
		var pct float64
		if totalHeap > 0 {
			pct = float64(shallow) / float64(totalHeap) * 100
		}
		// Only include classes using >= 0.1% of heap (like JXRay)
		if pct < 0.1 {
			continue
		}
		entries = append(entries, types.ClassMemoryEntry{
			ClassName:     name,
			InstanceCount: int(ci.InstanceCount),
			ShallowBytes:  shallow,
			Percent:       pct,
		})
	}

	// Sort by shallow bytes descending
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].ShallowBytes != entries[j].ShallowBytes {
			return entries[i].ShallowBytes > entries[j].ShallowBytes
		}
		return entries[i].ClassName < entries[j].ClassName
	})

	return &types.MemoryByClassReport{
		Entries:   entries,
		TotalHeap: totalHeap,
	}
}

// GenerateRecommendations produces actionable suggestions based on analysis results
func (a *MemoryAnalyzer) GenerateRecommendations(report *types.FullAnalysisReport) []types.Recommendation {
	var recs []types.Recommendation
	totalHeap := report.TotalHeapUsed

	// Recommendation: Duplicate strings
	if report.DuplicateStrings != nil && report.DuplicateStrings.TotalWastedBytes > 0 {
		saved := report.DuplicateStrings.TotalWastedBytes
		var pct float64
		if totalHeap > 0 {
			pct = float64(saved) / float64(totalHeap) * 100
		}

		severity := "low"
		if pct > 5 {
			severity = "high"
		} else if pct > 1 {
			severity = "medium"
		}

		recs = append(recs, types.Recommendation{
			Category:       "duplicate-strings",
			Severity:       severity,
			Title:          "Deduplicate String objects",
			Description:    "Enable -XX:+UseStringDeduplication (G1GC) or use String.intern() for frequently duplicated strings. Consider using a canonicalization cache for hot strings.",
			EstimatedSaved: saved,
			SavedPercent:   pct,
		})
	}

	// Recommendation: Empty/oversized collections
	if report.CollectionWaste != nil && report.CollectionWaste.TotalWastedBytes > 0 {
		saved := report.CollectionWaste.TotalWastedBytes
		var pct float64
		if totalHeap > 0 {
			pct = float64(saved) / float64(totalHeap) * 100
		}

		severity := "low"
		if pct > 3 {
			severity = "high"
		} else if pct > 1 {
			severity = "medium"
		}

		desc := "Review empty and oversized collections. "
		if report.CollectionWaste.EmptyCollections > 0 {
			desc += "Use lazy initialization (allocate collections only when first element is added). "
		}
		if report.CollectionWaste.OversizedCollections > 0 {
			desc += "Use appropriate initial capacity or call trimToSize() after population. "
		}

		recs = append(recs, types.Recommendation{
			Category:       "collection-waste",
			Severity:       severity,
			Title:          "Optimize collection sizing",
			Description:    desc,
			EstimatedSaved: saved,
			SavedPercent:   pct,
		})
	}

	// Recommendation: Boxed numbers
	if report.BoxedNumbers != nil && report.BoxedNumbers.WastedBytes > 0 {
		saved := report.BoxedNumbers.WastedBytes
		var pct float64
		if totalHeap > 0 {
			pct = float64(saved) / float64(totalHeap) * 100
		}

		severity := "low"
		if pct > 5 {
			severity = "high"
		} else if pct > 1 {
			severity = "medium"
		}

		recs = append(recs, types.Recommendation{
			Category:       "boxed-numbers",
			Severity:       severity,
			Title:          "Replace boxed primitives with unboxed types",
			Description:    "Use primitive types (int, long, double) instead of boxed wrappers (Integer, Long, Double). Consider using specialized collections like Eclipse Collections IntObjectHashMap or Trove TIntArrayList to avoid autoboxing overhead.",
			EstimatedSaved: saved,
			SavedPercent:   pct,
		})
	}

	// Recommendation: empty/sparse primitive arrays (over-allocated buffers).
	if report.ArrayWaste != nil && report.ArrayWaste.SparseBytes > 0 {
		saved := report.ArrayWaste.SparseBytes
		pct := report.ArrayWaste.SparsePercent
		severity := "low"
		if pct > 10 {
			severity = "high"
		} else if pct > 3 {
			severity = "medium"
		}
		recs = append(recs, types.Recommendation{
			Category:       "sparse-arrays",
			Severity:       severity,
			Title:          "Right-size empty / mostly-zero arrays",
			Description:    "Large primitive arrays are mostly zero — over-allocated buffers. Allocate them lazily and at the actual capacity needed, or release them when idle; for big read buffers, size them to the data instead of a fixed maximum.",
			EstimatedSaved: saved,
			SavedPercent:   pct,
		})
	}

	// Recommendation: per-object header overhead (only the reducible portion is
	// addressable, by having fewer objects).
	if report.ObjectHeaders != nil && report.ObjectHeaders.Percent >= 10 {
		oh := report.ObjectHeaders
		severity := "medium"
		if oh.Percent >= 20 {
			severity = "high"
		}
		recs = append(recs, types.Recommendation{
			Category:       "object-headers",
			Severity:       severity,
			Title:          "Reduce object count to cut per-object header overhead",
			Description:    "A large share of the heap is per-object JVM headers — you have many small objects. Combine small objects, use primitive arrays/fields instead of wrapper objects, or batch data into fewer, larger structures.",
			EstimatedSaved: oh.OverheadBytes,
			SavedPercent:   oh.Percent,
		})
	}

	// Sort by estimated savings descending
	sort.Slice(recs, func(i, j int) bool {
		return recs[i].EstimatedSaved > recs[j].EstimatedSaved
	})

	return recs
}

// AnalyzeBoxedNumbers finds instances of boxed primitive types and calculates waste
func (a *MemoryAnalyzer) AnalyzeBoxedNumbers() *types.BoxedNumberReport {
	report := &types.BoxedNumberReport{}
	totalHeap := a.totalHeapSize()

	// Map of boxed wrapper class names to their unboxed size in bytes
	boxedTypes := map[string]int64{
		"java/lang/Integer":   4,
		"java.lang.Integer":   4,
		"java/lang/Long":      8,
		"java.lang.Long":      8,
		"java/lang/Double":    8,
		"java.lang.Double":    8,
		"java/lang/Float":     4,
		"java.lang.Float":     4,
		"java/lang/Short":     2,
		"java.lang.Short":     2,
		"java/lang/Byte":      1,
		"java.lang.Byte":      1,
		"java/lang/Character": 2,
		"java.lang.Character": 2,
		"java/lang/Boolean":   1,
		"java.lang.Boolean":   1,
	}

	byType := make(map[string]*types.BoxedNumberEntry)
	for _, ci := range a.heap.Classes {
		primSize, ok := boxedTypes[ci.ClassName]
		if !ok || ci.InstanceCount == 0 {
			continue
		}
		name := normalizeName(ci.ClassName)
		if byType[name] == nil {
			byType[name] = &types.BoxedNumberEntry{ClassName: name}
		}
		n := int(ci.InstanceCount)
		byType[name].Count += n
		byType[name].Bytes += ci.InstanceSize
		report.TotalCount += n
		report.TotalBytes += ci.InstanceSize
		// Waste = object size - primitive size (the overhead of boxing)
		report.WastedBytes += ci.InstanceSize - int64(n)*primSize
	}

	if totalHeap > 0 {
		report.WastedPercent = float64(report.WastedBytes) / float64(totalHeap) * 100
	}

	// Collect and sort by byte count descending
	for _, entry := range byType {
		report.ByType = append(report.ByType, *entry)
	}
	sort.Slice(report.ByType, func(i, j int) bool {
		x, y := &report.ByType[i], &report.ByType[j]
		if x.Bytes != y.Bytes {
			return x.Bytes > y.Bytes
		}
		return x.ClassName < y.ClassName
	})

	return report
}

// truncateString truncates a string to maxLen and adds "..." if truncated
func truncateString(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\r", "\\r")
	s = strings.ReplaceAll(s, "\t", "\\t")
	if len(s) > maxLen {
		return s[:maxLen-3] + "..."
	}
	return s
}
