// Package pipeline wires the parser and analyzer together so that the CLI and
// the HTTP server share a single, consistent analysis path.
package pipeline

import (
	"fmt"

	"github.com/sachin-handiekar/HeapBuddy/internal/analysis"
	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
	"github.com/sachin-handiekar/HeapBuddy/internal/parser"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// Options configure an analysis.
type Options struct {
	Debug   bool
	TempDir string // for the working files of large dumps; "" is the OS default

	allOffHeap bool // for tests: use files whatever the size
}

// Result is everything one analysis pass produces.
type Result struct {
	Stats    *parser.HeapStats
	Report   *types.FullAnalysisReport
	Analyzer *analysis.MemoryAnalyzer // for follow-up queries, until Close
}

// Close releases the heap. Stats and Report stay valid.
func (r *Result) Close() {
	r.Analyzer.Close()
	r.Stats.Heap = nil
}

// Analyze parses the dump once and runs the full analysis. It is the single
// analysis path behind both `heapbuddy analyze` and `heapbuddy serve`. The caller
// must Close the result.
func Analyze(path string, opt Options) (res *Result, err error) {
	stats, err := parse(path, opt)
	if err != nil {
		return nil, err
	}
	res = &Result{Stats: stats, Analyzer: analysis.NewAnalyzer(stats.Heap)}
	defer closeOnError(&res, &err)
	defer offheap.Catch(&err)
	res.Report = res.Analyzer.RunFullAnalysis()
	return res, nil
}

func closeOnError(res **Result, err *error) {
	if *err != nil && *res != nil {
		(*res).Close()
		*res = nil
	}
}

// AnalyzeFile is Analyze for callers that need only the statistics and report.
func AnalyzeFile(path string, opt Options) (*parser.HeapStats, *types.FullAnalysisReport, error) {
	res, err := Analyze(path, opt)
	if err != nil {
		return nil, nil, err
	}
	res.Close()
	return res.Stats, res.Report, nil
}

// AnalyzeFileCachingGraph is AnalyzeFile plus the graph cache: it also writes the
// reference graph to graphPath, so the interactive views can later be served
// from a fast mmap load (analysis.LoadGraphFile) instead of a full re-parse.
// A cache-write failure is reported separately (cacheErr) and does not fail the
// analysis — the caller keeps the re-parse fallback.
func AnalyzeFileCachingGraph(path, graphPath string, opt Options) (stats *parser.HeapStats, report *types.FullAnalysisReport, cacheErr error, err error) {
	res, err := Analyze(path, opt)
	if err != nil {
		return nil, nil, nil, err
	}
	defer res.Close()
	return res.Stats, res.Report, res.Analyzer.Graph().WriteFile(graphPath), nil
}

// LoadGraph parses the dump at path and builds only the reference graph. It backs
// the interactive views (Object Inspector, OQL, dominator tree) when there is no
// graph cache.
func LoadGraph(path string, opt Options) (g *analysis.ReferenceGraph, err error) {
	stats, err := parse(path, opt)
	if err != nil {
		return nil, err
	}
	defer offheap.Catch(&err)
	return analysis.NewReferenceGraph(stats.Heap), nil
}

// Dominators computes the dominator tree of a graph. totalHeap is its live bytes.
func Dominators(g *analysis.ReferenceGraph, totalHeap int64) (dt *analysis.DominatorTree, err error) {
	defer offheap.Catch(&err)
	return analysis.NewDominatorTree(g, totalHeap), nil
}

func parse(path string, opt Options) (*parser.HeapStats, error) {
	p, err := parser.NewParser(path)
	if err != nil {
		return nil, fmt.Errorf("creating parser: %w", err)
	}
	defer p.Close()
	p.SetDebug(opt.Debug)
	p.SetTempDir(opt.TempDir)
	if opt.allOffHeap {
		p.SetOffHeapFrom(0)
	}

	stats, err := p.Parse()
	if err != nil {
		return nil, fmt.Errorf("parsing heap dump: %w", err)
	}
	return stats, nil
}
