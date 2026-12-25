package parser

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"strings"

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
			r.skip(int64(trailing))
			if r.err != nil {
				return
			}
			p.stats.GCRootCount++
			if _, seen := p.stats.GCRoots[id]; !seen {
				p.stats.GCRoots[id] = name
			}
			if tag == HProfGCTag_ROOT_THREAD_OBJ {
				p.stats.ThreadRoots = append(p.stats.ThreadRoots, id)
			}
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
	// Signers, protection domain, two reserved ids, and the instance size. The
	// last is not used: JVMs disagree on whether it is the in-memory size.
	r.skip(int64(4*p.identifierSize) + 4)

	for n := r.u2(); n > 0 && r.err == nil; n-- { // constant pool
		r.u2()
		p.skipValue(r)
	}

	var statics []types.Reference
	for n := r.u2(); n > 0 && r.err == nil; n-- {
		nameID := r.id()
		t := HProfValueType(r.u1())
		if t != HProfValueType_OBJECT {
			p.skipTyped(r, t)
			continue
		}
		if target := r.id(); target != 0 {
			statics = append(statics, types.Reference{
				SourceId: classID, TargetId: target, RefType: p.stats.StringMap[nameID],
			})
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
	if len(statics) > 0 {
		p.stats.StaticHolders[classID] = &types.Object{
			ObjectId:   classID,
			ClassId:    classID,
			Size:       0, // synthetic node; the class's own memory isn't counted here
			References: statics,
		}
	}
}

func (p *HProfParser) skipValue(r *recordReader) { p.skipTyped(r, HProfValueType(r.u1())) }

func (p *HProfParser) skipTyped(r *recordReader, t HProfValueType) {
	n := p.valueSize(t)
	if n == 0 && r.err == nil {
		r.err = errCorrupt // unknown type: its width, and so the next field, is unknown
	}
	r.skip(int64(n))
}

// classShape is a class's instance fields with the inherited ones appended, in
// the order their values appear in an INSTANCE_DUMP.
type classShape struct {
	fields    []hprofField
	refs      int64
	isString  bool
	sizeField string // element-count field, for java.util collections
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

// shape returns the flattened fields of a class. complete is false while a class
// in the hierarchy has not been dumped yet.
func (p *HProfParser) shape(classID uint64) (s *classShape, complete bool) {
	if s, ok := p.shapes[classID]; ok {
		return s, true
	}
	s = &classShape{}
	const maxDepth = 1000 // guards against a cycle in a corrupt hierarchy
	depth := 0
	for id := classID; id != 0 && depth < maxDepth; depth++ {
		fields, ok := p.classFields[id]
		if !ok {
			return s, false
		}
		s.fields = append(s.fields, fields...)
		ci := p.class(id)
		name := strings.ReplaceAll(ci.ClassName, "/", ".")
		s.isString = s.isString || name == "java.lang.String"
		if s.sizeField == "" {
			s.sizeField = collectionSizeFields[name]
		}
		id = ci.SuperClassId
	}
	for _, f := range s.fields {
		if f.Type == HProfValueType_OBJECT {
			s.refs++
		}
	}
	p.shapes[classID] = s
	return s, true
}

// pendingInstance is an instance read before its class was dumped. HotSpot
// writes classes first; Android interleaves them.
type pendingInstance struct {
	obj  *types.Object
	data []byte
}

func (p *HProfParser) parseInstanceDump(r *recordReader) {
	id := r.id()
	r.u4() // stack trace serial number
	classID := r.id()
	n := int64(r.u4())
	obj := &types.Object{ObjectId: id, ClassId: classID}

	shape, complete := p.shape(classID)
	if !complete {
		if data := r.bytes(n); r.err == nil {
			p.stats.Objects[id] = obj
			p.pending = append(p.pending, pendingInstance{obj, data})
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
	p.stats.Objects[id] = obj
	p.decodeInstance(obj, shape, data)
	p.layouts.observe(id, n-shape.refs*int64(p.identifierSize), shape.refs, false)
}

// decodeInstance records an instance's object references, plus the few primitive
// fields the analysis needs. Until finish computes the shallow size, obj.Size
// holds the size of the field block.
func (p *HProfParser) decodeInstance(obj *types.Object, shape *classShape, data []byte) {
	obj.Size = int64(len(data))
	if shape.isString {
		p.stringCoder[obj.ObjectId] = 0 // LATIN1, unless a coder field says otherwise
	}
	off := 0
	for _, f := range shape.fields {
		size := p.valueSize(f.Type)
		if off+size > len(data) {
			return
		}
		v := data[off : off+size]
		off += size
		switch {
		case f.Type == HProfValueType_OBJECT:
			target := readIDFromBytes(v, p.identifierSize)
			if target == 0 {
				continue
			}
			if obj.References == nil {
				obj.References = make([]types.Reference, 0, shape.refs)
			}
			obj.References = append(obj.References, types.Reference{
				SourceId: obj.ObjectId, TargetId: target, RefType: f.Name,
			})
			if shape.isString && f.Name == "value" {
				p.stats.StringBacking[obj.ObjectId] = target
			}
		case shape.isString && f.Name == "coder" && f.Type == HProfValueType_BYTE:
			p.stringCoder[obj.ObjectId] = int8(v[0])
		case shape.sizeField != "" && f.Name == shape.sizeField:
			// The last match is the one declared furthest up, i.e. the
			// collection's own field rather than a subclass's namesake.
			switch f.Type {
			case HProfValueType_INT:
				p.stats.CollectionSizes[obj.ObjectId] = int64(int32(binary.BigEndian.Uint32(v)))
			case HProfValueType_LONG:
				p.stats.CollectionSizes[obj.ObjectId] = int64(binary.BigEndian.Uint64(v))
			}
		}
	}
}

// maxElementLabels bounds the shared table of "[i]" edge labels. Elements past
// it keep their edge, and so count fully toward retained sizes, but share one
// label.
const maxElementLabels = 1 << 16

var elementLabels = func() []string {
	labels := make([]string, maxElementLabels)
	for i := range labels {
		labels[i] = fmt.Sprintf("[%d]", i)
	}
	return labels
}()

func elementLabel(i int64) string {
	if i < maxElementLabels {
		return elementLabels[i]
	}
	return "[65536+]"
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

	var refs []types.Reference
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
				refs = append(refs, types.Reference{SourceId: id, TargetId: target, RefType: elementLabel(i)})
			}
		}
	}
	p.stats.ObjectArrays[id] = &types.Object{
		ObjectId: id, ClassId: classID, Length: int32(length), References: refs,
	}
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
	arr := types.PrimitiveArray{ID: id, Length: length, Type: uint8(t)}

	switch {
	case !hasData:
		arr.Hash = id // unknown content: equal to nothing else
	case (t == HProfValueType_BYTE || t == HProfValueType_CHAR) && size <= maxStringBackingBytes:
		// Possibly the backing store of a java.lang.String; keep the content so
		// the value can be resolved later.
		data := r.bytes(size)
		if r.err != nil {
			return
		}
		arr.Hash = maphash.Bytes(p.hashSeed, data)
		var zeros int64
		if size >= sparseArrayMinBytes {
			zeros = int64(bytes.Count(data, zeroByte))
		}
		arr.Sparse = p.recordArrayWaste(size, zeros)
		p.arrayPayloads[id] = arrayPayload{elemType: t, data: data}
	default:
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
			left -= int64(len(chunk))
		}
		arr.Hash = h.Sum64()
		arr.Sparse = p.recordArrayWaste(size, zeros)
	}
	p.stats.PrimArrays = append(p.stats.PrimArrays, arr)
	p.layouts.observe(id, size, 0, true)
}

// finish runs once the whole dump has been read: it decodes instances that
// preceded their class, resolves strings, and derives shallow sizes and totals.
func (p *HProfParser) finish() {
	s := p.stats
	incomplete := 0
	for _, pi := range p.pending {
		shape, complete := p.shape(pi.obj.ClassId)
		if !complete {
			incomplete++
		}
		p.decodeInstance(pi.obj, shape, pi.data)
	}
	p.pending = nil
	if incomplete > 0 {
		p.warnf("%d objects belong to classes missing from the dump; their references could not be followed.", incomplete)
	}

	s.Layout = p.detectLayout()
	p.computeSizes()
	p.resolveStringValues()
	p.findJVMVersion()

	for _, id := range s.ThreadRoots {
		if o, ok := s.Objects[id]; ok {
			o.IsThread = true
		}
	}
	s.HeapSummary = &HeapSummary{
		TotalLiveBytes:          uint64(s.TotalBytes),
		TotalLiveInstances:      uint64(s.ObjectCount),
		TotalBytesAllocated:     uint64(s.TotalBytes),
		TotalInstancesAllocated: uint64(s.ObjectCount),
	}
}

// computeSizes sets every object's shallow size and the per-class and overall
// totals, so that they agree by construction.
func (p *HProfParser) computeSizes() {
	s := p.stats
	for _, o := range s.Objects {
		var refs int64
		if shape, ok := p.shapes[o.ClassId]; ok {
			refs = shape.refs
		}
		o.Size = s.Layout.InstanceSize(o.Size-refs*int64(p.identifierSize), refs)
		ci := p.class(o.ClassId)
		ci.InstanceCount++
		ci.InstanceSize += o.Size
		s.InstanceBytes += o.Size
	}
	for _, o := range s.ObjectArrays {
		o.Size = s.Layout.ArraySize(int64(o.Length), s.Layout.RefSize)
		ci := p.class(o.ClassId)
		ci.IsArray = true
		ci.InstanceCount++
		ci.ArrayBytes += o.Size
		s.ArrayBytes += o.Size
	}
	for _, a := range s.PrimArrays {
		size := s.Layout.ArraySize(int64(a.Length), types.PrimitiveSize(a.Type))
		ci := p.class(types.PrimitiveArrayClassID(a.Type))
		if !ci.IsArray {
			ci.IsArray = true
			ci.ClassName = primArrayClassName(HProfValueType(a.Type))
		}
		ci.InstanceCount++
		ci.ArrayBytes += size
		s.ArrayBytes += size
	}
	s.ArrayCount = int64(len(s.ObjectArrays) + len(s.PrimArrays))
	s.ObjectCount = int64(len(s.Objects)) + s.ArrayCount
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
func (p *HProfParser) findJVMVersion() {
	for id, holder := range p.stats.StaticHolders {
		switch p.class(id).ClassName {
		case "java/lang/VersionProps", "sun/misc/Version":
		default:
			continue
		}
		for _, ref := range holder.References {
			v, ok := p.stats.StringValues[ref.TargetId]
			switch {
			case !ok:
			case ref.RefType == "java_version":
				p.stats.SystemProps["java.version"] = v
			case ref.RefType == "java_runtime_version":
				p.stats.SystemProps["java.runtime.version"] = v
			}
		}
	}
}
