//go:build !linux && !darwin

package offheap

import "os"

func reserve(f *os.File, size int64) error { return writeZeros(f, size) }
