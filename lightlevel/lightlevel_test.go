package lightlevel

import (
	"fmt"
	"go/parser"
	"go/token"
	"math"
	"math/big"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// format describes the frames of a test: planes as ffmpeg writes them raw.
type format struct {
	name   string
	depth  int
	sx, sy int
	rgb    bool
}

var formats = []format{
	{"yuv420p", 8, 1, 1, false},
	{"yuv420p10le", 10, 1, 1, false},
	{"yuv422p10le", 10, 1, 0, false},
	{"yuv440p12le", 12, 0, 1, false},
	{"yuv444p12le", 12, 0, 0, false},
	{"yuv420p16le", 16, 1, 1, false},
	{"gbrp", 8, 0, 0, true},
	{"gbrp10le", 10, 0, 0, true},
	{"gbrp16le", 16, 0, 0, true},
}

// frame is a test frame's samples, plane by plane (Y, Cb, Cr or G, B, R).
type frame struct {
	w, h, cw, ch int
	planes       [3][]int
}

func newFrame(f format, w, h int) *frame {
	fr := &frame{w: w, h: h, cw: w, ch: h}
	if !f.rgb {
		fr.cw = (w + 1<<f.sx - 1) >> f.sx
		fr.ch = (h + 1<<f.sy - 1) >> f.sy
	}
	fr.planes[0] = make([]int, w*h)
	if f.rgb {
		fr.planes[1], fr.planes[2] = make([]int, w*h), make([]int, w*h)
	} else {
		fr.planes[1], fr.planes[2] = make([]int, fr.cw*fr.ch), make([]int, fr.cw*fr.ch)
	}
	return fr
}

// bytes writes the frame as ffmpeg's rawvideo muxer does: plane after plane, 16-bit samples
// little-endian above 8 bits.
func (fr *frame) bytes(f format) []byte {
	var b []byte
	for _, plane := range fr.planes {
		for _, v := range plane {
			if f.depth > 8 {
				b = append(b, byte(v), byte(v>>8))
			} else {
				b = append(b, byte(v))
			}
		}
	}
	return b
}

// pqFloat is the PQ EOTF in float64, written apart from the package's: math.Pow on the
// constants of SMPTE ST 2084.
func pqFloat(e float64) float64 {
	if e <= 0 {
		return 0
	}
	if e >= 1 {
		return 10000
	}
	const (
		m1 = 2610.0 / 16384
		m2 = 2523.0 / 4096 * 128
		c1 = 3424.0 / 4096
		c2 = 2413.0 / 4096 * 32
		c3 = 2392.0 / 4096 * 32
	)
	p := math.Pow(e, 1/m2)
	n := math.Max(p-c1, 0)
	return 10000 * math.Pow(n/(c2-c3*p), 1/m1)
}

// chromaAt interpolates a chroma plane (cn samples on an axis) at luma position x: the chroma
// sample i lies at luma position 2i+offset (offset 0 cosited with the even positions, 0.5 between,
// 1 on the odd ones), and x reads between the two samples around it, linearly, positions past the
// first and the last sample taking theirs. Written from the sitings' geometry, apart from the
// package's tables of weights.
func chromaAt(x int, offset float64, cn int) (i0, i1 int, w1 float64) {
	u := (float64(x) - offset) / 2
	u = math.Max(0, math.Min(u, float64(cn-1)))
	i0 = int(math.Floor(u))
	i1 = min(i0+1, cn-1)
	return i0, i1, u - float64(i0)
}

// reference measures frames in float64: the normalised samples, the conversion of each standard
// written with its K, the chroma by chromaAt, the light by pqFloat. It returns MaxCLL and MaxFALL
// unrounded.
func reference(f format, full bool, mx Matrix, siting Siting, frames []*frame) (maxCLL, maxFALL float64) {
	kr, kb := float64(mx.Kr)/10000, float64(mx.Kb)/10000
	kg := 1 - kr - kb
	s := math.Ldexp(1, f.depth-8)
	y0, ys, c0, cs := 16*s, 219*s, 128*s, 224*s
	if full {
		top := math.Ldexp(1, f.depth) - 1
		y0, ys, c0, cs = 0, top, math.Ldexp(1, f.depth-1), top
	}
	hOffset, vOffset := 0.0, 0.0
	if f.sx == 1 && !(siting == SitingLeft || siting == SitingTopLeft || siting == SitingBottomLeft) {
		hOffset = 0.5
	}
	if f.sy == 1 {
		switch siting {
		case SitingLeft, SitingCenter:
			vOffset = 0.5
		case SitingBottomLeft, SitingBottom:
			vOffset = 1
		}
	}
	for _, fr := range frames {
		var sum float64
		for y := range fr.h {
			for x := range fr.w {
				var m float64
				if f.rgb {
					top := math.Ldexp(1, f.depth) - 1
					i := y*fr.w + x
					m = math.Max(float64(fr.planes[0][i]), math.Max(float64(fr.planes[1][i]), float64(fr.planes[2][i]))) / top
				} else {
					chroma := func(plane []int) float64 {
						cx0, cx1, wx := x, x, 0.0
						if f.sx == 1 {
							cx0, cx1, wx = chromaAt(x, hOffset, fr.cw)
						}
						cy0, cy1, wy := y, y, 0.0
						if f.sy == 1 {
							cy0, cy1, wy = chromaAt(y, vOffset, fr.ch)
						}
						at := func(cx, cy int) float64 { return float64(plane[cy*fr.cw+cx]) }
						top := (1-wx)*at(cx0, cy0) + wx*at(cx1, cy0)
						bottom := (1-wx)*at(cx0, cy1) + wx*at(cx1, cy1)
						return ((1-wy)*top + wy*bottom - c0) / cs
					}
					luma := (float64(fr.planes[0][y*fr.w+x]) - y0) / ys
					cb, cr := chroma(fr.planes[1]), chroma(fr.planes[2])
					r := luma + 2*(1-kr)*cr
					b := luma + 2*(1-kb)*cb
					g := luma - 2*kb*(1-kb)/kg*cb - 2*kr*(1-kr)/kg*cr
					m = math.Max(r, math.Max(g, b))
				}
				l := pqFloat(m)
				maxCLL = math.Max(maxCLL, l)
				sum += l
			}
		}
		maxFALL = math.Max(maxFALL, sum/float64(fr.w*fr.h))
	}
	return
}

func measure(t *testing.T, config Config, frames []*frame, f format) Result {
	t.Helper()
	m, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, fr := range frames {
		b := fr.bytes(f)
		if len(b) != m.FrameSize() {
			t.Fatalf("frame of %d bytes, the measure expects %d", len(b), m.FrameSize())
		}
		if _, err = m.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	return m.Result()
}

func configOf(f format, w, h int, full bool, mx Matrix, siting Siting, threads int) Config {
	return Config{Width: w, Height: h, BitDepth: f.depth, RGB: f.rgb, ChromaShiftX: f.sx, ChromaShiftY: f.sy,
		FullRange: full, Matrix: mx, Siting: siting, Threads: threads}
}

// TestAgainstReference measures random frames of every format, range, siting and of three
// matrices, at odd and even sizes, and holds MaxCLL to the ceiling of the reference's and MaxFALL
// to it or one more where the reference lies within 40 µcd/m² below an integer: the measure
// rounds up values it computes exactly (MaxCLL) or from above, by at most about 30 µcd/m² (MaxFALL,
// see TestLuminanceAtOrAbove).
func TestAgainstReference(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	matrices := []Matrix{MatrixBT2020NC, MatrixBT709, MatrixBT601}
	equalFALL, cases := 0, 0
	for _, f := range formats {
		for _, full := range []bool{false, true} {
			if f.rgb && !full {
				continue
			}
			for _, size := range [][2]int{{16, 8}, {17, 9}} {
				for siting := SitingLeft; siting <= SitingBottom; siting++ {
					for mi, mx := range matrices {
						if f.rgb && (siting != SitingLeft || mi > 0) {
							continue
						}
						top := 1<<f.depth - 1
						var frames []*frame
						for k := range 3 {
							fr := newFrame(f, size[0], size[1])
							for p := range fr.planes {
								for i := range fr.planes[p] {
									switch {
									case k == 2: // a frame of two levels, its chroma alternating
										fr.planes[p][i] = top / 3 * (1 + i%2)
									case p == 0 || f.rgb:
										fr.planes[p][i] = rng.IntN(top*7/10) + top/4
									default:
										fr.planes[p][i] = top/2 + rng.IntN(top/4) - top/8
									}
								}
							}
							frames = append(frames, fr)
						}
						name := fmt.Sprintf("%s/full=%v/%dx%d/%s/%v", f.name, full, size[0], size[1], siting, mx)
						got := measure(t, configOf(f, size[0], size[1], full, mx, siting, 0), frames, f)
						refCLL, refFALL := reference(f, full, mx, siting, frames)
						cases++
						if near := math.Abs(refCLL-math.Round(refCLL)) < 1e-6*refCLL; !near && got.MaxCLL != int(math.Ceil(refCLL)) {
							t.Errorf("%s: MaxCLL %d, the reference %.9f", name, got.MaxCLL, refCLL)
						}
						low, high := int(math.Ceil(refFALL*(1-1e-12))), int(math.Ceil(refFALL+4e-5))
						if got.MaxFALL < low || got.MaxFALL > high {
							t.Errorf("%s: MaxFALL %d, the reference %.9f", name, got.MaxFALL, refFALL)
						}
						if got.MaxFALL == int(math.Ceil(refFALL)) {
							equalFALL++
						}
						if got.Frames != 3 {
							t.Errorf("%s: %d frames measured, 3 written", name, got.Frames)
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases, MaxFALL the ceiling of the reference's in %d", cases, equalFALL)
}

// TestHandComputed measures frames whose values were computed by hand (with Python's decimal
// module at 50 digits, from the definitions of BT.2020's conversion and of the PQ EOTF): 10-bit
// limited range BT.2020 4:4:4 unless said.
func TestHandComputed(t *testing.T) {
	f444 := format{"yuv444p10le", 10, 0, 0, false}
	flat := func(f format, w, h, y, cb, cr int) *frame {
		fr := newFrame(f, w, h)
		for i := range fr.planes[0] {
			fr.planes[0][i] = y
		}
		for i := range fr.planes[1] {
			fr.planes[1][i], fr.planes[2][i] = cb, cr
		}
		return fr
	}
	cases := []struct {
		name   string
		f      format
		full   bool
		mx     Matrix
		frames []*frame
		want   Result
	}{
		{"black", f444, false, MatrixBT2020NC, []*frame{flat(f444, 8, 8, 64, 512, 512)}, Result{1, 0, 0, false}},
		// E' = (283 - 64) / 876 = 0.25: 5.15417600983...
		{"grey 0.25", f444, false, MatrixBT2020NC, []*frame{flat(f444, 8, 8, 283, 512, 512)}, Result{1, 6, 6, false}},
		// E' = 0.5: 92.24570899406...
		{"grey 0.5", f444, false, MatrixBT2020NC, []*frame{flat(f444, 8, 8, 502, 512, 512)}, Result{1, 93, 93, false}},
		{"white", f444, false, MatrixBT2020NC, []*frame{flat(f444, 8, 8, 940, 512, 512)}, Result{1, 10000, 10000, false}},
		// above the white, read as 1: clamped
		{"above white", f444, false, MatrixBT2020NC, []*frame{flat(f444, 8, 8, 1023, 512, 512)}, Result{1, 10000, 10000, true}},
		// G' = 0.86812521659..., the largest: 2908.38940459...
		{"green", f444, false, MatrixBT2020NC, []*frame{flat(f444, 4, 4, 600, 200, 200)}, Result{1, 2909, 2909, false}},
		// R' = 0.57880907126...: 199.380178766...
		{"red", f444, false, MatrixBT2020NC, []*frame{flat(f444, 4, 4, 300, 300, 700)}, Result{1, 200, 200, false}},
		// B' = 1.19827503669..., above 1: clamped
		{"blue overshoot", f444, false, MatrixBT2020NC, []*frame{flat(f444, 4, 4, 400, 900, 512)}, Result{1, 10000, 10000, true}},
		// full range 8-bit, E' = 128/255: 94.0745991723...
		{"8-bit full", format{"yuv420p", 8, 1, 1, false}, true, MatrixBT709,
			[]*frame{flat(format{"yuv420p", 8, 1, 1, false}, 6, 4, 128, 128, 128)}, Result{1, 95, 95, false}},
		// the largest frame wins MaxFALL, the brightest pixel MaxCLL, in another frame
		{"two frames", f444, false, MatrixBT2020NC,
			[]*frame{flat(f444, 4, 4, 502, 512, 512), flat(f444, 4, 4, 283, 512, 512)}, Result{2, 93, 93, false}},
	}
	// a 2x2 white block on a 64x32 grey of E' = 0.5: (2044 * 92.2457... + 4 * 10000) / 2048 =
	// 111.596791593...
	block := flat(f444, 64, 32, 502, 512, 512)
	for _, i := range []int{10*64 + 20, 10*64 + 21, 11*64 + 20, 11*64 + 21} {
		block.planes[0][i] = 940
	}
	cases = append(cases, struct {
		name   string
		f      format
		full   bool
		mx     Matrix
		frames []*frame
		want   Result
	}{"white block", f444, false, MatrixBT2020NC, []*frame{block}, Result{1, 10000, 112, false}})
	// RGB, 10-bit: G 100, B 700, R 300, the max 700/1023: 536.845492567...
	rgb := format{"gbrp10le", 10, 0, 0, true}
	fr := newFrame(rgb, 4, 2)
	for i := range fr.planes[0] {
		fr.planes[0][i], fr.planes[1][i], fr.planes[2][i] = 100, 700, 300
	}
	cases = append(cases, struct {
		name   string
		f      format
		full   bool
		mx     Matrix
		frames []*frame
		want   Result
	}{"rgb", rgb, true, Matrix{}, []*frame{fr}, Result{1, 537, 537, false}})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, h := c.frames[0].w, c.frames[0].h
			got := measure(t, configOf(c.f, w, h, c.full, c.mx, SitingLeft, 0), c.frames, c.f)
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// TestSitings holds the chroma each siting gives a luma sample, written by hand: a 4:2:0 frame of
// one luma level, its chroma 0 but for one sample at the middle, and the light of each luma
// sample, which grows with the chroma it is given, compared across them.
func TestSitings(t *testing.T) {
	// the weight, in sixteenths, of the chroma sample (1, 1) of a 4:2:0 picture on the luma sample
	// (x, y) of a 6x6 picture, x and y from 0 to 5, for each siting: the product of the horizontal
	// and vertical weights in quarters, written from the geometry of each siting
	type grid [6][6]int
	horizontal := map[bool][6]int{
		true:  {0, 2, 4, 2, 0, 0}, // cosited: column 2 is the sample's, 1 and 3 its neighbours' halves
		false: {0, 1, 3, 3, 1, 0}, // half a column after 2
	}
	vertical := map[Siting][6]int{
		SitingLeft:       {0, 1, 3, 3, 1, 0}, // half a row below 2
		SitingCenter:     {0, 1, 3, 3, 1, 0},
		SitingTopLeft:    {0, 2, 4, 2, 0, 0}, // on row 2
		SitingTop:        {0, 2, 4, 2, 0, 0},
		SitingBottomLeft: {0, 0, 2, 4, 2, 0}, // on row 3
		SitingBottom:     {0, 0, 2, 4, 2, 0},
	}
	f := format{"yuv420p16le", 16, 1, 1, false}
	for siting := SitingLeft; siting <= SitingBottom; siting++ {
		var want grid
		for y := range 6 {
			for x := range 6 {
				want[y][x] = horizontal[siting.horizontallyCosited()][x] * vertical[siting][y]
			}
		}
		// one measure per luma sample: the frame is all of one luma, so the light of the sample
		// read alone is its frame's MaxCLL; reading each sample's light from the measure's numerators
		// instead
		m, err := New(configOf(f, 6, 6, true, MatrixBT2020NC, siting, 1))
		if err != nil {
			t.Fatal(err)
		}
		fr := newFrame(f, 6, 6)
		for i := range fr.planes[0] {
			fr.planes[0][i] = 30000
		}
		for i := range fr.planes[1] {
			fr.planes[1][i], fr.planes[2][i] = 32768, 32768 // zero
		}
		fr.planes[2][1*3+1] = 32768 + 16000 // Cr of the sample (1, 1)
		b := fr.bytes(f)
		w := m.workers[0]
		for y := range 6 {
			m.yuvRow(w, b, y)
			// the row's Cr in sixteenths, less its zero, at each luma column: the one of the
			// interpolation of yuvRow
			for x := range 6 {
				cr := m.hw0[x]*w.vcr[m.hi0[x]] + m.hw1[x]*w.vcr[m.hi1[x]] - m.cOffset
				if got := int(cr / 16000); got != want[y][x] || cr%16000 != 0 {
					t.Errorf("%s: luma (%d, %d) takes %d/16 of the chroma sample (1, 1), want %d/16", siting, x, y, cr, want[y][x])
				}
			}
		}
	}
}

// TestThreads requires the same result at every number of threads.
func TestThreads(t *testing.T) {
	f := format{"yuv422p10le", 10, 1, 0, false}
	rng := rand.New(rand.NewPCG(3, 4))
	var frames []*frame
	for range 4 {
		fr := newFrame(f, 37, 23)
		for p := range fr.planes {
			for i := range fr.planes[p] {
				fr.planes[p][i] = 64 + rng.IntN(877)
			}
		}
		frames = append(frames, fr)
	}
	first := measure(t, configOf(f, 37, 23, false, MatrixBT2020NC, SitingTopLeft, 1), frames, f)
	for _, threads := range []int{3, 23, 32, 0} {
		if got := measure(t, configOf(f, 37, 23, false, MatrixBT2020NC, SitingTopLeft, threads), frames, f); got != first {
			t.Errorf("%d threads: %+v, 1 thread: %+v", threads, got, first)
		}
	}
}

// TestLargestPicture measures a 16-bit white frame of 7680x4320, the sums at their largest: MaxFALL
// 10000, no overflow.
func TestLargestPicture(t *testing.T) {
	config := Config{Width: 7680, Height: 4320, BitDepth: 16, ChromaShiftX: 1, ChromaShiftY: 1, FullRange: true,
		Matrix: MatrixBT709}
	m, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, m.FrameSize())
	luma := 7680 * 4320 * 2
	for i := 0; i < luma; i += 2 {
		b[i], b[i+1] = 0xff, 0xff
	}
	for i := luma; i < len(b); i += 2 {
		b[i], b[i+1] = 0x00, 0x80 // 32768, the chroma's zero
	}
	if _, err = m.Write(b); err != nil {
		t.Fatal(err)
	}
	if got := m.Result(); got != (Result{1, 10000, 10000, false}) {
		t.Errorf("got %+v", got)
	}
}

// TestEveryMatrixHolds builds a measure of every matrix at every bit depth and range: the bound
// of the numerators holds in 64 bits for each, which New checks.
func TestEveryMatrixHolds(t *testing.T) {
	for _, mx := range []Matrix{MatrixBT2020NC, MatrixBT709, MatrixBT601, MatrixFCC, MatrixSMPTE240M} {
		for depth := 8; depth <= 16; depth++ {
			for _, full := range []bool{false, true} {
				if _, err := New(Config{Width: 2, Height: 2, BitDepth: depth, ChromaShiftX: 1, ChromaShiftY: 1,
					FullRange: full, Matrix: mx}); err != nil {
					t.Errorf("%+v, %d bits, full %v: %s", mx, depth, full, err)
				}
			}
		}
	}
}

// TestRefusals: New refuses, by name, a configuration it can not measure (a size, a bit depth, a
// chroma subsampling, a siting, a matrix or a number of threads outside what it takes, an RGB stream
// with subsampled chroma), and a Write of more than one frame.
func TestRefusals(t *testing.T) {
	good := Config{Width: 4, Height: 4, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: MatrixBT2020NC}
	for name, change := range map[string]func(*Config){
		"size":      func(c *Config) { c.Width = 0 },
		"too large": func(c *Config) { c.Width, c.Height = 1<<16, 1<<15 },
		"depth":     func(c *Config) { c.BitDepth = 17 },
		"shift":     func(c *Config) { c.ChromaShiftX = 2 },
		"rgb chroma": func(c *Config) {
			c.RGB = true
		},
		"siting":  func(c *Config) { c.Siting = 6 },
		"matrix":  func(c *Config) { c.Matrix = Matrix{Kr: 6000, Kb: 4000} },
		"threads": func(c *Config) { c.Threads = MaxThreads + 1 },
	} {
		c := good
		change(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	m, err := New(good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Write(make([]byte, m.FrameSize()+1)); err == nil {
		t.Error("a frame and a byte: no error")
	}
	if got := m.Result(); got != (Result{}) {
		t.Errorf("nothing measured: %+v", got)
	}
}

// TestUnion: the largest of each value, the frames of both, and Clamped only where the result
// clamped holds the MaxCLL of the union. A Measure's clamped result holds 10000, the largest
// MaxCLL there is, but Union takes any Result: one clamped below the other's MaxCLL does not make
// the union's clamped, in either order.
func TestUnion(t *testing.T) {
	a := Result{Frames: 2, MaxCLL: 10000, MaxFALL: 50, Clamped: true}
	b := Result{Frames: 3, MaxCLL: 900, MaxFALL: 80}
	if got := Union(a, b); got != (Result{5, 10000, 80, true}) {
		t.Errorf("got %+v", got)
	}
	if got := Union(b, a); got != (Result{5, 10000, 80, true}) {
		t.Errorf("got %+v", got)
	}
	if got := Union(b, Result{Frames: 1, MaxCLL: 10000}); got != (Result{4, 10000, 80, false}) {
		t.Errorf("got %+v", got)
	}
	low := Result{Frames: 1, MaxCLL: 500, MaxFALL: 90, Clamped: true}
	if got := Union(low, b); got != (Result{4, 900, 90, false}) {
		t.Errorf("a clamped result below the other's MaxCLL: got %+v", got)
	}
	if got := Union(b, low); got != (Result{4, 900, 90, false}) {
		t.Errorf("a clamped result below the other's MaxCLL, second: got %+v", got)
	}
}

// TestPQConvex checks that the PQ EOTF is convex on [0, 1], which makes the chord between two
// entries of the table an upper bound of the curve (see Measure.luminance). With p = E'^(1/m2) and
// g(p) = (p - c1)/(c2 - c3 p), L = 10000 g^(1/m1); its second derivative in E' has the sign of
//
//	a p ((b - 1) g'/g + 2 c3 / (c2 - c3 p)) - (1 - a)
//
// for a = 1/m2 and b = 1/m1 (g' = (c2 - c3 c1)/(c2 - c3 p)^2), on p in (c1, 1], L being 0 below c1.
// Scanned on a million values of p, it stays above 0.6: far from 0 for float64's errors.
func TestPQConvex(t *testing.T) {
	const (
		m1 = 2610.0 / 16384
		m2 = 2523.0 / 4096 * 128
		c1 = 3424.0 / 4096
		c2 = 2413.0 / 4096 * 32
		c3 = 2392.0 / 4096 * 32
		a  = 1 / m2
		b  = 1 / m1
	)
	least := math.Inf(1)
	const n = 1_000_000
	for i := 1; i <= n; i++ {
		p := c1 + (1-c1)*float64(i)/n
		gOverG := (c2 - c3*c1) / ((c2 - c3*p) * (p - c1))
		v := a*p*((b-1)*gOverG+2*c3/(c2-c3*p)) - (1 - a)
		least = math.Min(least, v)
	}
	if least < 0.6 {
		t.Fatalf("the sign of the second derivative goes down to %g", least)
	}
	t.Logf("least %g", least)
}

// TestPQAgainstFloat compares the table, evaluated with math/big, with math.Pow's float64 EOTF:
// every entry above 1 µcd/m² within 1e-9 relative (the entries are rounded up to the µcd/m²).
func TestPQAgainstFloat(t *testing.T) {
	table, err := pqTable()
	if err != nil {
		t.Fatal(err)
	}
	for i := range tableSize + 1 {
		want := pqFloat(float64(i)/tableSize) * 1e6
		got := float64(table[i])
		if got < want-1e-9*want || got > want+1+1e-9*want {
			t.Errorf("entry %d: %d µcd/m², math.Pow %.3f", i, table[i], want)
		}
	}
}

// TestStandardLibraryOnly requires the package's files, its tests included, to import the standard
// library alone, without cgo nor unsafe: as go list reports it for the package. It needs the go
// command and the module: a copy of the test binary run outside the module fails on go list.
func TestStandardLibraryOnly(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if path == "C" || path == "unsafe" {
				t.Errorf("%s: imports %q", fset.Position(spec.Pos()), path)
			}
		}
	}
	output, err := exec.Command("go", "list", "-deps", "-test", "-f", "{{.ImportPath}} {{.Standard}}", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %s\n%s", err, output)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(output)), "\n") {
		path, standard, _ := strings.Cut(line, " ")
		if standard != "true" && !strings.HasPrefix(path, "github.com/hekmon/sptenc/lightlevel") {
			t.Errorf("depends on %s, outside the standard library", path)
		}
	}
}

// TestLuminanceAtOrAbove holds the light luminance gives a numerator to at or above its exact
// light, evaluated with math/big, and above it by at most the chord's distance to the curve plus
// 2 µcd/m² (the rounding up of the entries and of the position): on random numerators of three
// denominators, and around the entries. The chord's distance is bounded by an eighth of the largest
// second difference of the table (h² L”/8 on an interval of width h, the second difference being
// h² L” at a point of the two intervals), with a tenth more for L” growing inside them: 222/8
// µcd/m² near the top of the curve, where it bends most, a pixel's light above its exact one by up to
// 28 µcd/m² there (measured on these numerators).
func TestLuminanceAtOrAbove(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for _, config := range []Config{
		{Width: 2, Height: 2, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: MatrixBT2020NC},
		{Width: 2, Height: 2, BitDepth: 16, FullRange: true, Matrix: MatrixBT709},
		{Width: 2, Height: 2, BitDepth: 12, RGB: true},
	} {
		m, err := New(config)
		if err != nil {
			t.Fatal(err)
		}
		var second int64
		for i := 1; i < tableSize; i++ {
			second = max(second, int64(m.table[i+1])-2*int64(m.table[i])+int64(m.table[i-1]))
		}
		bound := float64(second)/8*1.1 + 2
		var values []int64
		for range 1500 {
			values = append(values, 1+rng.Int64N(m.d-1))
		}
		for _, i := range []int64{1, 2, 1000, 30000, 65534} {
			at := (i*m.d + tableSize - 1) / tableSize
			values = append(values, at-1, at, at+1)
		}
		for _, v := range values {
			exact, _ := new(big.Float).Mul(pqLuminance(big.NewInt(v), big.NewInt(m.d)), big.NewFloat(1e6)).Float64()
			got := float64(m.luminance(v))
			if got < exact || got > exact+bound {
				t.Errorf("%+v: %d/%d gives %.0f µcd/m², exactly %.6f", config, v, m.d, got, exact)
			}
		}
	}
}

// TestPositionAtOrAbove holds where position puts a signal in the table to the exact place, with
// math/big: the entry below it, and the distance from it in 2^-32ths at or above the exact distance
// and at most one 2^-32th above its ceiling. On random numerators of three denominators, around the
// entries, and at the ends. Without the distance's correction upward (see WHY t++), the distance is
// the floor of the exact one on nearly every numerator, which the chord's slack hides from
// TestLuminanceAtOrAbove.
func TestPositionAtOrAbove(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	two32 := new(big.Int).Lsh(big.NewInt(1), 32)
	for _, config := range []Config{
		{Width: 2, Height: 2, BitDepth: 10, ChromaShiftX: 1, ChromaShiftY: 1, Matrix: MatrixBT2020NC},
		{Width: 2, Height: 2, BitDepth: 16, FullRange: true, Matrix: MatrixBT709},
		{Width: 2, Height: 2, BitDepth: 12, RGB: true},
	} {
		m, err := New(config)
		if err != nil {
			t.Fatal(err)
		}
		values := []int64{1, m.d - 1}
		for range 5000 {
			values = append(values, 1+rng.Int64N(m.d-1))
		}
		for _, i := range []int64{1, 2, 1000, 30000, 65534} {
			at := (i*m.d + tableSize - 1) / tableSize
			values = append(values, at-1, at, at+1)
		}
		d := big.NewInt(m.d)
		var below int
		for _, v := range values {
			q, pos := m.position(v)
			wantQ, r := new(big.Int).QuoRem(new(big.Int).Mul(big.NewInt(v), big.NewInt(tableSize)), d, new(big.Int))
			if q != wantQ.Uint64() {
				t.Errorf("%+v: %d/%d in entry %d, want %d", config, v, m.d, q, wantQ.Uint64())
				continue
			}
			// exact distance r * 2^32 / d: pos * d must be at or above r * 2^32, and pos at most
			// its ceiling plus one
			exact := new(big.Int).Mul(r, two32)
			got := new(big.Int).Mul(new(big.Int).SetUint64(pos), d)
			ceiling := new(big.Int).Div(new(big.Int).Add(exact, new(big.Int).Sub(d, big.NewInt(1))), d)
			switch {
			case got.Cmp(exact) < 0:
				below++
				if below <= 3 {
					t.Errorf("%+v: %d/%d at %d 2^-32ths of entry %d, below the exact %s/%d", config, v, m.d, pos, q, exact, m.d)
				}
			case new(big.Int).SetUint64(pos).Cmp(new(big.Int).Add(ceiling, big.NewInt(1))) > 0:
				t.Errorf("%+v: %d/%d at %d 2^-32ths, above the ceiling %s plus one", config, v, m.d, pos, ceiling)
			}
		}
		if below > 0 {
			t.Errorf("%+v: %d of %d positions below the exact one", config, below, len(values))
		}
	}
}
