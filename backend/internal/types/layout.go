package types

// HeapLayout describes how the JVM that wrote the dump laid objects out in
// memory. HPROF records carry field values and element counts but not object
// sizes, so shallow sizes have to be reconstructed from these parameters.
type HeapLayout struct {
	Name         string
	ObjectHeader int64 // bytes before the first field
	ArrayHeader  int64 // bytes before the first element (includes the length word)
	RefSize      int64 // in-memory size of a reference (not the HPROF id size)
	Alignment    int64 // allocation granularity; 0 means ObjectAlignment
	// Verified is true when the layout was confirmed against object addresses in
	// the dump, false when it is only the most likely default.
	Verified bool
}

// ObjectAlignment is the allocation granularity of HotSpot (default) and ART.
// HotSpot's -XX:ObjectAlignmentInBytes raises it, to at most MaxObjectAlignment.
const (
	ObjectAlignment    = 8
	MaxObjectAlignment = 256
)

// Known layouts. The 64-bit HotSpot ones are told apart by the parser.
var (
	LayoutCompactHeaders = HeapLayout{Name: "64-bit, compact object headers", ObjectHeader: 8, ArrayHeader: 12, RefSize: 4}
	LayoutCompressedOops = HeapLayout{Name: "64-bit, compressed oops", ObjectHeader: 12, ArrayHeader: 16, RefSize: 4}
	LayoutWideOops       = HeapLayout{Name: "64-bit, uncompressed oops", ObjectHeader: 12, ArrayHeader: 16, RefSize: 8}
	LayoutWideAll        = HeapLayout{Name: "64-bit, uncompressed oops and class pointers", ObjectHeader: 16, ArrayHeader: 24, RefSize: 8}
	Layout32Bit          = HeapLayout{Name: "32-bit", ObjectHeader: 8, ArrayHeader: 12, RefSize: 4}
	// LayoutAndroid has no separate header: ART dumps the header words as the
	// java.lang.Object fields shadow$_klass_ and shadow$_monitor_.
	LayoutAndroid = HeapLayout{Name: "Android ART", ObjectHeader: 0, ArrayHeader: 12, RefSize: 4}
)

// OrDefault returns the compressed-oops layout for an unset layout.
func (l HeapLayout) OrDefault() HeapLayout {
	if l.RefSize == 0 {
		return LayoutCompressedOops
	}
	return l
}

func (l HeapLayout) alignUp(n int64) int64 {
	a := max(l.Alignment, ObjectAlignment)
	return (n + a - 1) &^ (a - 1)
}

// InstanceSize is the shallow size of an instance with primBytes of primitive
// fields and refs reference fields (including inherited ones).
func (l HeapLayout) InstanceSize(primBytes, refs int64) int64 {
	return l.alignUp(l.ObjectHeader + primBytes + refs*l.RefSize)
}

// ArraySize is the shallow size of an array of n elements of elemSize bytes.
func (l HeapLayout) ArraySize(n, elemSize int64) int64 {
	return l.alignUp(l.ArrayHeader + n*elemSize)
}

// PrimitiveArray is one primitive array. Primitive arrays are among the most
// numerous objects in a heap, so they are kept as small pointer-free records
// rather than as Objects.
type PrimitiveArray struct {
	ID     uint64
	Hash   uint64 // content hash, comparable only within one parse
	Length uint32
	Type   uint8 // HPROF element type
	Sparse bool  // large and mostly zero
}

// PrimitiveSize returns the element width of an HPROF primitive type, or 0 if t
// is not one.
func PrimitiveSize(t uint8) int64 {
	switch t {
	case 4, 8: // boolean, byte
		return 1
	case 5, 9: // char, short
		return 2
	case 6, 10: // float, int
		return 4
	case 7, 11: // double, long
		return 8
	}
	return 0
}

// PrimitiveArrayClassID is the synthetic class id under which arrays of an
// element type are aggregated: HPROF primitive-array records name no class. The
// ids sit at the top of the address space, where no real object can live.
func PrimitiveArrayClassID(t uint8) uint64 { return 0xFFFFFFFFFFFFFF00 | uint64(t) }
