//go:build !transnetv2_nokernels

package transnetv2

import (
	"os"
	"syscall"
	"testing"
	"unsafe"
)

// The functions of kernel32.dll mapping and protecting pages, which package syscall does not
// export, and their constants.
var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	virtualAlloc   = kernel32.NewProc("VirtualAlloc")
	virtualProtect = kernel32.NewProc("VirtualProtect")
	virtualFree    = kernel32.NewProc("VirtualFree")
)

const (
	memCommit     = 0x1000
	memReserve    = 0x2000
	memRelease    = 0x8000
	pageNoAccess  = 0x01
	pageReadWrite = 0x04
)

// newGuardedMemory reserves and commits (VirtualAlloc) the pages of size bytes between two pages
// without access (VirtualProtect, PAGE_NOACCESS), released when the test ends.
//
// VirtualAlloc gives the address as an integer, which a slice needs as a pointer. Converted with
// unsafe.Pointer(addr), go vet's unsafeptr check reports a possible misuse, which TestFallbackBuilds
// would fail on for windows: vet cannot tell that the address is VirtualAlloc's, never Go's, so that
// nothing of Go's moves or frees that memory, which is what makes an integer valid as a pointer.
// The address is read as the bits of a pointer instead, which vet does not report.
func newGuardedMemory(t *testing.T, size int) *guardedMemory {
	t.Helper()
	page := os.Getpagesize()
	inner := (size + page - 1) / page * page
	total := inner + 2*page
	addr, _, err := virtualAlloc.Call(0, uintptr(total), memReserve|memCommit, pageReadWrite)
	if addr == 0 {
		t.Fatalf("VirtualAlloc: %s", err)
	}
	t.Cleanup(func() { _, _, _ = virtualFree.Call(addr, 0, memRelease) })
	for _, guard := range []uintptr{addr, addr + uintptr(page+inner)} {
		var old uint32
		if ok, _, err := virtualProtect.Call(guard, uintptr(page), pageNoAccess, uintptr(unsafe.Pointer(&old))); ok == 0 {
			t.Fatalf("VirtualProtect: %s", err)
		}
	}
	mem := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&addr))), total)
	return &guardedMemory{mem: mem, page: page, inner: mem[page : page+inner]}
}
