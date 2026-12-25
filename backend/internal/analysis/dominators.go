package analysis

import (
	"slices"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
)

// DominatorTree is the dominator tree of the heap object graph, rooted at a
// virtual super-root (index 0) that points to every GC root and every object
// with no incoming reference (a de-facto root: garbage not yet collected, or
// something held only by soft or weak references). It yields each object's
// retained size: the total shallow size of everything it dominates, i.e. what
// would be freed if that object were collected.
//
// Built with an iterative Lengauer–Tarjan (simple link/eval with path
// compression), which is near-linear and avoids recursion so very deep heaps
// don't overflow the stack. Objects unreachable from any root get no dominator
// and are omitted from the tree.
type DominatorTree struct {
	g         *ReferenceGraph
	totalHeap int64

	// Dominator-tree indices are 1..n, where index i corresponds to graph node
	// i-1; index 0 is the virtual super-root. The dense node table lives on the
	// reference graph, so the tree reuses it (binary search id->index) instead of
	// keeping its own id<->index maps.
	n        int32   // number of real nodes (== graph node count)
	idom     []int32 // idx -> immediate-dominator idx (-1 if unreachable)
	childOff []int32 // idx -> [start,end) into childIdx
	childIdx []int32 // dominator-tree children, sorted by retained desc
	retained []int64 // idx -> retained size

	arena *offheap.Arena // owns the arrays above
}

// NewDominatorTree computes the dominator tree over g. It panics with an
// *offheap.Error if storage runs out. totalHeap is used to
// derive each node's percentage of the heap.
func NewDominatorTree(g *ReferenceGraph, totalHeap int64) *DominatorTree {
	dt := &DominatorTree{g: g, totalHeap: totalHeap, arena: g.arena.Scope()}
	dt.build()
	return dt
}

// Close releases the tree's arrays without waiting for the garbage collector.
func (dt *DominatorTree) Close() { dt.arena.Close() }

func (dt *DominatorTree) build() {
	g := dt.g
	tmp := g.arena.Scope()
	defer tmp.Close()
	ints := func(a *offheap.Arena, n int32) []int32 { return offheap.Alloc[int32](a, int(n)) }

	// 1. Node set: the graph already holds a dense, id-sorted node table covering
	//    every instance, object array, and static holder. Dominator index i maps
	//    to graph node i-1; index 0 is the virtual root.
	gn := int32(len(g.ids))
	dt.n = gn
	n := gn + 1

	// 2. Roots. The virtual root points at all GC roots and de-facto roots (nodes
	//    with no strong incoming node-edge — an object held only through
	//    soft/weak/phantom referents is not retained by its holder, so it hangs
	//    off the virtual root and its own subtree is still sized). All other
	//    edges are read straight from the graph's adjacency arrays; referent
	//    edges don't retain and are skipped, which keeps a cache's Reference
	//    objects from appearing to dominate every cached value.
	isRoot := offheap.Alloc[bool](tmp, int(n))
	gcRoots := g.rootNodes()
	for _, i := range gcRoots {
		isRoot[i+1] = true
	}
	offheap.Parallel(int(gn), 1<<14, func(from, to int) {
		for i := from; i < to; i++ {
			if !isRoot[i+1] && !g.stronglyHeld(int32(i)) {
				isRoot[i+1] = true
			}
		}
	})

	// 3. Iterative DFS from the root, assigning preorder numbers (semi[v] starts
	//    as v's own dfnum, per Lengauer–Tarjan) and DFS-tree parents. The parents
	//    double as the stack, so only a per-vertex edge cursor is needed.
	semi := ints(tmp, n)
	parent := ints(tmp, n)
	vertexAt := ints(tmp, n) // dfnum -> vertex
	label := ints(tmp, n)
	cursor := label // edges already followed; label is not in use yet
	for i := range semi {
		semi[i] = -1 // unvisited
	}
	parent[0] = -1
	semi[0] = 0
	dfnum := int32(1)
	visit := func(r int32) {
		if semi[r] != -1 {
			return
		}
		semi[r], vertexAt[dfnum], parent[r] = dfnum, r, 0
		dfnum++
		for v := r; v != 0; {
			e := g.outOff[v-1] + int64(cursor[v])
			if e > g.outOff[v] {
				v = parent[v]
				continue
			}
			cursor[v]++
			var w int32
			if e == g.outOff[v] { // after its fields, an object's class
				w = g.classOf(v-1) + 1
			} else if w = g.outNode[e] + 1; g.edgeWeakOut(e) {
				continue
			}
			if w <= 0 || semi[w] != -1 {
				continue
			}
			semi[w], vertexAt[dfnum], parent[w] = dfnum, w, v
			dfnum++
			v = w
		}
	}
	// What the GC roots reach comes first. A reference to it from anything else
	// (garbage, or an object only softly held) keeps nothing alive, so it must not
	// cost the real owner its credit; step 4 ignores such references.
	for _, i := range gcRoots {
		visit(i + 1)
	}
	live := offheap.Alloc[bool](tmp, int(n))
	for i := int32(1); i < dfnum; i++ {
		live[vertexAt[i]] = true
	}
	for r := int32(1); r < n; r++ {
		if isRoot[r] {
			visit(r)
		}
	}
	// A loader and its classes hold each other, so if what holds them is missing
	// (a truncated dump) they are a cycle nothing leads to. Count them anyway.
	for _, l := range g.classLoaders() {
		if l >= 0 && semi[l+1] == -1 {
			isRoot[l+1] = true
			visit(l + 1)
		}
	}

	// 4. Lengauer–Tarjan main loop. Buckets are intrusive linked lists, since each
	//    vertex is in at most one.
	dt.idom = ints(dt.arena, n)
	ancestor := ints(tmp, n)
	bucketHead := ints(tmp, n)
	bucketNext := ints(tmp, n)
	var path []int32 // reused by compress
	for v := int32(0); v < n; v++ {
		dt.idom[v] = -1
		ancestor[v] = -1
		label[v] = v
		bucketHead[v] = -1
	}

	for i := dfnum - 1; i >= 1; i-- {
		w := vertexAt[i]
		pred := func(v int32) {
			if semi[v] == -1 {
				return // an unreachable predecessor
			}
			if live[w] && !live[v] {
				return
			}
			u := eval(v, ancestor, label, semi, &path)
			if semi[u] < semi[w] {
				semi[w] = semi[u]
			}
		}
		if isRoot[w] {
			semi[w] = 0 // the virtual root is a predecessor; none can beat it
		} else {
			for e := g.inOff[w-1]; e < g.inOff[w]; e++ {
				if !g.edgeWeakIn(e) {
					pred(g.inSrc[e] + 1)
				}
			}
			for _, i := range g.instances(w - 1) {
				pred(i + 1)
			}
		}
		s := vertexAt[semi[w]]
		bucketNext[w] = bucketHead[s]
		bucketHead[s] = w
		ancestor[w] = parent[w] // LINK(parent[w], w)

		pw := parent[w]
		for v := bucketHead[pw]; v != -1; v = bucketNext[v] {
			u := eval(v, ancestor, label, semi, &path)
			if semi[u] < semi[v] {
				dt.idom[v] = u
			} else {
				dt.idom[v] = pw
			}
		}
		bucketHead[pw] = -1
	}
	for i := int32(1); i < dfnum; i++ {
		w := vertexAt[i]
		if dt.idom[w] != vertexAt[semi[w]] {
			dt.idom[w] = dt.idom[dt.idom[w]]
		}
	}

	// 5. Dominator-tree children (as one flat array), retained sizes, and sorted
	//    siblings.
	dt.childOff = ints(dt.arena, n+1)
	for i := int32(1); i < dfnum; i++ {
		dt.childOff[dt.idom[vertexAt[i]]+1]++
	}
	for v := int32(0); v < n; v++ {
		dt.childOff[v+1] += dt.childOff[v]
	}
	dt.childIdx = ints(dt.arena, dfnum-1)
	next := bucketNext // no longer in use
	copy(next, dt.childOff[:n])
	for i := int32(1); i < dfnum; i++ {
		w := vertexAt[i]
		d := dt.idom[w]
		dt.childIdx[next[d]] = w
		next[d]++
	}

	dt.retained = offheap.Alloc[int64](dt.arena, int(n))
	for i := int32(0); i < dfnum; i++ {
		w := vertexAt[i]
		dt.retained[w] = dt.shallow(w)
	}
	// idom[w] always has a smaller dfnum than w, so processing in decreasing
	// dfnum order accumulates each subtree's retained size into its dominator.
	for i := dfnum - 1; i >= 1; i-- {
		w := vertexAt[i]
		dt.retained[dt.idom[w]] += dt.retained[w]
	}

	offheap.Parallel(int(n), 1<<14, func(from, to int) {
		for v := from; v < to; v++ {
			dt.sortByRetainedDesc(dt.childrenAt(int32(v)))
		}
	})
}

// childrenAt returns the dominator-tree children of an index, largest first.
func (dt *DominatorTree) childrenAt(i int32) []int32 {
	return dt.childIdx[dt.childOff[i]:dt.childOff[i+1]]
}

// eval returns the vertex with the minimum-semi label on the path from v to the
// root of its link-tree, compressing the path as it goes. Iterative to bound
// stack depth.
func eval(v int32, ancestor, label, semi []int32, path *[]int32) int32 {
	if ancestor[v] == -1 {
		return label[v]
	}
	compress(v, ancestor, label, semi, path)
	return label[v]
}

func compress(v int32, ancestor, label, semi []int32, buf *[]int32) {
	path := (*buf)[:0]
	for ancestor[ancestor[v]] != -1 {
		path = append(path, v)
		v = ancestor[v]
	}
	for i := len(path) - 1; i >= 0; i-- {
		w := path[i]
		if semi[label[ancestor[w]]] < semi[label[w]] {
			label[w] = label[ancestor[w]]
		}
		ancestor[w] = ancestor[ancestor[w]]
	}
	*buf = path
}

func (dt *DominatorTree) shallow(idx int32) int64 {
	if idx == 0 {
		return 0 // virtual root
	}
	return dt.g.sizes[idx-1]
}

// dtIndexOf maps an object id to its dominator-tree index (graph index + 1), or
// (0,false) if it is not a node.
func (dt *DominatorTree) dtIndexOf(id uint64) (int32, bool) {
	gi, ok := dt.g.nodeIndex(id)
	if !ok {
		return 0, false
	}
	return gi + 1, true
}

func (dt *DominatorTree) sortByRetainedDesc(idxs []int32) {
	slices.SortFunc(idxs, func(a, b int32) int {
		if ra, rb := dt.retained[a], dt.retained[b]; ra > rb {
			return -1
		} else if ra < rb {
			return 1
		}
		return int(a) - int(b)
	})
}

// Roots returns the object ids directly dominated by the virtual root (the heap's
// top-level retainers), ordered by retained size descending.
func (dt *DominatorTree) Roots() []uint64 { return dt.toIDs(dt.childrenAt(0)) }

// Children returns the object ids immediately dominated by id, ordered by
// retained size descending. Returns nil for an unknown or leaf object.
func (dt *DominatorTree) Children(id uint64) []uint64 {
	i, ok := dt.dtIndexOf(id)
	if !ok || dt.idom[i] == -1 {
		return nil
	}
	return dt.toIDs(dt.childrenAt(i))
}

// Retained returns id's retained size (0 if unknown/unreachable).
func (dt *DominatorTree) Retained(id uint64) int64 {
	if i, ok := dt.dtIndexOf(id); ok {
		return dt.retained[i]
	}
	return 0
}

// Shallow returns id's shallow size (0 if unknown).
func (dt *DominatorTree) Shallow(id uint64) int64 {
	if i, ok := dt.dtIndexOf(id); ok {
		return dt.shallow(i)
	}
	return 0
}

// ClassName returns id's dotted class name (delegates to the reference graph).
func (dt *DominatorTree) ClassName(id uint64) string { return dt.g.ClassName(id) }

// ChildCount returns how many objects id immediately dominates.
func (dt *DominatorTree) ChildCount(id uint64) int {
	i, ok := dt.dtIndexOf(id)
	if !ok || dt.idom[i] == -1 {
		return 0
	}
	return len(dt.childrenAt(i))
}

// PercentOfHeap returns id's retained size as a percentage of the total heap.
func (dt *DominatorTree) PercentOfHeap(id uint64) float64 {
	if dt.totalHeap <= 0 {
		return 0
	}
	return float64(dt.Retained(id)) / float64(dt.totalHeap) * 100
}

// RetainedByClass returns the true retained size per class (dotted name): the
// size of the heap that would be freed if every instance of the class were
// removed. It equals the sum of dominator-subtree retained sizes of the class's
// "top-level" instances (those not dominated by another instance of the same
// class); because such subtrees are disjoint in the dominator tree, summing is
// exact. Synthetic class nodes (static-field holders) are not counted as
// instances but are still descended through.
func (dt *DominatorTree) RetainedByClass() map[string]int64 {
	g := dt.g
	out := make(map[string]int64)
	active := make([]int32, len(g.classIDs)) // instances of a class on the current path
	tmp := g.arena.Scope()
	defer tmp.Close()
	cursor := offheap.Alloc[int32](tmp, int(dt.n)+1) // children already visited

	// The virtual root (0) and static holders are descended through but not
	// counted as instances.
	counts := func(i int32) bool { return i != 0 && g.kinds[i-1] != heap.Static }
	for i := int32(0); i >= 0; {
		if cursor[i] == 0 && counts(i) {
			c := g.classIdx[i-1]
			if active[c] == 0 { // top-level instance of its class
				out[g.classNameAt(i-1)] += dt.retained[i]
			}
			active[c]++
		}
		if kids := dt.childrenAt(i); int(cursor[i]) < len(kids) {
			next := kids[cursor[i]]
			cursor[i]++
			if dt.childOff[next] == dt.childOff[next+1] { // a leaf, by far the most common
				if counts(next) && active[g.classIdx[next-1]] == 0 {
					out[g.classNameAt(next-1)] += dt.retained[next]
				}
				continue
			}
			i = next
			continue
		}
		if counts(i) {
			active[g.classIdx[i-1]]--
		}
		i = dt.idom[i] // -1 above the virtual root
	}
	return out
}

func (dt *DominatorTree) toIDs(idxs []int32) []uint64 {
	out := make([]uint64, len(idxs))
	for i, x := range idxs {
		out[i] = dt.g.ids[x-1] // dt index -> graph node index
	}
	return out
}
