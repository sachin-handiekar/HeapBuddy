package analysis

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// MemoryAnalyzer provides methods for analyzing heap dump data
type MemoryAnalyzer struct {
	heap       *HeapData
	refGraph   *ReferenceGraph // lazily built reverse-reference index (see graph)
	dominators *DominatorTree  // lazily built
}

// graph returns the reverse-reference index, building it on first use.
func (a *MemoryAnalyzer) graph() *ReferenceGraph {
	if a.refGraph == nil {
		a.refGraph = NewReferenceGraph(a.heap)
	}
	return a.refGraph
}

// Object is a heap object node. It aliases types.Object so the parser and the
// analysis layer share one representation and the object graph is referenced by
// pointer rather than copied between layers.
type Object = types.Object

// HeapData contains the parsed heap information. The object maps hold pointers
// shared directly with the parser's output (no per-object copy); the parser
// produced them and nothing mutates them after analysis begins.
type HeapData struct {
	Objects map[uint64]*Object
	// ArrayObjects holds object-array nodes (arrayId -> node with array->element
	// edges). Separate from Objects so only the reference graph sees them; the
	// class histogram and heap totals are computed from Objects alone.
	ArrayObjects map[uint64]*Object
	// GCRoots maps a GC-root object id to its root-type label, used to anchor
	// retention chains at real roots.
	GCRoots map[uint64]string
	// StaticHolders are synthetic class nodes (class id -> node with edges to its
	// static object fields). Like ArrayObjects, only the reference graph sees
	// them; they carry size 0 so heap totals are unaffected.
	StaticHolders map[uint64]*Object
	Strings       map[uint64]string
	Classes       map[uint64]types.ClassInfo
	References    []types.Reference

	// PrimArrays lists every primitive array; StringBacking maps a String to its
	// backing one; CollectionSizes holds java.util collections' element counts;
	// ThreadRoots lists live threads; Layout is what shallow sizes assume.
	PrimArrays      []types.PrimitiveArray
	StringBacking   map[uint64]uint64
	CollectionSizes map[uint64]int64
	ThreadRoots     []uint64
	Layout          types.HeapLayout

	// Primitive-array waste summary, carried from the parser (computed while
	// reading array element bytes).
	SparseArrayCount  int64
	SparseArrayBytes  int64
	HumongousCount    int64
	HumongousBytes    int64
	LargestArrayBytes int64
}

func (h *HeapData) primArraySize(a types.PrimitiveArray) int64 {
	return h.Layout.OrDefault().ArraySize(int64(a.Length), types.PrimitiveSize(a.Type))
}

// NewAnalyzer creates a new memory analyzer
func NewAnalyzer(heap *HeapData) *MemoryAnalyzer {
	return &MemoryAnalyzer{
		heap: heap,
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

// AnalyzeThreads lists the live threads by the memory only they keep alive.
func (a *MemoryAnalyzer) AnalyzeThreads() []types.ThreadInfo {
	dt := a.Dominators()
	out := make([]types.ThreadInfo, 0, len(a.heap.ThreadRoots))
	for _, id := range a.heap.ThreadRoots {
		obj, ok := a.heap.Objects[id]
		if !ok {
			continue
		}
		info := types.ThreadInfo{ThreadId: id, ClassName: dt.ClassName(id), RetainedSize: dt.Retained(id)}
		for _, ref := range obj.References {
			if ref.RefType == "name" {
				info.ThreadName = a.heap.Strings[ref.TargetId]
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RetainedSize > out[j].RetainedSize })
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
