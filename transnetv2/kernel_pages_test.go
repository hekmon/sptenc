//go:build (darwin || linux) && !transnetv2_nokernels

package transnetv2

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"syscall"
	"testing"
	"unsafe"
)

// guardedMemory is memory mapped by the test between two pages without access: a slice placed so
// that it ends on the last byte before the second page, or starts on the first byte after the
// first one, makes a read or a write past its end, or before its start, fault.
type guardedMemory struct {
	mem   []byte
	page  int
	inner []byte // the accessible pages
}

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

// place returns where a slice of size bytes starts: against the second guard page (atEnd), or
// right after the first one.
func (g *guardedMemory) place(size int, atEnd bool) unsafe.Pointer {
	if atEnd {
		return unsafe.Pointer(unsafe.SliceData(g.inner[len(g.inner)-size:]))
	}
	return unsafe.Pointer(unsafe.SliceData(g.inner))
}

// guardedFloats copies s into the guarded memory, placed as place says.
func (g *guardedMemory) guardedFloats(s []float32, atEnd bool) []float32 {
	placed := unsafe.Slice((*float32)(g.place(4*len(s), atEnd)), len(s))
	copy(placed, s)
	return placed
}

// TestKernelReadsInsideItsPages: each assembly kernel of the build reads and writes nothing before
// the first or past the last element of the slices it is given, at every size of the tests: each
// of a, pb, c and every row of c is placed in turn so that it ends on the last byte before a page
// without access, then so that it starts on the first byte after one, the others in Go's memory.
// A fault is recovered as a panic (debug.SetPanicOnFault) and reported with the slice placed; the
// rows of c must also hold kernelGo's results.
func TestKernelReadsInsideItsPages(t *testing.T) {
	if len(testedKernels) == 0 {
		t.Skip("no assembly kernel of this build runs on this CPU")
	}
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	failures := 0
	for _, kernel := range testedKernels {
		rowsMax := kernelMaxGroups * kernel.panels * 4
		sliceHeader := int(unsafe.Sizeof([]float32(nil)))
		g := newGuardedMemory(t, max(4*rowsMax*kernelMaxK, 4*4*kernelMaxK, sliceHeader*rowsMax, 4*(kernelMaxJ+4+kernelRowExtras[len(kernelRowExtras)-1])))
		for k := 0; k <= kernelMaxK; k++ {
			for groups := 0; groups <= kernelMaxGroups; groups++ {
				rows := groups * kernel.panels * 4
				rng := rand.New(rand.NewPCG(uint64(k), uint64(groups)))
				a := make([]float32, rows*k)
				pb := make([]float32, k*4)
				uniformInputs(rng)(a, pb)
				for j := 0; j <= kernelMaxJ; j++ {
					for _, extra := range kernelRowExtras {
						rowLen := j + 4 + extra
						ref := make([][]float32, rows)
						for r := range ref {
							ref[r] = make([]float32, rowLen)
						}
						kernelGo(packed{m: rows, k: k, data: a}, pb, ref, j, 0, rows/4)
						// each slice placed in turn: a, pb, c, then each row of c
						for placed := -3; placed < rows; placed++ {
							for _, atEnd := range []bool{true, false} {
								c := make([][]float32, rows)
								for r := range c {
									c[r] = make([]float32, rowLen)
								}
								callA, callPB, callC := a, pb, c
								var name string
								switch placed {
								case -3:
									name, callA = "a", g.guardedFloats(a, atEnd)
								case -2:
									name, callPB = "pb", g.guardedFloats(pb, atEnd)
								case -1:
									name = "c"
									callC = unsafe.Slice((*[]float32)(g.place(sliceHeader*rows, atEnd)), rows)
									copy(callC, c)
								default:
									name = fmt.Sprintf("row %d of c", placed)
									c[placed] = g.guardedFloats(c[placed], atEnd)
								}
								where := "starting on the first byte after a page without access"
								if atEnd {
									where = "ending on the last byte before a page without access"
								}
								failure := func() (failure string) {
									defer func() {
										if r := recover(); r != nil {
											failure = fmt.Sprint(r)
											if fault, ok := r.(interface{ Addr() uintptr }); ok {
												failure = fmt.Sprintf("fault at %#x, the accessible pages from %p to %p: %s",
													fault.Addr(), unsafe.SliceData(g.inner), unsafe.Add(unsafe.Pointer(unsafe.SliceData(g.inner)), len(g.inner)), r)
											}
										}
									}()
									kernel.fn(callA, callPB, callC, k, j)
									return ""
								}()
								if failure == "" {
									for r := range c {
										for i := range c[r] {
											if math.Float32bits(c[r][i]) != math.Float32bits(ref[r][i]) {
												failure = fmt.Sprintf("row %d, float %d: %v, kernelGo %v", r, i, c[r][i], ref[r][i])
												break
											}
										}
									}
								}
								if failure != "" {
									t.Errorf("%s, k=%d, %d groups, j=%d, rows of %d floats, %s %s: %s",
										kernel.name, k, groups, j, rowLen, name, where, failure)
									if failures++; failures >= 20 {
										t.Fatal("20 failures, the rest not run")
									}
								}
							}
						}
					}
				}
			}
		}
	}
}
