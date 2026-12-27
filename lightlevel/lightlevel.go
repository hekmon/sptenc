// Package lightlevel measures the content light level of pictures coded with the PQ transfer
// (SMPTE ST 2084): MaxCLL, the light of the brightest pixel, and MaxFALL, the largest average light
// of a frame, in cd/m², the two values HDR10's static metadata declare beside the mastering display.
//
// A Measure is given the frames of a stream one after the other, as a decoder writes them raw
// (planar, no padding, 16-bit samples little-endian), and gives the two values of every frame it
// was given (Result). It knows nothing of how the frames are decoded: the caller says what they
// are (Config), and feeds them. It imports the standard library alone, and nothing of sptenc: the
// measure is a computation on frames, not a command of ffmpeg, so the package ffmpeg does not
// import it, and what joins the two is in cmd/sptenc (lightlevel.go).
//
// # WHAT IS MEASURED
//
// For every pixel of every frame, its R', G' and B' (from Y'CbCr with the matrix and the range the
// stream declares, the chroma interpolated at the luma sample's position, see Siting; an RGB
// stream's own R'G'B'), their maximum m clamped to [0, 1], and the light of m through the PQ EOTF,
// 10000 * EOTF(m) cd/m² (the EOTF is monotonic: the light of the maximum is the maximum of the
// three lights). MaxCLL is the largest of those over every pixel of every frame, MaxFALL the largest
// over the frames of their mean over every pixel of the frame. The definition is that of the public
// tools measuring them (Psychtoolbox's ComputeHDRStaticMetadataType1ContentLightLevels citing
// CTA-861-G Annex P, MaxCLLFindAVS, Telestream's Light Level filters, which take max(R,G,B) of RGB
// pictures); CTA-861.3 itself was not read.
//
//   - The whole picture: letterbox bars included. Excluding them needs a detection of the active
//     area, a threshold of its own; the bars are light the display emits too.
//   - The strict maximum, no percentile: what every source found takes.
//   - The value is the light level of the pictures measured: of the pictures given, not a bound on
//     another encode of them. Encodes of two 4K PQ excerpts with libx265 at QP 18 and 30 measured a
//     MaxCLL 0.2% to 11.4% below their source's and the same MaxFALL (BENCHMARKS.md, Measured
//     content light levels): an encode moves it, by an amount its content and QP decide.
//
// # WHY INTEGERS
//
// R', G' and B' are computed in exact integer arithmetic from the samples: each is a numerator over
// one denominator common to the stream (its range, its matrix, its bit depth), and no float takes
// part in the computation of a pixel. ffmpeg's own conversion is not exact (its 16-bit RGB put the
// white of a limited range 10-bit stream, code 940, at 65283 of 65535 instead of 65535, whose light
// is 3.6% below the 10000 cd/m² of that white: BENCHMARKS.md, Measured content light levels), and
// floats would leave the result to the order of the operations and to the compiler's fusion of
// multiply-adds, which changes from one platform to another. In integers a result is the same on every platform, at any
// number of threads (the sums of a frame are added in any order and give the same total).
//
// # WHY MAXCLL IS EXACT AND MAXFALL AN UPPER BOUND OF THE EXACT MEAN
//
// The EOTF being monotonic, MaxCLL is the light of the largest numerator of max(R', G', B') met, an
// exact integer: the EOTF is evaluated once, at the end, with math/big at 256 bits, and rounded up
// to an integer number of cd/m² (see pqLuminance).
//
// MaxFALL needs the light of every pixel. It is read from a table of the EOTF at the 65,536 signals
// i/65535 (pq_table.bin, evaluated with the same math/big code and committed, its SHA-256 checked
// when it is loaded, each entry rounded up to an integer number of µcd/m²), interpolated linearly
// between the two entries around the pixel's signal, the position between them rounded up. The EOTF
// is convex on [0, 1] (TestPQConvex), so the chord between two entries lies above the curve: the
// light given to a pixel is never below its exact light, and above it by at most 30 µcd/m² (near
// the top of the curve, where it bends most: TestLuminanceAtOrAbove). The lights of a frame are
// summed exactly, in µcd/m² (an uint64: pictures of up to 2^30 pixels), and the largest sum is
// divided by the number of pixels and rounded up once, at the end. MaxFALL is the exact maximum
// rounded up, or one more where the exact one lies within 30 µcd/m² below an integer.
//
// Both are rounded up because they are integers the metadata declare, and the convention picks a
// side: a rounded down MaxCLL would declare a pixel brighter than the value.
//
// The tests hold both against a reference computing every pixel with math/big
// (TestAgainstReference), and against pictures computed by hand for every siting (TestHandComputed,
// TestSitings).
//
// # LIMITS
//
//   - Chroma is interpolated linearly at the siting the stream declares (see Siting): a convention,
//     what the definition does not say. Each luma sample given the chroma sample nearest it instead,
//     MaxCLL came out 2.5% higher on a 4:2:0 excerpt of a UHD Blu-ray remux and 28.8% higher on a
//     4:2:2 ProRes excerpt, MaxFALL the same on both (BENCHMARKS.md, Measured content light levels).
//   - The matrices are those of non-constant luminance (Matrix); RGB pictures are read as full range
//     integers. Float samples are not taken.
package lightlevel

import (
	"errors"
	"fmt"
	"math/big"
	"math/bits"
	"runtime"
	"sync"
)

// Siting is where the chroma samples of a subsampled picture lie against the luma ones, as
// H.273's chroma sample location types number them (ffmpeg's chroma_location: left, center,
// topleft, top, bottomleft, bottom). A stream declaring none is read as SitingLeft, what HEVC and
// H.264 decoders assume when the stream does not say.
//
// The chroma of each luma sample is interpolated linearly from the two nearest chroma samples on
// each subsampled axis, weights in quarters, the samples past an edge being the edge's:
//   - horizontally (4:2:0, 4:2:2): cosited with the even luma columns for the left sitings (the even
//     columns take their chroma sample, the odd ones the mean of their two neighbours), half a
//     luma sample to the right of them for the others (3/4 of the nearer sample, 1/4 of the farther);
//   - vertically (4:2:0, 4:4:0): half a luma row below the even rows for SitingLeft and
//     SitingCenter, cosited with the even rows for the top sitings, with the odd rows for the bottom
//     ones.
type Siting int

// The chroma sample locations, numbered as H.273's types 0 to 5.
const (
	SitingLeft Siting = iota
	SitingCenter
	SitingTopLeft
	SitingTop
	SitingBottomLeft
	SitingBottom
)

// String names a siting as ffmpeg does.
func (s Siting) String() string {
	switch s {
	case SitingLeft:
		return "left"
	case SitingCenter:
		return "center"
	case SitingTopLeft:
		return "topleft"
	case SitingTop:
		return "top"
	case SitingBottomLeft:
		return "bottomleft"
	case SitingBottom:
		return "bottom"
	}
	return fmt.Sprintf("Siting(%d)", int(s))
}

// horizontallyCosited tells the left sitings, whose chroma samples lie on the even luma columns.
func (s Siting) horizontallyCosited() bool {
	return s == SitingLeft || s == SitingTopLeft || s == SitingBottomLeft
}

// Matrix is a matrix of non-constant luminance from R'G'B' to Y'CbCr, by its Kr and Kb in
// ten-thousandths (Kg = 1 - Kr - Kb): the integers the conversion is computed with, each standard
// defining them to 4 decimals.
type Matrix struct {
	Kr, Kb int
}

// The matrices of the standards, named as ffmpeg names them.
var (
	MatrixBT2020NC  = Matrix{Kr: 2627, Kb: 593}  // bt2020nc, ITU-R BT.2020 non-constant luminance
	MatrixBT709     = Matrix{Kr: 2126, Kb: 722}  // bt709
	MatrixBT601     = Matrix{Kr: 2990, Kb: 1140} // smpte170m, bt470bg
	MatrixFCC       = Matrix{Kr: 3000, Kb: 1100} // fcc
	MatrixSMPTE240M = Matrix{Kr: 2120, Kb: 870}  // smpte240m
)

// MaxThreads bounds Config.Threads.
const MaxThreads = 1024

// maxPixels bounds the picture size: the sum of a frame's lights, at most 10^10 µcd/m² a pixel,
// is an uint64.
const maxPixels = 1 << 30

// Config describes the frames a Measure is given.
type Config struct {
	Width, Height int
	// BitDepth is the bits of a sample, 8 to 16: one byte a sample at 8, two little-endian bytes
	// above (ffmpeg's ...le formats).
	BitDepth int
	// RGB tells planar R'G'B' frames, in ffmpeg's order (G, then B, then R: its gbrp formats), read
	// as full range; Y'CbCr otherwise (Y, then Cb, then Cr).
	RGB bool
	// ChromaShiftX and ChromaShiftY are the subsampling of a Y'CbCr picture's chroma, 0 or 1 each:
	// 1 and 1 for 4:2:0, 1 and 0 for 4:2:2, 0 and 1 for 4:4:0, 0 and 0 for 4:4:4. 0 for RGB.
	ChromaShiftX, ChromaShiftY int
	// FullRange tells Y'CbCr samples in the full range, the limited one otherwise.
	FullRange bool
	// Matrix converts Y'CbCr to R'G'B'.
	Matrix Matrix
	// Siting is where the chroma of a subsampled picture lies (see Siting).
	Siting Siting
	// Threads is the number of goroutines a frame is computed on, 0 for runtime.GOMAXPROCS(0), at
	// most MaxThreads; the results do not depend on it.
	Threads int
}

// Result is what a Measure found.
type Result struct {
	// Frames is the number of frames measured.
	Frames int
	// MaxCLL and MaxFALL are in cd/m², rounded up: 0 and 0 when no pixel is above 0 cd/m².
	MaxCLL, MaxFALL int
	// Clamped tells that MaxCLL is 10000 because a pixel's R', G' or B' came out above 1 from its
	// Y'CbCr, read as 1: a reconstruction overshoot, not a signal of 1.
	Clamped bool
}

// Union is the result of the frames of two measures: the largest of each value, the frames of
// both. It is the measure of their frames together: the rounding up commutes with the maximum.
func Union(a, b Result) Result {
	u := Result{Frames: a.Frames + b.Frames, MaxCLL: max(a.MaxCLL, b.MaxCLL), MaxFALL: max(a.MaxFALL, b.MaxFALL)}
	u.Clamped = (a.Clamped && a.MaxCLL == u.MaxCLL) || (b.Clamped && b.MaxCLL == u.MaxCLL)
	return u
}

// Measure measures the light level of the frames written to it. It is not safe for concurrent use.
type Measure struct {
	config    Config
	threads   int
	bytes     int // per sample
	frameSize int
	cw, ch    int // the chroma planes' size
	// the conversion: m = max(R', G', B') * d, from yScale * Y - yOffset and the chroma terms
	// (see frame)
	d                  int64
	yScale, yOffset    int64
	cOffset            int64 // 16 * the chroma's zero
	cR, cB, cGb, cGr   int64
	rgbShift           uint // RGB: the shift making d at least 2^33
	inv, invFrac       uint64
	table              []uint64
	hi0, hi1, vi0, vi1 []int   // the chroma samples of each luma column and row
	hw0, hw1, vw0, vw1 []int64 // and their weights, in quarters
	workers            []*worker
	frames             int
	maxM, rawMax       int64  // the largest numerator, clamped to [0, d] and as computed
	maxSum             uint64 // the largest sum of a frame's lights, in µcd/m²
}

type worker struct {
	y, cb, cr, vcb, vcr []int64
	sum                 uint64
	rawMax              int64
}

// New returns a Measure of frames described by config.
func New(config Config) (*Measure, error) {
	if config.Width <= 0 || config.Height <= 0 {
		return nil, fmt.Errorf("invalid picture size %dx%d", config.Width, config.Height)
	}
	if config.Width*config.Height > maxPixels {
		return nil, fmt.Errorf("pictures of %dx%d are over the %d pixels the sums can hold", config.Width, config.Height, maxPixels)
	}
	if config.BitDepth < 8 || config.BitDepth > 16 {
		return nil, fmt.Errorf("invalid bit depth %d: 8 to 16", config.BitDepth)
	}
	if config.ChromaShiftX < 0 || config.ChromaShiftX > 1 || config.ChromaShiftY < 0 || config.ChromaShiftY > 1 {
		return nil, fmt.Errorf("invalid chroma subsampling %d, %d: 0 or 1 each", config.ChromaShiftX, config.ChromaShiftY)
	}
	if config.RGB && (config.ChromaShiftX != 0 || config.ChromaShiftY != 0) {
		return nil, errors.New("RGB pictures have no subsampled chroma")
	}
	if config.Siting < SitingLeft || config.Siting > SitingBottom {
		return nil, fmt.Errorf("invalid chroma siting %d", int(config.Siting))
	}
	if !config.RGB && (config.Matrix.Kr <= 0 || config.Matrix.Kb <= 0 || config.Matrix.Kr+config.Matrix.Kb >= 10000) {
		return nil, fmt.Errorf("invalid matrix Kr %d, Kb %d (ten-thousandths)", config.Matrix.Kr, config.Matrix.Kb)
	}
	threads := config.Threads
	switch {
	case threads < 0 || threads > MaxThreads:
		return nil, fmt.Errorf("invalid number of threads %d: 0 to %d", threads, MaxThreads)
	case threads == 0:
		threads = runtime.GOMAXPROCS(0)
	}
	threads = min(threads, config.Height)
	table, err := pqTable()
	if err != nil {
		return nil, err
	}
	m := &Measure{config: config, threads: threads, table: table, bytes: 1}
	if config.BitDepth > 8 {
		m.bytes = 2
	}
	m.cw = (config.Width + 1<<config.ChromaShiftX - 1) >> config.ChromaShiftX
	m.ch = (config.Height + 1<<config.ChromaShiftY - 1) >> config.ChromaShiftY
	if config.RGB {
		m.frameSize = 3 * config.Width * config.Height * m.bytes
		m.d = int64(1)<<config.BitDepth - 1
		for m.d < 1<<33 {
			m.d <<= 1
			m.rgbShift++
		}
	} else {
		m.frameSize = (config.Width*config.Height + 2*m.cw*m.ch) * m.bytes
		if err = m.setConversion(); err != nil {
			return nil, err
		}
	}
	// the reciprocals of the luminance (see luminance), d being in [2^33, 2^62)
	m.inv = reciprocal(new(big.Int).Lsh(big.NewInt(tableSize), 64), m.d, false)
	m.invFrac = reciprocal(new(big.Int).Lsh(big.NewInt(1), 96), m.d, true)
	m.setInterpolation()
	m.workers = make([]*worker, threads)
	for i := range m.workers {
		w := &worker{y: make([]int64, config.Width)}
		if !config.RGB {
			w.cb, w.cr = make([]int64, m.cw), make([]int64, m.cw)
			w.vcb, w.vcr = make([]int64, m.cw), make([]int64, m.cw)
		} else {
			w.cb, w.cr = make([]int64, config.Width), make([]int64, config.Width)
		}
		m.workers[i] = w
	}
	return m, nil
}

// reciprocal returns floor(n/d), plus one when up.
func reciprocal(n *big.Int, d int64, up bool) uint64 {
	q := new(big.Int).Quo(n, big.NewInt(d))
	if up {
		q.Add(q, big.NewInt(1))
	}
	return q.Uint64()
}

// setConversion computes the integers of the Y'CbCr to R'G'B' conversion. With y and c the samples
// normalised by the range (y = (Y - y0)/ys, c = (C - c0)/cs) and the matrix's Kr, Kb and Kg:
//
//	R' = y + 2 (1 - Kr) cr
//	B' = y + 2 (1 - Kb) cb
//	G' = y - 2 Kb (1 - Kb) / Kg cb - 2 Kr (1 - Kr) / Kg cr
//
// Over the common denominator ys cs 10000 kg (the K in ten-thousandths), every term is an integer
// coefficient times a sample less its zero; the coefficients and the denominator are divided by
// their greatest common divisor, and the chroma, interpolated in sixteenths (see Siting), is
// matched by a luma and a denominator times 16. A numerator must hold in an int64 for every sample
// a frame can hold (any 16-bit value, whatever the bit depth): checked here, so that no
// computation of a frame can overflow.
func (m *Measure) setConversion() error {
	depth := m.config.BitDepth
	s := int64(1) << (depth - 8)
	var y0, ys, c0, cs int64
	if m.config.FullRange {
		y0, ys, c0, cs = 0, int64(1)<<depth-1, int64(1)<<(depth-1), int64(1)<<depth-1
	} else {
		y0, ys, c0, cs = 16*s, 219*s, 128*s, 224*s
	}
	kr, kb := int64(m.config.Matrix.Kr), int64(m.config.Matrix.Kb)
	kg := 10000 - kr - kb
	coef := []int64{
		cs * 10000 * kg,            // Y
		ys * 2 * (10000 - kr) * kg, // Cr in R'
		ys * 2 * (10000 - kb) * kg, // Cb in B'
		ys * 2 * kb * (10000 - kb), // Cb in G'
		ys * 2 * kr * (10000 - kr), // Cr in G'
	}
	g := coef[0]
	for _, c := range coef[1:] {
		g = gcd(g, c)
	}
	for i := range coef {
		coef[i] /= g
	}
	d := ys * coef[0] // ys cs 10000 kg / g
	// the bound of every numerator, in big integers: the largest sample less its zero, either way
	maxSample := int64(255)
	if m.bytes == 2 {
		maxSample = 65535
	}
	maxY := big.NewInt(max(y0, maxSample-y0))
	maxC := big.NewInt(16 * max(c0, maxSample-c0))
	yTerm := new(big.Int).Mul(maxY, big.NewInt(16*coef[0]))
	bound := func(chroma ...int64) *big.Int {
		b := new(big.Int).Set(yTerm)
		for _, c := range chroma {
			b.Add(b, new(big.Int).Mul(maxC, big.NewInt(c)))
		}
		return b
	}
	limit := new(big.Int).Lsh(big.NewInt(1), 62)
	for _, b := range []*big.Int{bound(coef[1]), bound(coef[2]), bound(coef[3], coef[4]), big.NewInt(16 * d)} {
		if b.Cmp(limit) >= 0 {
			return fmt.Errorf("the conversion of %d-bit samples with Kr %d and Kb %d does not hold in 64 bits", depth, kr, kb)
		}
	}
	m.d = 16 * d
	m.yScale, m.yOffset = 16*coef[0], 16*y0*coef[0]
	m.cOffset = 16 * c0
	m.cR, m.cB, m.cGb, m.cGr = coef[1], coef[2], coef[3], coef[4]
	if m.d < 1<<33 {
		// every coefficient times 2^k, d with them: at most 2^33/d more, which the bound above
		// leaves room for only where d is small, checked again
		k := uint(0)
		for m.d<<k < 1<<33 {
			k++
		}
		for _, b := range []*big.Int{bound(coef[1]), bound(coef[2]), bound(coef[3], coef[4])} {
			if b.Lsh(b, k).Cmp(limit) >= 0 {
				return fmt.Errorf("the conversion of %d-bit samples with Kr %d and Kb %d does not hold in 64 bits", depth, kr, kb)
			}
		}
		m.d <<= k
		m.yScale <<= k
		m.yOffset <<= k
		m.cR, m.cB, m.cGb, m.cGr = m.cR<<k, m.cB<<k, m.cGb<<k, m.cGr<<k
	}
	return nil
}

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// setInterpolation computes, for every luma column and row, the two chroma samples it is
// interpolated from and their weights in quarters (see Siting).
func (m *Measure) setInterpolation() {
	clamp := func(i, n int) int { return max(0, min(i, n-1)) }
	axis := func(n, cn, shift int, cosited, bottom bool) (i0, i1 []int, w0, w1 []int64) {
		i0, i1, w0, w1 = make([]int, n), make([]int, n), make([]int64, n), make([]int64, n)
		for x := range n {
			k := x >> shift
			switch {
			case shift == 0:
				i0[x], i1[x], w0[x], w1[x] = clamp(x, cn), clamp(x, cn), 4, 0
			case cosited && !bottom: // samples on the even positions
				if x&1 == 0 {
					i0[x], i1[x], w0[x], w1[x] = clamp(k, cn), clamp(k, cn), 4, 0
				} else {
					i0[x], i1[x], w0[x], w1[x] = clamp(k, cn), clamp(k+1, cn), 2, 2
				}
			case bottom: // samples on the odd positions
				if x&1 == 1 {
					i0[x], i1[x], w0[x], w1[x] = clamp(k, cn), clamp(k, cn), 4, 0
				} else {
					i0[x], i1[x], w0[x], w1[x] = clamp(k-1, cn), clamp(k, cn), 2, 2
				}
			default: // samples half a position after the even ones
				if x&1 == 0 {
					i0[x], i1[x], w0[x], w1[x] = clamp(k-1, cn), clamp(k, cn), 1, 3
				} else {
					i0[x], i1[x], w0[x], w1[x] = clamp(k, cn), clamp(k+1, cn), 3, 1
				}
			}
		}
		return
	}
	s := m.config.Siting
	m.hi0, m.hi1, m.hw0, m.hw1 = axis(m.config.Width, m.cw, m.config.ChromaShiftX, s.horizontallyCosited(), false)
	m.vi0, m.vi1, m.vw0, m.vw1 = axis(m.config.Height, m.ch, m.config.ChromaShiftY,
		s == SitingTopLeft || s == SitingTop, s == SitingBottomLeft || s == SitingBottom)
}

// FrameSize is the size in bytes of a frame.
func (m *Measure) FrameSize() int {
	return m.frameSize
}

// Write measures the frames of p, which must hold a whole number of them (an empty p included).
func (m *Measure) Write(p []byte) (int, error) {
	if len(p)%m.frameSize != 0 {
		return 0, fmt.Errorf("%d bytes are not a whole number of frames of %d bytes", len(p), m.frameSize)
	}
	for off := 0; off < len(p); off += m.frameSize {
		m.frame(p[off : off+m.frameSize])
	}
	return len(p), nil
}

// frame measures one frame, its rows shared among the workers.
func (m *Measure) frame(f []byte) {
	h := m.config.Height
	var wg sync.WaitGroup
	for i, w := range m.workers {
		w.sum, w.rawMax = 0, 0
		first, last := i*h/len(m.workers), (i+1)*h/len(m.workers)
		wg.Go(func() {
			for y := first; y < last; y++ {
				if m.config.RGB {
					m.rgbRow(w, f, y)
				} else {
					m.yuvRow(w, f, y)
				}
			}
		})
	}
	wg.Wait()
	var sum uint64
	for _, w := range m.workers {
		sum += w.sum
		m.rawMax = max(m.rawMax, w.rawMax)
	}
	m.maxSum = max(m.maxSum, sum)
	m.maxM = max(0, min(m.rawMax, m.d))
	m.frames++
}

// samples reads n samples of a plane from its sample start into dst.
func (m *Measure) samples(dst []int64, plane []byte, start int) {
	if m.bytes == 1 {
		for i, b := range plane[start : start+len(dst)] {
			dst[i] = int64(b)
		}
		return
	}
	src := plane[2*start : 2*(start+len(dst))]
	for i := range dst {
		dst[i] = int64(src[2*i]) | int64(src[2*i+1])<<8
	}
}

// yuvRow measures the luma row y of a Y'CbCr frame.
func (m *Measure) yuvRow(w *worker, f []byte, y int) {
	width := m.config.Width
	lumaPlane := width * m.config.Height * m.bytes
	chromaPlane := m.cw * m.ch * m.bytes
	planeY, planeCb, planeCr := f[:lumaPlane], f[lumaPlane:lumaPlane+chromaPlane], f[lumaPlane+chromaPlane:]
	m.samples(w.y, planeY, y*width)
	// the chroma of the row, vertically interpolated, in quarters
	r0, r1, w0, w1 := m.vi0[y], m.vi1[y], m.vw0[y], m.vw1[y]
	m.samples(w.cb, planeCb, r0*m.cw)
	m.samples(w.cr, planeCr, r0*m.cw)
	for i := range w.vcb {
		w.vcb[i], w.vcr[i] = w0*w.cb[i], w0*w.cr[i]
	}
	if w1 != 0 {
		m.samples(w.cb, planeCb, r1*m.cw)
		m.samples(w.cr, planeCr, r1*m.cw)
		for i := range w.vcb {
			w.vcb[i] += w1 * w.cb[i]
			w.vcr[i] += w1 * w.cr[i]
		}
	}
	var sum uint64
	rawMax := w.rawMax
	for x, luma := range w.y {
		i0, i1, h0, h1 := m.hi0[x], m.hi1[x], m.hw0[x], m.hw1[x]
		cb := h0*w.vcb[i0] + h1*w.vcb[i1] - m.cOffset
		cr := h0*w.vcr[i0] + h1*w.vcr[i1] - m.cOffset
		yy := m.yScale*luma - m.yOffset
		v := yy + m.cR*cr
		if b := yy + m.cB*cb; b > v {
			v = b
		}
		if g := yy - m.cGb*cb - m.cGr*cr; g > v {
			v = g
		}
		rawMax = max(rawMax, v)
		sum += m.luminance(v)
	}
	w.sum += sum
	w.rawMax = rawMax
}

// rgbRow measures the row y of an RGB frame.
func (m *Measure) rgbRow(w *worker, f []byte, y int) {
	width := m.config.Width
	plane := width * m.config.Height * m.bytes
	m.samples(w.y, f[:plane], y*width)           // G
	m.samples(w.cb, f[plane:2*plane], y*width)   // B
	m.samples(w.cr, f[2*plane:3*plane], y*width) // R
	var sum uint64
	rawMax := w.rawMax
	for x, g := range w.y {
		v := max(g, w.cb[x], w.cr[x]) << m.rgbShift
		rawMax = max(rawMax, v)
		sum += m.luminance(v)
	}
	w.sum += sum
	w.rawMax = rawMax
}

// luminance returns the light, in µcd/m², of the signal v/d clamped to [0, 1], at or above its exact
// value: the table's entries around the signal, interpolated linearly (see WHY MAXCLL IS EXACT AND
// MAXFALL AN UPPER BOUND OF THE EXACT MEAN). The signal's position in the table is v*65535/d,
// computed with the reciprocal inv (floor(65535 * 2^64 / d)), which gives the integer part or one
// less, then corrected by the exact remainder; the position between the two entries is the
// remainder over d in 2^-32ths, rounded up with the reciprocal invFrac (floor(2^96 / d) + 1), see
// position.
func (m *Measure) luminance(v int64) uint64 {
	if v <= 0 {
		return 0
	}
	if uint64(v) >= uint64(m.d) {
		return m.table[tableSize]
	}
	q, t := m.position(v)
	base := m.table[q]
	return base + ((m.table[q+1]-base)*t+(1<<32-1))>>32
}

// position returns where the signal v/d (0 < v < d) lies in the table: the entry q below it, and
// t, its distance from q in 2^-32ths of an entry, never below the exact distance, so that the
// light interpolated is never below the chord's at the exact position (TestPositionAtOrAbove).
//
// # WHY t++
//
// The exact distance is r * 2^32 / d, r the remainder of v*65535 over d. invFrac is above 2^96 / d,
// so the high word of r * invFrac is floor(r * 2^32 / d) or more, but in almost every case that very
// floor: below the exact distance whenever d does not divide r * 2^32, which is nearly always. One
// more makes it the ceiling or above: the distance rounded up, as the interpolation must be, by at
// most 2^-32 of an entry beyond the ceiling (TestPositionAtOrAbove). The chord's own slack above the
// curve (TestLuminanceAtOrAbove) would hide its absence, the light still coming out above the
// curve's, which is why the position is held to the exact one by a test of its own.
func (m *Measure) position(v int64) (q, t uint64) {
	d := uint64(m.d)
	q, _ = bits.Mul64(uint64(v), m.inv)
	// the remainder, under 2d: its low word alone, the products' low words taken modulo 2^64
	r := uint64(v)*tableSize - q*d
	if r >= d {
		q++
		r -= d
	}
	t, _ = bits.Mul64(r, m.invFrac)
	t++
	return q, t
}

// Result returns what the frames written so far measure.
func (m *Measure) Result() Result {
	r := Result{Frames: m.frames, Clamped: m.rawMax > m.d}
	if m.frames == 0 {
		return r
	}
	r.MaxCLL = int(ceilScaled(pqLuminance(big.NewInt(m.maxM), big.NewInt(m.d)), 1))
	pixels := uint64(m.config.Width) * uint64(m.config.Height) * 1_000_000
	r.MaxFALL = int((m.maxSum + pixels - 1) / pixels)
	return r
}
