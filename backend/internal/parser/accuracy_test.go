package parser

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"sort"
	"testing"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/hproftest"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// TestSizesMatchObjectAddresses checks shallow sizes on a real HotSpot dump
// against evidence the size computation doesn't see per object: ids are
// addresses, so no object may overlap the next, and since the heap is compacted
// nearly all should end exactly where the next begins.
func TestSizesMatchObjectAddresses(t *testing.T) {
	p, err := NewParser(sampleHPROFPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	stats, err := p.Parse()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Layout.Name != types.LayoutCompressedOops.Name || !stats.Layout.Verified {
		t.Fatalf("layout = %+v, want verified compressed oops", stats.Layout)
	}

	type obj struct {
		id   uint64
		size int64
	}
	var all []obj
	var total int64
	for _, n := range stats.Heap.Nodes {
		if n.Kind != heap.Static && n.Kind != heap.Extra {
			all = append(all, obj{n.ID, n.Size})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id < all[j].id })
	exact := 0
	for i, o := range all {
		total += o.size
		if i+1 == len(all) {
			break
		}
		gap := int64(all[i+1].id - o.id)
		if o.size > gap {
			t.Fatalf("object 0x%x: size %d overlaps the next object, %d bytes away", o.id, o.size, gap)
		}
		if o.size == gap {
			exact++
		}
	}
	if share := float64(exact) / float64(len(all)); share < 0.95 {
		t.Errorf("only %.1f%% of sizes match the distance to the next object", share*100)
	}
	if stats.TotalBytes != total {
		t.Errorf("TotalBytes = %d, objects sum to %d", stats.TotalBytes, total)
	}
	var classes int64
	for _, ci := range stats.Classes {
		classes += ci.InstanceSize + ci.ArrayBytes
	}
	if classes != total {
		t.Errorf("classes sum to %d, objects to %d", classes, total)
	}
	if v := stats.SystemProps["java.version"]; v == "" {
		t.Error("JVM version not found")
	}
}

func TestLayoutDetection(t *testing.T) {
	var layouts []types.HeapLayout
	for _, layout := range probeLayouts {
		for _, layout.Alignment = range []int64{8, 16, 32} {
			layouts = append(layouts, layout)
		}
	}
	for _, layout := range layouts {
		t.Run(fmt.Sprintf("%s/%d", layout.Name, layout.Alignment), func(t *testing.T) {
			b := hproftest.New(8, layout)
			b.Class("java/lang/Object", "")
			b.Class("app/Node", "java/lang/Object",
				hproftest.Field{Name: "a", Type: hproftest.Object},
				hproftest.Field{Name: "b", Type: hproftest.Object},
				hproftest.Field{Name: "n", Type: hproftest.Int})
			b.DeclareClass("[Lapp/Node;", "java/lang/Object")
			for i := 0; i < 300; i++ {
				n := b.Instance("app/Node", 0, 0, 1)
				b.Array("[Lapp/Node;", n, n, n)
				b.Bytes(make([]byte, i%67))
			}
			stats, err := parseBytes(t, b.Build())
			if err != nil {
				t.Fatal(err)
			}
			want := layout
			want.Verified = true
			if stats.Layout != want {
				t.Fatalf("detected %+v, want %+v", stats.Layout, want)
			}
		})
	}
}

// TestClassWithoutInstancesHasNoBytes: a class's own size must not leak into its instance
// total (it once did, so every class was counted one instance too large).
func TestClassWithoutInstancesHasNoBytes(t *testing.T) {
	b := hproftest.New(8, types.LayoutCompressedOops)
	b.Class("app/Unused", "", hproftest.Field{Name: "n", Type: hproftest.Long})
	stats, err := parseBytes(t, b.Build())
	if err != nil {
		t.Fatal(err)
	}
	for _, ci := range stats.Classes {
		if ci.InstanceSize != 0 || ci.InstanceCount != 0 {
			t.Errorf("%s: %d bytes in %d instances", ci.ClassName, ci.InstanceSize, ci.InstanceCount)
		}
	}
}

// TestAndroidDump covers what ART does differently: 4-byte ids, extra
// sub-records, header words dumped as Object fields, and instances written
// before their class.
func TestAndroidDump(t *testing.T) {
	b := hproftest.New(4, types.LayoutAndroid)
	b.DeclareClass("java/lang/Object", "",
		hproftest.Field{Name: "shadow$_klass_", Type: hproftest.Object},
		hproftest.Field{Name: "shadow$_monitor_", Type: hproftest.Int})
	b.DeclareClass("app/Holder", "java/lang/Object", hproftest.Field{Name: "data", Type: hproftest.Object})

	b.Raw(0xFE, 0, 0, 0, 'A', 0, 0, 0, 1) // HEAP_DUMP_INFO: heap id, name
	data := b.Bytes([]byte("abc"))
	holder := b.Instance("app/Holder", data, 0, 0)
	b.Root(0x89, holder)                         // interned string
	b.Root(0x8E, holder, 0, 0, 0, 1, 0, 0, 0, 2) // ART JNI monitor
	b.Root(0x8D, holder)                         // VM internal
	b.Root(0x90, data)                           // unreachable: not a root
	b.DumpClass("java/lang/Object", "")
	b.DumpClass("app/Holder", "java/lang/Object")

	stats, err := parseBytes(t, b.Build())
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Warnings) != 0 {
		t.Errorf("warnings: %v", stats.Warnings)
	}
	if stats.Layout != types.LayoutAndroid {
		t.Errorf("layout = %+v, want Android", stats.Layout)
	}
	if stats.GCRootCount != 3 || len(stats.GCRoots) != 3 || stats.GCRoots[holder] != "interned string" {
		t.Errorf("roots = %d records / %v, want 3 records for one object, and two system classes", stats.GCRootCount, stats.GCRoots)
	}
	h := stats.Heap
	o := h.Find(holder)
	if o == nil || o.Size != 16 { // klass 4 + monitor 4 + data 4, aligned
		t.Fatalf("holder = %+v, want size 16", o)
	}
	if o.Edges != 1 || h.Targets[o.First] != data || heap.Label(h.Labels, h.EdgeLabels[o.First]) != "data" {
		t.Errorf("holder = %+v, want one reference, .data -> 0x%x", o, data)
	}
}

func smallDump() *hproftest.Builder {
	b := hproftest.New(8, types.LayoutCompressedOops)
	b.Class("app/A", "", hproftest.Field{Name: "n", Type: hproftest.Int})
	for i := 0; i < 10; i++ {
		b.Instance("app/A", 1)
	}
	b.EndSegment()
	return b
}

func TestTruncatedDumpIsPartialAndSaysSo(t *testing.T) {
	b := smallDump()
	for i := 0; i < 10; i++ {
		b.Instance("app/A", 1)
	}
	full := b.Build()
	for _, cut := range []int{15, 40, 200} {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			stats, err := parseBytes(t, full[:len(full)-cut])
			if err != nil {
				t.Fatal(err)
			}
			if n := stats.ObjectCount; n < 10 || n >= 20 {
				t.Errorf("%d objects, want the readable ones (10..19)", n)
			}
			if len(stats.Warnings) != 1 {
				t.Errorf("warnings = %q, want one about truncation", stats.Warnings)
			}
		})
	}
}

// TestDamagedSegmentIsContained: an unreadable sub-record costs the rest of its
// segment, not the segments after it.
func TestDamagedSegmentIsContained(t *testing.T) {
	b := smallDump()
	b.Instance("app/A", 1)
	b.Raw(0x77, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19)
	b.EndSegment()
	b.Instance("app/A", 1)
	stats, err := parseBytes(t, b.Build())
	if err != nil {
		t.Fatal(err)
	}
	if stats.ObjectCount != 12 {
		t.Errorf("%d objects, want 12", stats.ObjectCount)
	}
	if len(stats.Warnings) != 1 {
		t.Errorf("warnings = %q, want one", stats.Warnings)
	}
}

func TestGzipDump(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(smallDump().Build())
	_ = zw.Close()
	stats, err := parseBytes(t, buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if stats.ObjectCount != 10 || len(stats.Warnings) != 0 {
		t.Errorf("%d objects, warnings %q", stats.ObjectCount, stats.Warnings)
	}
	if got := stats.CreationTime.UnixMilli(); got != hproftest.Timestamp {
		t.Errorf("creation time = %d, want %d", got, int64(hproftest.Timestamp))
	}
}

// FuzzParse feeds mutated dumps; Parse must return, whatever the input.
func FuzzParse(f *testing.F) {
	f.Add(smallDump().Build())
	f.Fuzz(func(t *testing.T, data []byte) { _, _ = parseBytes(t, data) })
}
