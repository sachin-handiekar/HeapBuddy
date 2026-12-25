//go:build !windows

package offheap

import (
	"os"
	"syscall"
)

// Map maps size bytes of f. The returned func unmaps; f may be closed as soon as
// this returns.
func Map(f *os.File, size int64, writable bool) ([]byte, func(), error) {
	if int64(int(size)) != size {
		return nil, nil, errTooLarge
	}
	prot := syscall.PROT_READ
	if writable {
		prot |= syscall.PROT_WRITE
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(size), prot, syscall.MAP_SHARED)
	if err != nil {
		return nil, nil, err
	}
	return data, func() { _ = syscall.Munmap(data) }, nil
}
