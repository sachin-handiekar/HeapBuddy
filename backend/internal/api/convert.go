package api

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sachin-handiekar/HeapBuddy/internal/analysis"
	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/parser"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// Limits on how much detail we serialize, to keep payloads bounded. Larger,
// paginated variants are a later (Phase 3) concern.
const (
	maxHistogram      = 500
	maxDominators     = 100
	maxBreakdown      = 8
	maxDetailRows     = 200
	classBreakdownKey = "Other"

	// Bounds on the retention-chain search shown on each leak card.
	maxChainDepth = 25
	maxChainNodes = 50000
)

// BuildBundle converts the analyzer output and parse stats into the JSON DTOs the
// frontend consumes. It builds only the headline report — summary, histogram,
// waste, top issues, and the leak-suspect list — and does not hold the
// reference graph or dominator tree. Those are loaded lazily when an interactive
// view is first requested (see Bundle).
//
// dumpPath is the analyzed dump, retained for the bundle's lifetime so those views
// can be built on demand; cleanup removes it on eviction (nil when the store does
// not own the file, e.g. a user-supplied path). The report id is assigned later by
// Store.Put.
//
// Retained sizes and leak suspects come from the dominator tree the analysis pass
// built; only their results are kept.
func BuildBundle(filename string, sizeBytes int64, dumpPath string, cleanup func(), debug bool, enableAdvanced bool, stats *parser.HeapStats, report *types.FullAnalysisReport) *Bundle {
	summary := buildSummary(filename, sizeBytes, stats, report, 0)

	suspects := buildLeakSuspects(report.LeakSuspects)
	summary.LeakSuspects = len(suspects)

	heapReport := HeapReport{
		Summary:        summary,
		Histogram:      buildHistogram(report),
		Dominators:     buildDominators(report),
		ClassBreakdown: buildClassBreakdown(report),
		Wasted:         buildWastedCategories(report),
		LeakSuspects:   suspects,
		// The Object Inspector and leak chains are always available on demand (the
		// dump is retained, so the graph can be rebuilt). The Dominator Tree and
		// OQL are gated: they build the full dominator tree, the heaviest step, and
		// are opt-in so the default analysis stays fast.
		Features: Features{
			Leaks:           true,
			DominatorTree:   enableAdvanced,
			ObjectInspector: true,
			OQL:             enableAdvanced,
		},
	}

	// CreatedAt is stamped by Store.Put at insertion time.
	return &Bundle{
		Report: heapReport,
		Wasted: buildWastedDetail(report),

		Threads:      buildThreads(report.Threads, report.LiveBytes()),
		ClassLoaders: buildClassLoaders(report.ClassLoaders, report.LiveBytes()),

		snapshot: report.Snapshot,

		dumpPath:  dumpPath,
		cleanup:   cleanup,
		debug:     debug,
		totalHeap: report.LiveBytes(),
		suspects:  report.LeakSuspects,
	}
}

func buildSummary(filename string, sizeBytes int64, stats *parser.HeapStats, report *types.FullAnalysisReport, leakSuspects int) HeapReportSummary {
	capacity := stats.TotalBytes
	if stats.HeapSummary != nil && stats.HeapSummary.TotalBytesAllocated > uint64(stats.TotalBytes) {
		capacity = int64(stats.HeapSummary.TotalBytesAllocated)
	}

	return HeapReportSummary{
		Filename:           filename,
		SizeBytes:          sizeBytes,
		CreatedAt:          stats.CreationTime.UTC().Format(time.RFC3339Nano), // when the dump was taken
		TotalObjects:       stats.ObjectCount,
		TotalClasses:       stats.ClassCount,
		HeapUsedBytes:      stats.TotalBytes,
		UnreachableBytes:   report.UnreachableBytes,
		UnreachableObjects: report.UnreachableObjects,
		HeapCapacityBytes:  capacity,
		GCRoots:            int64(stats.GCRootCount),
		Threads:            len(stats.ThreadRoots),
		LeakSuspects:       leakSuspects,
		JVMVersion:         jvmVersion(stats.SystemProps),
		WastedBytes:        totalWasted(report),
		ObjectLayout:       stats.Layout.Name,
		Warnings:           append([]string{}, stats.Warnings...), // non-nil, for JSON
	}
}

// buildHistogram maps the per-class memory breakdown to histogram rows.
func buildHistogram(report *types.FullAnalysisReport) []HistogramEntry {
	out := []HistogramEntry{}
	if report.MemoryByClass == nil {
		return out
	}
	for i, e := range report.MemoryByClass.Entries {
		if i >= maxHistogram {
			break
		}
		out = append(out, HistogramEntry{
			ClassName:     normalizeClassName(e.ClassName),
			Instances:     int64(e.InstanceCount),
			ShallowBytes:  e.ShallowBytes,
			RetainedBytes: e.RetainedBytes,
		})
	}
	return out
}

func buildDominators(report *types.FullAnalysisReport) []DominatorEntry {
	out := []DominatorEntry{}
	if report.MemoryByClass == nil {
		return out
	}
	for _, e := range report.MemoryByClass.Entries {
		row := DominatorEntry{
			ClassName:     normalizeClassName(e.ClassName),
			RetainedBytes: e.RetainedBytes,
			ShallowBytes:  e.ShallowBytes,
			Instances:     int64(e.InstanceCount),
		}
		if total := report.MemoryByClass.TotalHeap; total > 0 {
			row.PercentOfHeap = float64(e.RetainedBytes) / float64(total) * 100
		}
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].RetainedBytes > out[j].RetainedBytes })
	if len(out) > maxDominators {
		out = out[:maxDominators]
	}
	return out
}

func buildClassBreakdown(report *types.FullAnalysisReport) []ClassBreakdownEntry {
	out := []ClassBreakdownEntry{}
	if report.MemoryByClass == nil {
		return out
	}
	var top int64
	for i, e := range report.MemoryByClass.Entries {
		if i >= maxBreakdown {
			break
		}
		out = append(out, ClassBreakdownEntry{
			ClassName:     normalizeClassName(e.ClassName),
			RetainedBytes: e.ShallowBytes,
		})
		top += e.ShallowBytes
	}
	if other := report.MemoryByClass.TotalHeap - top; other > 0 {
		out = append(out, ClassBreakdownEntry{ClassName: classBreakdownKey, RetainedBytes: other})
	}
	return out
}

// buildLeakSuspects renders the dominator-tree findings as list entries.
func buildLeakSuspects(suspects []types.LeakSuspect) []LeakSuspect {
	out := make([]LeakSuspect, 0, len(suspects))
	for i, s := range suspects {
		short := shortClassName(s.ClassName)
		var who string
		switch {
		case s.IsLoader:
			who = "A leaked class loader, " + short + ","
		case s.IsClass:
			who = "Static fields of " + short
		case s.Count > 1:
			who = fmt.Sprintf("%d instances of %s", s.Count, short)
		default:
			who = "One instance of " + short
		}
		verb := "retains"
		if s.IsClass || s.Count > 1 {
			verb = "retain"
		}
		out = append(out, LeakSuspect{
			ID:            fmt.Sprintf("leak_%d", i),
			Title:         fmt.Sprintf("%s %s %.1f%% of the live heap", who, verb, s.Percent),
			ClassName:     s.ClassName,
			RetainedBytes: s.RetainedBytes,
			PercentOfHeap: s.Percent,
			Severity:      leakSeverity(s.Percent),
			Description:   describeSuspect(s),
		})
	}
	return out
}

func describeSuspect(s types.LeakSuspect) string {
	acc := shortClassName(s.AccumulationClass)
	switch {
	case s.IsLoader:
		return "It belongs to an application that was probably stopped or redeployed, yet something still refers to it. All classes and static data of that application stay in memory with it."
	case s.Count > 1:
		return "No single instance stands out; together they keep this memory alive. Check whether this many should exist."
	case s.AccumulationID == s.ObjectID:
		return "Nothing else keeps this memory alive: it would be freed if this object became unreachable."
	default:
		return fmt.Sprintf("Nothing else keeps this memory alive. It accumulates in one %s, which directly holds %d objects.",
			acc, s.AccumulationChildren)
	}
}

// buildLeakDetails expands each suspect into the card the Leak Suspects tab
// renders, with the reference chain from a GC root to the accumulation point.
func buildLeakDetails(suspects []types.LeakSuspect, graph *analysis.ReferenceGraph) []LeakSuspectDetail {
	rows := buildLeakSuspects(suspects)
	out := make([]LeakSuspectDetail, 0, len(suspects))
	for i, s := range suspects {
		detail := LeakSuspectDetail{
			LeakSuspect:       rows[i],
			Problem:           rows[i].Description,
			AccumulationPoint: s.AccumulationClass,
			IdentityHash:      hexID(s.AccumulationID),
			Recommendation:    recommendFor(s),
		}
		if s.IsLoader { // the question is why the loader itself is alive
			detail.IdentityHash = hexID(s.ObjectID)
			detail.AccumulationPoint = s.ClassName
			detail.RootChain = toGcRootSteps(s.Path)
		} else {
			detail.RootChain = toGcRootSteps(graph.RetentionChain(s.AccumulationID, maxChainDepth, maxChainNodes))
		}
		out = append(out, detail)
	}
	return out
}

func recommendFor(s types.LeakSuspect) string {
	switch {
	case s.IsLoader:
		return "The first step of the chain outside the application is what to fix. Common causes: a ThreadLocal not removed from a pooled thread, a thread the application started and didn't stop, or a JDBC driver, logger or shutdown hook it registered and didn't deregister."
	case s.IsClass:
		return "Static fields live as long as their class. If this is a cache, bound its size or expire entries; if it is a registry, make sure entries are removed."
	case s.Count > 1:
		return "Compare the instance count with what you expect (sessions, requests, listeners). The chain shows what holds the largest one."
	default:
		return "Follow the chain to the owner in your code and check that entries are removed when no longer needed. Unbounded caches, listener lists and ThreadLocals are common causes."
	}
}

// toGcRootSteps maps an analysis retention chain (root -> leaf) to the GcRootStep
// list the frontend renders. Each step's detail is the field by which its parent
// holds it.
func toGcRootSteps(steps []analysis.ChainStep) []GcRootStep {
	out := make([]GcRootStep, 0, len(steps))
	for i, st := range steps {
		step := GcRootStep{ClassName: st.ClassName, IdentityHash: hexID(st.ObjectID)}

		// The edge into this node is the previous node's holding field.
		var incoming string
		if i > 0 {
			incoming = steps[i-1].Field
		}
		step.Detail = edgeLabel(incoming)

		switch {
		case i == 0 && st.IsRoot:
			step.Kind = "gc-root"
			step.Label = "GC root"
			if st.RootType != "" {
				step.Label = "GC root: " + st.RootType
			}
		case strings.HasPrefix(incoming, "<local"):
			step.Kind = "thread-local"
			step.Label = "Local variable"
		case incoming == heap.LabelClass:
			step.Kind = "object"
			step.Label = "Its class"
		case incoming == heap.LabelLoader:
			step.Kind = "object"
			step.Label = "Its class loader"
		case i > 0 && steps[i-1].IsClass && !strings.HasPrefix(incoming, "<"):
			step.Kind = "static"
			step.Label = "Static field"
		case strings.HasPrefix(incoming, "["):
			step.Kind = "array-element"
			step.Label = "Array element"
		default:
			step.Kind = "field"
			step.Label = "Field"
		}
		if i == len(steps)-1 {
			step.Label = "Leaking object"
		}

		out = append(out, step)
	}
	return out
}

// leakSeverity maps a class's share of the heap to a severity bucket matching the
// frontend's LeakSeverity union (critical|high|medium|low).
func leakSeverity(percent float64) string {
	switch {
	case percent >= 20:
		return "critical"
	case percent >= 10:
		return "high"
	case percent >= 3:
		return "medium"
	default:
		return "low"
	}
}

func buildWastedCategories(report *types.FullAnalysisReport) []WastedCategory {
	var dupStrBytes, collBytes, boxedBytes, dupArrBytes, sparseBytes int64
	var dupStrCount, collCount, boxedCount, dupArrCount, sparseCount int

	if r := report.DuplicateStrings; r != nil {
		dupStrBytes, dupStrCount = r.TotalWastedBytes, r.DuplicateGroups
	}
	if r := report.CollectionWaste; r != nil {
		collBytes, collCount = r.TotalWastedBytes, r.TotalCollections
	}
	if r := report.BoxedNumbers; r != nil {
		boxedBytes, boxedCount = r.WastedBytes, r.TotalCount
	}
	if r := report.DuplicateObjects; r != nil {
		dupArrBytes, dupArrCount = r.TotalWastedBytes, r.TotalDuplicateGroups
	}
	if r := report.ArrayWaste; r != nil {
		sparseBytes, sparseCount = r.SparseBytes, int(r.SparseCount)
	}

	return []WastedCategory{
		{
			Kind:        "duplicate-strings",
			Title:       "Duplicate strings",
			Description: "Identical java.lang.String values that could be interned.",
			WastedBytes: dupStrBytes,
			Count:       dupStrCount,
		},
		{
			Kind:        "duplicate-arrays",
			Title:       "Duplicate arrays",
			Description: "Primitive arrays with identical content, not counting those behind strings.",
			WastedBytes: dupArrBytes,
			Count:       dupArrCount,
		},
		{
			Kind:        "sparse-arrays",
			Title:       "Empty and sparse arrays",
			Description: "Primitive arrays of 1 KB or more that consist almost entirely of zeros.",
			WastedBytes: sparseBytes,
			Count:       sparseCount,
		},
		{
			Kind:        "inefficient-collections",
			Title:       "Inefficient collections",
			Description: "Empty collections, and ones whose backing array is at least twice the size needed.",
			WastedBytes: collBytes,
			Count:       collCount,
		},
		{
			Kind:        "boxed-numbers",
			Title:       "Boxed numbers",
			Description: "Integer/Long/Double boxes outside the JVM cache range.",
			WastedBytes: boxedBytes,
			Count:       boxedCount,
		},
	}
}

func buildWastedDetail(report *types.FullAnalysisReport) *WastedDetail {
	detail := &WastedDetail{
		DuplicateStrings:       []DuplicateStringEntry{},
		DuplicateArrays:        []DuplicateArrayEntry{},
		SparseArrays:           []SparseArrayEntry{},
		InefficientCollections: []InefficientCollectionEntry{},
		BoxedNumbers:           []BoxedNumberEntry{},
		ObjectHeaderOverhead:   []ObjectHeaderOverheadEntry{},
	}

	if r := report.DuplicateStrings; r != nil {
		for i, g := range r.Groups {
			if i >= maxDetailRows {
				break
			}
			detail.DuplicateStrings = append(detail.DuplicateStrings, DuplicateStringEntry{
				Value:       g.Value,
				Count:       g.Count,
				WastedBytes: g.WastedBytes,
			})
		}
	}

	if r := report.ArrayWaste; r != nil {
		for _, t := range r.SparseByType {
			detail.SparseArrays = append(detail.SparseArrays, SparseArrayEntry{
				Type:         normalizeClassName(t.ClassName),
				Count:        t.Count,
				LargestID:    hexID(t.LargestID),
				LargestBytes: t.LargestBytes,
				WastedBytes:  t.Bytes,
			})
		}
	}

	if r := report.CollectionWaste; r != nil {
		detail.InefficientCollections = collectionRows(r.ByClass)
	}

	if r := report.BoxedNumbers; r != nil {
		for _, e := range r.ByType {
			detail.BoxedNumbers = append(detail.BoxedNumbers, BoxedNumberEntry{
				Type:         normalizeClassName(e.ClassName),
				SampleValues: "", // sample values are not retained by the analyzer
				Count:        e.Count,
				WastedBytes:  e.Bytes,
			})
		}
	}

	if r := report.DuplicateObjects; r != nil {
		for i, g := range r.Groups {
			if i >= maxDetailRows {
				break
			}
			name := normalizeClassName(g.ClassName)
			if !strings.HasSuffix(name, "[]") {
				continue
			}
			detail.DuplicateArrays = append(detail.DuplicateArrays, DuplicateArrayEntry{
				Preview:     fmt.Sprintf("%s[%d]", strings.TrimSuffix(name, "[]"), g.Length),
				Type:        name,
				Length:      g.Length,
				Count:       g.Count,
				WastedBytes: g.WastedBytes,
			})
		}
	}

	if r := report.ObjectHeaders; r != nil {
		for _, e := range r.Entries {
			detail.ObjectHeaderOverhead = append(detail.ObjectHeaderOverhead, ObjectHeaderOverheadEntry{
				ClassName:   normalizeClassName(e.ClassName),
				Instances:   e.ObjectCount,
				HeaderBytes: e.OverheadBytes / e.ObjectCount,
				WastedBytes: e.OverheadBytes,
			})
		}
	}

	return detail
}

// collectionRows maps the per-class collection waste to detail-table rows.
func collectionRows(classes []types.CollectionClassWaste) []InefficientCollectionEntry {
	out := make([]InefficientCollectionEntry, 0, len(classes))
	for _, c := range classes {
		out = append(out, InefficientCollectionEntry{
			ClassName:   normalizeClassName(c.ClassName),
			Pattern:     c.WasteType,
			Count:       c.Count,
			WastedBytes: c.WastedBytes,
		})
	}
	return out
}

// totalWasted is the same total that the CLI shows.
func totalWasted(report *types.FullAnalysisReport) int64 {
	if report.TopIssues == nil {
		return 0
	}
	return report.TopIssues.ReclaimableBytes
}

func jvmVersion(props map[string]string) string {
	for _, key := range []string{"java.version", "java.runtime.version", "java.vm.version"} {
		if v, ok := props[key]; ok && v != "" {
			return v
		}
	}
	return ""
}

// normalizeClassName converts internal JVM names (java/lang/String) to the
// dotted form the frontend expects (java.lang.String).
func normalizeClassName(name string) string {
	return strings.ReplaceAll(name, "/", ".")
}

// shortClassName strips the package from a dotted FQCN, preserving an array
// suffix (e.g. "java.util.HashMap$Node[]" -> "HashMap$Node[]").
func shortClassName(fqcn string) string {
	base := fqcn
	suffix := ""
	for strings.HasSuffix(base, "[]") {
		base = strings.TrimSuffix(base, "[]")
		suffix += "[]"
	}
	if idx := strings.LastIndex(base, "."); idx != -1 {
		base = base[idx+1:]
	}
	return base + suffix
}
