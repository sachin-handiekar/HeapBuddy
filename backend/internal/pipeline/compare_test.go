package pipeline

import (
	"testing"

	"github.com/sachin-handiekar/HeapBuddy/internal/analysis"
	"github.com/sachin-handiekar/HeapBuddy/internal/hproftest"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// shop is a heap with a registry of sessions, a linked list of jobs, a lambda,
// a cache on a thread, and garbage of the same classes.
func shop(sessions, jobs, garbage, cacheBytes int, lambda string) *hproftest.Builder {
	b := jdk()
	b.Class("app/Session", "java/lang/Object", ref("buffer"))
	b.Class("app/Job", "java/lang/Object", ref("next"))
	b.Class("app/Cache", "java/lang/Object", ref("data"))
	b.Class(lambda, "java/lang/Object", num("x"))
	session := func() uint64 { return b.Instance("app/Session", b.Bytes(make([]byte, 1000))) }
	ids := make([]uint64, sessions)
	for i := range ids {
		ids[i] = session()
	}
	for i := 0; i < garbage; i++ {
		session()
	}
	list := b.Instance("java/util/ArrayList", uint64(sessions), b.Array("[Ljava/lang/Object;", ids...))
	b.DeclareClass("app/Registry", "java/lang/Object")
	b.DumpClass("app/Registry", "java/lang/Object", hproftest.Field{Name: "SESSIONS", Type: hproftest.Object, Value: list})
	registry := b.DeclareClass("app/Registry", "java/lang/Object")
	b.Root(0x05, registry)
	var job uint64
	for i := 0; i < jobs; i++ {
		job = b.Instance("app/Job", job)
	}
	thread(b, job)
	thread(b, b.Instance("app/Cache", b.Bytes(make([]byte, cacheBytes))))
	thread(b, b.Instance(lambda, 1))
	return b
}

// TestCompareNamesOwnerOfGrowth: more sessions, a shorter linked list, a cache of
// the same size, and a lot more garbage.
func TestCompareNamesOwnerOfGrowth(t *testing.T) {
	base := analyzeDump(t, shop(1000, 50_000, 0, 300_000, "app/Shop$$Lambda/0x00000001"))
	current := analyzeDump(t, shop(3000, 100, 9000, 300_000, "app/Shop$$Lambda/0x00000abc"))
	d := analysis.Compare(base.Report.Snapshot, current.Report.Snapshot)

	if d.BaseBytes != base.Report.LiveBytes() || d.CurrentBytes != current.Report.LiveBytes() || current.Report.UnreachableBytes == 0 {
		t.Errorf("live bytes = %d and %d, want %d and %d", d.BaseBytes, d.CurrentBytes, base.Report.LiveBytes(), current.Report.LiveBytes())
	}
	if len(d.Owners) != 2 {
		t.Fatalf("owners = %+v, want the registry and the jobs", d.Owners)
	}

	reg := d.Owners[0]
	sessionBytes := int64(1016 + 16) // the array with its header, and the session
	slots := int64(4 * 2000)
	if reg.ClassName != "app.Registry" || !reg.IsClass || reg.CurrentBytes-reg.BaseBytes != 2000*sessionBytes+slots {
		t.Errorf("top owner = %+v, want app.Registry growing by %d", reg.OwnerStep, 2000*sessionBytes+slots)
	}
	var path []string
	for _, s := range reg.Path {
		path = append(path, s.ClassName)
	}
	want := []string{"java.util.ArrayList", "[Ljava.lang.Object;", "app.Session", "byte[]"}
	if len(path) != len(want) {
		t.Fatalf("path = %v, want %v", path, want)
	}
	for i := range want {
		if path[i] != want[i] {
			t.Errorf("path = %v, want %v", path, want)
			break
		}
	}
	if s := reg.Path[2]; s.BaseCount != 1000 || s.CurrentCount != 3000 {
		t.Errorf("sessions = %d -> %d, want 1000 -> 3000", s.BaseCount, s.CurrentCount)
	}

	// A linked list is one owner with many nodes, not a path of 50,000 steps.
	if j := d.Owners[1]; j.ClassName != "app.Job" || j.BaseCount != 50_000 || j.CurrentCount != 100 || len(j.Path) != 0 {
		t.Errorf("last owner = %+v, want app.Job shrinking from 50000 to 100", j)
	}
	for _, c := range d.Classes {
		if c.ClassName == "app.Session" && c.CurrentInstances != 3000 {
			t.Errorf("sessions = %d, want the 3000 live ones", c.CurrentInstances)
		}
		if c.ClassName == "app.Shop$$Lambda" {
			t.Errorf("the lambda changed: %+v", c)
		}
	}
}

// TestSnapshotCoversLiveHeap: both views add up to the live heap, in real dumps too.
func TestSnapshotCoversLiveHeap(t *testing.T) {
	heaps := map[string]*types.FullAnalysisReport{}
	tomcatDump, _, _ := tomcat()
	heaps["class loaders"] = analyzeDump(t, tomcatDump).Report
	for _, name := range []string{"demo", "sample"} {
		res, err := Analyze("../../sample-hprof/"+name+".hprof", Options{})
		if err != nil {
			t.Fatal(err)
		}
		heaps[name] = res.Report
	}
	// Garbage refers directly to what is otherwise softly held, and a softly held
	// object that refers to itself.
	b := jdk()
	b.Class("java/lang/ref/Reference", "java/lang/Object", ref("referent"))
	b.Class("java/lang/ref/SoftReference", "java/lang/ref/Reference")
	b.Class("app/Node", "java/lang/Object", ref("next"))
	cached := b.Bytes(make([]byte, 5000))
	b.Instance("app/Node", cached)
	first, second := b.Instance("app/Node", 0), b.Instance("app/Node", 0)
	cycle := b.Instance("app/Node", second+(second-first)) // the id it is about to get
	thread(b, b.Instance("java/lang/ref/SoftReference", cached))
	thread(b, b.Instance("java/lang/ref/SoftReference", cycle))
	heaps["soft references"] = analyzeDump(t, b).Report

	for name, r := range heaps {
		var owners, classes int64
		for _, o := range r.Snapshot.Owners {
			owners += o.Bytes
		}
		for _, c := range r.Snapshot.Classes {
			classes += c.Bytes
		}
		if owners != r.LiveBytes() || classes != r.LiveBytes() {
			t.Errorf("%s: owners add up to %d and classes to %d, want %d", name, owners, classes, r.LiveBytes())
		}
	}
}
