package analysis

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// MemoryAnalyzer provides methods for analyzing heap dump data
type MemoryAnalyzer struct {
	heap       *heap.Heap      // only its small tables, once refGraph is built
	refGraph   *ReferenceGraph // lazily built (see graph)
	dominators *DominatorTree  // lazily built
}

// graph returns the reverse-reference index, building it on first use.
func (a *MemoryAnalyzer) graph() *ReferenceGraph {
	if a.refGraph == nil {
		a.refGraph = NewReferenceGraph(a.heap)
	}
	return a.refGraph
}

// NewAnalyzer creates an analyzer, which takes over h. Its methods panic with an
// *offheap.Error if temporary storage runs out.
func NewAnalyzer(h *heap.Heap) *MemoryAnalyzer { return &MemoryAnalyzer{heap: h} }

// Close releases the heap, graph and dominator tree.
func (a *MemoryAnalyzer) Close() {
	a.heap.Release()
	if a.refGraph != nil {
		a.refGraph.Close()
	}
	if a.dominators != nil {
		a.dominators.Close()
	}
}

// Graph returns the reference graph, building it on first use.
func (a *MemoryAnalyzer) Graph() *ReferenceGraph { return a.graph() }

// Dominators returns the dominator tree, building it on first use.
func (a *MemoryAnalyzer) Dominators() *DominatorTree {
	if a.dominators == nil {
		a.dominators = NewDominatorTree(a.graph(), a.totalHeapSize())
	}
	return a.dominators
}

// AnalyzeThreads lists the live threads, with their stacks, by the memory only
// they keep alive.
func (a *MemoryAnalyzer) AnalyzeThreads() []types.ThreadInfo {
	dt := a.Dominators()
	g := a.graph()
	out := make([]types.ThreadInfo, 0, len(a.heap.Threads))
	locals := func(ids []uint64) []types.LocalVariable {
		var out []types.LocalVariable
		for _, id := range ids {
			i, ok := g.nodeIndex(id)
			if !ok {
				continue
			}
			v := types.LocalVariable{ObjectId: id, ClassName: g.classNameAt(i), RetainedSize: dt.Retained(id)}
			if g.kinds[i] == heap.Static {
				v.ClassName = "java.lang.Class"
			}
			out = append(out, v)
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].RetainedSize > out[j].RetainedSize })
		return out
	}
	for _, t := range a.heap.Threads {
		if _, _, ok := g.Node(t.ID); !ok {
			continue
		}
		info := types.ThreadInfo{
			ThreadId: t.ID, ClassName: dt.ClassName(t.ID), RetainedSize: dt.Retained(t.ID), Locals: locals(t.Locals),
		}
		info.ThreadName, _ = g.StringValue(g.field(t.ID, "name"))
		for i := range t.Frames {
			f := &t.Frames[i]
			info.Frames = append(info.Frames, types.StackFrame{
				ClassName: f.ClassName, Method: f.Method, Source: f.Source, Line: int(f.Line), Locals: locals(f.Locals),
			})
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].RetainedSize > out[j].RetainedSize })
	return out
}

// FindRetentionChains finds reference chains for specified objects
func (a *MemoryAnalyzer) FindRetentionChains(targetObjectIds []uint64, maxChainLength int) ([]types.RetentionChain, error) {
	var chains []types.RetentionChain

	for _, targetId := range targetObjectIds {
		chain := a.findRetentionChain(targetId, maxChainLength)
		if chain != nil {
			chains = append(chains, *chain)
		}
	}

	return chains, nil
}

// findRetentionChain finds a single retention chain for an object by walking the
// reverse-reference graph from the object up to a GC-root-like terminal (an
// object nothing else points at). Returns nil if no chain could be built.
func (a *MemoryAnalyzer) findRetentionChain(targetId uint64, maxLength int) *types.RetentionChain {
	steps := a.graph().RetentionChain(targetId, maxLength, defaultMaxChainNodes)
	if len(steps) == 0 {
		return nil
	}

	// Each consecutive pair (parent holds child via Field) becomes one edge,
	// ordered root -> leaf.
	path := make([]types.Reference, 0, len(steps))
	for i := 0; i+1 < len(steps); i++ {
		path = append(path, types.Reference{
			SourceId: steps[i].ObjectID,
			TargetId: steps[i+1].ObjectID,
			RefType:  steps[i].Field,
		})
	}

	_, totalSize, _ := a.graph().Node(targetId)

	return &types.RetentionChain{
		TargetObjectId: targetId,
		Path:           path,
		TotalSize:      totalSize,
		Description:    a.generateChainDescription(path),
	}
}

func (a *MemoryAnalyzer) generateChainDescription(path []types.Reference) string {
	parts := make([]string, 0, len(path))
	for _, ref := range path {
		parts = append(parts, fmt.Sprintf("%s [%s]", a.graph().ClassName(ref.SourceId), ref.RefType))
	}
	return strings.Join(parts, " -> ")
}
