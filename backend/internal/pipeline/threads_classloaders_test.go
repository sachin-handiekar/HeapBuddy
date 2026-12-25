package pipeline

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"testing"

	"github.com/sachin-handiekar/HeapBuddy/internal/heap"
	"github.com/sachin-handiekar/HeapBuddy/internal/hproftest"
	"github.com/sachin-handiekar/HeapBuddy/internal/types"
)

// TestThreadStacks plants a big buffer that only a local variable refers to and
// expects it under the right frame and in the thread's retained size.
func TestThreadStacks(t *testing.T) {
	b := jdk()
	b.Class("java/lang/Thread", "java/lang/Object", ref("name"))
	b.Class("app/Worker", "java/lang/Object")
	frames := []uint64{
		b.Frame("app/Worker", "load", "Worker.java", 42),
		b.Frame("app/Worker", "run", "", -3),
	}
	b.Trace(7, frames...)
	name := b.Instance("java/lang/String", b.Bytes([]byte("worker-1")), 0, 0, 0)
	th := b.Instance("java/lang/Thread", name)
	buf := b.Bytes(make([]byte, 5000))
	other := b.Instance("app/Worker")
	u4 := func(vs ...uint32) (out []byte) {
		for _, v := range vs {
			out = binary.BigEndian.AppendUint32(out, v)
		}
		return out
	}
	b.Root(0x03, buf, u4(3, 0)...) // before its thread, which must not matter
	b.Root(0x03, buf, u4(3, 0)...)
	b.Root(0x08, th, u4(3, 7)...)
	b.Root(0x03, buf, u4(3, 1)...)
	b.Root(0x02, other, u4(3, ^uint32(0))...) // JNI local outside any frame

	res := analyzeDump(t, b)
	defer res.Close()
	if n := len(res.Report.Threads); n != 1 {
		t.Fatalf("%d threads", n)
	}
	got := res.Report.Threads[0]
	big := types.LocalVariable{ObjectId: buf, ClassName: "byte[]", RetainedSize: 5016}
	want := types.ThreadInfo{
		ThreadId: th, ThreadName: "worker-1", ClassName: "java.lang.Thread",
		RetainedSize: 16 + 24 + 24 + 5016 + 16, // thread, name and its array, buffer, other
		Frames: []types.StackFrame{
			{ClassName: "app.Worker", Method: "load", Source: "Worker.java", Line: 42, Locals: []types.LocalVariable{big}},
			{ClassName: "app.Worker", Method: "run", Line: -3, Locals: []types.LocalVariable{big}},
		},
		Locals: []types.LocalVariable{{ObjectId: other, ClassName: "app.Worker", RetainedSize: 16}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("thread = %+v\nwant %+v", got, want)
	}
	chain := res.Analyzer.Graph().RetentionChain(buf, 25, 1000)
	if len(chain) != 2 || chain[0].RootType != "thread" || chain[0].Field != "<local in app.Worker.load>" {
		t.Errorf("chain = %+v", chain)
	}
}

// webapp deploys an application: a loader, five classes, and a static cache.
func webapp(b *hproftest.Builder, state uint64) (loader, session uint64) {
	loader = b.Instance("org/apache/catalina/loader/WebappClassLoader", state)
	b.Loader = loader
	defer func() { b.Loader = 0 }()
	cache := b.Array("[Ljava/lang/Object;", b.Bytes(make([]byte, 10_000)))
	for i := 0; i < 5; i++ {
		b.DeclareClass(fmt.Sprintf("shop/C%d", i), "java/lang/Object")
		var statics []hproftest.Field
		if i == 0 {
			statics = append(statics, hproftest.Field{Name: "CACHE", Type: hproftest.Object, Value: cache})
		}
		b.DumpClass(fmt.Sprintf("shop/C%d", i), "java/lang/Object", statics...)
	}
	return loader, b.Instance("shop/C1")
}

func tomcat() (b *hproftest.Builder, started, stopped uint64) {
	b = jdk()
	b.Class("java/lang/Thread", "java/lang/Object", ref("value"))
	b.Class("org/apache/catalina/LifecycleState", "java/lang/Object", ref("name"))
	b.Class("org/apache/catalina/loader/WebappClassLoader", "java/lang/Object", ref("state"))
	state := func(s string) uint64 {
		return b.Instance("org/apache/catalina/LifecycleState", b.Instance("java/lang/String", b.Bytes([]byte(s)), 0, 0, 0))
	}
	return b, state("STARTED"), state("DESTROYED")
}

// TestFindsClassLoaderLeak redeploys a web application while a pooled thread still
// refers to one object of the old deployment, which keeps all of it alive.
func TestFindsClassLoaderLeak(t *testing.T) {
	for _, known := range []bool{true, false} { // is the lifecycle state in the dump?
		b, started, stopped := tomcat()
		if !known {
			started, stopped = 0, 0
		}
		old, session := webapp(b, stopped)
		current, _ := webapp(b, started)
		pool := b.Instance("java/lang/Thread", session)
		thread(b, pool)
		b.Root(0x01, current, make([]byte, 8)...)

		res := analyzeDump(t, b)
		defer res.Close()
		byID := map[uint64]types.ClassLoaderInfo{}
		for _, l := range res.Report.ClassLoaders {
			byID[l.ObjectId] = l
		}
		o, c := byID[old], byID[current]
		if o.ClassCount != 5 || o.DuplicateClasses != 5 || o.Siblings != 1 || o.RetainedSize < 10_000 {
			t.Errorf("old loader = %+v", o)
		}
		wantOld, wantCurrent := "stopped", ""
		if !known {
			wantOld, wantCurrent = "duplicate", "duplicate"
		}
		if o.Leak != wantOld || c.Leak != wantCurrent {
			t.Errorf("leaks = %q, %q; want %q, %q", o.Leak, c.Leak, wantOld, wantCurrent)
		}
		var path []string
		for _, s := range o.Path {
			path = append(path, s.ClassName+"."+s.Field)
		}
		want := []string{"java.lang.Thread.value", "shop.C1." + heap.LabelClass, "shop.C1." + heap.LabelLoader, o.ClassName + "."}
		if !reflect.DeepEqual(path, want) {
			t.Errorf("path = %q, want %q", path, want)
		}
		// The old deployment is a suspect as a whole, although a thread retains it;
		// the current one, if known to be healthy, only for its cache.
		found := map[uint64]bool{}
		for _, s := range res.Report.LeakSuspects {
			if s.IsLoader {
				found[s.ObjectID] = true
			}
		}
		if !found[old] || found[current] == known {
			t.Errorf("suspects = %+v", res.Report.LeakSuspects)
		}
	}
}
