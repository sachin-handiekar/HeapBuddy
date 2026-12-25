package hproftest

import (
	"slices"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// HeapObject is an object of a hand-written Heap.
type HeapObject struct {
	ObjectId   uint64
	ClassId    uint64
	Size       int64
	References []types.Reference
}

// Heap describes a small heap literally, for tests that need no dump.
type Heap struct {
	Objects       map[uint64]*HeapObject
	ArrayObjects  map[uint64]*HeapObject
	StaticHolders map[uint64]*HeapObject // keyed by class id
	GCRoots       map[uint64]string
	Strings       map[uint64]string // values of the java.lang.String objects
	Classes       map[uint64]types.ClassInfo
}

// Build converts the description to a parsed heap.
func (d *Heap) Build() *heap.Heap {
	b := heap.NewBuilder(nil)
	h := b.Heap()
	for _, id := range sortedKeys(d.Classes) {
		ci := d.Classes[id]
		h.Classes[id] = &ci
		b.Class(id)
	}
	for kind, objects := range []map[uint64]*HeapObject{heap.Instance: d.Objects, heap.Array: d.ArrayObjects, heap.Static: d.StaticHolders} {
		for _, id := range sortedKeys(objects) {
			o := objects[id]
			n := heap.Node{
				ID: id, Kind: heap.Kind(kind), Class: b.Class(o.ClassId), Size: o.Size,
				First: b.NextEdge(), Edges: uint32(len(o.References)),
			}
			for _, r := range o.References {
				b.Edge(r.TargetId, b.Label(r.RefType))
			}
			b.Node(n)
		}
	}
	for id, label := range d.GCRoots {
		h.GCRoots[id] = label
	}
	h.Strings = d.Strings
	h, err := b.Finish()
	if err != nil {
		panic(err)
	}
	return h
}

func sortedKeys[V any](m map[uint64]V) []uint64 {
	keys := make([]uint64, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
