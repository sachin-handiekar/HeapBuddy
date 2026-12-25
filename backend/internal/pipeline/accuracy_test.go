package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sachin-handiekar/HeapBuddy/internal/hproftest"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

func ref(name string) hproftest.Field { return hproftest.Field{Name: name, Type: hproftest.Object} }
func num(name string) hproftest.Field { return hproftest.Field{Name: name, Type: hproftest.Int} }

// jdk declares the few java.* classes the tests use, laid out like the JDK's.
func jdk() *hproftest.Builder {
	b := hproftest.New(8, types.LayoutCompressedOops)
	b.Class("java/lang/Object", "")
	b.Class("java/lang/String", "java/lang/Object", ref("value"), num("hash"),
		hproftest.Field{Name: "coder", Type: hproftest.Byte}, hproftest.Field{Name: "hashIsZero", Type: hproftest.Bool})
	b.Class("java/util/ArrayList", "java/lang/Object", num("size"), ref("elementData"))
	b.Class("java/util/HashMap", "java/lang/Object", ref("table"), num("size"))
	b.Class("[Ljava/lang/Object;", "java/lang/Object")
	return b
}

func analyzeDump(t *testing.T, b *hproftest.Builder) *Result {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.hprof")
	if err := os.WriteFile(path, b.Build(), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Analyze(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stats.Warnings) > 0 {
		t.Fatalf("warnings: %v", res.Stats.Warnings)
	}
	return res
}

func thread(b *hproftest.Builder, id uint64) { b.Root(0x08, id, 0, 0, 0, 1, 0, 0, 0, 0) }

// TestFindsPlantedLeak plants a classic leak, a static list that only grows, and
// expects its owner, its exact size, the list's array, and the path to it. The
// list is longer than 65536 elements, past which edges were once dropped.
func TestFindsPlantedLeak(t *testing.T) {
	const sessions = 100_000
	b := jdk()
	b.Class("app/Session", "java/lang/Object", ref("buffer"))
	ids := make([]uint64, sessions)
	for i := range ids {
		ids[i] = b.Instance("app/Session", b.Bytes(make([]byte, 100)))
	}
	array := b.Array("[Ljava/lang/Object;", ids...)
	list := b.Instance("java/util/ArrayList", sessions, array)
	registry := b.DeclareClass("app/Registry", "java/lang/Object")
	b.DumpClass("app/Registry", "java/lang/Object", hproftest.Field{Name: "SESSIONS", Type: hproftest.Object, Value: list})
	b.Root(0x05, registry)

	res := analyzeDump(t, b)
	const want = sessions*(16+120) + (16 + 4*sessions) + 24 // sessions with buffers, array, list
	if len(res.Report.LeakSuspects) != 1 {
		t.Fatalf("suspects = %+v, want exactly one", res.Report.LeakSuspects)
	}
	s := res.Report.LeakSuspects[0]
	if s.ClassName != "app.Registry" || !s.IsClass || s.RetainedBytes != want {
		t.Errorf("suspect = %+v, want app.Registry's statics retaining %d", s, want)
	}
	if s.AccumulationID != array || s.AccumulationChildren != sessions {
		t.Errorf("accumulation = 0x%x with %d children, want 0x%x with %d", s.AccumulationID, s.AccumulationChildren, array, sessions)
	}
	var fields []string
	for _, step := range res.Analyzer.Graph().RetentionChain(s.AccumulationID, 25, 50000) {
		fields = append(fields, step.Field)
	}
	if len(fields) != 3 || fields[0] != "SESSIONS" || fields[1] != "elementData" {
		t.Errorf("chain fields = %q, want SESSIONS, elementData", fields)
	}
}

// TestCollectionWaste: fullness must come from contents, not object size.
func TestCollectionWaste(t *testing.T) {
	b := jdk()
	b.Class("java/util/LinkedHashMap", "java/util/HashMap", ref("head"))
	x := b.Instance("java/lang/Object")
	slots := func(length, used int) uint64 {
		elems := make([]uint64, length)
		for i := 0; i < used; i++ {
			elems[i] = x
		}
		return b.Array("[Ljava/lang/Object;", elems...)
	}
	full := b.Instance("java/util/ArrayList", 10, slots(10, 10))
	emptyShared := b.Instance("java/util/ArrayList", 0, slots(0, 0))
	emptyAlloc := b.Instance("java/util/ArrayList", 0, slots(10, 0))
	oversized := b.Instance("java/util/ArrayList", 1, slots(100, 1))
	goodMap := b.Instance("java/util/HashMap", slots(16, 10), 12)
	subclass := b.Instance("java/util/LinkedHashMap", 0, slots(64, 1), 1)

	got := map[uint64]types.CollectionWaste{}
	r := analyzeDump(t, b).Report.CollectionWaste
	for _, w := range r.Collections {
		got[w.ObjectId] = w
	}
	if r.TotalCollections != 6 {
		t.Errorf("TotalCollections = %d, want 6", r.TotalCollections)
	}
	for _, id := range []uint64{full, goodMap} {
		if w, ok := got[id]; ok {
			t.Errorf("well-filled collection flagged: %+v", w)
		}
	}
	for id, want := range map[uint64]struct {
		kind   string
		wasted int64
	}{
		emptyShared: {"empty", 24},
		emptyAlloc:  {"empty", 24 + 56},
		oversized:   {"oversized", 416 - 24}, // 100 slots where 1 would do
		subclass:    {"oversized", 272 - 24}, // 64 slots where 2 would do
	} {
		if w := got[id]; w.WasteType != want.kind || w.WastedBytes != want.wasted {
			t.Errorf("got %+v, want %s wasting %d", w, want.kind, want.wasted)
		}
	}
}

func TestDuplicates(t *testing.T) {
	b := jdk()
	str := func(arr uint64) uint64 { return b.Instance("java/lang/String", arr, 0, 0, 0) }
	shared := b.Bytes([]byte("hello"))
	str(shared)
	str(shared)                   // same backing array: only the String is waste
	str(b.Bytes([]byte("hello"))) // String and array are waste
	str(b.Bytes([]byte("other")))
	b.Bytes([]byte("raw data"))
	b.Bytes([]byte("raw data"))
	b.Bytes([]byte("raw dat4"))

	r := analyzeDump(t, b).Report
	if ds := r.DuplicateStrings; ds.DuplicateGroups != 1 || ds.UniqueStrings != 2 || ds.TotalWastedBytes != 2*24+24 {
		t.Errorf("duplicate strings = %d groups, %d unique, %d wasted; want 1, 2, 72", ds.DuplicateGroups, ds.UniqueStrings, ds.TotalWastedBytes)
	}
	if da := r.DuplicateObjects; da.TotalDuplicateGroups != 1 || da.TotalWastedBytes != 24 || da.Groups[0].Length != 8 {
		t.Errorf("duplicate arrays = %+v, want one group of byte[8] wasting 24", da)
	}
}

// TestHealthyHeapHasNoSuspects guards against crying wolf: many small,
// independent owners are not a leak, however large byte[] is in total.
func TestHealthyHeapHasNoSuspects(t *testing.T) {
	b := jdk()
	for i := 0; i < 50; i++ {
		name := "app/Owner" + string(rune('A'+i/26)) + string(rune('A'+i%26))
		b.Class(name, "java/lang/Object", ref("data"))
		thread(b, b.Instance(name, b.Bytes(make([]byte, 1000))))
	}
	if s := analyzeDump(t, b).Report.LeakSuspects; len(s) != 0 {
		t.Errorf("suspects = %+v, want none", s)
	}
}

// TestSuspectSize: what counts as large depends on the size of the heap. The
// sizes are those seen in real dumps, of leaks and of healthy processes.
func TestSuspectSize(t *testing.T) {
	const kb, mb = 1 << 10, 1 << 20
	for _, c := range []struct {
		name         string
		owners, each int // objects of class app/Owner, and what each holds
		rest         int // held by other objects, of a class each
		want         bool
	}{
		{"JVM strings in a tiny heap", 500, kb, 700 * kb, false},
		{"framework in a small heap", 1, 1300 * kb, 9 * mb, false},
		{"leak in a tiny heap", 1, 1500 * kb, mb, true},
		{"leak in a small heap", 1, 5 * mb, 9 * mb, true},
		{"many leaked objects", 600, 10 * kb, 8 * mb, true},
		{"large owner in a larger heap", 1, 6 * mb, 32 * mb, true},
		{"modest owner in a larger heap", 1, 3 * mb, 32 * mb, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := jdk()
			b.Class("app/Owner", "java/lang/Object", ref("data"))
			for i := 0; i < c.owners; i++ {
				thread(b, b.Instance("app/Owner", b.Bytes(make([]byte, c.each))))
			}
			for i := 0; i < 32; i++ {
				name := fmt.Sprint("app/Other", i)
				b.Class(name, "java/lang/Object", ref("data"))
				thread(b, b.Instance(name, b.Bytes(make([]byte, c.rest/32))))
			}
			s := analyzeDump(t, b).Report.LeakSuspects
			if got := len(s) == 1 && s[0].ClassName == "app.Owner" && s[0].Count == c.owners; got != c.want || !c.want && len(s) > 0 {
				t.Errorf("suspects = %+v, want app.Owner: %v", s, c.want)
			}
		})
	}
}

// TestGarbageIsNotLive: garbage is reported apart, and doesn't dilute what the
// live objects retain.
func TestGarbageIsNotLive(t *testing.T) {
	b := jdk()
	b.Class("app/Owner", "java/lang/Object", ref("data"))
	thread(b, b.Instance("app/Owner", b.Bytes(make([]byte, 1000)))) // 16 + 1016 bytes
	for i := 0; i < 9; i++ {
		b.Bytes(make([]byte, 1984)) // 2000 bytes
	}
	r := analyzeDump(t, b).Report
	if r.UnreachableObjects != 9 || r.UnreachableBytes != 18000 || r.LiveBytes() != 1032 {
		t.Errorf("unreachable = %d objects, %d bytes; live = %d bytes; want 9, 18000, 1032",
			r.UnreachableObjects, r.UnreachableBytes, r.LiveBytes())
	}
	if len(r.LeakSuspects) != 1 || r.LeakSuspects[0].Percent != 100 {
		t.Errorf("suspects = %+v, want the owner with 100%% of the live heap", r.LeakSuspects)
	}
}

// TestTruncatedDumpReportsNoGarbage: roots come last in a dump, so in a truncated
// one an object without a root needn't be garbage.
func TestTruncatedDumpReportsNoGarbage(t *testing.T) {
	b := jdk()
	b.Class("app/Owner", "java/lang/Object", ref("data"))
	for i := 0; i < 20; i++ {
		thread(b, b.Instance("app/Owner", b.Bytes(make([]byte, 1000))))
	}
	full := b.Build()
	path := filepath.Join(t.TempDir(), "x.hprof")
	if err := os.WriteFile(path, full[:len(full)-1500], 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Analyze(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	if r := res.Report; len(res.Stats.Warnings) == 0 || r.UnreachableBytes != 0 || r.LiveBytes() != r.TotalHeapUsed {
		t.Errorf("warnings %q, unreachable %d of %d bytes; want a warning and none", res.Stats.Warnings, r.UnreachableBytes, r.TotalHeapUsed)
	}
}
