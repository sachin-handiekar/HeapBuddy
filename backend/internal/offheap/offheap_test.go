package offheap

import (
	"errors"
	"math/rand"
	"os"
	"slices"
	"testing"
)

func TestArraysSurviveOffHeap(t *testing.T) {
	for _, threshold := range []int64{0, 1 << 40} {
		dir := t.TempDir()
		a := New(dir, threshold)
		sp := NewSpool[uint64](a)
		const n = 300_000 // several buffers' worth
		for i := 0; i < n; i++ {
			sp.Append(uint64(i) * 3)
		}
		sp.AppendSlice([]uint64{n * 3, n*3 + 3})
		if all := sp.Finish(); len(all) != n+2 || all[n+1] != n*3+3 {
			t.Fatalf("AppendSlice: %d elements", len(all))
		}
		sp = NewSpool[uint64](a)
		big := make([]uint64, n)
		for i := range big {
			big[i] = uint64(i) * 3
		}
		sp.AppendSlice(big)
		if sp.Len() != n {
			t.Fatalf("Len = %d", sp.Len())
		}
		got := sp.Finish()
		if len(got) != n || got[0] != 0 || got[n-1] != (n-1)*3 {
			t.Fatalf("threshold %d: wrong contents", threshold)
		}
		arr := Alloc[int32](a, 1000)
		for _, v := range arr {
			if v != 0 {
				t.Fatal("not zeroed")
			}
		}
		arr[999] = 7
		if len(Alloc[int32](a, 0)) != 0 || len(NewSpool[int32](a).Finish()) != 0 {
			t.Fatal("empty arrays")
		}
		a.Close()
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("threshold %d: files left behind: %v", threshold, left)
		}
	}
}

func TestSort(t *testing.T) {
	type rec struct{ key, seq int }
	a := New(t.TempDir(), 0)
	defer a.Close()
	rng := rand.New(rand.NewSource(1))
	for _, n := range append(rng.Perm(200), 5*sortChunk+17) {
		s := make([]rec, n)
		for i := range s {
			s[i] = rec{rng.Intn(50), i}
		}
		want := slices.Clone(s)
		slices.SortStableFunc(want, func(x, y rec) int { return x.key - y.key })
		Sort(a, s, func(x, y *rec) bool { return x.key < y.key })
		if !slices.Equal(s, want) {
			t.Fatalf("n=%d: not sorted, or not stable", n)
		}
	}
}

func TestCatchReportsStorageFailure(t *testing.T) {
	run := func() (err error) {
		defer Catch(&err)
		Alloc[byte](New("/does/not/exist", 0), 10)
		return nil
	}
	var e *Error
	if err := run(); !errors.As(err, &e) {
		t.Fatalf("err = %v, want an *Error", err)
	}
}
