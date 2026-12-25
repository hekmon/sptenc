package lightlevel

import (
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/big"
	"sync"
)

// The constants of the PQ EOTF (SMPTE ST 2084), as exact fractions:
//
//	m1 = 2610/16384, so 1/m1 = 8192/1305
//	m2 = 2523/4096 * 128 = 2523/32, so 1/m2 = 32/2523
//	c1 = 3424/4096 = 107/128
//	c2 = 2413/4096 * 32 = 2413/128
//	c3 = 2392/4096 * 32 = 299/16
//
// and the luminance of a signal E' in [0, 1] is
//
//	L = 10000 * (max(E'^(1/m2) - c1, 0) / (c2 - c3 * E'^(1/m2)))^(1/m1) cd/m²
var (
	pqInvM1 = big.NewRat(8192, 1305)
	pqInvM2 = big.NewRat(32, 2523)
	pqC1    = big.NewRat(107, 128)
	pqC2    = big.NewRat(2413, 128)
	pqC3    = big.NewRat(299, 16)
)

// bigPrec is the precision, in bits, of the evaluation of the PQ EOTF (see pqLuminance). The
// result is rounded up to an integer number of cd/m² (or of µcd/m² for the table): 256 bits leave
// that rounding wrong only for a luminance within about 2^-240 of an integer, which no 16-bit
// signal was seen to give (the table's 65,536 entries are evaluated at this precision).
const bigPrec = 256

// workPrec is the precision of the intermediate values of the evaluation: the reduction of the
// argument of exp and the sums of the series lose a few bits, which these guard bits cover.
const workPrec = bigPrec + 64

func newFloat() *big.Float { return new(big.Float).SetPrec(workPrec) }

func ratFloat(r *big.Rat) *big.Float { return newFloat().SetRat(r) }

// bigLn2 is ln 2 at workPrec bits, 2 atanh(1/3).
var bigLn2 = func() *big.Float {
	return bigAtanh2(newFloat().Quo(newFloat().SetInt64(1), newFloat().SetInt64(3)))
}()

// bigAtanh2 returns 2 atanh(z) = ln((1+z)/(1-z)) for |z| <= 1/3, by its series
// 2 (z + z^3/3 + z^5/5 + ...), summed until a term no longer changes the sum.
func bigAtanh2(z *big.Float) *big.Float {
	z2 := newFloat().Mul(z, z)
	term := newFloat().Set(z) // z^(2k+1)
	sum := newFloat().Set(z)
	for k := int64(1); ; k++ {
		term.Mul(term, z2)
		add := newFloat().Quo(term, newFloat().SetInt64(2*k+1))
		if add.Sign() == 0 || add.MantExp(nil)-sum.MantExp(nil) < -workPrec-2 {
			break
		}
		sum.Add(sum, add)
	}
	return sum.Mul(sum, newFloat().SetInt64(2))
}

// bigLn returns ln x for x > 0: x = mant * 2^exp with mant in [0.5, 1), ln x = exp ln 2 + ln mant,
// ln mant = 2 atanh((mant-1)/(mant+1)), the argument of atanh in [-1/3, 0).
func bigLn(x *big.Float) *big.Float {
	mant := newFloat()
	exp := x.MantExp(mant)
	one := newFloat().SetInt64(1)
	z := newFloat().Quo(newFloat().Sub(mant, one), newFloat().Add(mant, one))
	ln := bigAtanh2(z)
	return ln.Add(ln, newFloat().Mul(newFloat().SetInt64(int64(exp)), bigLn2))
}

// bigExp returns e^x: x = k ln 2 + r with |r| <= ln 2 / 2, e^r from its Taylor series on r/2^16
// squared 16 times, then multiplied by 2^k.
func bigExp(x *big.Float) *big.Float {
	kf := newFloat().Quo(x, bigLn2)
	k, _ := kf.Int64() // truncated, then rounded below
	if frac := newFloat().Sub(kf, newFloat().SetInt64(k)); frac.Cmp(newFloat().SetFloat64(0.5)) > 0 {
		k++
	} else if frac.Cmp(newFloat().SetFloat64(-0.5)) < 0 {
		k--
	}
	r := newFloat().Sub(x, newFloat().Mul(newFloat().SetInt64(k), bigLn2))
	const halvings = 16
	r.SetMantExp(r, -halvings)
	sum := newFloat().SetInt64(1)
	term := newFloat().SetInt64(1)
	for n := int64(1); ; n++ {
		term.Mul(term, r)
		term.Quo(term, newFloat().SetInt64(n))
		if term.Sign() == 0 || term.MantExp(nil) < -workPrec-2 {
			break
		}
		sum.Add(sum, term)
	}
	for range halvings {
		sum.Mul(sum, sum)
	}
	return sum.SetMantExp(sum, int(k))
}

// pqLuminance returns the luminance, in cd/m², of the PQ signal num/den (den > 0), clamped to [0, 1]:
// 0 at or below 0 and 10000 at or above 1, exactly, the EOTF evaluated at workPrec bits in between.
func pqLuminance(num, den *big.Int) *big.Float {
	if num.Sign() <= 0 {
		return newFloat()
	}
	if num.Cmp(den) >= 0 {
		return newFloat().SetInt64(10000)
	}
	e := newFloat().Quo(newFloat().SetInt(num), newFloat().SetInt(den))
	p := bigExp(newFloat().Mul(bigLn(e), ratFloat(pqInvM2)))
	n := newFloat().Sub(p, ratFloat(pqC1))
	if n.Sign() <= 0 {
		return newFloat()
	}
	d := newFloat().Sub(ratFloat(pqC2), newFloat().Mul(ratFloat(pqC3), p))
	l := bigExp(newFloat().Mul(bigLn(newFloat().Quo(n, d)), ratFloat(pqInvM1)))
	return l.Mul(l, newFloat().SetInt64(10000))
}

// ceilScaled returns the smallest integer at or above l * scale.
func ceilScaled(l *big.Float, scale int64) uint64 {
	v := newFloat().Mul(l, newFloat().SetInt64(scale))
	i, acc := v.Uint64()
	if acc == big.Below {
		i++
	}
	return i
}

// tableSize is the number of steps of the table of the PQ EOTF: its entries are at the signals
// i/tableSize, i from 0 to tableSize.
const tableSize = 65535

// pqTableBytes is the table of the PQ EOTF (see pqTable), written by TestPQTable run with
// LIGHTLEVEL_WRITE_TABLE=1 (table_test.go): its entry i is the luminance of the signal i/65535, in
// µcd/m², rounded up, a little-endian uint64 per entry.
//
//go:embed pq_table.bin
var pqTableBytes []byte

// pqTableSHA256 is the SHA-256 of pq_table.bin, checked before the table is first used.
const pqTableSHA256 = "4d40db790b97d5af679b21751e487224442066b4c41e24d2f7e11fe2599ce81e"

// pqTable is pqTableBytes read, with one more entry repeating its last, so that the interpolation
// of a signal at 1 reads an entry after it (see Measure.luminance); an error when pq_table.bin is
// not the committed table. Read once, when New first needs it.
var pqTable = sync.OnceValues(func() ([]uint64, error) {
	sum := sha256.Sum256(pqTableBytes)
	if hex.EncodeToString(sum[:]) != pqTableSHA256 || len(pqTableBytes) != (tableSize+1)*8 {
		return nil, fmt.Errorf("pq_table.bin is not the committed table: %d bytes, SHA-256 %x", len(pqTableBytes), sum)
	}
	table := make([]uint64, tableSize+2)
	for i := range tableSize + 1 {
		table[i] = binary.LittleEndian.Uint64(pqTableBytes[i*8:])
	}
	table[tableSize+1] = table[tableSize]
	return table, nil
})

// tableEntry computes the entry i of the table (see pqTableBytes): the luminance of the signal
// i/65535 in µcd/m², rounded up.
func tableEntry(i int) uint64 {
	return ceilScaled(pqLuminance(big.NewInt(int64(i)), big.NewInt(tableSize)), 1_000_000)
}
