// Package pipeline wires the parser and analyzer together so that the CLI and
// the HTTP server share a single, consistent analysis path.
package pipeline

import (
	"fmt"

	"github.com/sachin-handiekar/HeapBuddy/internal/analysis"
	"github.com/sachin-handiekar/HeapBuddy/internal/parser"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// BuildHeapData wraps raw parser output in the in-memory model the analyzer
// consumes. The object/array/static-holder maps are shared directly with the
// parser's output — they hold *types.Object pointers, so no per-object copy is
// made (the parser is done mutating them by the time analysis begins). Only the
// small per-class map is copied (values, one entry per class). This avoids a full
// second copy of the heap graph, which dominates memory on large dumps.
func BuildHeapData(stats *parser.HeapStats) *analysis.HeapData {
	heapData := &analysis.HeapData{
		Objects:       stats.Objects,
		ArrayObjects:  stats.ObjectArrays,
		StaticHolders: stats.StaticHolders,
		GCRoots:       stats.GCRoots,
		Strings:       stats.StringValues,
		Classes:       make(map[uint64]types.ClassInfo, len(stats.Classes)),
		References:    make([]types.Reference, 0),

		PrimArrays:      stats.PrimArrays,
		StringBacking:   stats.StringBacking,
		CollectionSizes: stats.CollectionSizes,
		ThreadRoots:     stats.ThreadRoots,
		Layout:          stats.Layout,

		SparseArrayCount:  stats.SparseArrayCount,
		SparseArrayBytes:  stats.SparseArrayBytes,
		HumongousCount:    stats.HumongousCount,
		HumongousBytes:    stats.HumongousBytes,
		LargestArrayBytes: stats.LargestArrayBytes,
	}

	for id, info := range stats.Classes {
		heapData.Classes[id] = *info
	}

	return heapData
}

// Result is everything one analysis pass produces.
type Result struct {
	Stats    *parser.HeapStats
	Report   *types.FullAnalysisReport
	Analyzer *analysis.MemoryAnalyzer // for follow-up queries; holds the whole heap
}

// Analyze parses the dump once and runs the full analysis. It is the single
// analysis path behind both `heapbuddy analyze` and `heapbuddy serve`.
func Analyze(path string, debug bool) (*Result, error) {
	stats, err := parse(path, debug)
	if err != nil {
		return nil, err
	}
	analyzer := analysis.NewAnalyzer(BuildHeapData(stats))
	return &Result{Stats: stats, Report: analyzer.RunFullAnalysis(), Analyzer: analyzer}, nil
}

// AnalyzeFile is Analyze for callers that need only the statistics and report,
// letting the heap itself be collected.
func AnalyzeFile(path string, debug bool) (*parser.HeapStats, *types.FullAnalysisReport, error) {
	res, err := Analyze(path, debug)
	if err != nil {
		return nil, nil, err
	}
	return res.Stats, res.Report, nil
}

// AnalyzeFileCachingGraph is AnalyzeFile plus the Phase 2b graph cache: while
// the reference graph built for the analysis is still alive it serializes it to graphPath, so the interactive views can later be served
// from a fast mmap load (analysis.LoadGraphFile) instead of a full re-parse.
// A cache-write failure is reported separately (cacheErr) and does not fail the
// analysis — the caller keeps the re-parse fallback.
func AnalyzeFileCachingGraph(path, graphPath string, debug bool) (stats *parser.HeapStats, report *types.FullAnalysisReport, cacheErr error, err error) {
	res, err := Analyze(path, debug)
	if err != nil {
		return nil, nil, nil, err
	}
	return res.Stats, res.Report, res.Analyzer.Graph().WriteFile(graphPath), nil
}

// LoadGraph parses the dump at path and builds only the reverse-reference graph,
// skipping the per-class report. It backs the on-demand construction of the
// interactive views (Object Inspector, OQL, dominator tree): those are built
// lazily on first request rather than eagerly for every analysis, so a dump the
// user only skims (summary + waste) never pays for — or holds in memory — the
// full object graph.
func LoadGraph(path string, debug bool) (*analysis.ReferenceGraph, error) {
	stats, err := parse(path, debug)
	if err != nil {
		return nil, err
	}
	return analysis.NewReferenceGraph(BuildHeapData(stats)), nil
}

func parse(path string, debug bool) (*parser.HeapStats, error) {
	p, err := parser.NewParser(path)
	if err != nil {
		return nil, fmt.Errorf("creating parser: %w", err)
	}
	defer p.Close()
	p.SetDebug(debug)

	stats, err := p.Parse()
	if err != nil {
		return nil, fmt.Errorf("parsing heap dump: %w", err)
	}
	return stats, nil
}
