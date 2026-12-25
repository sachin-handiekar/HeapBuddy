// Package hproftest writes small, valid HPROF dumps with known contents, so
// tests can check analysis results against exact expected values.
package hproftest

import (
	"encoding/binary"

	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// HPROF value types.
const (
	Object byte = 2
	Bool   byte = 4
	Char   byte = 5
	Byte   byte = 8
	Int    byte = 10
	Long   byte = 11
)

// Field is a declared field; Value is its value when used as a static.
type Field struct {
	Name  string
	Type  byte
	Value uint64
}

// Builder accumulates a dump. Objects get consecutive addresses, spaced as a JVM
// using Layout would space them.
type Builder struct {
	IDSize int
	Layout types.HeapLayout
	Loader uint64 // defining class loader of the classes dumped from now on

	top, heap []byte
	names     map[string]uint64
	classes   map[string]class
	nextName  uint64
	nextClass uint64
	nextObj   uint64
}

type class struct {
	id     uint64
	serial uint32
	fields []Field // own, then inherited
}

// New returns a builder for a dump with the given id size and object layout.
func New(idSize int, layout types.HeapLayout) *Builder {
	return &Builder{
		IDSize: idSize, Layout: layout,
		names: map[string]uint64{}, classes: map[string]class{},
		nextName: 0x100, nextClass: 0x10000, nextObj: 0x40000000,
	}
}

func (b *Builder) id(dst []byte, v uint64) []byte {
	if b.IDSize == 4 {
		return binary.BigEndian.AppendUint32(dst, uint32(v))
	}
	return binary.BigEndian.AppendUint64(dst, v)
}

func (b *Builder) value(dst []byte, t byte, v uint64) []byte {
	switch {
	case t == Object:
		return b.id(dst, v)
	default:
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], v)
		return append(dst, buf[8-types.PrimitiveSize(t):]...)
	}
}

// Record appends a top-level record.
func (b *Builder) Record(tag byte, body []byte) {
	b.top = append(b.top, tag, 0, 0, 0, 0)
	b.top = binary.BigEndian.AppendUint32(b.top, uint32(len(body)))
	b.top = append(b.top, body...)
}

func (b *Builder) name(s string) uint64 {
	if id, ok := b.names[s]; ok {
		return id
	}
	b.nextName++
	b.names[s] = b.nextName
	b.Record(0x01, append(b.id(nil, b.nextName), s...))
	return b.nextName
}

// DeclareClass loads a class (slashed name) without dumping it yet. fields are
// its own instance fields; super must already be declared, or be "". Declaring a
// name again makes it mean the new class, as when another loader defines it.
func (b *Builder) DeclareClass(name, super string, fields ...Field) uint64 {
	b.nextClass += 0x100
	c := class{id: b.nextClass, serial: uint32(b.nextClass >> 8), fields: append(append([]Field{}, fields...), b.classes[super].fields...)}
	b.classes[name] = c
	body := binary.BigEndian.AppendUint32(nil, c.serial)
	body = b.id(body, c.id)
	body = binary.BigEndian.AppendUint32(body, 0)
	b.Record(0x02, b.id(body, b.name(name)))
	for _, f := range fields {
		b.name(f.Name)
	}
	return c.id
}

// DumpClass writes the CLASS_DUMP of a declared class.
func (b *Builder) DumpClass(name, super string, statics ...Field) {
	c := b.classes[name]
	own := c.fields[:len(c.fields)-len(b.classes[super].fields)]
	for _, f := range statics {
		b.name(f.Name)
	}
	h := b.id(append(b.heap, 0x20), c.id)
	h = binary.BigEndian.AppendUint32(h, 0)
	h = b.id(h, b.classes[super].id)
	h = b.id(h, b.Loader)
	for i := 0; i < 4; i++ {
		h = b.id(h, 0)
	}
	h = binary.BigEndian.AppendUint32(h, 0)
	h = binary.BigEndian.AppendUint16(h, 0)
	h = binary.BigEndian.AppendUint16(h, uint16(len(statics)))
	for _, f := range statics {
		h = b.value(append(b.id(h, b.names[f.Name]), f.Type), f.Type, f.Value)
	}
	h = binary.BigEndian.AppendUint16(h, uint16(len(own)))
	for _, f := range own {
		h = append(b.id(h, b.names[f.Name]), f.Type)
	}
	b.heap = h
}

// Frame writes a stack frame of a declared class and returns its id.
func (b *Builder) Frame(className, method, source string, line int32) uint64 {
	b.nextName++
	id := b.nextName
	rec := b.id(b.id(b.id(nil, id), b.name(method)), b.name("()V"))
	if source == "" {
		rec = b.id(rec, 0)
	} else {
		rec = b.id(rec, b.name(source))
	}
	rec = binary.BigEndian.AppendUint32(rec, b.classes[className].serial)
	b.Record(0x04, binary.BigEndian.AppendUint32(rec, uint32(line)))
	return id
}

// Trace writes a stack trace, innermost frame first.
func (b *Builder) Trace(serial uint32, frames ...uint64) {
	rec := binary.BigEndian.AppendUint32(nil, serial)
	rec = binary.BigEndian.AppendUint32(rec, 0)
	rec = binary.BigEndian.AppendUint32(rec, uint32(len(frames)))
	for _, f := range frames {
		rec = b.id(rec, f)
	}
	b.Record(0x05, rec)
}

// Class declares and dumps a class without statics.
func (b *Builder) Class(name, super string, fields ...Field) {
	b.DeclareClass(name, super, fields...)
	b.DumpClass(name, super)
}

func (b *Builder) alloc(size int64) uint64 {
	id := b.nextObj
	b.nextObj += uint64(size)
	return id
}

// Instance writes an object. values holds one value per field: own fields first,
// then inherited ones.
func (b *Builder) Instance(className string, values ...uint64) uint64 {
	c := b.classes[className]
	var data []byte
	var prim, refs int64
	for i, f := range c.fields {
		if f.Type == Object {
			refs++
		} else {
			prim += types.PrimitiveSize(f.Type)
		}
		data = b.value(data, f.Type, values[i])
	}
	id := b.alloc(b.Layout.InstanceSize(prim, refs))
	h := b.id(append(b.heap, 0x21), id)
	h = binary.BigEndian.AppendUint32(h, 0)
	h = b.id(h, c.id)
	h = binary.BigEndian.AppendUint32(h, uint32(len(data)))
	b.heap = append(h, data...)
	return id
}

// Array writes an object array of the named array class.
func (b *Builder) Array(className string, elems ...uint64) uint64 {
	id := b.alloc(b.Layout.ArraySize(int64(len(elems)), b.Layout.RefSize))
	h := b.id(append(b.heap, 0x22), id)
	h = binary.BigEndian.AppendUint32(h, 0)
	h = binary.BigEndian.AppendUint32(h, uint32(len(elems)))
	h = b.id(h, b.classes[className].id)
	for _, e := range elems {
		h = b.id(h, e)
	}
	b.heap = h
	return id
}

// Bytes writes a byte[].
func (b *Builder) Bytes(data []byte) uint64 {
	id := b.alloc(b.Layout.ArraySize(int64(len(data)), 1))
	h := b.id(append(b.heap, 0x23), id)
	h = binary.BigEndian.AppendUint32(h, 0)
	h = binary.BigEndian.AppendUint32(h, uint32(len(data)))
	b.heap = append(append(h, Byte), data...)
	return id
}

// Root writes a GC-root sub-record; extra is the data following the object id.
func (b *Builder) Root(tag byte, id uint64, extra ...byte) {
	b.heap = append(b.id(append(b.heap, tag), id), extra...)
}

// Raw appends bytes to the current heap segment.
func (b *Builder) Raw(data ...byte) { b.heap = append(b.heap, data...) }

// EndSegment writes what has accumulated as a HEAP_DUMP_SEGMENT.
func (b *Builder) EndSegment() {
	b.Record(0x1C, b.heap)
	b.heap = nil
}

// Timestamp is the creation time of built dumps, in Unix milliseconds.
const Timestamp = 1700000000123

// Build returns the finished dump.
func (b *Builder) Build() []byte {
	if len(b.heap) > 0 {
		b.EndSegment()
	}
	b.Record(0x2C, nil)
	out := append([]byte("JAVA PROFILE 1.0.2"), 0)
	out = binary.BigEndian.AppendUint32(out, uint32(b.IDSize))
	out = binary.BigEndian.AppendUint64(out, Timestamp)
	return append(out, b.top...)
}
