package analysis

import (
	"sort"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

const (
	// Groups below 1/ownerDetail of the live heap are left out of the owner tree,
	// except at the top, as are levels below maxOwnerDepth. This bounds its size.
	ownerDetail   = 1000
	maxOwnerDepth = 24
)

// Snapshot summarizes the live heap by class, for Compare. It is small enough to
// keep for every report.
//
// Owners is the dominator tree with siblings of one class merged: the top level
// says what holds the heap, and adds up to all of it; the levels below, what each
// owner holds it in. As for leak suspects, the content of a class loader that
// isn't leaked counts as top level. Objects held by one of their own class, such
// as the nodes of a linked list, are merged with it.
func (dt *DominatorTree) Snapshot(loaders []types.ClassLoaderInfo) *types.Snapshot {
	g := dt.g
	s := &types.Snapshot{Classes: make(map[string]types.ClassTotals)}

	names := make([]string, len(g.classIDs))
	name := func(i int32) string {
		c := g.classIdx[i]
		if names[c] == "" {
			names[c] = stableName(g.classNameAt(i))
		}
		return names[c]
	}
	totals := make([]types.ClassTotals, len(g.classIDs))
	for i, k := range g.kinds {
		if k != heap.Static && g.reach[i] != reachNone {
			t := &totals[g.classIdx[i]]
			t.Instances++
			t.Bytes += g.sizes[i]
			name(int32(i))
		}
	}
	for c, t := range totals {
		if t.Instances > 0 {
			sum := s.Classes[names[c]]
			sum.Instances += t.Instances
			sum.Bytes += t.Bytes
			s.Classes[names[c]] = sum
		}
	}

	healthy := make(map[int32]bool)
	for i := range loaders {
		if l, ok := dt.dtIndexOf(loaders[i].ObjectId); ok && loaders[i].Leak == "" {
			healthy[l] = true
		}
	}

	// The tree is walked level by level. level holds the objects whose children are
	// next, and groupOf the group each of them is in.
	type group struct {
		*types.Owner
		depth    int
		children map[types.OwnerKey]int32
	}
	root := &types.Owner{}
	groups := []group{{Owner: root, children: map[types.OwnerKey]int32{}}}
	tmp := g.arena.Scope()
	defer tmp.Close()
	level, next := offheap.Alloc[int32](tmp, int(dt.n)+1), offheap.Alloc[int32](tmp, int(dt.n)+1)
	groupOf := offheap.Alloc[int32](tmp, int(dt.n)+1)

	keyOf := func(i int32) types.OwnerKey {
		return types.OwnerKey{ClassName: name(i - 1), IsClass: g.kinds[i-1] == heap.Static}
	}

	// enter adds object i to the group for its class below parent, and returns it.
	enter := func(i, parent int32, bytes int64) int32 {
		key := keyOf(i)
		if parent != 0 && groups[parent].Key == key {
			groups[parent].Count++
			return parent
		}
		child, ok := groups[parent].children[key]
		if !ok {
			child = int32(len(groups))
			o := &types.Owner{Key: key}
			groups[parent].children[key] = child
			groups[parent].Children = append(groups[parent].Children, o)
			groups = append(groups, group{Owner: o, depth: groups[parent].depth + 1, children: map[types.OwnerKey]int32{}})
		}
		groups[child].Count++
		groups[child].Bytes += bytes
		return child
	}

	// above tells whether i, the dominator of a live object, leaves that object at
	// the top level. Garbage can dominate what is otherwise only softly held.
	above := func(i int32) bool {
		for i > 0 && g.reach[i-1] != reachNone {
			if !healthy[i] {
				return false
			}
			i = dt.idom[i]
		}
		return true
	}
	n := 0
	for i := int32(1); i <= dt.n; i++ {
		switch {
		case g.reach[i-1] == reachNone || !above(dt.idom[i]):
		case healthy[i] || dt.idom[i] < 0: // the latter: a softly held cycle, which isn't in the tree
			enter(i, 0, dt.shallow(i))
		default:
			groupOf[i] = enter(i, 0, dt.retained[i])
			level[n] = i
			n++
		}
	}

	least := dt.totalHeap / ownerDetail
	for n > 0 {
		m := 0
		for _, i := range level[:n] {
			p := groupOf[i]
			detailed := groups[p].Bytes >= least && groups[p].depth < maxOwnerDepth
			for _, c := range dt.childrenAt(i) {
				if !detailed && keyOf(c) != groups[p].Key {
					continue // still count the rest of a linked list
				}
				groupOf[c] = enter(c, p, dt.retained[c])
				next[m] = c
				m++
			}
		}
		level, next, n = next, level, m
	}

	var prune func(o *types.Owner)
	prune = func(o *types.Owner) {
		kept := o.Children[:0]
		for _, c := range o.Children {
			if c.Bytes >= least {
				prune(c)
				kept = append(kept, c)
			} else if o == root {
				c.Children = nil
				kept = append(kept, c)
			}
		}
		o.Children = append([]*types.Owner(nil), kept...) // drops the spare capacity
	}
	prune(root)
	s.Owners = root.Children
	return s
}

// stableName is the class name without the address that the JVM appends to the
// names of hidden classes, such as lambdas. It differs from process to process.
func stableName(name string) string {
	if i := strings.LastIndex(name, ".0x"); i > 0 {
		return name[:i]
	}
	return name
}

// growthShare is the part of an owner's growth that one group below it must
// account for to be named as the place where the growth is.
const growthShare = 0.5

// Compare returns how the live heap changed from base to current. Classes and
// owners that didn't change are left out; what grew most comes first.
func Compare(base, current *types.Snapshot) *types.HeapGrowth {
	r := &types.HeapGrowth{Owners: []types.OwnerGrowth{}, Classes: []types.ClassGrowth{}}

	names := make(map[string]bool, len(current.Classes))
	for n := range base.Classes {
		names[n] = true
	}
	for n := range current.Classes {
		names[n] = true
	}
	for n := range names {
		b, c := base.Classes[n], current.Classes[n]
		r.BaseBytes += b.Bytes
		r.CurrentBytes += c.Bytes
		r.BaseObjects += b.Instances
		r.CurrentObjects += c.Instances
		if b != c {
			r.Classes = append(r.Classes, types.ClassGrowth{
				ClassName: n, BaseInstances: b.Instances, CurrentInstances: c.Instances,
				BaseBytes: b.Bytes, CurrentBytes: c.Bytes,
			})
		}
	}
	sort.Slice(r.Classes, func(i, j int) bool {
		x, y := &r.Classes[i], &r.Classes[j]
		if a, b := x.CurrentBytes-x.BaseBytes, y.CurrentBytes-y.BaseBytes; a != b {
			return a > b
		}
		return x.ClassName < y.ClassName
	})

	for _, o := range growth(base.Owners, current.Owners) {
		if o.BaseBytes == o.CurrentBytes && o.BaseCount == o.CurrentCount {
			continue
		}
		row := types.OwnerGrowth{OwnerStep: o.OwnerStep, Path: []types.OwnerStep{}}
		for at := o; ; {
			below := growth(at.base, at.current)
			if len(below) == 0 {
				break
			}
			grew := below[0].CurrentBytes - below[0].BaseBytes
			if grew <= 0 || float64(grew) < growthShare*float64(at.CurrentBytes-at.BaseBytes) {
				break
			}
			at = below[0]
			row.Path = append(row.Path, at.OwnerStep)
		}
		r.Owners = append(r.Owners, row)
	}
	return r
}

type ownerPair struct {
	types.OwnerStep
	base, current []*types.Owner // children
}

// growth pairs up the owners of two levels, those that grew most first.
func growth(base, current []*types.Owner) []ownerPair {
	at := make(map[types.OwnerKey]int, len(current))
	out := make([]ownerPair, 0, len(current))
	pair := func(k types.OwnerKey) *ownerPair {
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, ownerPair{OwnerStep: types.OwnerStep{OwnerKey: k}})
		}
		return &out[i]
	}
	for _, o := range base {
		p := pair(o.Key)
		p.BaseBytes, p.BaseCount, p.base = o.Bytes, o.Count, o.Children
	}
	for _, o := range current {
		p := pair(o.Key)
		p.CurrentBytes, p.CurrentCount, p.current = o.Bytes, o.Count, o.Children
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := &out[i], &out[j]
		if a, b := x.CurrentBytes-x.BaseBytes, y.CurrentBytes-y.BaseBytes; a != b {
			return a > b
		}
		if x.ClassName != y.ClassName {
			return x.ClassName < y.ClassName
		}
		return !x.IsClass && y.IsClass
	})
	return out
}
