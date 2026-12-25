package parser

import (
	"strings"

	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// layoutProbe infers the object layout from object addresses. HotSpot uses
// addresses as HPROF ids and dumps the heap in address order, so the distance
// between consecutive objects is an upper bound on the first one's size, and
// equals it when the two are adjacent. A layout that makes objects larger than
// that distance is wrong; of the rest, the right one explains the most
// distances exactly.
type layoutProbe struct {
	prev      uint64
	prevSizes [len(probeLayouts)]int64
	hasPrev   bool

	pairs   int64
	tooBig  [len(probeLayouts)]int64
	exact   [len(probeLayouts)]int64
	lo, hi  uint64
	idBits  uint64 // all ids ORed together: their common alignment
	anyID   bool
	stopped bool
}

// probeLayouts starts with HotSpot's default, which wins a tie.
var probeLayouts = [...]types.HeapLayout{
	types.LayoutCompressedOops,
	types.LayoutCompactHeaders,
	types.LayoutWideOops,
	types.LayoutWideAll,
}

const (
	probeMaxPairs = 2_000_000 // plenty; stops the cost growing with the heap
	probeMinExact = 100       // exact matches needed to call a layout verified
)

// observe feeds the next object in dump order: its primitive bytes and number of
// reference slots (fields or elements).
func (l *layoutProbe) observe(id uint64, primBytes, refs int64, isArray bool) {
	if !l.anyID || id < l.lo {
		l.lo = id
	}
	if !l.anyID || id > l.hi {
		l.hi = id
	}
	l.anyID = true
	l.idBits |= id
	if l.stopped {
		return
	}
	if l.hasPrev && id > l.prev {
		gap := id - l.prev
		l.pairs++
		for i, size := range l.prevSizes {
			if uint64(size) > gap {
				l.tooBig[i]++
			} else if a := l.alignment(); (uint64(size)+a-1)&^(a-1) == gap {
				l.exact[i]++
			}
		}
		l.stopped = l.pairs >= probeMaxPairs
	}
	l.prev, l.hasPrev = id, true
	for i, layout := range probeLayouts {
		if isArray {
			l.prevSizes[i] = layout.ArraySize(1, primBytes+refs*layout.RefSize)
		} else {
			l.prevSizes[i] = layout.InstanceSize(primBytes, refs)
		}
	}
}

// alignment is the object alignment, judging by the ids so far: the largest power
// of two dividing them all.
func (l *layoutProbe) alignment() uint64 {
	bits := l.idBits | types.MaxObjectAlignment
	return max(bits&-bits, types.ObjectAlignment)
}

// reset forgets the previous object, when one had to be left out.
func (l *layoutProbe) reset() { l.hasPrev = false }

func (l *layoutProbe) best() (types.HeapLayout, bool) {
	best := -1
	for i := range probeLayouts {
		// Allow a stray contradiction: a few ids may be out of order.
		if l.tooBig[i]*1000 > l.pairs || l.exact[i] < probeMinExact {
			continue
		}
		if best < 0 || l.exact[i] > l.exact[best] {
			best = i
		}
	}
	if best < 0 {
		return types.HeapLayout{}, false
	}
	layout := probeLayouts[best]
	layout.Alignment = int64(l.alignment())
	return layout, true
}

// detectLayout picks the layout used to compute shallow sizes.
func (p *HProfParser) detectLayout() types.HeapLayout {
	for id, ci := range p.stats.Classes {
		if strings.ReplaceAll(ci.ClassName, "/", ".") == "java.lang.Object" && len(p.classFields[id]) > 0 {
			return types.LayoutAndroid // only ART gives Object fields
		}
	}
	if p.identifierSize == 4 {
		return types.Layout32Bit
	}
	if layout, ok := p.layouts.best(); ok {
		layout.Verified = true
		return layout
	}
	// Not enough evidence. HotSpot compresses references by default whenever the
	// heap fits in 32 GiB.
	if p.layouts.hi-p.layouts.lo < 32<<30 {
		return types.LayoutCompressedOops
	}
	return types.LayoutWideOops
}
