// Package heap holds a parsed heap dump as flat, pointer-free tables that can
// live off the Go heap (see offheap), so its size is bounded by disk, not RAM.
package heap

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"unicode/utf16"

	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// Kind tells the node populations apart. If ids collide, the lowest kind
// provides the node's class and size.
type Kind = uint8

const (
	Instance  Kind = iota // a regular instance
	Array                 // an object array
	Static                // a class: its static fields, loader and superclass
	Primitive             // a primitive array
	Extra                 // not an object: further edges of the node with the same id
)

// Node flags.
const (
	HasAux uint8 = 1 << iota // Aux is known
	Sparse                   // a large, mostly zero primitive array
	UTF16                    // a String whose byte[] holds UTF-16
)

// Node is one object.
type Node struct {
	ID uint64
	// Aux depends on the object: a String's backing array id, a java.util
	// collection's element count, or a primitive array's content hash (comparable
	// only within one parse).
	Aux    uint64
	First  int64  // index of its first edge; for a primitive array, its content's offset in Payload or -1
	Size   int64  // shallow size
	Edges  uint32 // number of edges, at First
	Length uint32 // element count, for arrays
	Class  int32  // index into Heap.ClassIDs
	Kind   Kind
	Elem   uint8 // HPROF element type, for primitive arrays
	Flags  uint8
}

// Heap is a parsed heap dump. Everything from Nodes to Payload is released once
// the reference graph has been built.
type Heap struct {
	Nodes      []Node   // sorted by (ID, Kind), without duplicates
	Targets    []uint64 // per edge: id of the referenced object
	EdgeLabels []int32  // per edge: see Label
	Payload    []byte   // contents of the primitive arrays that may back a String

	Labels   []string // field names
	ClassIDs []uint64 // class index -> class id
	Classes  map[uint64]*types.ClassInfo
	GCRoots  map[uint64]string // object id -> root type
	Threads  []Thread
	Layout   types.HeapLayout

	// Incomplete is set if part of the dump could not be read. GC roots may be
	// among what is missing, so an object they don't reach needn't be garbage.
	Incomplete bool

	// Strings gives String values directly, for heaps built without backing
	// arrays.
	Strings map[uint64]string

	// Primitive-array waste, computed while reading element bytes.
	SparseArrayCount  int64
	SparseArrayBytes  int64
	HumongousCount    int64
	HumongousBytes    int64
	LargestArrayBytes int64

	arena *offheap.Arena
}

// Thread is a live thread and its stack at the time of the dump.
type Thread struct {
	ID     uint64   // its java.lang.Thread object
	Frames []Frame  // innermost first
	Locals []uint64 // local references that belong to no known frame
}

// Frame is one stack frame.
type Frame struct {
	ClassName string // dotted
	Method    string
	Source    string // file name, or ""
	Line      int32  // <= 0: unknown (-1), compiled (-2) or native (-3) method
	Locals    []uint64
}

// Labels of the edges that aren't fields.
const (
	LabelClass            = "<class>"
	LabelLoader           = "<class loader>"
	LabelSuperclass       = "<superclass>"
	LabelDefines          = "<defined class>" // from a loader to its classes
	LabelSigners          = "<signers>"
	LabelProtectionDomain = "<protection domain>"
	LabelLocal            = "<local variable>"
)

// LabelLocalIn labels the edge from a thread to a local variable.
func LabelLocalIn(f *Frame) string { return "<local in " + f.ClassName + "." + f.Method + ">" }

// Arena returns a new arena with the heap's storage settings.
func (h *Heap) Arena() *offheap.Arena { return h.arena.Scope() }

// Release frees the per-object tables.
func (h *Heap) Release() {
	h.Nodes, h.Targets, h.EdgeLabels, h.Payload = nil, nil, nil, nil
	h.arena.Close()
}

// Find returns the first node with the given id, or nil.
func (h *Heap) Find(id uint64) *Node {
	i := sort.Search(len(h.Nodes), func(k int) bool { return h.Nodes[k].ID >= id })
	if i < len(h.Nodes) && h.Nodes[i].ID == id {
		return &h.Nodes[i]
	}
	return nil
}

// StringValue decodes a java.lang.String. It is not ok if the backing array is
// missing or was too large to keep.
func (h *Heap) StringValue(id uint64) (string, bool) {
	if v, ok := h.Strings[id]; ok {
		return v, true
	}
	s := h.Find(id)
	if s == nil || s.Kind != Instance || s.Flags&HasAux == 0 {
		return "", false
	}
	data, enc, ok := h.StringBytes(s, h.Find(s.Aux))
	if !ok {
		return "", false
	}
	return Decode(data, enc), true
}

// StringBytes returns the content of String s given its backing array.
func (h *Heap) StringBytes(s, backing *Node) ([]byte, Encoding, bool) {
	if backing == nil || backing.Kind != Primitive || backing.First < 0 {
		return nil, 0, false
	}
	enc := Latin1
	switch {
	case backing.Elem == 5: // char[]
		enc = UTF16BE
	case s.Flags&UTF16 != 0:
		enc = UTF16LE
	}
	n := int64(backing.Length) * types.PrimitiveSize(backing.Elem)
	return h.Payload[backing.First : backing.First+n], enc, true
}

// Encoding is how a String's characters are stored.
type Encoding uint8

const (
	Latin1  Encoding = iota
	UTF16LE          // byte[] of JDK 9+; its byte order is the machine's, assumed little-endian
	UTF16BE          // char[]: HPROF writes elements big-endian
	UTF8
)

// Decode converts a String's content to a Go string.
func Decode(b []byte, enc Encoding) string {
	switch enc {
	case UTF8:
		return string(b)
	case Latin1:
		ascii := true
		for _, c := range b {
			ascii = ascii && c < 0x80
		}
		if ascii {
			return string(b)
		}
		runes := make([]rune, len(b))
		for i, c := range b {
			runes[i] = rune(c)
		}
		return string(runes)
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		if enc == UTF16BE {
			units[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		} else {
			units[i] = uint16(b[2*i+1])<<8 | uint16(b[2*i])
		}
	}
	return string(utf16.Decode(units))
}

// Label renders an edge label: a field name, or "[i]" for an array element.
func Label(labels []string, l int32) string {
	if l < 0 {
		return fmt.Sprintf("[%d]", ^l)
	}
	return labels[l]
}

// ElementLabel is the label of array element i.
func ElementLabel(i int64) int32 { return ^int32(i) }

// Builder accumulates a Heap in any order.
type Builder struct {
	h        *Heap
	nodes    *offheap.Spool[Node]
	targets  *offheap.Spool[uint64]
	labels   *offheap.Spool[int32]
	payload  *offheap.Spool[byte]
	labelIdx map[string]int32
	classIdx map[uint64]int32
}

// NewBuilder returns a builder that keeps its tables in arena, which may be nil.
func NewBuilder(arena *offheap.Arena) *Builder {
	return &Builder{
		h: &Heap{
			Classes: make(map[uint64]*types.ClassInfo),
			GCRoots: make(map[uint64]string),
			arena:   arena,
		},
		nodes:    offheap.NewSpool[Node](arena),
		targets:  offheap.NewSpool[uint64](arena),
		labels:   offheap.NewSpool[int32](arena),
		payload:  offheap.NewSpool[byte](arena),
		labelIdx: make(map[string]int32),
		classIdx: make(map[uint64]int32),
	}
}

// Heap gives access to the tables that are filled in directly. The per-object
// ones are empty until Finish.
func (b *Builder) Heap() *Heap { return b.h }

// Class returns the index of a class, adding it if needed.
func (b *Builder) Class(id uint64) int32 {
	i, ok := b.classIdx[id]
	if !ok {
		i = int32(len(b.h.ClassIDs))
		b.classIdx[id] = i
		b.h.ClassIDs = append(b.h.ClassIDs, id)
		if b.h.Classes[id] == nil {
			b.h.Classes[id] = &types.ClassInfo{ClassId: id}
		}
	}
	return i
}

// Label returns the index of a field name.
func (b *Builder) Label(name string) int32 {
	i, ok := b.labelIdx[name]
	if !ok {
		i = int32(len(b.h.Labels))
		b.labelIdx[name] = i
		b.h.Labels = append(b.h.Labels, name)
	}
	return i
}

// NextEdge and NextPayload are where the next Edge or Content call will write.
func (b *Builder) NextEdge() int64    { return int64(b.targets.Len()) }
func (b *Builder) NextPayload() int64 { return int64(b.payload.Len()) }

// Edge appends an edge; a node's edges must be appended consecutively.
func (b *Builder) Edge(target uint64, label int32) {
	b.targets.Append(target)
	b.labels.Append(label)
}

// Content appends primitive-array content.
func (b *Builder) Content(data []byte) { b.payload.AppendSlice(data) }

// Node appends a node.
func (b *Builder) Node(n Node) { b.nodes.Append(n) }

var errTooManyObjects = errors.New("the dump has more than 2 billion objects")

// Finish sorts the nodes and returns the heap. If an id occurs twice within one
// kind, the later node replaces the earlier one.
func (b *Builder) Finish() (*Heap, error) {
	h := b.h
	h.Nodes = b.nodes.Finish()
	h.Targets = b.targets.Finish()
	h.EdgeLabels = b.labels.Finish()
	h.Payload = b.payload.Finish()
	if len(h.Nodes) >= math.MaxInt32-1 {
		return nil, errTooManyObjects
	}
	offheap.Sort(h.arena, h.Nodes, func(x, y *Node) bool {
		if x.ID != y.ID {
			return x.ID < y.ID
		}
		return x.Kind < y.Kind
	})
	n := 0
	for i := range h.Nodes {
		sameID := n > 0 && h.Nodes[i].ID == h.Nodes[n-1].ID
		if h.Nodes[i].Kind == Extra {
			if !sameID {
				continue // its object is missing from the dump
			}
		} else if sameID && h.Nodes[i].Kind == h.Nodes[n-1].Kind {
			n--
		}
		if n != i { // don't dirty pages for nothing
			h.Nodes[n] = h.Nodes[i]
		}
		n++
	}
	h.Nodes = h.Nodes[:n]
	return h, nil
}

// Discard frees everything, when Finish won't be called or failed.
func (b *Builder) Discard() {
	b.nodes.Discard()
	b.targets.Discard()
	b.labels.Discard()
	b.payload.Discard()
	b.h.Release()
}
