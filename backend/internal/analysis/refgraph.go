package analysis

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// Bounds on retention-chain search, keeping it fast on large heaps. A chain that
// hits these caps is returned anyway, with its highest node marked as a
// best-effort root.
const (
	defaultMaxChainDepth = 25
	defaultMaxChainNodes = 50000
)

// Reference kinds classify classes descending from java.lang.ref.Reference.
// The `referent` field of such an instance is a NON-STRONG edge: the collector
// may clear it, so it must not contribute to retained sizes or leak chains —
// otherwise a big soft/weak cache shows up as if its owner strongly held every
// value (a classic divergence from MAT on cache-heavy heaps).
const (
	refKindNone    uint8 = iota // ordinary class; all fields are strong
	refKindSoft                 // java.lang.ref.SoftReference descendants
	refKindWeak                 // java.lang.ref.WeakReference descendants
	refKindPhantom              // java.lang.ref.PhantomReference descendants
	refKindFinal                // java.lang.ref.FinalReference / Finalizer descendants
)

// referentField is the java.lang.ref.Reference field holding the referent; the
// same name is used by the JVM and Android runtimes.
const referentField = "referent"

// ReferenceGraph is a compact, pointer-free index over a parsed heap: a CSR
// adjacency in both directions plus small per-class tables. Its arrays live off
// the Go heap once they are large (see offheap), so the graph costs the garbage
// collector nothing and can be larger than RAM.
//
// Nodes are densely indexed 0..n-1 in ascending object-id order; an id maps to its
// index by binary search over ids. Edges come from instance-field references,
// object-array element references, and static-field references.
//
// The arrays are unmapped when the graph is garbage collected. Code that uses a
// graph for the last time must keep it alive until it returns
// (runtime.KeepAlive): a slice of mapped memory doesn't.
type ReferenceGraph struct {
	// Dense node table, parallel arrays indexed by node index (sorted by id).
	ids      []uint64    // node index -> object id (ascending)
	classIdx []int32     // node index -> class-table index
	sizes    []int64     // node index -> shallow size
	kinds    []heap.Kind // node index -> node kind

	// Outgoing edges in CSR form. All edges are kept, including those to objects
	// that aren't nodes (such as a java.lang.Class without static fields), so the
	// inspector renders fields faithfully. A target >= 0 is a node index; ^target
	// is an index into extern, which holds the raw id.
	outOff   []int64 // node index -> [start,end) into outNode/outLabel
	outNode  []int32
	outLabel []int32  // see heap.Label
	outWeak  []uint64 // bitset per outgoing edge: set = non-strong (referent) edge
	extern   []uint64

	// Incoming edges in CSR form.
	inOff   []int64  // node index -> [start,end) into inSrc/inLabel
	inSrc   []int32  // source node index per incoming edge
	inLabel []int32  // see heap.Label
	inWeak  []uint64 // bitset per incoming edge: set = non-strong (referent) edge

	labels []string // field names

	// Every object also references its class. Rather than as an edge each, this
	// is kept per class: the class's own node, and the nodes of its instances.
	classNode []int32 // class-table index -> node index, or -1
	instOff   []int64 // class-table index -> [start,end) into instNode
	instNode  []int32 // ascending node indices per class

	// Values of the java.lang.String nodes. Strings sharing a backing array share
	// its content.
	strNode []int32  // ascending node indices
	strOff  []int64  // offset of the content in strBlob
	strLen  []uint32 // its length in bytes, and in the top bits its heap.Encoding
	strBlob []byte

	// Small per-class tables (thousands of entries, not millions).
	classIDs     []uint64          // class-table index -> class id
	classNames   []string          // class-table index -> dotted class name
	classRefKind []uint8           // class-table index -> refKind* (Reference descendants)
	instCount    map[uint64]int    // class id -> instance count (for InstanceCount)
	byName       map[string]uint64 // dotted class name -> class id
	largest      map[uint64]uint64 // class id -> object id of largest instance

	reach []uint8 // per node: see reachNone

	roots map[uint64]string // GC-root object id -> root-type label

	// Used only while analyzing a dump; absent from the graph-cache file.
	aux    []uint64 // see heap.Node.Aux
	length []uint32 // array element count
	flags  []uint8  // heap.Node.Flags | flagStringBacking
	elems  []uint8  // element type of primitive arrays
	strArr []int32  // per strNode: its backing array's node index, or -1

	// File-backed GC roots, set (instead of roots) only by LoadGraphFile.
	rootIDs      []uint64 // sorted GC-root ids
	rootLabelIdx []int32  // per root, index into rootLabels
	rootLabels   []string // interned root-type labels
	backing      *graphMapping

	arena *offheap.Arena // owns the arrays; nil for a cache file or tiny test graphs
}

// flagStringBacking marks primitive arrays that back a String. It extends
// heap.Node's flags.
const flagStringBacking uint8 = 1 << 7

const (
	strLenBits = 30
	strLenMask = 1<<strLenBits - 1
)

// NewReferenceGraph builds the graph from h in a few linear passes and releases
// h's per-object tables. It panics with an *offheap.Error if storage runs out.
func NewReferenceGraph(h *heap.Heap) *ReferenceGraph {
	g := &ReferenceGraph{
		instCount: make(map[uint64]int, len(h.Classes)),
		byName:    make(map[string]uint64, len(h.Classes)),
		largest:   make(map[uint64]uint64),
		roots:     h.GCRoots,
		labels:    h.Labels,
		arena:     h.Arena(),
	}
	done := false
	defer func() {
		h.Release()
		if !done {
			g.arena.Close()
		}
	}()
	g.buildClasses(h)
	g.buildNodes(h)
	g.buildOutgoing(h)
	g.buildStrings(h)
	h.Release()
	g.buildIncoming()
	g.buildInstances()
	g.buildLargest()
	g.buildReach(h.Incomplete || len(h.GCRoots) == 0)
	done = true
	return g
}

// Close releases the graph's arrays without waiting for the garbage collector.
// Neither the graph nor a dominator tree built on it may be used afterwards.
func (g *ReferenceGraph) Close() {
	g.arena.Close()
	if g.backing != nil {
		g.backing.release()
	}
}

// buildClasses assembles the dense class table and the name/count lookups.
func (g *ReferenceGraph) buildClasses(h *heap.Heap) {
	g.classIDs = h.ClassIDs
	g.classNames = make([]string, len(g.classIDs))
	g.classRefKind = make([]uint8, len(g.classIDs))
	for i, id := range g.classIDs {
		ci := h.Classes[id]
		name := normalizeName(ci.ClassName)
		g.classNames[i] = name
		g.classRefKind[i] = referenceKind(h.Classes, id)
		g.instCount[id] = int(ci.InstanceCount)
		// Of same-named classes from different loaders, prefer the most used.
		if prev, ok := g.byName[name]; !ok || g.instCount[id] > g.instCount[prev] {
			g.byName[name] = id
		}
	}
}

// referenceKind classifies a class by walking its superclass chain, so any
// descendant (ThreadLocalMap$Entry, Finalizer, framework cache entries, …)
// inherits the kind of the java.lang.ref ancestor it descends from.
func referenceKind(classes map[uint64]*types.ClassInfo, id uint64) uint8 {
	for depth := 0; depth < 64; depth++ { // depth cap guards corrupt cycles
		ci, ok := classes[id]
		if !ok {
			return refKindNone
		}
		switch normalizeName(ci.ClassName) {
		case "java.lang.ref.SoftReference":
			return refKindSoft
		case "java.lang.ref.WeakReference":
			return refKindWeak
		case "java.lang.ref.PhantomReference":
			return refKindPhantom
		case "java.lang.ref.FinalReference", "java.lang.ref.Finalizer":
			return refKindFinal
		}
		if ci.SuperClassId == 0 || ci.SuperClassId == id {
			return refKindNone
		}
		id = ci.SuperClassId
	}
	return refKindNone
}

// buildNodes fills the node table. If an id occurs in several populations, the
// first node (they are sorted by kind) provides everything but the edges.
func (g *ReferenceGraph) buildNodes(h *heap.Heap) {
	n := 0
	for i := range h.Nodes {
		if i == 0 || h.Nodes[i].ID != h.Nodes[i-1].ID {
			n++
		}
	}
	g.ids = offheap.Alloc[uint64](g.arena, n)
	g.classIdx = offheap.Alloc[int32](g.arena, n)
	g.sizes = offheap.Alloc[int64](g.arena, n)
	g.kinds = offheap.Alloc[heap.Kind](g.arena, n)
	g.aux = offheap.Alloc[uint64](g.arena, n)
	g.length = offheap.Alloc[uint32](g.arena, n)
	g.flags = offheap.Alloc[uint8](g.arena, n)
	g.elems = offheap.Alloc[uint8](g.arena, n)
	g.outOff = offheap.Alloc[int64](g.arena, n+1)
	i := -1
	var edges int64
	for k := range h.Nodes {
		r := &h.Nodes[k]
		if k == 0 || r.ID != h.Nodes[k-1].ID {
			i++
			g.ids[i] = r.ID
			g.classIdx[i] = r.Class
			g.sizes[i] = r.Size
			g.kinds[i] = r.Kind
			g.aux[i] = r.Aux
			g.length[i] = r.Length
			g.flags[i] = r.Flags
			g.elems[i] = r.Elem
		}
		edges += int64(r.Edges)
		g.outOff[i+1] = edges
	}
}

// idIndex speeds up id lookups for a pass over all edges: a table over the
// address range narrows each binary search to a few neighbours.
type idIndex struct {
	ids   []uint64
	first []int32 // bucket -> first node at or above the bucket's lowest address
	shift uint
}

func newIDIndex(a *offheap.Arena, ids []uint64) *idIndex {
	x := &idIndex{ids: ids}
	if len(ids) == 0 {
		return x
	}
	span := ids[len(ids)-1] - ids[0]
	for span>>x.shift > uint64(len(ids)) {
		x.shift++
	}
	x.first = offheap.Alloc[int32](a, int(span>>x.shift)+2)
	bucket := 0
	for i, id := range ids {
		for b := int((id - ids[0]) >> x.shift); bucket <= b; bucket++ {
			x.first[bucket] = int32(i)
		}
	}
	x.first[bucket] = int32(len(ids))
	return x
}

// find returns the node index of an id, or -1.
func (x *idIndex) find(id uint64) int32 {
	n := len(x.ids)
	if n == 0 || id < x.ids[0] || id > x.ids[n-1] {
		return -1
	}
	b := (id - x.ids[0]) >> x.shift
	lo, hi := x.first[b], x.first[b+1]
	for lo < hi {
		mid := int32(uint32(lo+hi) >> 1)
		if x.ids[mid] < id {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if int(lo) < n && x.ids[lo] == id {
		return lo
	}
	return -1
}

var errTooManyExternal = errors.New("too many references to objects missing from the dump")

// buildOutgoing fills the outgoing CSR. A node's edges are the union of the
// references of all populations that hold its id.
func (g *ReferenceGraph) buildOutgoing(h *heap.Heap) {
	n := len(g.ids)
	tmp := g.arena.Scope()
	defer tmp.Close()
	index := newIDIndex(tmp, g.ids)

	edges := int(g.outOff[n])
	g.outNode = offheap.Alloc[int32](g.arena, edges)
	g.outLabel = offheap.Alloc[int32](g.arena, edges)
	g.outWeak = offheap.Alloc[uint64](g.arena, bitsetWords(edges))

	offheap.Parallel(n, 1<<14, func(from, to int) {
		k := sort.Search(len(h.Nodes), func(k int) bool { return h.Nodes[k].ID >= g.ids[from] })
		pos := g.outOff[from]
		for ; k < len(h.Nodes) && pos < g.outOff[to]; k++ {
			r := &h.Nodes[k]
			for e := r.First; e < r.First+int64(r.Edges); e++ {
				g.outNode[pos] = index.find(h.Targets[e])
				g.outLabel[pos] = h.EdgeLabels[e]
				pos++
			}
		}
	})

	referent := int32(math.MaxInt32)
	for i, l := range g.labels {
		if l == referentField {
			referent = int32(i)
		}
	}
	// What is left can't be done in parallel: numbering the targets that aren't
	// nodes, and setting bits in shared words.
	extern := offheap.NewSpool[uint64](g.arena)
	pos, i := 0, -1
	for k := range h.Nodes {
		r := &h.Nodes[k]
		if k == 0 || r.ID != h.Nodes[k-1].ID {
			i++
		}
		// Only a real instance of a java.lang.ref.Reference descendant holds
		// its referent non-strongly; static fields named "referent" elsewhere
		// stay strong.
		weakSrc := g.kinds[i] == heap.Instance && g.classRefKind[g.classIdx[i]] != refKindNone
		for e := r.First; e < r.First+int64(r.Edges); e++ {
			if g.outNode[pos] < 0 {
				if extern.Len() == math.MaxInt32 {
					panic(&offheap.Error{Err: errTooManyExternal})
				}
				g.outNode[pos] = ^int32(extern.Len())
				extern.Append(h.Targets[e])
			}
			if weakSrc && g.outLabel[pos] == referent {
				setBit(g.outWeak, pos)
			}
			pos++
		}
	}
	g.extern = extern.Finish()
}

// buildStrings gathers the content of the arrays that back Strings, in the
// Strings' order.
func (g *ReferenceGraph) buildStrings(h *heap.Heap) {
	strNode := offheap.NewSpool[int32](g.arena)
	strOff := offheap.NewSpool[int64](g.arena)
	strLen := offheap.NewSpool[uint32](g.arena)
	strArr := offheap.NewSpool[int32](g.arena)
	blob := offheap.NewSpool[byte](g.arena)
	add := func(node, arr int32, off int64, data []byte, enc heap.Encoding) {
		strNode.Append(node)
		strArr.Append(arr)
		strOff.Append(off)
		strLen.Append(uint32(len(data)) | uint32(enc)<<strLenBits)
	}

	tmp := g.arena.Scope()
	defer tmp.Close()
	// Per array, 1 + the offset at which its content was already copied.
	copied := offheap.Alloc[int64](tmp, len(g.ids))
	index := newIDIndex(tmp, g.ids)
	isString := g.classesNamed("java.lang.String")
	for i := range g.ids {
		if g.kinds[i] != heap.Instance || !isString[g.classIdx[i]] {
			continue
		}
		if v, ok := h.Strings[g.ids[i]]; ok {
			off := int64(blob.Len())
			blob.AppendSlice([]byte(v))
			add(int32(i), -1, off, []byte(v), heap.UTF8)
			continue
		}
		if g.flags[i]&heap.HasAux == 0 {
			continue
		}
		arr := index.find(g.aux[i])
		if arr < 0 || g.kinds[arr] != heap.Primitive {
			continue
		}
		g.flags[arr] |= flagStringBacking
		// Unless ids collide, h.Nodes and the graph have the same positions.
		raw := int(arr)
		if h.Nodes[raw].ID != g.ids[arr] {
			raw = sort.Search(len(h.Nodes), func(k int) bool { return h.Nodes[k].ID >= g.ids[arr] })
		}
		data, enc, ok := h.StringBytes(&heap.Node{Flags: g.flags[i]}, &h.Nodes[raw])
		if !ok {
			continue
		}
		if copied[arr] == 0 {
			copied[arr] = 1 + int64(blob.Len())
			blob.AppendSlice(data)
		}
		add(int32(i), arr, copied[arr]-1, data, enc)
	}
	g.strNode, g.strArr = strNode.Finish(), strArr.Finish()
	g.strOff, g.strLen = strOff.Finish(), strLen.Finish()
	g.strBlob = blob.Finish()
}

// classesNamed tells, per class index, whether the class has the dotted name.
func (g *ReferenceGraph) classesNamed(name string) []bool {
	out := make([]bool, len(g.classNames))
	for i, n := range g.classNames {
		out[i] = n == name
	}
	return out
}

// buildIncoming derives the reverse CSR from the outgoing edges to nodes.
func (g *ReferenceGraph) buildIncoming() {
	n := len(g.ids)
	// Counting into slot j+2 and summing leaves j's start in slot j+1. Filling
	// advances it to j's end, which is where j+1 starts: the final offsets.
	off := offheap.Alloc[int64](g.arena, n+2)
	for _, j := range g.outNode {
		if j >= 0 {
			off[j+2]++
		}
	}
	for i := 1; i < len(off); i++ {
		off[i] += off[i-1]
	}
	total := int(off[n+1])
	g.inSrc = offheap.Alloc[int32](g.arena, total)
	g.inLabel = offheap.Alloc[int32](g.arena, total)
	g.inWeak = offheap.Alloc[uint64](g.arena, bitsetWords(total))
	for src := 0; src < n; src++ {
		for e := g.outOff[src]; e < g.outOff[src+1]; e++ {
			j := g.outNode[e]
			if j < 0 {
				continue
			}
			p := off[j+1]
			off[j+1]++
			g.inSrc[p] = int32(src)
			g.inLabel[p] = g.outLabel[e]
			if g.edgeWeakOut(e) {
				setBit(g.inWeak, int(p))
			}
		}
	}
	g.inOff = off[:n+1]
}

// buildInstances groups the nodes by class.
func (g *ReferenceGraph) buildInstances() {
	g.classNode = make([]int32, len(g.classIDs))
	for c, id := range g.classIDs {
		g.classNode[c] = -1
		if i, ok := g.nodeIndex(id); ok && g.kinds[i] == heap.Static {
			g.classNode[c] = i
		}
	}
	off := make([]int64, len(g.classIDs)+2) // as in buildIncoming
	for i, c := range g.classIdx {
		if g.kinds[i] != heap.Static {
			off[c+2]++
		}
	}
	for c := 1; c < len(off); c++ {
		off[c] += off[c-1]
	}
	g.instNode = offheap.Alloc[int32](g.arena, int(off[len(off)-1]))
	for i, c := range g.classIdx {
		if g.kinds[i] != heap.Static {
			g.instNode[off[c+1]] = int32(i)
			off[c+1]++
		}
	}
	g.instOff = off[:len(g.classIDs)+1]
}

// classOf returns the node of an object's class, or -1 if there is none or the
// node is itself a class.
func (g *ReferenceGraph) classOf(i int32) int32 {
	if g.kinds[i] == heap.Static {
		return -1
	}
	return g.classNode[g.classIdx[i]]
}

// instances returns the nodes of a class node's instances, or nil for any other
// node.
func (g *ReferenceGraph) instances(i int32) []int32 {
	if g.kinds[i] != heap.Static || g.classNode[g.classIdx[i]] != i {
		return nil
	}
	c := g.classIdx[i]
	return g.instNode[g.instOff[c]:g.instOff[c+1]]
}

// bitsetWords is the []uint64 length needed for n bits.
func bitsetWords(n int) int { return (n + 63) / 64 }

func setBit(bs []uint64, i int)      { bs[i>>6] |= 1 << (uint(i) & 63) }
func getBit(bs []uint64, i int) bool { return bs[i>>6]&(1<<(uint(i)&63)) != 0 }

// edgeWeakOut / edgeWeakIn report whether an edge (by position in the
// respective CSR) is a non-strong referent edge.
func (g *ReferenceGraph) edgeWeakOut(e int64) bool { return getBit(g.outWeak, int(e)) }
func (g *ReferenceGraph) edgeWeakIn(e int64) bool  { return getBit(g.inWeak, int(e)) }

// stronglyHeld reports whether a node has a strong (non-referent) incoming edge.
// A node held only by soft/weak/phantom/final references is a de-facto root:
// nothing strongly retains it.
func (g *ReferenceGraph) stronglyHeld(i int32) bool {
	for e := g.inOff[i]; e < g.inOff[i+1]; e++ {
		if !g.edgeWeakIn(e) {
			return true
		}
	}
	return len(g.instances(i)) > 0
}

// buildLargest records, per class, the largest instance (by shallow size,
// tie-broken by out-degree so a populated container beats an empty one).
// Arrays count; synthetic class nodes don't.
func (g *ReferenceGraph) buildLargest() {
	bestSize := make(map[uint64]int64)
	bestDeg := make(map[uint64]int64)
	for i := 0; i < len(g.ids); i++ {
		if g.kinds[i] == heap.Static {
			continue
		}
		cid := g.classIDs[g.classIdx[i]]
		deg := g.outOff[i+1] - g.outOff[i]
		if _, ok := g.largest[cid]; !ok {
			g.largest[cid] = g.ids[i]
			bestSize[cid] = g.sizes[i]
			bestDeg[cid] = deg
			continue
		}
		if g.sizes[i] > bestSize[cid] || (g.sizes[i] == bestSize[cid] && deg > bestDeg[cid]) {
			g.largest[cid] = g.ids[i]
			bestSize[cid] = g.sizes[i]
			bestDeg[cid] = deg
		}
	}
}

// nodeIndex returns the node index for an object id, or (0,false) if id is not a
// node. ids is sorted, so this is a binary search.
func (g *ReferenceGraph) nodeIndex(id uint64) (int32, bool) {
	i := sort.Search(len(g.ids), func(k int) bool { return g.ids[k] >= id })
	if i < len(g.ids) && g.ids[i] == id {
		return int32(i), true
	}
	return 0, false
}

// Incoming returns the edges that point at id (its holders).
func (g *ReferenceGraph) Incoming(id uint64) []types.Reference {
	return g.IncomingN(id, math.MaxInt)
}

// InDegree is the length of Incoming.
func (g *ReferenceGraph) InDegree(id uint64) int {
	i, ok := g.nodeIndex(id)
	if !ok {
		return 0
	}
	return int(g.inOff[i+1]-g.inOff[i]) + len(g.instances(i))
}

// OutDegree is the length of Outgoing.
func (g *ReferenceGraph) OutDegree(id uint64) int {
	i, ok := g.nodeIndex(id)
	if !ok {
		return 0
	}
	n := int(g.outOff[i+1] - g.outOff[i])
	if g.classOf(i) >= 0 {
		n++
	}
	return n
}

// IncomingN returns the first max edges of Incoming.
func (g *ReferenceGraph) IncomingN(id uint64, max int) []types.Reference {
	n := min(g.InDegree(id), max)
	if n <= 0 {
		return nil
	}
	i, _ := g.nodeIndex(id)
	out := make([]types.Reference, 0, n)
	for e := g.inOff[i]; e < g.inOff[i+1] && len(out) < n; e++ {
		out = append(out, types.Reference{
			SourceId: g.ids[g.inSrc[e]],
			TargetId: id,
			RefType:  heap.Label(g.labels, g.inLabel[e]),
		})
	}
	for _, src := range g.instances(i)[:n-len(out)] {
		out = append(out, types.Reference{SourceId: g.ids[src], TargetId: id, RefType: heap.LabelClass})
	}
	return out
}

// IsRoot reports whether id is a GC root.
func (g *ReferenceGraph) IsRoot(id uint64) bool {
	if g.roots != nil {
		_, ok := g.roots[id]
		return ok
	}
	_, ok := searchU64(g.rootIDs, id)
	return ok
}

// RootType returns the GC-root type label for id, or "" if it is not a root.
func (g *ReferenceGraph) RootType(id uint64) string {
	if g.roots != nil {
		return g.roots[id]
	}
	if i, ok := searchU64(g.rootIDs, id); ok {
		return g.rootLabels[g.rootLabelIdx[i]]
	}
	return ""
}

// searchU64 binary-searches a sorted slice for v.
func searchU64(s []uint64, v uint64) (int, bool) {
	i := sort.Search(len(s), func(k int) bool { return s[k] >= v })
	if i < len(s) && s[i] == v {
		return i, true
	}
	return 0, false
}

// Outgoing returns the edges from id to the objects it references (including
// array->element edges when id is an object array), and last to its class.
func (g *ReferenceGraph) Outgoing(id uint64) []types.Reference { return g.OutgoingN(id, math.MaxInt) }

// OutgoingN returns the first max edges of Outgoing.
func (g *ReferenceGraph) OutgoingN(id uint64, max int) []types.Reference {
	n := min(g.OutDegree(id), max)
	if n <= 0 {
		return nil
	}
	i, _ := g.nodeIndex(id)
	out := make([]types.Reference, 0, n)
	for e := g.outOff[i]; e < g.outOff[i+1] && len(out) < n; e++ {
		out = append(out, types.Reference{
			SourceId: id,
			TargetId: g.targetID(e),
			RefType:  heap.Label(g.labels, g.outLabel[e]),
		})
	}
	if len(out) < n {
		out = append(out, types.Reference{SourceId: id, TargetId: g.ids[g.classOf(i)], RefType: heap.LabelClass})
	}
	return out
}

// targetID returns the object id an outgoing edge points at.
func (g *ReferenceGraph) targetID(e int64) uint64 {
	if j := g.outNode[e]; j >= 0 {
		return g.ids[j]
	}
	return g.extern[^g.outNode[e]]
}

// Node returns an object's class id and shallow size, whether it is a regular
// instance or an object array.
func (g *ReferenceGraph) Node(id uint64) (classID uint64, size int64, ok bool) {
	i, found := g.nodeIndex(id)
	if !found {
		return 0, 0, false
	}
	return g.classIDAt(i), g.sizes[i], true
}

// ClassName returns the dotted class name of an object (instance or array), or
// "unknown".
func (g *ReferenceGraph) ClassName(id uint64) string {
	i, ok := g.nodeIndex(id)
	if !ok {
		return "unknown"
	}
	return g.classNameAt(i)
}

// InstanceCount returns how many instances of a class were seen in the heap.
func (g *ReferenceGraph) InstanceCount(classID uint64) int { return g.instCount[classID] }

// InstancesOf returns the ids of every instance (and object array) whose dotted
// class name equals className. Matching by name catches classes loaded under
// multiple class loaders.
func (g *ReferenceGraph) InstancesOf(className string) []uint64 {
	var out []uint64
	classes := 0
	for c, match := range g.classesNamed(normalizeName(className)) {
		if !match || g.instOff[c] == g.instOff[c+1] {
			continue
		}
		classes++
		for _, i := range g.instNode[g.instOff[c]:g.instOff[c+1]] {
			out = append(out, g.ids[i])
		}
	}
	if classes > 1 {
		slices.Sort(out)
	}
	return out
}

// StringValue returns the value of a java.lang.String instance, if its content
// was kept.
func (g *ReferenceGraph) StringValue(id uint64) (string, bool) {
	i, ok := g.nodeIndex(id)
	if !ok {
		return "", false
	}
	k := sort.Search(len(g.strNode), func(k int) bool { return g.strNode[k] >= i })
	if k == len(g.strNode) || g.strNode[k] != i {
		return "", false
	}
	return g.stringAt(k), true
}

// stringAt decodes the k-th String.
func (g *ReferenceGraph) stringAt(k int) string {
	n := int64(g.strLen[k] & strLenMask)
	return heap.Decode(g.strBlob[g.strOff[k]:g.strOff[k]+n], heap.Encoding(g.strLen[k]>>strLenBits))
}

// IsStaticHolder reports whether id is a synthetic class node (a static-field
// holder) rather than a real heap object.
func (g *ReferenceGraph) IsStaticHolder(id uint64) bool {
	i, ok := g.nodeIndex(id)
	return ok && g.kinds[i] == heap.Static
}

// RepresentativeInstance returns the largest instance of a class (by dotted or
// slashed name), used as the object whose retention we explain.
func (g *ReferenceGraph) RepresentativeInstance(className string) (uint64, bool) {
	cid, ok := g.byName[normalizeName(className)]
	if !ok {
		return 0, false
	}
	id, ok := g.largest[cid]
	return id, ok
}

// classIDAt returns the class id for a node index.
func (g *ReferenceGraph) classIDAt(i int32) uint64 { return g.classIDs[g.classIdx[i]] }

// classNameAt returns the dotted class name for a node index ("unknown" if the
// class is unnamed).
func (g *ReferenceGraph) classNameAt(i int32) string {
	if name := g.classNames[g.classIdx[i]]; name != "" {
		return name
	}
	return "unknown"
}

// ChainStep is one node in a retention chain, ordered root -> leaf.
type ChainStep = types.ChainStep

// RetentionChain walks incoming references from objID up to a terminal (an object
// nothing points at) via shortest path, and returns the chain ordered root ->
// leaf. maxDepth/maxNodes bound the breadth-first search; when they are hit, the
// highest reached node becomes a best-effort root. Returns nil if objID is not in
// the heap.
//
// A holder must be at least as reachable as the object: garbage that still points
// at a live object is not why it is alive.
//
// The chain ends at a class: a static field explains itself, and why the class is
// loaded is a matter of its class loader (see pathsFromRoots).
func (g *ReferenceGraph) RetentionChain(objID uint64, maxDepth, maxNodes int) []ChainStep {
	start, ok := g.nodeIndex(objID)
	if !ok {
		return nil
	}

	// Breadth-first over incoming edges. toLeaf[node] records the edge toward the
	// leaf so the path can be reconstructed once a terminal is found. Work in node
	// indices for speed; convert to ids only when emitting the chain.
	type link struct {
		child int32
		field string
	}
	toLeaf := map[int32]link{}
	visited := map[int32]bool{start: true}
	frontier := []int32{start}

	terminal := start
	found := false
	for depth := 0; depth < maxDepth && len(frontier) > 0 && len(visited) < maxNodes; depth++ {
		var next []int32
		for _, node := range frontier {
			lo, hi := g.inOff[node], g.inOff[node+1]
			// Stop at a real GC root, or at a node nothing strongly points at
			// (a de-facto root — a soft/weak/phantom referent edge doesn't
			// retain, so it neither continues a chain nor blocks a terminal).
			// Real roots take precedence so chains anchor at them.
			if g.IsRoot(g.ids[node]) || g.kinds[node] == heap.Static || !g.stronglyHeld(node) {
				terminal, found = node, true
				break
			}
			for e := lo; e < hi; e++ {
				if g.edgeWeakIn(e) {
					continue
				}
				src := g.inSrc[e]
				if visited[src] || g.reach[src] < g.reach[start] || g.inLabel[e] >= 0 && isClassLink(g.labels[g.inLabel[e]]) {
					continue
				}
				visited[src] = true
				toLeaf[src] = link{child: node, field: heap.Label(g.labels, g.inLabel[e])}
				next = append(next, src)
			}
		}
		if found {
			break
		}
		frontier = next
	}
	// Bounds hit without a true terminal: take any node from the last frontier as
	// a best-effort root so the chain still shows real holders.
	if !found && len(frontier) > 0 {
		terminal = frontier[0]
	}

	// Reconstruct root -> leaf by following toLeaf links down from the terminal.
	var chain []ChainStep
	for cur := terminal; ; {
		l, hasChild := toLeaf[cur]
		step := ChainStep{
			ObjectID:  g.ids[cur],
			ClassName: g.classNameAt(cur),
			IsClass:   g.kinds[cur] == heap.Static,
			Field:     l.field, // "" when this node is the leaf (no child link)
			IsRoot:    cur == terminal,
		}
		if step.IsRoot {
			step.RootType = g.RootType(g.ids[cur]) // "" for a de-facto (no-incoming) root
		}
		chain = append(chain, step)
		if !hasChild || cur == start {
			break
		}
		cur = l.child
	}
	return chain
}

// isClassLink tells whether an edge label is one by which a class holds what
// defines it, as opposed to a static field.
func isClassLink(label string) bool {
	switch label {
	case heap.LabelLoader, heap.LabelSuperclass, heap.LabelSigners, heap.LabelProtectionDomain:
		return true
	}
	return false
}

// How the GC roots reach a node, weakest first.
const (
	reachNone   uint8 = iota // not at all: garbage that has not been collected yet
	reachWeak                // only through soft, weak, phantom or final references, or unknown
	reachStrong              // through strong references
)

// buildReach finds out what the GC roots reach. If some may be missing from the
// dump, nothing is taken for garbage.
func (g *ReferenceGraph) buildReach(rootsMissing bool) {
	g.reach = offheap.Alloc[uint8](g.arena, len(g.ids))
	tmp := g.arena.Scope()
	defer tmp.Close()
	queue := offheap.Alloc[int32](tmp, len(g.ids))
	n := 0
	add := func(i int32, how uint8) {
		if i >= 0 && g.reach[i] == reachNone {
			g.reach[i] = how
			queue[n] = i
			n++
		}
	}
	for _, i := range g.rootNodes() {
		add(i, reachStrong)
	}
	head := 0
	for ; head < n; head++ {
		i := queue[head]
		for e := g.outOff[i]; e < g.outOff[i+1]; e++ {
			if !g.edgeWeakOut(e) {
				add(g.outNode[e], reachStrong)
			}
		}
		add(g.classOf(i), reachStrong)
	}
	for i, strong := 0, head; i < n; i++ {
		v := queue[i]
		for e := g.outOff[v]; e < g.outOff[v+1]; e++ {
			if i >= strong || g.edgeWeakOut(e) {
				add(g.outNode[e], reachWeak)
			}
		}
		add(g.classOf(v), reachWeak)
	}
	if rootsMissing {
		for i := range g.reach {
			g.reach[i] = max(g.reach[i], reachWeak)
		}
	}
}

// Unreachable returns the number and shallow size of the objects that the GC
// roots don't reach, even through soft or weak references.
func (g *ReferenceGraph) Unreachable() (count, bytes int64) {
	for i, how := range g.reach {
		if how == reachNone && g.kinds[i] != heap.Static {
			count++
			bytes += g.sizes[i]
		}
	}
	return count, bytes
}

// rootNodes returns the nodes of the GC roots, in ascending order.
func (g *ReferenceGraph) rootNodes() []int32 {
	var out []int32
	add := func(id uint64) {
		if i, ok := g.nodeIndex(id); ok {
			out = append(out, i)
		}
	}
	for id := range g.roots {
		add(id)
	}
	for _, id := range g.rootIDs {
		add(id)
	}
	slices.Sort(out)
	return out
}

// pathsFromRoots finds a shortest chain of strong references from a GC root to
// each target, through classes and class loaders as well. Unlike RetentionChain
// it searches from the roots, which costs a pass over the heap but always finds
// the path if there is one. The result is parallel to targets; nil means that a
// target is unreachable.
func (g *ReferenceGraph) pathsFromRoots(targets []int32) [][]ChainStep {
	paths := make([][]ChainStep, len(targets))
	missing := make(map[int32]bool, len(targets))
	for _, t := range targets {
		missing[t] = true
	}
	tmp := g.arena.Scope()
	defer tmp.Close()
	const isRoot = 1
	from := offheap.Alloc[int32](tmp, len(g.ids)) // 0: not reached, isRoot, or 2 + the holder
	queue := offheap.Alloc[int32](tmp, len(g.ids))
	n := 0
	reach := func(i, state int32) {
		if from[i] == 0 {
			from[i] = state
			queue[n] = i
			n++
			delete(missing, i)
		}
	}
	for _, i := range g.rootNodes() {
		reach(i, isRoot)
	}
	for head := 0; head < n && len(missing) > 0; head++ {
		i := queue[head]
		for e := g.outOff[i]; e < g.outOff[i+1]; e++ {
			if j := g.outNode[e]; j >= 0 && !g.edgeWeakOut(e) {
				reach(j, i+2)
			}
		}
		if c := g.classOf(i); c >= 0 {
			reach(c, i+2)
		}
	}

	for k, t := range targets {
		if from[t] == 0 {
			continue
		}
		var path []ChainStep
		for i, child := t, int32(-1); ; i, child = from[i]-2, i {
			step := ChainStep{ObjectID: g.ids[i], ClassName: g.classNameAt(i), IsClass: g.kinds[i] == heap.Static}
			if child >= 0 {
				step.Field = heap.LabelClass
				for e := g.outOff[i]; e < g.outOff[i+1]; e++ {
					if g.outNode[e] == child && !g.edgeWeakOut(e) {
						step.Field = heap.Label(g.labels, g.outLabel[e])
						break
					}
				}
			}
			if from[i] == isRoot {
				step.IsRoot, step.RootType = true, g.RootType(g.ids[i])
				path = append(path, step)
				break
			}
			path = append(path, step)
		}
		slices.Reverse(path)
		paths[k] = path
	}
	return paths
}

// normalizeName converts internal JVM names (java/lang/String) to the dotted
// form used across the API and UI.
func normalizeName(name string) string {
	return strings.ReplaceAll(name, "/", ".")
}
