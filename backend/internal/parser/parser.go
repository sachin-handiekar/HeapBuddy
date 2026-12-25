package parser

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"os"
	"time"
	"unicode/utf16"

	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// Record types
type HProfRecordType uint8

const (
	HProfRecordType_STRING_IN_UTF8    HProfRecordType = 0x01
	HProfRecordType_LOAD_CLASS        HProfRecordType = 0x02
	HProfRecordType_UNLOAD_CLASS      HProfRecordType = 0x03
	HProfRecordType_STACK_FRAME       HProfRecordType = 0x04
	HProfRecordType_STACK_TRACE       HProfRecordType = 0x05
	HProfRecordType_ALLOC_SITES       HProfRecordType = 0x06
	HProfRecordType_HEAP_SUMMARY      HProfRecordType = 0x07
	HProfRecordType_THREAD_OBJECT     HProfRecordType = 0x08
	HProfRecordType_START_THREAD      HProfRecordType = 0x0A
	HProfRecordType_END_THREAD        HProfRecordType = 0x0B
	HProfRecordType_HEAP_DUMP         HProfRecordType = 0x0C
	HProfRecordType_CPU_SAMPLES       HProfRecordType = 0x0D
	HProfRecordType_CONTROL_SETTINGS  HProfRecordType = 0x0E
	HProfRecordType_HEAP_DUMP_SEGMENT HProfRecordType = 0x1C
	HProfRecordType_HEAP_DUMP_END     HProfRecordType = 0x2C
	HProfRecordType_GC_ROOT_UNKNOWN   HProfRecordType = 0xFF
)

var HProfRecordType_name = map[HProfRecordType]string{
	HProfRecordType_STRING_IN_UTF8:    "STRING_IN_UTF8",
	HProfRecordType_LOAD_CLASS:        "LOAD_CLASS",
	HProfRecordType_UNLOAD_CLASS:      "UNLOAD_CLASS",
	HProfRecordType_STACK_FRAME:       "STACK_FRAME",
	HProfRecordType_STACK_TRACE:       "STACK_TRACE",
	HProfRecordType_ALLOC_SITES:       "ALLOC_SITES",
	HProfRecordType_HEAP_SUMMARY:      "HEAP_SUMMARY",
	HProfRecordType_THREAD_OBJECT:     "THREAD_OBJECT",
	HProfRecordType_START_THREAD:      "START_THREAD",
	HProfRecordType_END_THREAD:        "END_THREAD",
	HProfRecordType_HEAP_DUMP:         "HEAP_DUMP",
	HProfRecordType_CPU_SAMPLES:       "CPU_SAMPLES",
	HProfRecordType_CONTROL_SETTINGS:  "CONTROL_SETTINGS",
	HProfRecordType_HEAP_DUMP_SEGMENT: "HEAP_DUMP_SEGMENT",
	HProfRecordType_HEAP_DUMP_END:     "HEAP_DUMP_END",
	HProfRecordType_GC_ROOT_UNKNOWN:   "GC_ROOT_UNKNOWN",
}

// Value types
type HProfValueType byte

const (
	HProfValueType_OBJECT HProfValueType = 2
	HProfValueType_BOOL   HProfValueType = 4
	HProfValueType_CHAR   HProfValueType = 5
	HProfValueType_FLOAT  HProfValueType = 6
	HProfValueType_DOUBLE HProfValueType = 7
	HProfValueType_BYTE   HProfValueType = 8
	HProfValueType_SHORT  HProfValueType = 9
	HProfValueType_INT    HProfValueType = 10
	HProfValueType_LONG   HProfValueType = 11
)

// GC tags
type HProfGCTag byte

const (
	// Root record tags (0x01-0x0F)
	HProfGCTag_ROOT_JNI_GLOBAL   HProfGCTag = 0x01
	HProfGCTag_ROOT_JNI_LOCAL    HProfGCTag = 0x02
	HProfGCTag_ROOT_JAVA_FRAME   HProfGCTag = 0x03
	HProfGCTag_ROOT_NATIVE_STACK HProfGCTag = 0x04
	HProfGCTag_ROOT_STICKY_CLASS HProfGCTag = 0x05
	HProfGCTag_ROOT_THREAD_BLOCK HProfGCTag = 0x06
	HProfGCTag_ROOT_MONITOR_USED HProfGCTag = 0x07
	HProfGCTag_ROOT_THREAD_OBJ   HProfGCTag = 0x08
	HProfGCTag_ROOT_JNI_MONITOR  HProfGCTag = 0x09
	HProfGCTag_ROOT_SYSTEM_CLASS HProfGCTag = 0x0A
	HProfGCTag_ROOT_UNKNOWN      HProfGCTag = 0xFF

	// Android (ART/Dalvik) extensions, format "JAVA PROFILE 1.0.3".
	HProfGCTag_HEAP_DUMP_INFO         HProfGCTag = 0xFE
	HProfGCTag_ROOT_INTERNED_STRING   HProfGCTag = 0x89
	HProfGCTag_ROOT_FINALIZING        HProfGCTag = 0x8A
	HProfGCTag_ROOT_DEBUGGER          HProfGCTag = 0x8B
	HProfGCTag_ROOT_REFERENCE_CLEANUP HProfGCTag = 0x8C
	HProfGCTag_ROOT_VM_INTERNAL       HProfGCTag = 0x8D
	HProfGCTag_ROOT_ART_JNI_MONITOR   HProfGCTag = 0x8E
	HProfGCTag_UNREACHABLE            HProfGCTag = 0x90
	HProfGCTag_PRIMITIVE_ARRAY_NODATA HProfGCTag = 0xC3

	// Heap dump segment record tags (0x20-0x2F)
	HProfGCTag_CLASS_DUMP           HProfGCTag = 0x20
	HProfGCTag_INSTANCE_DUMP        HProfGCTag = 0x21
	HProfGCTag_OBJECT_ARRAY_DUMP    HProfGCTag = 0x22
	HProfGCTag_PRIMITIVE_ARRAY_DUMP HProfGCTag = 0x23
)

type HeapStats struct {
	ObjectCount     int64
	InstanceBytes   int64
	ArrayBytes      int64
	TotalBytes      int64
	StringCount     int64 // HPROF UTF8 string table records (internal)
	StringBytes     int64 // Bytes from HPROF UTF8 string table
	JavaStringCount int64 // Actual java.lang.String instances on the heap
	JavaStringBytes int64 // Bytes from java.lang.String instances
	ArrayCount      int64
	ClassCount      int64
	// Primitive-array waste, accumulated while reading element bytes.
	SparseArrayCount  int64 // primitive arrays that are >=90% zero bytes
	SparseArrayBytes  int64 // total shallow bytes of those sparse arrays
	HumongousCount    int64 // arrays >= humongousArrayBytes
	HumongousBytes    int64 // total bytes of those humongous arrays
	LargestArrayBytes int64 // single largest primitive array
	ClassNameMap      map[uint64]string
	StringMap         map[uint64]string // HPROF UTF8 table (class/field names)
	StringValues      map[uint64]string // java.lang.String object id -> decoded value
	SystemProps       map[string]string
	Objects           map[uint64]*types.Object
	Classes           map[uint64]*types.ClassInfo
	ClassLoaderCount  int
	Is64Bit           bool
	CreationTime      time.Time
	HeapSummary       *HeapSummary
	GCRootCount       int
	// GCRoots maps a GC-root object id to a human-readable root-type label
	// ("thread", "JNI global", "Java frame", …), used to anchor retention chains
	// at real roots.
	GCRoots map[uint64]string
	// StaticHolders models each class as a reference-graph node (keyed by class
	// id, which is itself an object id) whose edges are the class's static
	// object-typed fields. This lets retention chains reach objects held only
	// through static fields. Size is 0 so heap totals are unaffected.
	StaticHolders map[uint64]*types.Object
	// ObjectArrays holds object-array (Object[]) records as reference-graph nodes
	// (arrayId -> node with array->element edges). Kept separate from Objects so
	// the class histogram, object counts, and heap totals are unchanged; only the
	// reference graph consumes it, to let retention chains traverse collections.
	ObjectArrays map[uint64]*types.Object
	// PrimArrays lists every primitive array (byte[], int[], …).
	PrimArrays []types.PrimitiveArray
	// StringBacking maps a java.lang.String to its backing char[]/byte[].
	StringBacking map[uint64]uint64
	// CollectionSizes holds the element-count field of java.util collections.
	CollectionSizes map[uint64]int64
	// ThreadRoots lists the live threads' java.lang.Thread objects.
	ThreadRoots []uint64
	// Layout is the object layout shallow sizes were computed with.
	Layout types.HeapLayout
	// Warnings lists reasons the results may be incomplete (a truncated or
	// damaged dump). Empty for a clean parse.
	Warnings []string
}

type HeapSummary struct {
	TotalLiveBytes          uint64
	TotalLiveInstances      uint64
	TotalBytesAllocated     uint64
	TotalInstancesAllocated uint64
}

type HProfParser struct {
	reader         *bufio.Reader
	file           *os.File
	identifierSize int
	stats          *HeapStats
	debug          bool

	// Parse-time scratch state, released once parsing completes.
	classFields   map[uint64][]hprofField // class id -> its own (declared) instance fields, in dump order
	shapes        map[uint64]*classShape  // class id -> flattened fields, once the whole hierarchy is known
	pending       []pendingInstance       // instances that preceded their class dump
	arrayPayloads map[uint64]arrayPayload // byte[]/char[] object id -> raw element bytes
	stringCoder   map[uint64]int8         // String object id -> coder (0=LATIN1, 1=UTF16)
	layouts       layoutProbe
	hashSeed      maphash.Seed

	// scratch is a reusable buffer for streaming large payloads.
	scratch []byte
}

// hprofField describes a single declared instance field of a class.
type hprofField struct {
	Name string
	Type HProfValueType
}

// arrayPayload holds the raw bytes of a primitive array we may need to decode
// (byte[] and char[] are the possible backing stores of a java.lang.String).
type arrayPayload struct {
	elemType HProfValueType
	data     []byte
}

// maxStringBackingBytes caps the size of byte[]/char[] payloads retained for
// string-value resolution. Strings longer than this are not the target of
// duplicate-string analysis, and the cap bounds memory on large heaps.
const maxStringBackingBytes = 1 << 16 // 64 KiB

const (
	// sparseArrayMinBytes ignores tiny arrays when flagging sparse (mostly-zero)
	// buffers; only arrays at least this large contribute to array waste.
	sparseArrayMinBytes = 1024
	// sparseZeroNumer/sparseZeroDenom express the zero-byte fraction (>=90%) at
	// which an array is considered empty/sparse.
	sparseZeroNumer = 9
	sparseZeroDenom = 10
	// humongousArrayBytes flags an unusually large single array.
	humongousArrayBytes = 1 << 20 // 1 MiB
)

// maxRecordBytes is a sanity ceiling on a single length-prefixed allocation
// (UTF-8 string table entry). It guards against an attacker-controlled length
// driving a multi-gigabyte make(). Class/field/method names are tiny; this is a
// generous bound well above any legitimate value.
const maxRecordBytes = 64 << 20 // 64 MiB

type ParseError struct {
	Op  string
	Err error
}

func (e *ParseError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("parse error during %s", e.Op)
	}
	return fmt.Sprintf("parse error during %s: %v", e.Op, e.Err)
}

func NewParser(filename string) (*HProfParser, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, fmt.Errorf("open file: %w", err)
	}

	return &HProfParser{
		// A large read buffer keeps multi-GB sequential parses I/O-efficient
		// (far fewer syscalls than the 4 KiB default), which matters on slow or
		// network-backed storage.
		reader:         bufio.NewReaderSize(file, 1<<20),
		file:           file,
		identifierSize: 8, // Default to 8, will be updated from header
		stats:          &HeapStats{},
		hashSeed:       maphash.MakeSeed(),
		scratch:        make([]byte, 32*1024),
	}, nil
}

// primArrayClassName returns the Java class name for a primitive array type.
func primArrayClassName(t HProfValueType) string {
	switch t {
	case HProfValueType_BOOL:
		return "boolean[]"
	case HProfValueType_CHAR:
		return "char[]"
	case HProfValueType_FLOAT:
		return "float[]"
	case HProfValueType_DOUBLE:
		return "double[]"
	case HProfValueType_BYTE:
		return "byte[]"
	case HProfValueType_SHORT:
		return "short[]"
	case HProfValueType_INT:
		return "int[]"
	case HProfValueType_LONG:
		return "long[]"
	default:
		return "unknown[]"
	}
}

// zeroByte is the needle for counting zero bytes (avoids per-call allocation).
var zeroByte = []byte{0}

// recordArrayWaste classifies a primitive array by its zero-byte fraction and
// size: arrays that are mostly zero are "sparse/empty" (reclaimable capacity)
// and large single arrays are flagged humongous.
// It reports whether the array was sparse.
func (p *HProfParser) recordArrayWaste(size, zeroBytes int64) (sparse bool) {
	if size >= sparseArrayMinBytes && zeroBytes*sparseZeroDenom >= size*sparseZeroNumer {
		sparse = true
		p.stats.SparseArrayCount++
		p.stats.SparseArrayBytes += size
	}
	if size >= humongousArrayBytes {
		p.stats.HumongousCount++
		p.stats.HumongousBytes += size
	}
	if size > p.stats.LargestArrayBytes {
		p.stats.LargestArrayBytes = size
	}
	return sparse
}

func (p *HProfParser) SetDebug(debug bool) {
	p.debug = debug
}

func (p *HProfParser) Close() error {
	if p.file != nil {
		return p.file.Close()
	}
	return nil
}

func (p *HProfParser) logDebug(format string, args ...interface{}) {
	if p.debug {
		fmt.Fprintf(os.Stderr, format+"\n", args...) // stdout carries the report
	}
}

func (p *HProfParser) newError(op string, err error) error {
	return &ParseError{Op: op, Err: err}
}

// valueSize returns the in-dump byte width of an HPROF field/element value.
// Returns 0 for unrecognized types so callers can stop decoding safely.
func (p *HProfParser) valueSize(t HProfValueType) int {
	switch t {
	case HProfValueType_OBJECT:
		return p.identifierSize
	case HProfValueType_BOOL, HProfValueType_BYTE:
		return 1
	case HProfValueType_CHAR, HProfValueType_SHORT:
		return 2
	case HProfValueType_FLOAT, HProfValueType_INT:
		return 4
	case HProfValueType_DOUBLE, HProfValueType_LONG:
		return 8
	default:
		return 0
	}
}

// readIDFromBytes decodes a big-endian object identifier from a byte slice.
func readIDFromBytes(b []byte, idSize int) uint64 {
	switch idSize {
	case 4:
		return uint64(binary.BigEndian.Uint32(b))
	case 8:
		return binary.BigEndian.Uint64(b)
	default:
		return 0
	}
}

// resolveStringValues decodes the value of every java.lang.String instance
// from its backing array and populates stats.StringValues. Parse-time scratch
// buffers are released afterwards to reclaim memory before analysis.
func (p *HProfParser) resolveStringValues() {
	for objID, arrID := range p.stats.StringBacking {
		payload, ok := p.arrayPayloads[arrID]
		if !ok {
			continue // backing array was too large to retain, or absent
		}
		coder, ok := p.stringCoder[objID]
		if !ok {
			coder = -1
		}
		p.stats.StringValues[objID] = decodeStringBytes(payload, coder)
	}

	// Release scratch state — it is large and no longer needed.
	p.arrayPayloads = nil
	p.classFields = nil
	p.shapes = nil
	p.stringCoder = nil
}

// decodeStringBytes turns a String's backing array into a Go string.
//
//   - char[] (pre-JDK 9): UTF-16, big-endian (the HPROF writer emits char
//     elements big-endian).
//   - byte[] (JDK 9+ compact strings): coder 0 = LATIN1 (one byte per char),
//     coder 1 = UTF-16. The byte order of UTF-16 byte[] is architecture
//     dependent and not recorded in the dump; little-endian (x86/ARM, the
//     overwhelming majority of dumps) is assumed.
func decodeStringBytes(payload arrayPayload, coder int8) string {
	b := payload.data
	if payload.elemType == HProfValueType_CHAR {
		return decodeUTF16(b, true)
	}
	// byte[] backing store
	if coder == 1 {
		return decodeUTF16(b, false)
	}
	// LATIN1: each byte is a code point in U+0000..U+00FF.
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}
	return string(runes)
}

// decodeUTF16 decodes 2-byte UTF-16 code units (bigEndian selects byte order).
func decodeUTF16(b []byte, bigEndian bool) string {
	n := len(b) / 2
	units := make([]uint16, n)
	for i := 0; i < n; i++ {
		if bigEndian {
			units[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		} else {
			units[i] = uint16(b[2*i+1])<<8 | uint16(b[2*i])
		}
	}
	return string(utf16.Decode(units))
}
