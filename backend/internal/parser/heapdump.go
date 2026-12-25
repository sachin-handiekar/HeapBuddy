package parser

import (
	"bytes"
	"encoding/binary"
	"hash/maphash"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// parseHeapDump reads the sub-records of a HEAP_DUMP or HEAP_DUMP_SEGMENT.
// Sub-records carry no length, so after a bad one there is no way to find the
// next: r.err is left set and the caller skips the rest of the segment.
func (p *HProfParser) parseHeapDump(r *recordReader) {
	for r.left > 0 && r.err == nil {
		tag := HProfGCTag(r.u1())
		switch tag {
		case HProfGCTag_CLASS_DUMP:
			p.parseClassDump(r)
		case HProfGCTag_INSTANCE_DUMP:
			p.parseInstanceDump(r)
		case HProfGCTag_OBJECT_ARRAY_DUMP:
			p.parseObjectArrayDump(r)
		case HProfGCTag_PRIMITIVE_ARRAY_DUMP:
			p.parsePrimitiveArrayDump(r, true)
		case HProfGCTag_PRIMITIVE_ARRAY_NODATA:
			p.parsePrimitiveArrayDump(r, false)
		case HProfGCTag_HEAP_DUMP_INFO:
			r.u4() // heap type (app, image, zygote)
			r.id() // heap name
		case HProfGCTag_UNREACHABLE:
			r.id() // explicitly not a root
		default:
			name, trailing, ok := rootInfo(tag, p.identifierSize)
			if !ok {
				p.logDebug("Unknown heap sub-record 0x%02x, %d bytes left", tag, r.left)
				r.err = errCorrupt
				return
			}
			id := r.id()
			switch tag {
			case HProfGCTag_ROOT_THREAD_OBJ:
				t := threadRoot{id: id, serial: r.u4(), trace: r.u4()}
				if r.err == nil {
					p.threads = append(p.threads, t)
				}
			case HProfGCTag_ROOT_JAVA_FRAME, HProfGCTag_ROOT_JNI_LOCAL:
				l := localRoot{id: id, thread: r.u4(), frame: int32(r.u4()), label: name}
				if r.err == nil {
					// Not a root of its own, but held by its thread: see addThreads.
					p.locals = append(p.locals, l)
					p.stats.GCRootCount++
				}
				continue
			default:
				r.skip(int64(trailing))
			}
			if r.err != nil {
				return
			}
			p.stats.GCRootCount++
			p.addRoot(id, name)
		}
	}
}

// rootInfo returns a GC-root sub-record's display label and the number of bytes
// that follow its object id. ok is false if tag is not a GC root.
func rootInfo(tag HProfGCTag, idSize int) (name string, trailing int, ok bool) {
	switch tag {
	case HProfGCTag_ROOT_UNKNOWN:
		return "GC root", 0, true
	case HProfGCTag_ROOT_JNI_GLOBAL:
		return "JNI global", idSize, true // JNI global ref id
	case HProfGCTag_ROOT_JNI_LOCAL:
		return "JNI local", 8, true // thread serial (u4) + frame number (u4)
	case HProfGCTag_ROOT_JAVA_FRAME:
		return "Java frame", 8, true
	case HProfGCTag_ROOT_NATIVE_STACK:
		return "native stack", 4, true // thread serial (u4)
	case HProfGCTag_ROOT_STICKY_CLASS:
		return "sticky class", 0, true
	case HProfGCTag_ROOT_THREAD_BLOCK:
		return "thread block", 4, true
	case HProfGCTag_ROOT_MONITOR_USED:
		return "monitor", 0, true
	case HProfGCTag_ROOT_THREAD_OBJ:
		return "thread", 8, true // thread serial (u4) + stack-trace serial (u4)
	case HProfGCTag_ROOT_JNI_MONITOR, HProfGCTag_ROOT_ART_JNI_MONITOR:
		return "JNI monitor", 8, true
	case HProfGCTag_ROOT_SYSTEM_CLASS:
		return "system class", 0, true
	case HProfGCTag_ROOT_INTERNED_STRING:
		return "interned string", 0, true
	case HProfGCTag_ROOT_FINALIZING:
		return "finalizing", 0, true
	case HProfGCTag_ROOT_DEBUGGER:
		return "debugger", 0, true
	case HProfGCTag_ROOT_REFERENCE_CLEANUP:
		return "reference cleanup", 0, true
	case HProfGCTag_ROOT_VM_INTERNAL:
		return "VM internal", 0, true
	}
	return "", 0, false
}

func (p *HProfParser) parseClassDump(r *recordReader) {
	classID := r.id()
	r.u4() // stack trace serial number
	superID := r.id()
	loaderID := r.id()
	signersID := r.id()
	domainID := r.id()
	// Two reserved ids and the instance size, which is not used: JVMs disagree on
	// whether it is the in-memory size.
	r.skip(int64(2*p.identifierSize) + 4)

	for n := r.u2(); n > 0 && r.err == nil; n-- { // constant pool
		r.u2()
		p.skipValue(r)
	}

	firstStatic := p.heap.NextEdge()
	for n := r.u2(); n > 0 && r.err == nil; n-- {
		nameID := r.id()
		t := HProfValueType(r.u1())
		if t != HProfValueType_OBJECT {
			p.skipTyped(r, t)
			continue
		}
		if target := r.id(); target != 0 {
			p.heap.Edge(target, p.heap.Label(p.stats.StringMap[nameID]))
		}
	}

	count := r.u2()
	fields := make([]hprofField, 0, count)
	for ; count > 0 && r.err == nil; count-- {
		nameID := r.id()
		t := HProfValueType(r.u1())
		if r.err == nil && p.valueSize(t) == 0 {
			r.err = errCorrupt
		}
		fields = append(fields, hprofField{Name: p.stats.StringMap[nameID], Type: t})
	}
	if r.err != nil {
		return
	}

	// Field-value blocks in INSTANCE_DUMP records are laid out in this same
	// declared order (this class first, then each superclass), so retain it.
	p.classFields[classID] = fields
	ci := p.class(classID)
	ci.SuperClassId = superID
	ci.LoaderClass = loaderID
	delete(p.shapes, classID)
	p.lastShape = nil
	for _, e := range [...]struct {
		target uint64
		label  string
	}{
		{loaderID, heap.LabelLoader}, {superID, heap.LabelSuperclass},
		{signersID, heap.LabelSigners}, {domainID, heap.LabelProtectionDomain},
	} {
		if e.target != 0 {
			p.heap.Edge(e.target, p.heap.Label(e.label))
		}
	}
	p.heap.Node(heap.Node{ // size 0: the class's own memory isn't counted
		ID: classID, Kind: heap.Static, Class: p.heap.Class(classID),
		First: firstStatic, Edges: uint32(p.heap.NextEdge() - firstStatic),
	})
}

func (p *HProfParser) skipValue(r *recordReader) { p.skipTyped(r, HProfValueType(r.u1())) }

func (p *HProfParser) skipTyped(r *recordReader, t HProfValueType) {
	n := p.valueSize(t)
	if n == 0 && r.err == nil {
		r.err = errCorrupt // unknown type: its width, and so the next field, is unknown
	}
	r.skip(int64(n))
}

// classShape says where in an INSTANCE_DUMP's field block the values the analysis
// needs are. The block holds the class's own fields, then each superclass's.
type classShape struct {
	class    int32
	refs     []refField
	isString bool
	coder    int // offset of a String's coder field, or -1
	count    int // offset of a java.util collection's element count, or -1
	countLen int
}

type refField struct {
	off     int
	label   int32
	backing bool // a String's value field
}

// collectionSizeFields names the field holding the element count, for the
// collection classes whose fill ratio is analyzed. Subclasses inherit it.
var collectionSizeFields = map[string]string{
	"java.util.ArrayList":                    "size",
	"java.util.Vector":                       "elementCount",
	"java.util.PriorityQueue":                "size",
	"java.util.HashMap":                      "size",
	"java.util.Hashtable":                    "count",
	"java.util.concurrent.ConcurrentHashMap": "baseCount",
}

// shape returns the shape of a class. complete is false while a class in the
// hierarchy has not been dumped yet.
func (p *HProfParser) shape(classID uint64) (s *classShape, complete bool) {
	if p.lastShape != nil && p.lastClass == classID {
		return p.lastShape, true // objects of one class often come in a row
	}
	if s, ok := p.shapes[classID]; ok {
		p.lastClass, p.lastShape = classID, s
		return s, true
	}
	s = &classShape{class: p.heap.Class(classID), coder: -1, count: -1}
	countField := ""
	off := 0
	const maxDepth = 1000 // guards against a cycle in a corrupt hierarchy
	depth := 0
	for id := classID; id != 0 && depth < maxDepth; depth++ {
		fields, ok := p.classFields[id]
		if !ok {
			return s, false
		}
		ci := p.class(id)
		name := strings.ReplaceAll(ci.ClassName, "/", ".")
		s.isString = s.isString || name == "java.lang.String"
		if countField == "" {
			countField = collectionSizeFields[name]
		}
		for _, f := range fields {
			size := p.valueSize(f.Type)
			switch {
			case f.Type == HProfValueType_OBJECT:
				s.refs = append(s.refs, refField{off, p.heap.Label(f.Name), s.isString && f.Name == "value"})
			case s.isString && f.Name == "coder" && f.Type == HProfValueType_BYTE:
				s.coder = off
			case countField != "" && f.Name == countField && (f.Type == HProfValueType_INT || f.Type == HProfValueType_LONG):
				// The collection's own field, not a subclass's namesake: that one
				// comes before countField is known.
				s.count, s.countLen = off, size
			}
			off += size
		}
		id = ci.SuperClassId
	}
	p.shapes[classID] = s
	return s, true
}

// pendingInstance is an instance read before its class was dumped. HotSpot
// writes classes first; Android interleaves them.
type pendingInstance struct {
	id, classID uint64
	data        []byte
}

func (p *HProfParser) parseInstanceDump(r *recordReader) {
	id := r.id()
	r.u4() // stack trace serial number
	classID := r.id()
	n := int64(r.u4())

	shape, complete := p.shape(classID)
	if !complete {
		if data := r.bytes(n); r.err == nil {
			p.pending = append(p.pending, pendingInstance{id, classID, data})
			p.layouts.reset()
		}
		return
	}

	// The field block is decoded immediately, so small ones share a buffer.
	var data []byte
	if n <= int64(len(p.scratch)) {
		data = p.scratch[:n]
		r.read(data)
	} else {
		data = r.bytes(n)
	}
	if r.err != nil {
		return
	}
	p.addInstance(id, shape, data)
	refs := int64(len(shape.refs))
	p.layouts.observe(id, n-refs*int64(p.identifierSize), refs, false)
}

// addInstance records an instance and its object references. Until finish
// computes the shallow size, Size holds the size of the field block.
func (p *HProfParser) addInstance(id uint64, shape *classShape, data []byte) {
	n := heap.Node{
		ID: id, Kind: heap.Instance, Class: shape.class,
		First: p.heap.NextEdge(), Size: int64(len(data)),
	}
	for _, f := range shape.refs {
		if f.off+p.identifierSize > len(data) {
			break
		}
		target := readIDFromBytes(data[f.off:], p.identifierSize)
		if target == 0 {
			continue
		}
		p.heap.Edge(target, f.label)
		if f.backing {
			n.Aux = target
			n.Flags |= heap.HasAux
		}
	}
	if shape.coder >= 0 && shape.coder < len(data) && data[shape.coder] == 1 {
		n.Flags |= heap.UTF16
	}
	if shape.count >= 0 && shape.count+shape.countLen <= len(data) {
		v := data[shape.count:]
		if shape.countLen == 4 {
			n.Aux = uint64(int64(int32(binary.BigEndian.Uint32(v))))
		} else {
			n.Aux = binary.BigEndian.Uint64(v)
		}
		n.Flags |= heap.HasAux
	}
	n.Edges = uint32(p.heap.NextEdge() - n.First)
	p.heap.Node(n)
}

func (p *HProfParser) parseObjectArrayDump(r *recordReader) {
	id := r.id()
	r.u4() // stack trace serial number
	length := int64(r.u4())
	classID := r.id()
	idSize := int64(p.identifierSize)
	if r.err == nil && (length*idSize > r.left || length > 1<<31-1) {
		r.err = errCorrupt
	}
	if r.err != nil {
		return
	}

	first := p.heap.NextEdge()
	perChunk := int64(len(p.scratch)) / idSize
	for i := int64(0); i < length; {
		n := min(perChunk, length-i)
		chunk := p.scratch[:n*idSize]
		r.read(chunk)
		if r.err != nil {
			return
		}
		for ; len(chunk) > 0; chunk, i = chunk[idSize:], i+1 {
			if target := readIDFromBytes(chunk, p.identifierSize); target != 0 {
				p.heap.Edge(target, heap.ElementLabel(i))
			}
		}
	}
	p.heap.Node(heap.Node{
		ID: id, Kind: heap.Array, Class: p.heap.Class(classID), Length: uint32(length),
		First: first, Edges: uint32(p.heap.NextEdge() - first),
	})
	p.layouts.observe(id, 0, length, true)
}

func (p *HProfParser) parsePrimitiveArrayDump(r *recordReader, hasData bool) {
	id := r.id()
	r.u4() // stack trace serial number
	length := r.u4()
	t := HProfValueType(r.u1())
	elemSize := types.PrimitiveSize(uint8(t))
	if elemSize == 0 && r.err == nil {
		r.err = errCorrupt
	}
	if r.err != nil {
		return
	}
	size := int64(length) * elemSize
	arr := heap.Node{
		ID: id, Kind: heap.Primitive, Class: p.primitiveClass(t), Length: length, Elem: uint8(t),
		First: -1, Flags: heap.HasAux,
	}

	if !hasData {
		arr.Aux = id // unknown content: equal to nothing else
	} else {
		// Possibly the backing store of a java.lang.String; keep the content so
		// the value can be resolved later.
		keep := (t == HProfValueType_BYTE || t == HProfValueType_CHAR) && size <= maxStringBackingBytes
		if keep {
			arr.First = p.heap.NextPayload()
		}
		var h maphash.Hash
		h.SetSeed(p.hashSeed)
		var zeros int64
		for left := size; left > 0; {
			chunk := p.scratch[:min(left, int64(len(p.scratch)))]
			r.read(chunk)
			if r.err != nil {
				return
			}
			_, _ = h.Write(chunk)
			if size >= sparseArrayMinBytes {
				zeros += int64(bytes.Count(chunk, zeroByte))
			}
			if keep {
				p.heap.Content(chunk)
			}
			left -= int64(len(chunk))
		}
		arr.Aux = h.Sum64()
		if p.recordArrayWaste(size, zeros) {
			arr.Flags |= heap.Sparse
		}
	}
	p.heap.Node(arr)
	p.layouts.observe(id, size, 0, true)
}

// primitiveClass returns the index of a primitive array's synthetic class.
func (p *HProfParser) primitiveClass(t HProfValueType) int32 {
	id := types.PrimitiveArrayClassID(uint8(t))
	if ci := p.class(id); ci.ClassName == "" {
		ci.ClassName = primArrayClassName(t)
	}
	return p.heap.Class(id)
}

// finish runs once the whole dump has been read: it decodes instances that
// preceded their class, and derives shallow sizes and totals.
func (p *HProfParser) finish() error {
	s := p.stats
	incomplete := 0
	for _, pi := range p.pending {
		shape, complete := p.shape(pi.classID)
		if !complete {
			incomplete++
		}
		p.addInstance(pi.id, shape, pi.data)
	}
	p.pending = nil
	if incomplete > 0 {
		p.warnf("%d objects belong to classes missing from the dump; their references could not be followed.", incomplete)
	}

	threads := p.addThreads()
	p.addDefinedClasses()
	s.Layout = p.detectLayout()
	h, err := p.heap.Finish()
	if err != nil {
		return err
	}
	h.Layout = s.Layout
	h.Threads = threads
	h.Incomplete = len(s.Warnings) > 0
	p.addImplicitRoots(h)
	s.Heap = h
	p.computeSizes(h)
	p.findJVMVersion(h)

	s.HeapSummary = &HeapSummary{
		TotalLiveBytes:          uint64(s.TotalBytes),
		TotalLiveInstances:      uint64(s.ObjectCount),
		TotalBytesAllocated:     uint64(s.TotalBytes),
		TotalInstancesAllocated: uint64(s.ObjectCount),
	}
	return nil
}

// computeSizes sets every object's shallow size and the per-class and overall
// totals, so that they agree by construction.
func (p *HProfParser) computeSizes(h *heap.Heap) {
	s := p.stats
	classes := make([]*types.ClassInfo, len(h.ClassIDs))
	refs := make([]int64, len(h.ClassIDs))
	for i, id := range h.ClassIDs {
		classes[i] = h.Classes[id]
		if shape, ok := p.shapes[id]; ok {
			refs[i] = int64(len(shape.refs))
		}
	}
	for i := range h.Nodes {
		n := &h.Nodes[i]
		ci := classes[n.Class]
		switch n.Kind {
		case heap.Static, heap.Extra:
			continue
		case heap.Instance:
			n.Size = s.Layout.InstanceSize(n.Size-refs[n.Class]*int64(p.identifierSize), refs[n.Class])
			ci.InstanceSize += n.Size
			s.InstanceBytes += n.Size
		default:
			elemSize := s.Layout.RefSize
			if n.Kind == heap.Primitive {
				elemSize = types.PrimitiveSize(n.Elem)
			}
			n.Size = s.Layout.ArraySize(int64(n.Length), elemSize)
			ci.IsArray = true
			ci.ArrayBytes += n.Size
			s.ArrayBytes += n.Size
			s.ArrayCount++
		}
		ci.InstanceCount++
		s.ObjectCount++
	}
	s.TotalBytes = s.InstanceBytes + s.ArrayBytes
	s.ClassCount = int64(len(s.Classes))
	for _, ci := range s.Classes {
		switch {
		case strings.ReplaceAll(ci.ClassName, "/", ".") == "java.lang.String":
			s.JavaStringCount += int64(ci.InstanceCount)
			s.JavaStringBytes += ci.InstanceSize
		case strings.HasSuffix(ci.ClassName, "ClassLoader"):
			s.ClassLoaderCount++
		}
	}
}

// findJVMVersion reads the version constants the JDK keeps in static fields.
func (p *HProfParser) findJVMVersion(h *heap.Heap) {
	for id, ci := range h.Classes {
		if ci.ClassName != "java/lang/VersionProps" && ci.ClassName != "sun/misc/Version" {
			continue
		}
		holder := h.Find(id)
		if holder == nil || holder.Kind != heap.Static {
			continue
		}
		for e := holder.First; e < holder.First+int64(holder.Edges); e++ {
			key := ""
			switch heap.Label(h.Labels, h.EdgeLabels[e]) {
			case "java_version":
				key = "java.version"
			case "java_runtime_version":
				key = "java.runtime.version"
			default:
				continue
			}
			if v, ok := h.StringValue(h.Targets[e]); ok {
				p.stats.SystemProps[key] = v
			}
		}
	}
}
