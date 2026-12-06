package transnetv2

import (
	"fmt"
	"math"
	"runtime"
)

// The architecture of seedvr2x's transnetv2_pytorch.py built with its defaults: F=16, L=3, S=2,
// D=1024, frame similarity and colour histograms on, no mean pooling.
const (
	lookup  = 101 // lookup_window of the frame similarity and colour histogram layers
	simDim  = 128 // their output_dim and the projection's similarity_dim
	fc1Out  = 1024
	fc1In   = simDim + simDim + 256*3*6 // histograms, similarity, flattened last block
	bnEps   = 1e-3                      // BatchNorm3d's eps
	normEps = 1e-12                     // functional.normalize's eps
)

// ddcnn is a DilatedDCNNV2: four (2+1)D convolutions on the same input (a 1x3x3 spatial one into
// 2f channels, then a 3x1x1 temporal one into f channels, dilated 1, 2, 4 and 8 in time), their
// outputs concatenated (4f channels), then a batch norm. The four spatial convolutions are one
// matrix of 4*2f rows: row bi*2f+co is output channel co of branch bi, packed three times (see
// spatialTaps).
type ddcnn struct {
	cin, f      int
	spatial     [3]packed // 8f rows, cin*3*(rows of taps) columns (ci, ky, kx), by spatialTaps
	temporal    [4]packed // f rows, 2f*3 columns (ci, kt), branch bi dilated 1<<bi
	alpha, beta []float32 // the batch norm as x*alpha + beta, 4f channels
}

// The rows of the 1x3x3 kernel (ky) a block of pixels of the spatial convolutions reads: all three
// for a block inside the frame, ky 1 and 2 for a block of its first row of pixels, ky 0 and 1 for
// one of its last row (frames of 2 rows or more), indexed by spatialRow. A tap reading the zero
// padding above or below the frame adds a product by 0 to an accumulator that starts at +0: the
// product is a zero, and a zero added to a float32 x gives x, +0 when x is +0 (x is never -0: a
// sum starting at +0 is -0 only from adding -0 to -0), so leaving it out keeps every bit of the
// result, as long as the weights are finite. The other taps keep their order.
var spatialTaps = [3][2]int{{0, 3}, {1, 3}, {0, 2}} // [from, to) of ky

// spatialRow returns the index in spatialTaps, and in ddcnn.spatial, of row y of a frame of h rows.
func spatialRow(y, h int) int {
	switch y {
	case 0:
		return 1
	case h - 1:
		return 2
	}
	return 0
}

// stack is a StackedDDCNNV2: two DDCNNs on frames of h by w pixels, the first followed by a ReLU,
// then ReLU(second) + first, then a 2x2 average pooling.
type stack struct {
	d    [2]ddcnn
	h, w int
}

// network is TransNetV2 with its weights and the buffers of one forward pass: it runs one forward
// pass at a time, itself spread over its worker count of goroutines at most (threads, or
// GOMAXPROCS when threads is 0).
//
// Tensors are stored channel first, then frame, then pixel: element (c, t, p) of a tensor of T
// frames of P pixels at (c*T+t)*P + p, so that one channel of one frame is a contiguous row.
type network struct {
	stacks          [3]stack
	proj, simFc     packed // frame similarity: projection (128 x 448), fc (128 x 101)
	projB, simFcB   []float32
	histFc          packed // colour histograms: fc (128 x 101)
	histFcB         []float32
	fc1             packed // 1024 x 4864
	fc1B            []float32
	cls             []float32 // cls_layer1, 1024
	clsB            float32
	x0              []float32    // the input window, 3 channels
	s, a1           []float32    // the spatial convolutions' output, the first DDCNN's output
	outs            [3][]float32 // the output of each stack
	feat            [][]float32  // fc1's input, 4864 rows of Window
	projOut, simOut [][]float32
	histOut, fc1Out [][]float32
	lookRows        [][]float32
	sims            []float32
	hist            []float32
	threads         int // DetectConfig.Threads: the worker count of every forward pass, 0 for GOMAXPROCS
	workers         int // the worker count of the forward pass in progress
	scratch         []*scratch
	bounds          []int // the bound given to parallel by each of its calls in the last forward pass
	maxTmp, k       int
}

// scratch is what one goroutine needs: a packed panel of B, row slices for b and c, and the output
// of a second DDCNN for one frame.
type scratch struct {
	pb     []float32
	b, c   [][]float32
	tmp    []float32
	tmpRow [][]float32
}

// newNetwork builds the network from the bytes of a safetensors file holding its weights (the
// embedded ones in sptenc, see weights.go). Every tensor the network uses must be there under its
// name, float32 (F32), with its shape: the others are ignored (cls_layer2, the second head, is not
// computed, and the batch norms' num_batches_tracked are not used in inference).
func newNetwork(raw []byte) (*network, error) {
	ts, err := parseSafetensors(raw)
	if err != nil {
		return nil, err
	}
	m := &network{}
	cin := 3
	h, w := FrameHeight, FrameWidth
	for si := range m.stacks {
		f := 16 << si
		st := &m.stacks[si]
		st.h, st.w = h, w
		for di := range st.d {
			d := &st.d[di]
			d.cin, d.f = cin, f
			prefix := fmt.Sprintf("SDDCNN.%d.DDCNN.%d.", si, di)
			for r, taps := range spatialTaps {
				d.spatial[r] = newPacked(8*f, cin*(taps[1]-taps[0])*3)
			}
			for bi, name := range []string{"Conv3D_1", "Conv3D_2", "Conv3D_4", "Conv3D_8"} {
				ws, err := ts.float32s(prefix+name+".layers.0.weight", 2*f, cin, 1, 3, 3)
				if err != nil {
					return nil, err
				}
				for co := range 2 * f {
					for kk := range cin * 9 {
						ci, ky, kx := kk/9, kk%9/3, kk%3
						for r, taps := range spatialTaps {
							if ky >= taps[0] && ky < taps[1] {
								rows := taps[1] - taps[0]
								d.spatial[r].set(bi*2*f+co, (ci*rows+ky-taps[0])*3+kx, ws[co*cin*9+kk])
							}
						}
					}
				}
				wt, err := ts.float32s(prefix+name+".layers.1.weight", f, 2*f, 3, 1, 1)
				if err != nil {
					return nil, err
				}
				d.temporal[bi] = newPacked(f, 2*f*3)
				for co := range f {
					for kk := range 2 * f * 3 {
						d.temporal[bi].set(co, kk, wt[co*2*f*3+kk])
					}
				}
			}
			var bn [4][]float32
			for i, name := range []string{"weight", "bias", "running_mean", "running_var"} {
				if bn[i], err = ts.float32s(prefix+"bn."+name, 4*f); err != nil {
					return nil, err
				}
			}
			d.alpha, d.beta = make([]float32, 4*f), make([]float32, 4*f)
			for c := range 4 * f {
				// As ATen's CPU batch norm in inference: invstd = 1/sqrt(var+eps) in float32,
				// alpha = invstd*weight, beta = bias - mean*alpha.
				std := float32(math.Sqrt(float64(bn[3][c] + float32(bnEps))))
				d.alpha[c] = 1 / std * bn[0][c]
				d.beta[c] = bn[1][c] - float32(bn[2][c]*d.alpha[c])
			}
			cin = 4 * f
		}
		m.maxTmp = max(m.maxTmp, 4*f*h*w)
		h, w = h/2, w/2
	}
	dense := func(name string, out, in int) (packed, []float32, error) {
		wd, err := ts.float32s(name+".weight", out, in)
		if err != nil {
			return packed{}, nil, err
		}
		b, err := ts.float32s(name+".bias", out)
		if err != nil {
			return packed{}, nil, err
		}
		p := newPacked(out, in)
		for i := range out {
			for kk := range in {
				p.set(i, kk, wd[i*in+kk])
			}
		}
		return p, b, nil
	}
	if m.proj, m.projB, err = dense("frame_sim_layer.projection", simDim, 448); err != nil {
		return nil, err
	}
	if m.simFc, m.simFcB, err = dense("frame_sim_layer.fc", simDim, lookup); err != nil {
		return nil, err
	}
	if m.histFc, m.histFcB, err = dense("color_hist_layer.fc", simDim, lookup); err != nil {
		return nil, err
	}
	if m.fc1, m.fc1B, err = dense("fc1", fc1Out, fc1In); err != nil {
		return nil, err
	}
	if m.cls, err = ts.float32s("cls_layer1.weight", 1, fc1Out); err != nil {
		return nil, err
	}
	clsB, err := ts.float32s("cls_layer1.bias", 1)
	if err != nil {
		return nil, err
	}
	m.clsB = clsB[0]

	const P = FrameHeight * FrameWidth
	m.x0 = make([]float32, 3*Window*P)
	m.s = make([]float32, 8*16*Window*P) // the largest: first stack, 128 channels
	m.a1 = make([]float32, 4*16*Window*P)
	for si := range m.stacks {
		st := &m.stacks[si]
		m.outs[si] = make([]float32, 4*st.d[0].f*Window*(st.h/2)*(st.w/2))
	}
	rows := func(n int) [][]float32 {
		buf := make([]float32, n*Window)
		r := make([][]float32, n)
		for i := range r {
			r[i] = buf[i*Window : (i+1)*Window]
		}
		return r
	}
	m.projOut, m.simOut, m.histOut = rows(simDim), rows(simDim), rows(simDim)
	m.fc1Out, m.lookRows = rows(fc1Out), rows(lookup)
	m.feat = make([][]float32, fc1In)
	copy(m.feat, m.histOut)
	copy(m.feat[simDim:], m.simOut)
	copy(m.feat[2*simDim:], rows(fc1In-2*simDim))
	m.sims = make([]float32, Window*Window)
	m.hist = make([]float32, Window*512)
	m.k = fc1In // the most columns of any packed matrix (fc1's; the convolutions' at most 256*9)
	return m, nil
}

// forward returns the single-frame head's probability of each frame of a window of Window frames
// of RGB24 (Window*FrameSize bytes), the sigmoid of cls_layer1: a Scorer.
func (m *network) forward(frames []byte) []float32 {
	if len(frames) != Window*FrameSize {
		panic(fmt.Sprintf("transnetv2: a window of %d bytes, not %d frames of %d bytes", len(frames), Window, FrameSize))
	}
	m.workers = m.threads
	if m.workers == 0 {
		m.workers = runtime.GOMAXPROCS(0)
	}
	m.bounds = m.bounds[:0]
	for len(m.scratch) < m.workers {
		m.scratch = append(m.scratch, &scratch{
			pb:     make([]float32, 4*m.k),
			b:      make([][]float32, m.k),
			c:      make([][]float32, 8*64),
			tmp:    make([]float32, m.maxTmp),
			tmpRow: make([][]float32, 4*64),
		})
	}
	const P = FrameHeight * FrameWidth
	// inputs.permute([0, 4, 1, 2, 3]).float().div_(255.)
	m.parallel(Window, func(_, t int) {
		fr := frames[t*FrameSize : (t+1)*FrameSize]
		for p := range P {
			for c := range 3 {
				m.x0[(c*Window+t)*P+p] = float32(fr[p*3+c]) / 255
			}
		}
	})
	in := m.x0
	for si := range m.stacks {
		m.stack(&m.stacks[si], in, m.outs[si])
		in = m.outs[si]
	}
	m.colorHistograms(frames)
	m.frameSimilarity()
	// The last stack's output, permute(0, 2, 3, 4, 1) then flattened per frame: feature
	// (y*6+x)*256+c.
	last := m.outs[2]
	const p2 = 3 * 6
	for c := range 256 {
		for p := range p2 {
			row := m.feat[2*simDim+p*256+c]
			for t := range Window {
				row[t] = last[(c*Window+t)*p2+p]
			}
		}
	}
	// fc1 and ReLU, 256 panels of 4 rows in 32 tasks.
	const panels = fc1Out / 4
	const per = 8
	m.parallel(panels/per, func(worker, i int) {
		sc := m.scratch[worker]
		gemm(m.fc1, m.feat, m.fc1Out, Window, i*per, (i+1)*per, sc.pb)
		for r := i * per * 4; r < (i+1)*per*4; r++ {
			row := m.fc1Out[r]
			for t := range row {
				row[t] = max(row[t]+m.fc1B[r], 0)
			}
		}
	})
	probabilities := make([]float32, Window)
	for t := range Window {
		var z float32
		for i, w := range m.cls {
			z = madd(w, m.fc1Out[i][t], z)
		}
		probabilities[t] = sigmoid(z + m.clsB)
	}
	return probabilities
}

// parallel runs fn(worker, i) for every i < n with parallel, bounded by the worker count of the
// forward pass in progress: worker indexes m.scratch, which the pass sized to that count. The bound
// is recorded in m.bounds.
func (m *network) parallel(n int, fn func(worker, i int)) {
	bound := m.workers
	m.bounds = append(m.bounds, bound)
	parallel(bound, n, fn)
}

// stack runs st on in (st.d[0].cin channels of st.h by st.w) into out (4f channels, pooled).
func (m *network) stack(st *stack, in, out []float32) {
	h, w := st.h, st.w
	P := h * w
	d1, d2 := &st.d[0], &st.d[1]
	f := d1.f
	m.spatial(d1, in, h, w)
	m.parallel(Window, func(worker, t int) {
		sc := m.scratch[worker]
		for c := range 4 * f {
			sc.tmpRow[c] = m.a1[(c*Window+t)*P : (c*Window+t+1)*P]
		}
		m.temporal(d1, sc, t, P, sc.tmpRow[:4*f])
		for c := range 4 * f {
			row := sc.tmpRow[c]
			for p, v := range row {
				row[p] = max(madd(v, d1.alpha[c], d1.beta[c]), 0)
			}
		}
	})
	m.spatial(d2, m.a1, h, w)
	ph, pw := h/2, w/2
	P2 := ph * pw
	m.parallel(Window, func(worker, t int) {
		sc := m.scratch[worker]
		for c := range 4 * f {
			sc.tmpRow[c] = sc.tmp[c*P : (c+1)*P]
		}
		m.temporal(d2, sc, t, P, sc.tmpRow[:4*f])
		for c := range 4 * f {
			// relu(second DDCNN) + first, then AvgPool3d((1, 2, 2)): the sum of the four
			// pixels in row order, divided by 4.
			row := sc.tmpRow[c]
			short := m.a1[(c*Window+t)*P : (c*Window+t+1)*P]
			alpha, beta := d2.alpha[c], d2.beta[c]
			v := func(p int) float32 { return max(madd(row[p], alpha, beta), 0) + short[p] }
			dst := out[(c*Window+t)*P2 : (c*Window+t+1)*P2]
			for y := range ph {
				for x := range pw {
					p := 2*y*w + 2*x
					dst[y*pw+x] = (v(p) + v(p+1) + v(p+w) + v(p+w+1)) / 4
				}
			}
		}
	})
}

// spatialTaskMadds is about the number of multiply-adds of one task of spatial. A whole frame as
// one task is up to 85 million multiply-adds (the last stack's second DDCNN), and the goroutines
// done first wait at the end of each convolution for the last tasks to end. The size is a choice
// the measurement does not separate from a frame per task: on an M4 Max (14 cores), 20 windows of
// the fixture took 516 and 533 ms a window with a frame per task, 505 and 516 ms with this size,
// run alternately, two runs of each that overlap (516 ms is in both); 2^18 and 2^22 were within
// the same spread.
const spatialTaskMadds = 1 << 20

// spatial runs the four 1x3x3 convolutions of d on in (d.cin channels of h by w, zero padded by
// one pixel, w a multiple of 4) into m.s (8f channels). A task computes every output channel of
// a run of blocks of 4 pixels of one frame, a block lying in one row of pixels: for each block,
// the 4 columns of the im2col matrix are packed straight from in (packPatch), without the rows of
// taps reading the padding above or below the frame (spatialTaps), then multiplied by the weights
// packed for that row of pixels (kernel).
func (m *network) spatial(d *ddcnn, in []float32, h, w int) {
	P := h * w
	K := d.cin * 9
	M := 8 * d.f
	blocks := P / 4
	span := max(1, spatialTaskMadds/(M*K*4))
	runs := (blocks + span - 1) / span
	m.parallel(Window*runs, func(worker, task int) {
		sc := m.scratch[worker]
		t, run := task/runs, task%runs
		c := sc.c[:M]
		for co := range M {
			c[co] = m.s[(co*Window+t)*P : (co*Window+t+1)*P]
		}
		for block := run * span; block < min((run+1)*span, blocks); block++ {
			p := block * 4
			y := p / w
			r := spatialRow(y, h)
			a := d.spatial[r]
			pb := sc.pb[:a.k*4]
			packPatch(pb, in, d.cin, t, h, w, y, p%w, spatialTaps[r])
			kernel(a, pb, c, p, 0, M/4)
		}
	})
}

// packPatch writes into pb the columns of pixels (y, x0) to (y, x0+3) of frame t of the im2col
// matrix of in (cin channels of h by w, zero padded by one pixel), the rows of taps ky from
// taps[0] to taps[1]-1 alone: row kk = (ci*rows + ky-taps[0])*3 + kx at pb[kk*4:kk*4+4], rows
// being taps[1]-taps[0], pixel (y+ky-1, x+kx-1) of channel ci, 0 outside the frame.
func packPatch(pb, in []float32, cin, t, h, w, y, x0 int, taps [2]int) {
	P := h * w
	rows := taps[1] - taps[0]
	for ci := range cin {
		src := in[(ci*Window+t)*P : (ci*Window+t+1)*P]
		for ky := taps[0]; ky < taps[1]; ky++ {
			sy := y + ky - 1
			kk := (ci*rows + ky - taps[0]) * 3
			q := pb[kk*4 : (kk+3)*4]
			if sy < 0 || sy >= h {
				clear(q)
				continue
			}
			row := src[sy*w : (sy+1)*w]
			var v [6]float32 // pixels x0-1 to x0+4 of the row, 0 outside the frame
			if x0 > 0 && x0+5 <= w {
				copy(v[:], row[x0-1:x0+5])
			} else {
				for i := range v {
					if sx := x0 - 1 + i; sx >= 0 && sx < w {
						v[i] = row[sx]
					}
				}
			}
			q = q[:12]
			q[0], q[1], q[2], q[3] = v[0], v[1], v[2], v[3]   // kx 0
			q[4], q[5], q[6], q[7] = v[1], v[2], v[3], v[4]   // kx 1
			q[8], q[9], q[10], q[11] = v[2], v[3], v[4], v[5] // kx 2
		}
	}
}

// zeros is the row of a frame outside the window, for the temporal padding.
var zeros = make([]float32, FrameHeight*FrameWidth)

// temporal runs the four 3x1x1 convolutions of d, branch bi dilated 1<<bi and zero padded in
// time, on m.s for frame t, into dst (4f rows of P): the concatenation before the batch norm.
func (m *network) temporal(d *ddcnn, sc *scratch, t, P int, dst [][]float32) {
	f := d.f
	for bi := range 4 {
		dil := 1 << bi
		for ci := range 2 * f {
			ch := bi*2*f + ci
			for kt := range 3 {
				tt := t + (kt-1)*dil
				if tt < 0 || tt >= Window {
					sc.b[ci*3+kt] = zeros[:P]
				} else {
					sc.b[ci*3+kt] = m.s[(ch*Window+tt)*P : (ch*Window+tt+1)*P]
				}
			}
		}
		gemm(d.temporal[bi], sc.b[:2*f*3], dst[bi*f:(bi+1)*f], P, 0, f/4, sc.pb)
	}
}

// similarityLookup fills m.lookRows from m.sims: row j, frame t, holds the similarity of frame t
// with frame t+j-50, 0 outside the window (functional.pad then the index lookup).
func (m *network) similarityLookup() {
	const half = (lookup - 1) / 2
	for j := range lookup {
		row := m.lookRows[j]
		for t := range Window {
			u := t + j - half
			if u < 0 || u >= Window {
				row[t] = 0
			} else {
				row[t] = m.sims[t*Window+u]
			}
		}
	}
}

// fcReLU applies a 128 x 101 linear layer and a ReLU to m.lookRows, into out.
func (m *network) fcReLU(p packed, bias []float32, out [][]float32) {
	gemm(p, m.lookRows, out, Window, 0, simDim/4, m.scratch[0].pb)
	for i, row := range out {
		for t := range row {
			row[t] = max(row[t]+bias[i], 0)
		}
	}
}

// colorHistograms computes the ColorHistograms layer into m.histOut: per frame a histogram of
// 512 bins (3 bits per channel), L2-normalized, the similarity of each pair of frames, the lookup,
// fc and ReLU.
func (m *network) colorHistograms(frames []byte) {
	m.parallel(Window, func(_, t int) {
		var counts [512]int32
		fr := frames[t*FrameSize : (t+1)*FrameSize]
		for p := 0; p+3 <= len(fr); p += 3 {
			r, g, b := fr[p]>>5, fr[p+1]>>5, fr[p+2]>>5
			counts[int(r)<<6+int(g)<<3+int(b)]++
		}
		// The sum of squares is an integer under 2^24, exact in float32: its float32 square
		// root is the correctly rounded one, as torch's.
		var ss int64
		for _, c := range counts {
			ss += int64(c) * int64(c)
		}
		norm := max(float32(math.Sqrt(float64(ss))), normEps)
		h := m.hist[t*512 : (t+1)*512]
		for i, c := range counts {
			h[i] = float32(c) / norm
		}
	})
	m.parallel(Window, func(_, t1 int) {
		h1 := m.hist[t1*512 : (t1+1)*512]
		for t2 := range Window {
			h2 := m.hist[t2*512 : (t2+1)*512]
			var s float32
			for i, v := range h1 {
				s = madd(v, h2[i], s)
			}
			m.sims[t1*Window+t2] = s
		}
	})
	m.similarityLookup()
	m.fcReLU(m.histFc, m.histFcB, m.histOut)
}

// frameSimilarity computes the FrameSimilarity layer into m.simOut: the spatial mean of every
// stack's output (64+128+256 channels), the projection to 128, L2-normalized, the similarity of
// each pair of frames, the lookup, fc and ReLU.
func (m *network) frameSimilarity() {
	means := m.feat[2*simDim : 2*simDim+448] // borrowed: filled again by the flatten afterwards
	m.parallel(len(means), func(_, ch int) {
		si, c := 0, ch // the stack of mean ch, and its channel there
		for c >= 4*m.stacks[si].d[0].f {
			c -= 4 * m.stacks[si].d[0].f
			si++
		}
		st := &m.stacks[si]
		P := (st.h / 2) * (st.w / 2)
		row := means[ch]
		for t := range Window {
			var s float64
			for _, v := range m.outs[si][(c*Window+t)*P : (c*Window+t+1)*P] {
				s += float64(v)
			}
			row[t] = float32(s) / float32(P)
		}
	})
	gemm(m.proj, means, m.projOut, Window, 0, simDim/4, m.scratch[0].pb)
	var norms [Window]float64
	for i, row := range m.projOut {
		for t := range row {
			row[t] += m.projB[i]
			norms[t] += float64(float64(row[t]) * float64(row[t]))
		}
	}
	for _, row := range m.projOut {
		for t := range row {
			row[t] /= max(float32(math.Sqrt(norms[t])), normEps)
		}
	}
	m.parallel(Window, func(_, t1 int) {
		for t2 := range Window {
			var s float32
			for _, row := range m.projOut {
				s = madd(row[t1], row[t2], s)
			}
			m.sims[t1*Window+t2] = s
		}
	})
	m.similarityLookup()
	m.fcReLU(m.simFc, m.simFcB, m.simOut)
}
