package pipeline

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sachin-handiekar/HeapBuddy/internal/analysis"
	"github.com/sachin-handiekar/HeapBuddy/internal/offheap"
)

// sampleDump is the small fixture shared with the parser/analysis tests.
func sampleDump(tb testing.TB) string {
	tb.Helper()
	return filepath.Join("..", "..", "sample-hprof", "sample.hprof")
}

// TestOffHeapMatchesOnHeap analyzes a real dump with every table in a file, as
// happens with large dumps, and expects the same report and no files left over.
func TestOffHeapMatchesOnHeap(t *testing.T) {
	_, want, err := AnalyzeFile(sampleDump(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	res, err := Analyze(sampleDump(t), Options{TempDir: dir, allOffHeap: true})
	if err != nil {
		t.Fatal(err)
	}
	threads := len(res.Analyzer.AnalyzeThreads())
	res.Close()
	if !reflect.DeepEqual(res.Report, want) {
		t.Error("reports differ")
	}
	if threads != len(res.Stats.ThreadRoots) {
		t.Errorf("%d threads, want %d", threads, len(res.Stats.ThreadRoots))
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("%d working files left behind", len(left))
	}
}

func TestStorageFailureIsAnError(t *testing.T) {
	opt := Options{TempDir: filepath.Join(t.TempDir(), "missing"), allOffHeap: true}
	var storage *offheap.Error
	if _, _, err := AnalyzeFile(sampleDump(t), opt); !errors.As(err, &storage) {
		t.Errorf("err = %v, want an *offheap.Error", err)
	}
}

func BenchmarkAnalyze(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if _, _, err := AnalyzeFile(sampleDump(b), Options{}); err != nil {
			b.Fatal(err)
		}
	}
}

// TestInteractiveViewsOffHeap loads a cached graph and builds the dominator tree
// the way the server does, checking retained sizes against the analysis.
func TestInteractiveViewsOffHeap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.hbgraph")
	res, err := Analyze(sampleDump(t), Options{TempDir: t.TempDir(), allOffHeap: true})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	if err := res.Analyzer.Graph().WriteFile(path); err != nil {
		t.Fatal(err)
	}
	g, err := analysis.LoadGraphFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	dt, err := Dominators(g, res.Report.TotalHeapUsed)
	if err != nil {
		t.Fatal(err)
	}
	defer dt.Close()
	want := res.Analyzer.Dominators()
	if !reflect.DeepEqual(dt.Roots(), want.Roots()) {
		t.Fatal("dominator roots differ")
	}
	for _, id := range want.Roots() {
		if dt.Retained(id) != want.Retained(id) || !reflect.DeepEqual(dt.Children(id), want.Children(id)) {
			t.Fatalf("object 0x%x differs", id)
		}
	}
}
