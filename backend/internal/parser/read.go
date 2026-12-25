package parser

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

var (
	// errTruncated means the file ended in the middle of a record.
	errTruncated = errors.New("dump is truncated")
	// errCorrupt means a record claims more data than its enclosing record has.
	errCorrupt = errors.New("record exceeds its enclosing record")
)

// recordReader reads big-endian values from the body of one top-level record.
// The first failure sticks and later reads return zero, so decoding code can
// read a whole sub-record and check err once. It never reads past the end of
// the record, which confines damage to the record it occurs in.
type recordReader struct {
	r      *bufio.Reader
	left   int64
	idSize int
	err    error
	buf    [8]byte
}

func (r *recordReader) take(n int) []byte {
	b := r.buf[:n]
	r.read(b)
	return b
}

// read fills b, zeroing it on failure.
func (r *recordReader) read(b []byte) {
	if r.err == nil {
		if int64(len(b)) > r.left {
			r.err = errCorrupt
		} else if n, err := io.ReadFull(r.r, b); err != nil {
			r.left -= int64(n)
			r.err = readError(err)
		} else {
			r.left -= int64(n)
			return
		}
	}
	clear(b)
}

func (r *recordReader) u1() uint8  { return r.take(1)[0] }
func (r *recordReader) u2() uint16 { return binary.BigEndian.Uint16(r.take(2)) }
func (r *recordReader) u4() uint32 { return binary.BigEndian.Uint32(r.take(4)) }
func (r *recordReader) id() uint64 { return readIDFromBytes(r.take(r.idSize), r.idSize) }

func (r *recordReader) skip(n int64) {
	if r.err != nil {
		return
	}
	if n > r.left {
		r.err = errCorrupt
		return
	}
	copied, err := io.CopyN(io.Discard, r.r, n)
	r.left -= copied
	if err != nil {
		r.err = readError(err)
	}
}

// bytes returns the next n bytes in a new slice. The bound check comes first so
// a hostile length can't drive a huge allocation.
func (r *recordReader) bytes(n int64) []byte {
	if r.err == nil && n > r.left {
		r.err = errCorrupt
	}
	if r.err != nil {
		return nil
	}
	b := make([]byte, n)
	r.read(b)
	return b
}

func readError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errTruncated
	}
	return err
}

// parseHeader reads the file header, first unwrapping gzip (as written by
// `jcmd GC.heap_dump -gz`).
func (p *HProfParser) parseHeader() error {
	if magic, _ := p.reader.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(p.reader)
		if err != nil {
			return p.newError("open gzip dump", err)
		}
		p.reader = bufio.NewReaderSize(zr, 1<<20)
	}

	version, err := p.reader.ReadSlice(0)
	if err != nil {
		return p.newError("parse header", fmt.Errorf("not an HPROF file: %w", err))
	}
	const magic = "JAVA PROFILE "
	if len(version) < len(magic) || string(version[:len(magic)]) != magic {
		return p.newError("parse header", fmt.Errorf("not an HPROF file (expected it to start with %q)", magic))
	}
	p.logDebug("Found HPROF file: %s", version[:len(version)-1])

	var rest [12]byte
	if _, err := io.ReadFull(p.reader, rest[:]); err != nil {
		return p.newError("parse header", err)
	}
	p.identifierSize = int(binary.BigEndian.Uint32(rest[:]))
	if p.identifierSize != 4 && p.identifierSize != 8 {
		return p.newError("parse header", fmt.Errorf("invalid identifier size: %d", p.identifierSize))
	}
	p.stats.Is64Bit = p.identifierSize == 8
	p.stats.CreationTime = time.UnixMilli(int64(binary.BigEndian.Uint64(rest[4:])))
	return nil
}

// Parse reads the whole dump. A truncated or partly damaged dump yields what
// could be read, with HeapStats.Warnings saying what is missing.
func (p *HProfParser) Parse() (stats *HeapStats, err error) {
	// A malformed or hostile dump can drive the parser into an out-of-range slice
	// or a bad cast; recover so a bad upload returns an error instead of crashing
	// the server process.
	arena := offheap.New(p.tempDir, p.offHeapFrom)
	p.heap = heap.NewBuilder(arena)
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*offheap.Error); ok {
				err = e
			} else {
				err = fmt.Errorf("malformed heap dump: %v", r)
			}
		}
		if err != nil {
			stats = nil
			p.heap.Discard()
		}
		// Release the parse-time state; it is no longer needed.
		p.heap, p.classFields, p.shapes, p.lastShape, p.pending = nil, nil, nil, nil, nil
		p.classSerials, p.frames, p.traces, p.threads, p.locals = nil, nil, nil, nil, nil
	}()

	p.stats = &HeapStats{
		ClassNameMap: make(map[uint64]string),
		StringMap:    make(map[uint64]string),
		SystemProps:  make(map[string]string),
		Classes:      p.heap.Heap().Classes,
		GCRoots:      p.heap.Heap().GCRoots,
	}
	p.classFields = make(map[uint64][]hprofField)
	p.classSerials = make(map[uint32]uint64)
	p.frames = make(map[uint64]stackFrame)
	p.traces = make(map[uint32][]uint64)
	p.shapes = make(map[uint64]*classShape)

	if err := p.parseHeader(); err != nil {
		return nil, fmt.Errorf("error parsing header: %w", err)
	}

	for {
		var header [9]byte // tag (u1), time offset (u4), body length (u4)
		if _, err := io.ReadFull(p.reader, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if !errors.Is(readError(err), errTruncated) {
				return nil, p.newError("read record header", err)
			}
			p.warnTruncated()
			break
		}
		tag := HProfRecordType(header[0])
		r := &recordReader{
			r:      p.reader,
			left:   int64(binary.BigEndian.Uint32(header[5:])),
			idSize: p.identifierSize,
		}
		p.logDebug("Record 0x%02x (%s), %d bytes", header[0], HProfRecordType_name[tag], r.left)

		switch tag {
		case HProfRecordType_STRING_IN_UTF8:
			if r.left-int64(p.identifierSize) > maxRecordBytes {
				return nil, p.newError("read string", fmt.Errorf("length %d exceeds cap", r.left))
			}
			id := r.id()
			if s := r.bytes(r.left); r.err == nil {
				p.stats.StringMap[id] = string(s)
				p.stats.StringCount++
				p.stats.StringBytes += int64(len(s))
			}
		case HProfRecordType_LOAD_CLASS:
			serial := r.u4()
			classID := r.id()
			r.u4() // stack trace serial number
			nameID := r.id()
			if r.err == nil {
				p.classSerials[serial] = classID
				p.loadClass(classID, p.stats.StringMap[nameID])
			}
		case HProfRecordType_STACK_FRAME:
			p.parseStackFrame(r)
		case HProfRecordType_STACK_TRACE:
			p.parseStackTrace(r)
		case HProfRecordType_HEAP_DUMP, HProfRecordType_HEAP_DUMP_SEGMENT:
			// A classic single HEAP_DUMP (0x0C) record and a HEAP_DUMP_SEGMENT
			// (0x1C) carry the same sub-records.
			p.parseHeapDump(r)
		}

		if r.err != nil && !errors.Is(r.err, errTruncated) {
			if !errors.Is(r.err, errCorrupt) {
				return nil, p.newError("read record", r.err) // I/O failure
			}
			p.warnf("A damaged record (type 0x%02x) was found; %d bytes of it were skipped, so results may be incomplete.", header[0], r.left)
			r.err = nil
		}
		r.skip(r.left)
		if r.err != nil {
			if !errors.Is(r.err, errTruncated) {
				return nil, p.newError("read record", r.err)
			}
			p.warnTruncated()
			break
		}
	}

	if len(p.stats.Classes) == 0 && len(p.stats.StringMap) == 0 {
		return nil, fmt.Errorf("no heap dump data found")
	}
	if err := p.finish(); err != nil {
		return nil, err
	}
	return p.stats, nil
}

func (p *HProfParser) warnf(format string, args ...any) {
	const maxWarnings = 20
	if len(p.stats.Warnings) < maxWarnings {
		p.stats.Warnings = append(p.stats.Warnings, fmt.Sprintf(format, args...))
	}
}

func (p *HProfParser) warnTruncated() {
	p.warnf("The dump file is truncated (the JVM may have run out of disk space, or the copy was interrupted). Results cover only the part that was read.")
}

func (p *HProfParser) loadClass(id uint64, name string) {
	if name == "" {
		return
	}
	p.stats.ClassNameMap[id] = name
	p.class(id).ClassName = name
}

// class returns the entry for a class id, creating it if needed.
func (p *HProfParser) class(id uint64) *types.ClassInfo {
	ci, ok := p.stats.Classes[id]
	if !ok {
		p.heap.Class(id)
		ci = p.stats.Classes[id]
		ci.ClassName = p.stats.ClassNameMap[id]
	}
	return ci
}
