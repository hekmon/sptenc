package cores

import (
	"errors"
	"runtime"
	"testing"
)

// TestLowered: the count lowered to GOMAXPROCS when above it, and an error, with 0, for a count
// below 1 or an error of gopsutil, which it wraps.
func TestLowered(t *testing.T) {
	errCount := errors.New("no /sys")
	for _, tc := range []struct {
		count, maxProcs int
		err             error
		want            int
		fails           bool
	}{
		{count: 16, maxProcs: 32, want: 16},
		{count: 16, maxProcs: 4, want: 4},
		{count: 1, maxProcs: 1, want: 1},
		{count: 0, maxProcs: 32, fails: true},
		{count: -1, maxProcs: 32, fails: true},
		{count: 16, maxProcs: 32, err: errCount, fails: true},
	} {
		got, err := lowered(tc.count, tc.err, tc.maxProcs)
		if got != tc.want || (err != nil) != tc.fails || (tc.err != nil && !errors.Is(err, tc.err)) {
			t.Errorf("count %d, error %v, GOMAXPROCS %d: got %d, %v; expected %d, failing: %t",
				tc.count, tc.err, tc.maxProcs, got, err, tc.want, tc.fails)
		}
	}
}

// TestPhysical: on this machine, Physical gives a count from 1 to the number of logical CPUs
// without an error, and 1 under a GOMAXPROCS of 1.
func TestPhysical(t *testing.T) {
	count, err := Physical()
	if err != nil || count < 1 || count > runtime.NumCPU() {
		t.Errorf("Physical() = %d, %v: expected 1 to %d and no error", count, err, runtime.NumCPU())
	}
	t.Logf("Physical() = %d, %v (GOMAXPROCS %d, %d logical CPUs)", count, err, runtime.GOMAXPROCS(0), runtime.NumCPU())
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	if count, err = Physical(); count != 1 || err != nil {
		t.Errorf("Physical() = %d, %v under GOMAXPROCS 1: expected 1 and no error", count, err)
	}
}
