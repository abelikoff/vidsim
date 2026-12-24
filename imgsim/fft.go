// ==========================================================================
// vidsim - a tool to compare and group large sets of images for similarity.
//
// Copyright © 2024 Alexander L. Belikoff <alexander@belikoff.net>
//
// This software is released under the BSD 3-Clause License. See the LICENSE
// file for details.
//
// https://github.com/abelikoff/vidsim
//
// ==========================================================================

package imgsim

import (
	"math"
	"math/bits"
	"sync"
)

// cpx represents a complex float32 pair without Go's C99 complex64 NaN/Inf branching overhead.
type cpx struct {
	re, im float32
}

type fftPlan1D struct {
	n           int
	swapPairs   [][2]uint16
	fwdTwiddles []cpx
	invTwiddles []cpx
}

var (
	fftPlansMu sync.RWMutex
	fftPlans   = make(map[int]*fftPlan1D, 12)
)

func init() {
	for bits := 1; bits <= 12; bits++ {
		n := 1 << bits
		fftPlans[n] = newFftPlan1D(n)
	}
}

func getFftPlan1D(n int) *fftPlan1D {
	fftPlansMu.RLock()
	p := fftPlans[n]
	fftPlansMu.RUnlock()
	if p != nil {
		return p
	}
	p = newFftPlan1D(n)
	fftPlansMu.Lock()
	fftPlans[n] = p
	fftPlansMu.Unlock()
	return p
}

func nextPow2(v int) int {
	if v <= 1 {
		return 1
	}
	return 1 << bits.Len(uint(v-1))
}

func newFftPlan1D(n int) *fftPlan1D {
	var swapPairs [][2]uint16
	nbits := bits.TrailingZeros(uint(n))
	if nbits > 0 {
		swapPairs = make([][2]uint16, 0, n/2)
		shift := 64 - nbits
		for i := 0; i < n; i++ {
			j := int(bits.Reverse64(uint64(i)) >> shift)
			if i < j {
				swapPairs = append(swapPairs, [2]uint16{uint16(i), uint16(j)})
			}
		}
	}

	fwd := make([]cpx, 0, n)
	inv := make([]cpx, 0, n)
	for length := 2; length <= n; length <<= 1 {
		half := length >> 1
		base := 2.0 * math.Pi / float64(length)
		for k := 0; k < half; k++ {
			ang := base * float64(k)
			s, c := math.Sincos(ang)
			cf, sf := float32(c), float32(s)
			fwd = append(fwd, cpx{re: cf, im: -sf})
			inv = append(inv, cpx{re: cf, im: sf})
		}
	}

	return &fftPlan1D{
		n:           n,
		swapPairs:   swapPairs,
		fwdTwiddles: fwd,
		invTwiddles: inv,
	}
}

func (p *fftPlan1D) exec(buf []cpx, inverse bool) {
	n := p.n
	if n <= 1 {
		return
	}
	_ = buf[n-1]
	for _, sp := range p.swapPairs {
		i, j := sp[0], sp[1]
		buf[i], buf[j] = buf[j], buf[i]
	}

	// Stage len == 2: twiddle w0 == (1, 0), pure additions/subtractions.
	for base := 0; base < n; base += 2 {
		u := buf[base]
		v := buf[base+1]
		buf[base] = cpx{re: u.re + v.re, im: u.im + v.im}
		buf[base+1] = cpx{re: u.re - v.re, im: u.im - v.im}
	}

	if n >= 4 {
		// Stage len == 4: w0 == (1, 0), w1 == (0, -1) forward or (0, +1) inverse.
		if inverse {
			for base := 0; base < n; base += 4 {
				u0, v0 := buf[base], buf[base+2]
				u1, v1 := buf[base+1], buf[base+3]
				buf[base] = cpx{re: u0.re + v0.re, im: u0.im + v0.im}
				buf[base+2] = cpx{re: u0.re - v0.re, im: u0.im - v0.im}
				// tv1 = v1 * (0 + i) = (-v1.im, +v1.re)
				buf[base+1] = cpx{re: u1.re - v1.im, im: u1.im + v1.re}
				buf[base+3] = cpx{re: u1.re + v1.im, im: u1.im - v1.re}
			}
		} else {
			for base := 0; base < n; base += 4 {
				u0, v0 := buf[base], buf[base+2]
				u1, v1 := buf[base+1], buf[base+3]
				buf[base] = cpx{re: u0.re + v0.re, im: u0.im + v0.im}
				buf[base+2] = cpx{re: u0.re - v0.re, im: u0.im - v0.im}
				// tv1 = v1 * (0 - i) = (+v1.im, -v1.re)
				buf[base+1] = cpx{re: u1.re + v1.im, im: u1.im - v1.re}
				buf[base+3] = cpx{re: u1.re - v1.im, im: u1.im + v1.re}
			}
		}
	}

	twAll := p.fwdTwiddles
	if inverse {
		twAll = p.invTwiddles
	}
	// Offset past len=2 (1) and len=4 (2) twiddles = 3.
	twOff := 3
	for length := 8; length <= n; length <<= 1 {
		half := length >> 1
		tw := twAll[twOff : twOff+half]
		_ = tw[half-1]
		for base := 0; base < n; base += length {
			lo := buf[base : base+half]
			hi := buf[base+half : base+length]
			_ = lo[half-1]
			_ = hi[half-1]
			for k := 0; k < half; k += 4 {
				u0, v0, w0 := lo[k], hi[k], tw[k]
				t0re := v0.re*w0.re - v0.im*w0.im
				t0im := v0.re*w0.im + v0.im*w0.re
				lo[k] = cpx{re: u0.re + t0re, im: u0.im + t0im}
				hi[k] = cpx{re: u0.re - t0re, im: u0.im - t0im}

				u1, v1, w1 := lo[k+1], hi[k+1], tw[k+1]
				t1re := v1.re*w1.re - v1.im*w1.im
				t1im := v1.re*w1.im + v1.im*w1.re
				lo[k+1] = cpx{re: u1.re + t1re, im: u1.im + t1im}
				hi[k+1] = cpx{re: u1.re - t1re, im: u1.im - t1im}

				u2, v2, w2 := lo[k+2], hi[k+2], tw[k+2]
				t2re := v2.re*w2.re - v2.im*w2.im
				t2im := v2.re*w2.im + v2.im*w2.re
				lo[k+2] = cpx{re: u2.re + t2re, im: u2.im + t2im}
				hi[k+2] = cpx{re: u2.re - t2re, im: u2.im - t2im}

				u3, v3, w3 := lo[k+3], hi[k+3], tw[k+3]
				t3re := v3.re*w3.re - v3.im*w3.im
				t3im := v3.re*w3.im + v3.im*w3.re
				lo[k+3] = cpx{re: u3.re + t3re, im: u3.im + t3im}
				hi[k+3] = cpx{re: u3.re - t3re, im: u3.im - t3im}
			}
		}
		twOff += half
	}

	if inverse {
		invN := 1.0 / float32(n)
		for i := 0; i < n; i++ {
			buf[i].re *= invN
			buf[i].im *= invN
		}
	}
}

func transposeTiled(src []cpx, rows, cols int, dst []cpx) {
	const tile = 16
	for r0 := 0; r0 < rows; r0 += tile {
		r1 := min(r0+tile, rows)
		for c0 := 0; c0 < cols; c0 += tile {
			c1 := min(c0+tile, cols)
			for r := r0; r < r1; r++ {
				sRow := src[r*cols : r*cols+c1]
				for c := c0; c < c1; c++ {
					dst[c*rows+r] = sRow[c]
				}
			}
		}
	}
}

// rfft2DHalfColMajor computes a half-spectrum 2D forward RFFT in column-major layout (fwHalf * fh).
func rfft2DHalfColMajor(
	planW, planH *fftPlan1D,
	fh, fw, activeRows int,
	rowPairBuf []cpx,
	halfRowMajor []cpx,
	outColMajor []cpx,
	fillTwoRows func(y0, y1 int, hasY1 bool, buf []cpx),
) {
	fwHalf := (fw >> 1) + 1
	clear(halfRowMajor[:fh*fwHalf])

	for y := 0; y < activeRows; y += 2 {
		hasY2 := y+1 < activeRows
		clear(rowPairBuf[:fw])
		fillTwoRows(y, y+1, hasY2, rowPairBuf[:fw])
		planW.exec(rowPairBuf[:fw], false)

		r0 := y * fwHalf
		halfRowMajor[r0] = cpx{re: rowPairBuf[0].re, im: 0}
		if hasY2 {
			r1 := (y + 1) * fwHalf
			halfRowMajor[r1] = cpx{re: rowPairBuf[0].im, im: 0}
			for k := 1; k < fwHalf; k++ {
				zk := rowPairBuf[k]
				zm := rowPairBuf[fw-k] // conj: (zm.re, -zm.im)
				halfRowMajor[r0+k] = cpx{
					re: 0.5 * (zk.re + zm.re),
					im: 0.5 * (zk.im - zm.im),
				}
				halfRowMajor[r1+k] = cpx{
					re: 0.5 * (zk.im + zm.im),
					im: -0.5 * (zk.re - zm.re),
				}
			}
		} else {
			copy(halfRowMajor[r0+1:r0+fwHalf], rowPairBuf[1:fwHalf])
		}
	}

	transposeTiled(halfRowMajor[:fh*fwHalf], fh, fwHalf, outColMajor[:fwHalf*fh])
	for x := 0; x < fwHalf; x++ {
		planH.exec(outColMajor[x*fh:(x+1)*fh], false)
	}
}

// irfft2DHalfColMajor computes a half-spectrum 2D inverse IRFFT for rows 0..neededRows.
func irfft2DHalfColMajor(
	planW, planH *fftPlan1D,
	fh, fw, neededRows int,
	inColMajor []cpx,
	halfRowMajor []cpx,
	fullRowBuf []cpx,
	outReal []float32,
) {
	fwHalf := (fw >> 1) + 1
	for x := 0; x < fwHalf; x++ {
		planH.exec(inColMajor[x*fh:(x+1)*fh], true)
	}
	transposeTiled(inColMajor[:fwHalf*fh], fwHalf, fh, halfRowMajor[:fh*fwHalf])

	mirrorLim := fw - fwHalf + 1
	for y := 0; y < neededRows; {
		r0 := halfRowMajor[y*fwHalf : (y+1)*fwHalf]
		if y+1 < neededRows {
			r1 := halfRowMajor[(y+1)*fwHalf : (y+2)*fwHalf]
			for k := 0; k < fwHalf; k++ {
				xk := r0[k]
				yk := r1[k]
				fullRowBuf[k] = cpx{re: xk.re - yk.im, im: xk.im + yk.re}
			}
			for k := 1; k < mirrorLim; k++ {
				// xk = conj(r0[k]) = (r0[k].re, -r0[k].im), yk = conj(r1[k]) = (r1[k].re, -r1[k].im)
				xkRe, xkIm := r0[k].re, -r0[k].im
				ykRe, ykIm := r1[k].re, -r1[k].im
				fullRowBuf[fw-k] = cpx{re: xkRe - ykIm, im: xkIm + ykRe}
			}
			planW.exec(fullRowBuf[:fw], true)
			out0 := outReal[y*fw : (y+1)*fw]
			out1 := outReal[(y+1)*fw : (y+2)*fw]
			_ = out0[fw-1]
			_ = out1[fw-1]
			for x := 0; x < fw; x++ {
				z := fullRowBuf[x]
				out0[x] = z.re
				out1[x] = z.im
			}
			y += 2
		} else {
			copy(fullRowBuf[:fwHalf], r0)
			for k := 1; k < mirrorLim; k++ {
				fullRowBuf[fw-k] = cpx{re: r0[k].re, im: -r0[k].im}
			}
			planW.exec(fullRowBuf[:fw], true)
			out0 := outReal[y*fw : (y+1)*fw]
			_ = out0[fw-1]
			for x := 0; x < fw; x++ {
				out0[x] = fullRowBuf[x].re
			}
			y++
		}
	}
}

type fftScratch struct {
	rowPair   []cpx
	halfRM    []cpx
	pCM       []cpx
	accumCM   []cpx
	outReal   []float32
	satSum    []float64
	satSq     []float64
	denomAcc  []float64
	dynDenom  []float32
	zoomedBuf []float32
}

func ensureCpx(buf []cpx, n int) []cpx {
	if cap(buf) < n {
		return make([]cpx, n)
	}
	return buf[:n]
}

func ensureF64(buf []float64, n int) []float64 {
	if cap(buf) < n {
		return make([]float64, n)
	}
	return buf[:n]
}

// precompPatch3Ch stores a zero-mean 3-channel patch's 2D RFFT on a specific (fh, fw) grid.
type precompPatch3Ch struct {
	x0, y0   int
	invPNorm float32 // 0 if p_norm < 1e-4
	cm       [3][]cpx
}

type gridKey struct {
	fh, fw int
}

// fftScaleTarget caches the resampled 3-channel target map, its 3-channel 2D RFFT,
// and its standard sub-window / corner-window variance denominators for one scale s.
type fftScaleTarget struct {
	valid       bool
	hs, ws      int
	fh, fw      int
	fwHalf      int
	sEff        float64
	planW       *fftPlan1D
	planH       *fftPlan1D
	f2s         []float32 // retained for cross-aspect dynamic (ph, pw) denom queries
	targetCM    [3][]cpx
	stdPW       int
	stdPH       int
	denomSub    []float32
	stdCPW      int
	stdCPH      int
	denomCorner []float32
}

var (
	alignScales  = [7]float32{0.80, 0.87, 0.93, 1.00, 1.08, 1.16, 1.25}
	coarseScales = [4]float32{0.82, 0.94, 1.07, 1.22}
)

func isRansacScaleIdx(idx int) bool {
	// Scales 0.93 (2), 1.00 (3), 1.08 (4)
	return idx == 2 || idx == 3 || idx == 4
}

// coarseFftPack holds a tiny quarter-resolution (~142x80) 4-scale FFT pack used to
// screen out unrelated video pairs ~40x faster without missing zoomed/panned/rotated matches.
type coarseFftPack struct {
	qw, qh        int
	quarter3Ch    []float32
	stdPW, stdPH  int
	stdCPW        int
	stdCPH        int
	subCoords     [][2]int
	cornerCands   [][2]int
	targets       [4]fftScaleTarget
	subPatches    map[gridKey][]precompPatch3Ch
	cornerPatches map[gridKey][]precompPatch3Ch
}

// fftImagePack caches all per-image multi-scale FFT targets and standard patch RFFTs
// so pairwise alignment across videos avoids redundant zoom2D3Ch, forward RFFTs, and SATs.
type fftImagePack struct {
	hw, hh        int
	stdPW, stdPH  int
	stdCPW        int
	stdCPH        int
	subCoords     [][2]int
	cornerCands   [][2]int
	targets       [7]fftScaleTarget
	subPatches    map[gridKey][]precompPatch3Ch
	cornerPatches map[gridKey][]precompPatch3Ch

	fullOnce sync.Once
	coarse   *coarseFftPack
}

func computeDenomFromF2S(target []float32, ht, wt, ph, pw int, sc *fftScratch, dst []float32) []float32 {
	if ph >= ht || pw >= wt {
		return nil
	}
	vh := ht - ph + 1
	vw := wt - pw + 1
	sw := wt + 1
	sh := ht + 1
	nSat := sh * sw
	nOut := vh * vw

	sc.satSum = ensureF64(sc.satSum, nSat)
	sc.satSq = ensureF64(sc.satSq, nSat)
	sc.denomAcc = ensureF64(sc.denomAcc, nOut)
	satSum := sc.satSum
	satSq := sc.satSq
	denomAcc := sc.denomAcc
	clear(denomAcc)
	invNpix := 1.0 / float64(ph*pw)

	for c := 0; c < 3; c++ {
		clear(satSum)
		clear(satSq)
		for y := 0; y < ht; y++ {
			var rowS, rowQ float64
			tBase := y*wt*3 + c
			prevRow := y * sw
			currRow := (y + 1) * sw
			for x := 0; x < wt; x++ {
				vd := float64(target[tBase+x*3])
				rowS += vd
				rowQ += vd * vd
				satSum[currRow+x+1] = satSum[prevRow+x+1] + rowS
				satSq[currRow+x+1] = satSq[prevRow+x+1] + rowQ
			}
		}

		for y := 0; y < vh; y++ {
			y0 := y * sw
			y1 := (y + ph) * sw
			accRow := denomAcc[y*vw : (y+1)*vw]
			for x := 0; x < vw; x++ {
				x0 := x
				x1 := x + pw
				s := satSum[y1+x1] - satSum[y0+x1] - satSum[y1+x0] + satSum[y0+x0]
				q := satSq[y1+x1] - satSq[y0+x1] - satSq[y1+x0] + satSq[y0+x0]
				v := q - s*s*invNpix
				if v > 0 {
					accRow[x] += v
				}
			}
		}
	}

	if dst == nil {
		dst = make([]float32, nOut)
	} else {
		dst = ensureF32(dst, nOut)
	}
	for i := 0; i < nOut; i++ {
		dst[i] = float32(math.Sqrt(denomAcc[i] + 1e-4))
	}
	return dst
}

func buildPrecompPatches(
	half3Ch []float32,
	ws int,
	coords [][2]int,
	ph, pw, fh, fw int,
	planW, planH *fftPlan1D,
	sc *fftScratch,
) []precompPatch3Ch {
	fwHalf := (fw >> 1) + 1
	nHalf := fwHalf * fh
	sc.rowPair = ensureCpx(sc.rowPair, fw)
	sc.halfRM = ensureCpx(sc.halfRM, nHalf)

	out := make([]precompPatch3Ch, len(coords))
	npix := float32(ph * pw)

	for idx, pt := range coords {
		x0, y0 := pt[0], pt[1]
		out[idx].x0 = x0
		out[idx].y0 = y0

		var means [3]float32
		for y := 0; y < ph; y++ {
			base := ((y0+y)*ws + x0) * 3
			for x := 0; x < pw; x++ {
				o := base + x*3
				means[0] += half3Ch[o]
				means[1] += half3Ch[o+1]
				means[2] += half3Ch[o+2]
			}
		}
		means[0] /= npix
		means[1] /= npix
		means[2] /= npix

		var norm2 float32
		for y := 0; y < ph; y++ {
			base := ((y0+y)*ws + x0) * 3
			for x := 0; x < pw; x++ {
				o := base + x*3
				d0 := half3Ch[o] - means[0]
				d1 := half3Ch[o+1] - means[1]
				d2 := half3Ch[o+2] - means[2]
				norm2 += d0*d0 + d1*d1 + d2*d2
			}
		}
		pNorm := float32(math.Sqrt(float64(norm2)))
		if pNorm < 1e-4 {
			continue
		}
		out[idx].invPNorm = 1.0 / pNorm
		for c := 0; c < 3; c++ {
			cm := make([]cpx, nHalf)
			mc := means[c]
			ch := c
			rfft2DHalfColMajor(
				planW, planH, fh, fw, ph,
				sc.rowPair, sc.halfRM, cm,
				func(py0, py1 int, hasY1 bool, buf []cpx) {
					b0 := ((y0+py0)*ws+x0)*3 + ch
					if hasY1 {
						b1 := ((y0+py1)*ws+x0)*3 + ch
						for x := 0; x < pw; x++ {
							buf[x] = cpx{re: half3Ch[b0+x*3] - mc, im: half3Ch[b1+x*3] - mc}
						}
					} else {
						for x := 0; x < pw; x++ {
							buf[x] = cpx{re: half3Ch[b0+x*3] - mc, im: 0}
						}
					}
				},
			)
			out[idx].cm[c] = cm
		}
	}
	return out
}

func buildCoarseFftPack(d *Descriptor, sc *fftScratch) *coarseFftPack {
	qw := max(32, (d.HW+1)/2)
	qh := max(32, (d.HH+1)/2)
	q3 := make([]float32, qw*qh*3)
	zoom2D3Ch(d.Half3Ch, d.HW, d.HH, qw, qh, q3)

	stdPW := max(12, min(int(float32(qw)*0.34), max(0, qw-4)))
	stdPH := max(10, min(int(float32(qh)*0.50), max(0, qh-4)))
	stdCPW := max(10, min(16, min(qw/7, qw/4)))
	stdCPH := max(8, min(12, min(qh/3, qh/3)))

	// Sub-window coords at quarter-res (up to 4 corners/quadrants + center)
	var subCoords [][2]int
	if stdPH+3 < qh && stdPW+3 < qw {
		xEnd := max(2, qw-stdPW-2)
		yEnd := max(2, qh-stdPH-2)
		xs := [3]int{2, (2 + xEnd) / 2, xEnd}
		ys := [2]int{2, yEnd}
		for _, y0 := range ys {
			for _, x0 := range xs {
				if y0+stdPH <= qh && x0+stdPW <= qw && patchVariance3Ch(q3, qw, x0, y0, stdPH, stdPW) > 0.008 {
					subCoords = append(subCoords, [2]int{x0, y0})
				}
			}
		}
	}

	// Map top half-res corner candidates down to quarter-res coordinates
	halfCorners := extractCornerCands(d, max(14, min(20, d.HH/3)), max(16, min(28, min(d.HW/8, d.HW/4))))
	var cornerCands [][2]int
	for _, hc := range halfCorners {
		qx := min(max(1, hc[0]/2), max(1, qw-stdCPW-1))
		qy := min(max(1, hc[1]/2), max(1, qh-stdCPH-1))
		if qx+stdCPW < qw && qy+stdCPH < qh {
			cornerCands = append(cornerCands, [2]int{qx, qy})
			if len(cornerCands) >= 8 {
				break
			}
		}
	}

	cp := &coarseFftPack{
		qw:            qw,
		qh:            qh,
		quarter3Ch:    q3,
		stdPW:         stdPW,
		stdPH:         stdPH,
		stdCPW:        stdCPW,
		stdCPH:        stdCPH,
		subCoords:     subCoords,
		cornerCands:   cornerCands,
		subPatches:    make(map[gridKey][]precompPatch3Ch, 3),
		cornerPatches: make(map[gridKey][]precompPatch3Ch, 2),
	}

	for sIdx, s := range coarseScales {
		hs := int(math.Round(float64(float32(qh) / s)))
		ws := int(math.Round(float64(float32(qw) / s)))
		if hs <= 12 || ws <= 16 {
			continue
		}
		fh := nextPow2(hs)
		fw := nextPow2(ws)
		fwHalf := (fw >> 1) + 1
		nHalf := fwHalf * fh
		planW := getFftPlan1D(fw)
		planH := getFftPlan1D(fh)

		f2s := make([]float32, hs*ws*3)
		zoom2D3Ch(q3, qw, qh, ws, hs, f2s)

		sc.rowPair = ensureCpx(sc.rowPair, fw)
		sc.halfRM = ensureCpx(sc.halfRM, nHalf)

		var targetCM [3][]cpx
		for c := 0; c < 3; c++ {
			tcm := make([]cpx, nHalf)
			ch := c
			rfft2DHalfColMajor(
				planW, planH, fh, fw, hs,
				sc.rowPair, sc.halfRM, tcm,
				func(y0, y1 int, hasY1 bool, buf []cpx) {
					base0 := y0*ws*3 + ch
					if hasY1 {
						base1 := y1*ws*3 + ch
						for x := 0; x < ws; x++ {
							buf[x] = cpx{re: f2s[base0+x*3], im: f2s[base1+x*3]}
						}
					} else {
						for x := 0; x < ws; x++ {
							buf[x] = cpx{re: f2s[base0+x*3], im: 0}
						}
					}
				},
			)
			targetCM[c] = tcm
		}

		var denomSub, denomCorner []float32
		gk := gridKey{fh: fh, fw: fw}
		if hs > stdPH+2 && ws > stdPW+2 {
			denomSub = computeDenomFromF2S(f2s, hs, ws, stdPH, stdPW, sc, nil)
			if _, ok := cp.subPatches[gk]; !ok && len(subCoords) > 0 {
				cp.subPatches[gk] = buildPrecompPatches(q3, qw, subCoords, stdPH, stdPW, fh, fw, planW, planH, sc)
			}
		}
		// Run quarter-res corner matching at scales 0.94 (1) and 1.07 (2)
		if (sIdx == 1 || sIdx == 2) && hs > stdCPH+2 && ws > stdCPW+2 {
			denomCorner = computeDenomFromF2S(f2s, hs, ws, stdCPH, stdCPW, sc, nil)
			if _, ok := cp.cornerPatches[gk]; !ok && len(cornerCands) >= 3 {
				cp.cornerPatches[gk] = buildPrecompPatches(q3, qw, cornerCands, stdCPH, stdCPW, fh, fw, planW, planH, sc)
			}
		}

		cp.targets[sIdx] = fftScaleTarget{
			valid:       true,
			hs:          hs,
			ws:          ws,
			fh:          fh,
			fw:          fw,
			fwHalf:      fwHalf,
			sEff:        0.5 * (float64(qw)/float64(ws) + float64(qh)/float64(hs)),
			planW:       planW,
			planH:       planH,
			f2s:         f2s,
			targetCM:    targetCM,
			stdPW:       stdPW,
			stdPH:       stdPH,
			denomSub:    denomSub,
			stdCPW:      stdCPW,
			stdCPH:      stdCPH,
			denomCorner: denomCorner,
		}
	}
	return cp
}

func newLazyFftImagePack(d *Descriptor, sc *fftScratch) *fftImagePack {
	return &fftImagePack{
		hw:     d.HW,
		hh:     d.HH,
		coarse: buildCoarseFftPack(d, sc),
	}
}

func (pack *fftImagePack) ensureFull7Scale(d *Descriptor) {
	pack.fullOnce.Do(func() {
		ws := scratchPool.Get().(*workerScratch)
		defer scratchPool.Put(ws)
		full := buildFull7ScaleFftImagePack(d, &ws.fft)
		pack.stdPW = full.stdPW
		pack.stdPH = full.stdPH
		pack.stdCPW = full.stdCPW
		pack.stdCPH = full.stdCPH
		pack.subCoords = full.subCoords
		pack.cornerCands = full.cornerCands
		pack.targets = full.targets
		pack.subPatches = full.subPatches
		pack.cornerPatches = full.cornerPatches
	})
}

func buildFftImagePack(d *Descriptor, sc *fftScratch) *fftImagePack {
	p := buildFull7ScaleFftImagePack(d, sc)
	p.fullOnce.Do(func() {})
	return p
}

func buildFull7ScaleFftImagePack(d *Descriptor, sc *fftScratch) *fftImagePack {
	h, w := d.HH, d.HW
	stdPW := max(22, min(int(float32(w)*0.34), max(0, w-6)))
	stdPH := max(16, min(int(float32(h)*0.50), max(0, h-6)))
	stdCPW := max(16, min(28, min(w/8, w/4)))
	stdCPH := max(14, min(20, min(h/3, h/3)))

	pack := &fftImagePack{
		hw:            w,
		hh:            h,
		stdPW:         stdPW,
		stdPH:         stdPH,
		stdCPW:        stdCPW,
		stdCPH:        stdCPH,
		subCoords:     extractSubCoords(d, stdPH, stdPW),
		cornerCands:   extractCornerCands(d, stdCPH, stdCPW),
		subPatches:    make(map[gridKey][]precompPatch3Ch, 4),
		cornerPatches: make(map[gridKey][]precompPatch3Ch, 3),
	}

	for sIdx, s := range alignScales {
		hs := int(math.Round(float64(float32(h) / s)))
		ws := int(math.Round(float64(float32(w) / s)))
		if hs <= 20 || ws <= 26 {
			continue
		}
		fh := nextPow2(hs)
		fw := nextPow2(ws)
		fwHalf := (fw >> 1) + 1
		nHalf := fwHalf * fh
		planW := getFftPlan1D(fw)
		planH := getFftPlan1D(fh)

		f2s := make([]float32, hs*ws*3)
		zoom2D3Ch(d.Half3Ch, w, h, ws, hs, f2s)

		sc.rowPair = ensureCpx(sc.rowPair, fw)
		sc.halfRM = ensureCpx(sc.halfRM, nHalf)

		var targetCM [3][]cpx
		for c := 0; c < 3; c++ {
			tcm := make([]cpx, nHalf)
			ch := c
			rfft2DHalfColMajor(
				planW, planH, fh, fw, hs,
				sc.rowPair, sc.halfRM, tcm,
				func(y0, y1 int, hasY1 bool, buf []cpx) {
					base0 := y0*ws*3 + ch
					if hasY1 {
						base1 := y1*ws*3 + ch
						for x := 0; x < ws; x++ {
							buf[x] = cpx{re: f2s[base0+x*3], im: f2s[base1+x*3]}
						}
					} else {
						for x := 0; x < ws; x++ {
							buf[x] = cpx{re: f2s[base0+x*3], im: 0}
						}
					}
				},
			)
			targetCM[c] = tcm
		}

		var denomSub, denomCorner []float32
		if hs > stdPH+4 && ws > stdPW+4 {
			denomSub = computeDenomFromF2S(f2s, hs, ws, stdPH, stdPW, sc, nil)
			gk := gridKey{fh: fh, fw: fw}
			if _, ok := pack.subPatches[gk]; !ok && len(pack.subCoords) > 0 {
				pack.subPatches[gk] = buildPrecompPatches(
					d.Half3Ch, w, pack.subCoords, stdPH, stdPW, fh, fw, planW, planH, sc,
				)
			}
		}
		if isRansacScaleIdx(sIdx) && hs > stdCPH+4 && ws > stdCPW+4 {
			denomCorner = computeDenomFromF2S(f2s, hs, ws, stdCPH, stdCPW, sc, nil)
			gk := gridKey{fh: fh, fw: fw}
			if _, ok := pack.cornerPatches[gk]; !ok && len(pack.cornerCands) >= 4 {
				pack.cornerPatches[gk] = buildPrecompPatches(
					d.Half3Ch, w, pack.cornerCands, stdCPH, stdCPW, fh, fw, planW, planH, sc,
				)
			}
		}

		pack.targets[sIdx] = fftScaleTarget{
			valid:       true,
			hs:          hs,
			ws:          ws,
			fh:          fh,
			fw:          fw,
			fwHalf:      fwHalf,
			sEff:        0.5 * (float64(w)/float64(ws) + float64(h)/float64(hs)),
			planW:       planW,
			planH:       planH,
			f2s:         f2s,
			targetCM:    targetCM,
			stdPW:       stdPW,
			stdPH:       stdPH,
			denomSub:    denomSub,
			stdCPW:      stdCPW,
			stdCPH:      stdCPH,
			denomCorner: denomCorner,
		}
	}

	return pack
}

// matchPatchPrecomp correlates a pre-FFT'd 3-channel patch against a pre-FFT'd target scale.
func (tf *fftScaleTarget) matchPatchPrecomp(
	patch *precompPatch3Ch,
	ph, pw int,
	denom []float32,
	sc *fftScratch,
) (int, int, float32, bool) {
	if patch.invPNorm == 0 {
		return 0, 0, 0, false
	}
	vh := tf.hs - ph + 1
	vw := tf.ws - pw + 1
	nHalf := tf.fwHalf * tf.fh

	sc.rowPair = ensureCpx(sc.rowPair, tf.fw)
	sc.halfRM = ensureCpx(sc.halfRM, nHalf)
	sc.accumCM = ensureCpx(sc.accumCM, nHalf)
	sc.outReal = ensureF32(sc.outReal, vh*tf.fw)

	accum := sc.accumCM
	t0, t1, t2 := tf.targetCM[0], tf.targetCM[1], tf.targetCM[2]
	p0, p1, p2 := patch.cm[0], patch.cm[1], patch.cm[2]
	_ = accum[nHalf-1]
	_ = t0[nHalf-1]
	_ = t1[nHalf-1]
	_ = t2[nHalf-1]
	_ = p0[nHalf-1]
	_ = p1[nHalf-1]
	_ = p2[nHalf-1]

	// Fused 3-channel mul_conj accumulation in one memory pass!
	for i := 0; i < nHalf; i++ {
		a0, b0 := t0[i], p0[i]
		a1, b1 := t1[i], p1[i]
		a2, b2 := t2[i], p2[i]
		re := (a0.re*b0.re + a0.im*b0.im) + (a1.re*b1.re + a1.im*b1.im) + (a2.re*b2.re + a2.im*b2.im)
		im := (a0.im*b0.re - a0.re*b0.im) + (a1.im*b1.re - a1.re*b1.im) + (a2.im*b2.re - a2.re*b2.im)
		accum[i] = cpx{re: re, im: im}
	}

	irfft2DHalfColMajor(tf.planW, tf.planH, tf.fh, tf.fw, vh, accum, sc.halfRM, sc.rowPair, sc.outReal)
	return scanNccPeak(sc.outReal, tf.fw, denom, vh, vw, patch.invPNorm)
}

// matchPatchDynamic correlates a raw 3-channel patch against a pre-FFT'd target scale
// (used when comparing cross-aspect frames whose (fh, fw) or (ph, pw) differ).
func (tf *fftScaleTarget) matchPatchDynamic(
	src []float32,
	wsSrc, x0, y0, ph, pw int,
	denom []float32,
	sc *fftScratch,
) (int, int, float32, bool) {
	npix := float32(ph * pw)
	var means [3]float32
	for y := 0; y < ph; y++ {
		base := ((y0+y)*wsSrc + x0) * 3
		for x := 0; x < pw; x++ {
			o := base + x*3
			means[0] += src[o]
			means[1] += src[o+1]
			means[2] += src[o+2]
		}
	}
	means[0] /= npix
	means[1] /= npix
	means[2] /= npix

	var norm2 float32
	for y := 0; y < ph; y++ {
		base := ((y0+y)*wsSrc + x0) * 3
		for x := 0; x < pw; x++ {
			o := base + x*3
			d0 := src[o] - means[0]
			d1 := src[o+1] - means[1]
			d2 := src[o+2] - means[2]
			norm2 += d0*d0 + d1*d1 + d2*d2
		}
	}
	pNorm := float32(math.Sqrt(float64(norm2)))
	if pNorm < 1e-4 {
		return 0, 0, 0, false
	}

	vh := tf.hs - ph + 1
	vw := tf.ws - pw + 1
	nHalf := tf.fwHalf * tf.fh
	sc.rowPair = ensureCpx(sc.rowPair, tf.fw)
	sc.halfRM = ensureCpx(sc.halfRM, nHalf)
	sc.pCM = ensureCpx(sc.pCM, nHalf)
	sc.accumCM = ensureCpx(sc.accumCM, nHalf)
	clear(sc.accumCM)
	sc.outReal = ensureF32(sc.outReal, vh*tf.fw)

	for c := 0; c < 3; c++ {
		mc := means[c]
		ch := c
		rfft2DHalfColMajor(
			tf.planW, tf.planH, tf.fh, tf.fw, ph,
			sc.rowPair, sc.halfRM, sc.pCM,
			func(py0, py1 int, hasY1 bool, buf []cpx) {
				b0 := ((y0+py0)*wsSrc+x0)*3 + ch
				if hasY1 {
					b1 := ((y0+py1)*wsSrc+x0)*3 + ch
					for x := 0; x < pw; x++ {
						buf[x] = cpx{re: src[b0+x*3] - mc, im: src[b1+x*3] - mc}
					}
				} else {
					for x := 0; x < pw; x++ {
						buf[x] = cpx{re: src[b0+x*3] - mc, im: 0}
					}
				}
			},
		)
		tcm := tf.targetCM[c]
		pcm := sc.pCM
		accum := sc.accumCM
		_ = tcm[nHalf-1]
		_ = pcm[nHalf-1]
		_ = accum[nHalf-1]
		for i := 0; i < nHalf; i++ {
			a, b := tcm[i], pcm[i]
			accum[i].re += a.re*b.re + a.im*b.im
			accum[i].im += a.im*b.re - a.re*b.im
		}
	}

	irfft2DHalfColMajor(tf.planW, tf.planH, tf.fh, tf.fw, vh, sc.accumCM, sc.halfRM, sc.rowPair, sc.outReal)
	return scanNccPeak(sc.outReal, tf.fw, denom, vh, vw, 1.0/pNorm)
}

func scanNccPeak(outReal []float32, fw int, denom []float32, vh, vw int, invPNorm float32) (int, int, float32, bool) {
	bestSc := float32(math.Inf(-1))
	bestIX, bestIY := 0, 0
	for y := 0; y < vh; y++ {
		fRow := outReal[y*fw : y*fw+vw]
		dRow := denom[y*vw : (y+1)*vw]
		_ = fRow[vw-1]
		_ = dRow[vw-1]
		for x := 0; x < vw; x++ {
			sc := fRow[x] * invPNorm / dRow[x]
			if sc > bestSc {
				bestSc = sc
				bestIX = x
				bestIY = y
			}
		}
	}
	return bestIX, bestIY, bestSc, true
}
