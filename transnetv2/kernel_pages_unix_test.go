//go:build (darwin || linux) && !transnetv2_nokernels

package transnetv2

import (
	"os"
	"syscall"
	"testing"
)

// newGuardedMemory maps, anonymous and private, the pages of size bytes between two pages without
// access (PROT_NONE), unmapped when the test ends.
func newGuardedMemory(t *testing.T, size int) *guardedMemory {
	t.Helper()
	page := os.Getpagesize()
	inner := (size + page - 1) / page * page
	mem, err := syscall.Mmap(-1, 0, inner+2*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Munmap(mem) })
	for _, guard := range [][]byte{mem[:page], mem[page+inner:]} {
		if err = syscall.Mprotect(guard, syscall.PROT_NONE); err != nil {
			t.Fatal(err)
		}
	}
	return &guardedMemory{mem: mem, page: page, inner: mem[page : page+inner]}
}
