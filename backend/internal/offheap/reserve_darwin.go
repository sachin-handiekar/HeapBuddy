package offheap

import (
	"os"
	"syscall"
	"unsafe"
)

// reserve uses F_PREALLOCATE, macOS's counterpart to fallocate.
func reserve(f *os.File, size int64) error {
	store := struct {
		flags     uint32
		posMode   int32
		offset    int64
		length    int64
		allocated int64
	}{flags: 4 /* F_ALLOCATEALL */, posMode: 3 /* F_PEOFPOSMODE */, length: size}
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), 42 /* F_PREALLOCATE */, uintptr(unsafe.Pointer(&store)))
	switch errno {
	case 0:
		return f.Truncate(size)
	case syscall.ENOSPC:
		return errno
	}
	return writeZeros(f, size) // not supported by this file system
}
