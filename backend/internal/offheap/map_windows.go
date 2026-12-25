//go:build windows

package offheap

import (
	"os"
	"syscall"
	"unsafe"
)

// Map maps size bytes of f. The returned func unmaps; f may be closed as soon as
// this returns (the mapping holds its own reference via the section handle). A
// mapped file cannot be deleted on Windows, so callers must unmap first.
func Map(f *os.File, size int64, writable bool) ([]byte, func(), error) {
	if int64(int(size)) != size {
		return nil, nil, errTooLarge
	}
	protect, access := uint32(syscall.PAGE_READONLY), uint32(syscall.FILE_MAP_READ)
	if writable {
		protect, access = syscall.PAGE_READWRITE, syscall.FILE_MAP_WRITE
	}
	h, err := syscall.CreateFileMapping(syscall.Handle(f.Fd()), nil, protect,
		uint32(size>>32), uint32(size), nil)
	if err != nil {
		return nil, nil, err
	}
	addr, err := syscall.MapViewOfFile(h, access, 0, 0, uintptr(size))
	if err != nil {
		_ = syscall.CloseHandle(h)
		return nil, nil, err
	}
	// Build the []byte over the mapped view without a direct uintptr ->
	// unsafe.Pointer conversion (which vet flags): the view is OS-managed
	// memory, never moved by the Go GC, so a slice-header cast is safe here.
	var data []byte
	hdr := (*sliceHeader)(unsafe.Pointer(&data))
	hdr.data = addr
	hdr.len = int(size)
	hdr.cap = int(size)
	release := func() {
		_ = syscall.UnmapViewOfFile(addr)
		_ = syscall.CloseHandle(h)
	}
	return data, release, nil
}

// sliceHeader mirrors the runtime slice layout; see the comment at its use.
type sliceHeader struct {
	data uintptr
	len  int
	cap  int
}
