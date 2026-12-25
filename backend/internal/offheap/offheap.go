// Package offheap provides large arrays that live in memory-mapped temporary
// files instead of the Go heap. The garbage collector never sees them, and under
// memory pressure the OS writes their pages back to disk rather than killing the
// process, so a heap dump much larger than RAM can still be analyzed.
//
// Arrays below a threshold are ordinary slices: small dumps never touch disk.
package offheap

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"unsafe"
)

// FilePattern is the os.CreateTemp pattern of backing files. Where the OS allows
// it they are unlinked as soon as they are mapped, so a crash leaves nothing.
const FilePattern = "heapbuddy-*.hbtmp"

// DefaultThreshold is the size from which an array is file-backed.
const DefaultThreshold = 16 << 20

// Error reports that backing storage could not be obtained, typically because
// the temp directory is full. Allocation happens deep inside analysis code, so it
// is raised as a panic; callers at an API boundary turn it back with Catch.
type Error struct{ Err error }

func (e *Error) Error() string { return "allocating temporary storage: " + e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// Catch, when deferred, converts an *Error panic into *err. Other panics
// continue.
func Catch(err *error) {
	if r := recover(); r != nil {
		e, ok := r.(*Error)
		if !ok {
			panic(r)
		}
		*err = e
	}
}

func check(err error) {
	if err != nil {
		panic(&Error{err})
	}
}

// Arena owns a set of arrays and releases them together. A nil Arena is valid
// and allocates everything on the Go heap.
type Arena struct {
	dir       string
	threshold int64
	mu        sync.Mutex
	release   []func()
}

// New returns an arena whose files go in dir ("" means the OS temp directory).
// threshold is the size in bytes from which arrays are file-backed. Close
// releases the arena; an unreachable arena is released by the garbage collector.
func New(dir string, threshold int64) *Arena {
	a := &Arena{dir: dir, threshold: threshold}
	runtime.SetFinalizer(a, (*Arena).Close)
	return a
}

// Scope returns an arena with the same settings, for shorter-lived arrays.
func (a *Arena) Scope() *Arena {
	if a == nil {
		return nil
	}
	return New(a.dir, a.threshold)
}

// Close releases every array. They must not be used afterwards.
func (a *Arena) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, f := range a.release {
		f()
	}
	a.release = nil
}

func (a *Arena) create() *os.File {
	f, err := os.CreateTemp(a.dir, FilePattern)
	check(err)
	return f
}

// adopt maps f's first size bytes and takes ownership of the file.
func (a *Arena) adopt(f *os.File, size int64) []byte {
	name := f.Name()
	data, unmap, err := Map(f, size, true)
	_ = f.Close()
	if err != nil {
		_ = os.Remove(name)
		check(fmt.Errorf("mapping %s: %w", name, err))
	}
	// Fails on Windows while the file is mapped; retried after unmapping.
	removed := os.Remove(name) == nil
	a.mu.Lock()
	defer a.mu.Unlock()
	a.release = append(a.release, func() {
		unmap()
		if !removed {
			_ = os.Remove(name)
		}
	})
	return data
}

// Alloc returns a zeroed array of n elements. T must not contain pointers.
func Alloc[T any](a *Arena, n int) []T {
	var t T
	size := int64(n) * int64(unsafe.Sizeof(t))
	if a == nil || n == 0 || size < a.threshold {
		return make([]T, n)
	}
	f := a.create()
	// Reserve the blocks now. Writing through a mapping to a file that the disk
	// has no room for would kill the process instead of returning an error.
	if err := reserve(f, size); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		check(fmt.Errorf("reserving %d MB for %s: %w", size>>20, f.Name(), err))
	}
	return view[T](a.adopt(f, size), n)
}

func view[T any](b []byte, n int) []T { return unsafe.Slice((*T)(unsafe.Pointer(&b[0])), n) }

func asBytes[T any](s []T) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(&s[0])), len(s)*int(unsafe.Sizeof(s[0])))
}

// writeZeros is the portable way to reserve space.
func writeZeros(f *os.File, size int64) error {
	zeros := make([]byte, 1<<20)
	for off := int64(0); off < size; off += int64(len(zeros)) {
		if _, err := f.Write(zeros[:min(int64(len(zeros)), size-off)]); err != nil {
			return err
		}
	}
	return nil
}

// Spool is an append-only array of unknown final length. It starts on the Go
// heap and moves to a file once it reaches the arena's threshold.
type Spool[T any] struct {
	a   *Arena
	buf []T
	f   *os.File
	n   int // elements already in f
}

const spoolBuffer = 256 << 10 // bytes buffered in front of the file

// NewSpool returns an empty spool. T must not contain pointers.
func NewSpool[T any](a *Arena) *Spool[T] { return &Spool[T]{a: a} }

// Len is the number of elements appended so far.
func (s *Spool[T]) Len() int { return s.n + len(s.buf) }

// Append adds an element.
func (s *Spool[T]) Append(v T) {
	if len(s.buf) == cap(s.buf) {
		s.grow()
	}
	s.buf = append(s.buf, v)
}

// AppendSlice adds elements.
func (s *Spool[T]) AppendSlice(vs []T) {
	for len(vs) > 0 {
		if len(s.buf) == cap(s.buf) {
			s.grow()
		}
		if s.f == nil {
			// Still on the heap: append at most as much as keeps grow's
			// threshold check meaningful.
			n := min(len(vs), max(cap(s.buf)-len(s.buf), 1024))
			s.buf = append(s.buf, vs[:n]...)
			vs = vs[n:]
			continue
		}
		n := min(len(vs), cap(s.buf)-len(s.buf))
		s.buf = append(s.buf, vs[:n]...)
		vs = vs[n:]
	}
}

func (s *Spool[T]) grow() {
	var t T
	size := int64(unsafe.Sizeof(t))
	if s.f == nil && (s.a == nil || int64(cap(s.buf))*size*2 < max(s.a.threshold, spoolBuffer)) {
		return // let append grow it on the heap
	}
	if s.f == nil {
		s.f = s.a.create()
	}
	s.flush()
	if want := int(spoolBuffer / size); cap(s.buf) != want {
		s.buf = make([]T, 0, want)
	}
}

func (s *Spool[T]) flush() {
	if _, err := s.f.Write(asBytes(s.buf)); err != nil {
		s.Discard()
		check(err)
	}
	s.n += len(s.buf)
	s.buf = s.buf[:0]
}

// Finish returns the elements as an array owned by the arena. The spool must not
// be used afterwards.
func (s *Spool[T]) Finish() []T {
	if s.f == nil {
		return s.buf
	}
	s.flush()
	var t T
	f, n := s.f, s.n
	s.f, s.buf = nil, nil
	return view[T](s.a.adopt(f, int64(n)*int64(unsafe.Sizeof(t))), n)
}

// Discard drops an unfinished spool and its file.
func (s *Spool[T]) Discard() {
	if s != nil && s.f != nil {
		_ = s.f.Close()
		_ = os.Remove(s.f.Name())
		s.f = nil
	}
}

// sortChunk is the number of elements sorted in memory at a time when the input
// is not already mostly in order.
const sortChunk = 1 << 16

// Sort orders s by less, using temporary storage from the arena. It is a natural
// merge sort: heap dumps are written mostly in address order, which it exploits,
// and its sequential access suits arrays that don't fit in memory. It is stable.
func Sort[T any](a *Arena, s []T, less func(x, y *T) bool) {
	runs := []int{0}
	for i := 1; i < len(s); i++ {
		if less(&s[i], &s[i-1]) {
			runs = append(runs, i)
			if len(runs) > 1024+len(s)/1024 {
				runs = sortChunks(s, less)
				break
			}
		}
	}
	if len(runs) <= 1 {
		return
	}
	runs = append(runs, len(s))
	tmp := a.Scope()
	defer tmp.Close()
	src, dst := s, Alloc[T](tmp, len(s))
	inPlace := true
	for len(runs) > 2 {
		next := make([]int, len(runs)/2, len(runs)/2+1)
		Parallel(len(next), 1, func(from, to int) {
			for i := from; i < to; i++ {
				lo, mid := runs[2*i], runs[2*i+1]
				hi := mid
				if 2*i+2 < len(runs) {
					hi = runs[2*i+2]
				}
				merge(dst[lo:hi], src[lo:mid], src[mid:hi], less)
				next[i] = lo
			}
		})
		runs = append(next, len(s))
		src, dst = dst, src
		inPlace = !inPlace
	}
	if !inPlace {
		copy(s, src)
	}
}

func merge[T any](dst, x, y []T, less func(x, y *T) bool) {
	i, j, k := 0, 0, 0
	for i < len(x) && j < len(y) {
		if less(&y[j], &x[i]) {
			dst[k] = y[j]
			j++
		} else {
			dst[k] = x[i]
			i++
		}
		k++
	}
	k += copy(dst[k:], x[i:])
	copy(dst[k:], y[j:])
}

func sortChunks[T any](s []T, less func(x, y *T) bool) (runs []int) {
	for lo := 0; lo < len(s); lo += sortChunk {
		runs = append(runs, lo)
	}
	Parallel(len(runs), 1, func(from, to int) {
		for i := from; i < to; i++ {
			chunk := s[runs[i]:min(runs[i]+sortChunk, len(s))]
			sort.SliceStable(chunk, func(x, y int) bool { return less(&chunk[x], &chunk[y]) })
		}
	})
	return runs
}

// Parallel calls f on consecutive ranges covering [0,n), on all CPUs. Ranges
// hold at least grain items. f must not allocate from an arena: a panic in it
// can't be caught by the caller.
func Parallel(n, grain int, f func(from, to int)) {
	workers := runtime.GOMAXPROCS(0)
	step := max(grain, n/(workers*8), 1)
	if n <= step || workers == 1 {
		if n > 0 {
			f(0, n)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < min(workers, (n+step-1)/step); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				to := int(next.Add(int64(step)))
				from := to - step
				if from >= n {
					return
				}
				f(from, min(to, n))
			}
		}()
	}
	wg.Wait()
}

var errTooLarge = errors.New("too large to map on this platform")
