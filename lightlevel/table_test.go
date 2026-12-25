package lightlevel

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"runtime"
	"sync"
	"testing"
)

// writeTableEnv names the variable that makes TestPQTable write pq_table.bin instead of comparing
// it: LIGHTLEVEL_WRITE_TABLE=1 go test -run TestPQTable ./lightlevel/, then put the SHA-256 the test
// logs in pqTableSHA256. The table is a function of the arithmetic of math/big alone (see
// pqLuminance), the same on every platform: written again, it is the same file.
const writeTableEnv = "LIGHTLEVEL_WRITE_TABLE"

// computeTable evaluates every entry of the table, on every logical CPU.
func computeTable() []byte {
	table := make([]byte, (tableSize+1)*8)
	var wg sync.WaitGroup
	workers := runtime.GOMAXPROCS(0)
	for w := range workers {
		wg.Go(func() {
			for i := w; i <= tableSize; i += workers {
				binary.LittleEndian.PutUint64(table[i*8:], tableEntry(i))
			}
		})
	}
	wg.Wait()
	return table
}

// TestPQTable evaluates the whole table again and requires the bytes embedded, of the SHA-256 the
// package checks.
func TestPQTable(t *testing.T) {
	computed := computeTable()
	sum := sha256.Sum256(computed)
	if os.Getenv(writeTableEnv) != "" {
		if err := os.WriteFile("pq_table.bin", computed, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("pq_table.bin written, SHA-256 %s", hex.EncodeToString(sum[:]))
		return
	}
	if got := hex.EncodeToString(sum[:]); got != pqTableSHA256 {
		t.Fatalf("the table evaluated has SHA-256 %s, the package checks %s", got, pqTableSHA256)
	}
	if string(computed) != string(pqTableBytes) {
		t.Fatal("the table evaluated is not pq_table.bin")
	}
	if _, err := pqTable(); err != nil {
		t.Fatal(err)
	}
}
