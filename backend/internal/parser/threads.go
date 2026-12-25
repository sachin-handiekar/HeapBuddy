package parser

import (
	"slices"
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
)

// stackFrame is a STACK_FRAME record. Names are resolved only for the frames of
// live threads.
type stackFrame struct {
	method, source uint64 // name ids
	class          uint32 // class serial number
	line           int32
}

// threadRoot is a ROOT_THREAD_OBJ sub-record.
type threadRoot struct {
	id            uint64
	serial, trace uint32
}

// localRoot is a ROOT_JAVA_FRAME or ROOT_JNI_LOCAL sub-record.
type localRoot struct {
	id     uint64
	thread uint32
	frame  int32 // index into the thread's stack, or -1
	label  string
}

func (p *HProfParser) parseStackFrame(r *recordReader) {
	id := r.id()
	f := stackFrame{method: r.id()}
	r.id() // method signature
	f.source = r.id()
	f.class = r.u4()
	f.line = int32(r.u4())
	if r.err == nil {
		p.frames[id] = f
	}
}

func (p *HProfParser) parseStackTrace(r *recordReader) {
	serial := r.u4()
	r.u4() // thread serial number
	n := int64(r.u4())
	if r.err == nil && n*int64(p.identifierSize) > r.left {
		r.err = errCorrupt
	}
	if r.err != nil {
		return
	}
	frames := make([]uint64, n)
	for i := range frames {
		frames[i] = r.id()
	}
	if r.err == nil {
		p.traces[serial] = frames
	}
}

// addThreads assembles the live threads. What a stack refers to is alive because
// of the thread, so local variables become references from their thread rather
// than GC roots; the thread's retained size then includes them.
func (p *HProfParser) addThreads() []heap.Thread {
	threads := make([]heap.Thread, 0, len(p.threads))
	bySerial := make(map[uint32]int, len(p.threads))
	for _, t := range p.threads {
		if _, ok := bySerial[t.serial]; ok {
			continue
		}
		bySerial[t.serial] = len(threads)
		p.stats.ThreadRoots = append(p.stats.ThreadRoots, t.id)
		th := heap.Thread{ID: t.id}
		for _, id := range p.traces[t.trace] {
			f, ok := p.frames[id]
			if !ok {
				f.line = -1
			}
			th.Frames = append(th.Frames, heap.Frame{
				ClassName: orUnknown(strings.ReplaceAll(p.stats.ClassNameMap[p.classSerials[f.class]], "/", ".")),
				Method:    orUnknown(p.stats.StringMap[f.method]),
				Source:    p.stats.StringMap[f.source],
				Line:      f.line,
			})
		}
		threads = append(threads, th)
	}

	for _, l := range p.locals {
		i, ok := bySerial[l.thread]
		if !ok {
			p.addRoot(l.id, l.label)
			continue
		}
		locals := &threads[i].Locals
		if l.frame >= 0 && int(l.frame) < len(threads[i].Frames) {
			locals = &threads[i].Frames[l.frame].Locals
		}
		*locals = append(*locals, l.id)
	}
	for i := range threads {
		t := &threads[i]
		n := heap.Node{ID: t.ID, Kind: heap.Extra, First: p.heap.NextEdge()}
		add := func(locals []uint64, label string) []uint64 {
			slices.Sort(locals)
			locals = slices.Compact(locals)
			for _, id := range locals {
				p.heap.Edge(id, p.heap.Label(label))
			}
			return locals
		}
		for j := range t.Frames {
			f := &t.Frames[j]
			if len(f.Locals) > 0 {
				f.Locals = add(f.Locals, heap.LabelLocalIn(f))
			}
		}
		if len(t.Locals) > 0 {
			t.Locals = add(t.Locals, heap.LabelLocal)
		}
		if n.Edges = uint32(p.heap.NextEdge() - n.First); n.Edges > 0 {
			p.heap.Node(n)
		}
	}
	return threads
}

// addDefinedClasses adds references from class loaders to their classes. The JVM
// keeps a loader's classes alive as long as the loader; the ClassLoader object
// itself lists them only in part (no array classes) or, on Android, not at all.
func (p *HProfParser) addDefinedClasses() {
	byLoader := make(map[uint64][]uint64)
	for id := range p.classFields {
		if loader := p.class(id).LoaderClass; loader != 0 {
			byLoader[loader] = append(byLoader[loader], id)
		}
	}
	label := p.heap.Label(heap.LabelDefines)
	for loader, classes := range byLoader {
		slices.Sort(classes)
		p.heap.Node(heap.Node{ID: loader, Kind: heap.Extra, First: p.heap.NextEdge(), Edges: uint32(len(classes))})
		for _, id := range classes {
			p.heap.Edge(id, label)
		}
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func (p *HProfParser) addRoot(id uint64, label string) {
	if _, seen := p.stats.GCRoots[id]; !seen {
		p.stats.GCRoots[id] = label
	}
}

// addImplicitRoots marks what the JVM keeps alive without a root record of its
// own, or whose holder is missing from the dump.
func (p *HProfParser) addImplicitRoots(h *heap.Heap) {
	for id := range p.classFields {
		if h.Classes[id].LoaderClass == 0 {
			p.addRoot(id, "system class") // the boot loader never unloads classes
		}
	}
	for _, t := range h.Threads {
		if h.Find(t.ID) != nil {
			continue
		}
		for _, id := range t.Locals {
			p.addRoot(id, "Java frame")
		}
		for _, f := range t.Frames {
			for _, id := range f.Locals {
				p.addRoot(id, "Java frame")
			}
		}
	}
}
