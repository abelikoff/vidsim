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

import "math"

// filterScratch holds reusable buffers for multi-scale descriptor construction.
type filterScratch struct {
	gs     []float32
	tmp    []float32
	gx     []float32
	gy     []float32
	mag2   []float32
	loc    []float32
	pBuf   []float32
	ngxSq  []float32
	ngySq  []float32
	ngxNgy []float32
	jxx    []float32
	jyy    []float32
	jxy    []float32
	gh     []float32
	fhFeat []float32 //nh * 5
	mhFeat []float32 // nh * 5
}

func ensureF32(buf []float32, n int) []float32 {
	if cap(buf) < n {
		return make([]float32, n)
	}
	return buf[:n]
}

func reflectIdx(idx, length int) int {
	if length <= 1 {
		return 0
	}
	for idx < 0 || idx >= length {
		if idx < 0 {
			idx = -idx - 1
		}
		if idx >= length {
			idx = 2*length - idx - 1
		}
	}
	return idx
}

func gaussianKernel1D(sigma float32) (int, []float32) {
	radius := int(math.Floor(float64(4.0*sigma + 0.5)))
	if radius == 0 {
		return 0, []float32{1.0}
	}
	weights := make([]float32, 2*radius+1)
	invS2 := -0.5 / float64(sigma*sigma)
	var sum float32
	for k := -radius; k <= radius; k++ {
		w := float32(math.Exp(float64(k*k) * invS2))
		weights[k+radius] = w
		sum += w
	}
	invSum := 1.0 / sum
	for i := range weights {
		weights[i] *= invSum
	}
	return radius, weights
}

func gaussianFilter2D(src []float32, w, h int, sigma float32, temp, out []float32) {
	r, ker := gaussianKernel1D(sigma)
	if r == 0 {
		copy(out[:w*h], src[:w*h])
		return
	}
	kLen := len(ker)

	// Horizontal pass
	leftEnd := min(r, w)
	rightStart := max(leftEnd, w-r)

	for y := 0; y < h; y++ {
		sRow := src[y*w : (y+1)*w]
		dRow := temp[y*w : (y+1)*w]

		for x := 0; x < leftEnd; x++ {
			var acc float32
			for ki := 0; ki < kLen; ki++ {
				sx := reflectIdx(x+ki-r, w)
				acc += sRow[sx] * ker[ki]
			}
			dRow[x] = acc
		}

		if rightStart > leftEnd {
			_ = ker[kLen-1]
			for x := leftEnd; x < rightStart; x++ {
				sl := sRow[x-r : x-r+kLen]
				_ = sl[kLen-1]
				var a0, a1, a2, a3 float32
				i := 0
				for ; i+3 < kLen; i += 4 {
					a0 += sl[i] * ker[i]
					a1 += sl[i+1] * ker[i+1]
					a2 += sl[i+2] * ker[i+2]
					a3 += sl[i+3] * ker[i+3]
				}
				acc := (a0 + a1) + (a2 + a3)
				for ; i < kLen; i++ {
					acc += sl[i] * ker[i]
				}
				dRow[x] = acc
			}
		}

		for x := rightStart; x < w; x++ {
			var acc float32
			for ki := 0; ki < kLen; ki++ {
				sx := reflectIdx(x+ki-r, w)
				acc += sRow[sx] * ker[ki]
			}
			dRow[x] = acc
		}
	}

	// Vertical pass (row-major FMA accumulation)
	clear(out[:w*h])
	for y := 0; y < h; y++ {
		dRow := out[y*w : (y+1)*w]
		for ki := 0; ki < kLen; ki++ {
			sy := reflectIdx(y+ki-r, h)
			tRow := temp[sy*w : (sy+1)*w]
			axpyRow(dRow, tRow, ker[ki], w)
		}
	}
}

func sobelXY(src []float32, w, h int, gx, gy, tmp []float32) {
	// gx: vertical [1, 2, 1], then horizontal [-1, 0, +1]
	for y := 0; y < h; y++ {
		ym := reflectIdx(y-1, h)
		yp := reflectIdx(y+1, h)
		rM := src[ym*w : (ym+1)*w]
		r0 := src[y*w : (y+1)*w]
		rP := src[yp*w : (yp+1)*w]
		d := tmp[y*w : (y+1)*w]
		_ = rM[w-1]
		_ = r0[w-1]
		_ = rP[w-1]
		_ = d[w-1]
		for x := 0; x < w; x++ {
			d[x] = rM[x] + 2.0*r0[x] + rP[x]
		}
	}
	for y := 0; y < h; y++ {
		tRow := tmp[y*w : (y+1)*w]
		gRow := gx[y*w : (y+1)*w]
		gRow[0] = tRow[reflectIdx(1, w)] - tRow[reflectIdx(-1, w)]
		if w > 2 {
			_ = tRow[w-1]
			_ = gRow[w-2]
			for x := 1; x < w-1; x++ {
				gRow[x] = tRow[x+1] - tRow[x-1]
			}
		}
		if w > 1 {
			gRow[w-1] = tRow[reflectIdx(w, w)] - tRow[w-2]
		}
	}

	// gy: horizontal [1, 2, 1], then vertical [-1, 0, +1]
	for y := 0; y < h; y++ {
		sRow := src[y*w : (y+1)*w]
		dRow := tmp[y*w : (y+1)*w]
		dRow[0] = sRow[reflectIdx(-1, w)] + 2.0*sRow[0] + sRow[reflectIdx(1, w)]
		if w > 2 {
			_ = sRow[w-1]
			_ = dRow[w-2]
			for x := 1; x < w-1; x++ {
				dRow[x] = sRow[x-1] + 2.0*sRow[x] + sRow[x+1]
			}
		}
		if w > 1 {
			dRow[w-1] = sRow[w-2] + 2.0*sRow[w-1] + sRow[reflectIdx(w, w)]
		}
	}
	for y := 0; y < h; y++ {
		ym := reflectIdx(y-1, h)
		yp := reflectIdx(y+1, h)
		rM := tmp[ym*w : (ym+1)*w]
		rP := tmp[yp*w : (yp+1)*w]
		gRow := gy[y*w : (y+1)*w]
		_ = rM[w-1]
		_ = rP[w-1]
		_ = gRow[w-1]
		for x := 0; x < w; x++ {
			gRow[x] = rP[x] - rM[x]
		}
	}
}

// percentile55 finds the 55th percentile in O(N) expected time using in-place Quickselect.
func percentile55(vals, scratch []float32) float32 {
	n := len(vals)
	if n == 0 {
		return 0.0
	}
	copy(scratch[:n], vals)
	k := int(math.Round(float64(n-1) * 0.55))
	return quickselectF32(scratch[:n], k)
}

func quickselectF32(a []float32, k int) float32 {
	lo, hi := 0, len(a)-1
	for lo < hi {
		mid := (lo + hi) >> 1
		// Median-of-three pivot
		if a[mid] < a[lo] {
			a[lo], a[mid] = a[mid], a[lo]
		}
		if a[hi] < a[lo] {
			a[lo], a[hi] = a[hi], a[lo]
		}
		if a[mid] < a[hi] {
			a[mid], a[hi] = a[hi], a[mid]
		}
		pivot := a[hi]
		i := lo
		for j := lo; j < hi; j++ {
			if a[j] < pivot {
				a[i], a[j] = a[j], a[i]
				i++
			}
		}
		a[i], a[hi] = a[hi], a[i]
		// Group equal elements around i to stay O(N) on flat/solid-black images!
		lt := i
		for lt > lo && a[lt-1] == pivot {
			lt--
		}
		if k < lt {
			hi = lt - 1
		} else if k > i {
			lo = i + 1
		} else {
			return pivot
		}
	}
	return a[lo]
}

// computeScaleFeatures computes 5 locally contrast-normalized structural channels
// [ngx, ngy, c2, s2, m] into featOut (length n*5), plus optional Shi-Tomasi minimum
// eigenvalue corners into cornersOut (length n).
func computeScaleFeatures(
	g []float32,
	w, h int,
	sigma, normSigma float32,
	wantCorners bool,
	featOut []float32,
	cornersOut []float32,
	sc *filterScratch,
) {
	n := w * h
	sc.gs = ensureF32(sc.gs, n)
	sc.tmp = ensureF32(sc.tmp, n)
	sc.gx = ensureF32(sc.gx, n)
	sc.gy = ensureF32(sc.gy, n)
	sc.mag2 = ensureF32(sc.mag2, n)
	sc.loc = ensureF32(sc.loc, n)
	sc.pBuf = ensureF32(sc.pBuf, n)

	gaussianFilter2D(g, w, h, sigma, sc.tmp, sc.gs)
	sobelXY(sc.gs, w, h, sc.gx, sc.gy, sc.tmp)

	gx, gy, mag2 := sc.gx, sc.gy, sc.mag2
	_ = gx[n-1]
	_ = gy[n-1]
	_ = mag2[n-1]
	for i := 0; i < n; i++ {
		x, y := gx[i], gy[i]
		mag2[i] = x*x + y*y
	}

	noise := percentile55(mag2, sc.pBuf)*2.0 + 1e-5
	gaussianFilter2D(mag2, w, h, normSigma, sc.tmp, sc.loc)
	loc := sc.loc

	if wantCorners {
		sc.ngxSq = ensureF32(sc.ngxSq, n)
		sc.ngySq = ensureF32(sc.ngySq, n)
		sc.ngxNgy = ensureF32(sc.ngxNgy, n)
	}

	_ = loc[n-1]
	_ = featOut[n*5-1]
	for i := 0; i < n; i++ {
		gxi := gx[i]
		gyi := gy[i]
		m2 := mag2[i]
		d := loc[i] + noise
		invStd := float32(1.0 / math.Sqrt(float64(d)))
		nx := gxi * invStd
		ny := gyi * invStd
		invD := 1.0 / d
		c2 := (gxi*gxi - gyi*gyi) * invD
		s2 := (2.0 * gxi * gyi) * invD
		m := float32(math.Sqrt(float64(m2))) * invStd

		o := i * 5
		featOut[o] = nx
		featOut[o+1] = ny
		featOut[o+2] = c2
		featOut[o+3] = s2
		featOut[o+4] = m

		if wantCorners {
			sc.ngxSq[i] = nx * nx
			sc.ngySq[i] = ny * ny
			sc.ngxNgy[i] = nx * ny
		}
	}

	if wantCorners {
		sc.jxx = ensureF32(sc.jxx, n)
		sc.jyy = ensureF32(sc.jyy, n)
		sc.jxy = ensureF32(sc.jxy, n)
		gaussianFilter2D(sc.ngxSq, w, h, 5.0, sc.tmp, sc.jxx)
		gaussianFilter2D(sc.ngySq, w, h, 5.0, sc.tmp, sc.jyy)
		gaussianFilter2D(sc.ngxNgy, w, h, 5.0, sc.tmp, sc.jxy)
		jxx, jyy, jxy := sc.jxx, sc.jyy, sc.jxy
		_ = jxx[n-1]
		_ = jyy[n-1]
		_ = jxy[n-1]
		_ = cornersOut[n-1]
		for i := 0; i < n; i++ {
			xx, yy, xy := jxx[i], jyy[i], jxy[i]
			halfTr := 0.5 * (xx + yy)
			det := xx*yy - xy*xy
			discSq := halfTr*halfTr - det
			var disc float32
			if discSq > 0 {
				disc = float32(math.Sqrt(float64(discSq)))
			}
			lam := halfTr - disc
			if lam < 0 {
				lam = 0
			}
			cornersOut[i] = lam
		}
	}
}

func zoom2D1Ch(src []float32, w, h, outW, outH int, dst []float32) []float32 {
	dst = ensureF32(dst, outW*outH)
	var syScale, sxScale float32
	if outH > 1 {
		syScale = float32(h-1) / float32(outH-1)
	}
	if outW > 1 {
		sxScale = float32(w-1) / float32(outW-1)
	}
	hMax := float32(h - 1)
	wMax := float32(w - 1)

	for oy := 0; oy < outH; oy++ {
		fy := float32(oy) * syScale
		if fy < 0 {
			fy = 0
		} else if fy > hMax {
			fy = hMax
		}
		iy0 := min(int(fy), h-1)
		iy1 := min(iy0+1, h-1)
		wy := fy - float32(iy0)
		wy0 := 1.0 - wy
		row0 := src[iy0*w : (iy0+1)*w]
		row1 := src[iy1*w : (iy1+1)*w]
		dRow := dst[oy*outW : (oy+1)*outW]
		for ox := 0; ox < outW; ox++ {
			fx := float32(ox) * sxScale
			if fx < 0 {
				fx = 0
			} else if fx > wMax {
				fx = wMax
			}
			ix0 := min(int(fx), w-1)
			ix1 := min(ix0+1, w-1)
			wx := fx - float32(ix0)
			wx0 := 1.0 - wx
			v0 := row0[ix0]*wx0 + row0[ix1]*wx
			v1 := row1[ix0]*wx0 + row1[ix1]*wx
			dRow[ox] = v0*wy0 + v1*wy
		}
	}
	return dst
}

func zoom2D3Ch(src []float32, w, h, outW, outH int, dst []float32) []float32 {
	dst = ensureF32(dst, outW*outH*3)
	if w == outW && h == outH {
		copy(dst, src[:w*h*3])
		return dst
	}
	var syScale, sxScale float32
	if outH > 1 {
		syScale = float32(h-1) / float32(outH-1)
	}
	if outW > 1 {
		sxScale = float32(w-1) / float32(outW-1)
	}
	hMax := float32(h - 1)
	wMax := float32(w - 1)

	for oy := 0; oy < outH; oy++ {
		fy := float32(oy) * syScale
		if fy < 0 {
			fy = 0
		} else if fy > hMax {
			fy = hMax
		}
		iy0 := min(int(fy), h-1)
		iy1 := min(iy0+1, h-1)
		wy := fy - float32(iy0)
		wy0 := 1.0 - wy
		row0 := src[iy0*w*3 : (iy0+1)*w*3]
		row1 := src[iy1*w*3 : (iy1+1)*w*3]
		dRow := dst[oy*outW*3 : (oy+1)*outW*3]
		for ox := 0; ox < outW; ox++ {
			fx := float32(ox) * sxScale
			if fx < 0 {
				fx = 0
			} else if fx > wMax {
				fx = wMax
			}
			ix0 := min(int(fx), w-1)
			ix1 := min(ix0+1, w-1)
			wx := fx - float32(ix0)
			wx0 := 1.0 - wx
			w00 := wx0 * wy0
			w10 := wx * wy0
			w01 := wx0 * wy
			w11 := wx * wy
			o0 := ix0 * 3
			o1 := ix1 * 3
			d := ox * 3
			dRow[d] = row0[o0]*w00 + row0[o1]*w10 + row1[o0]*w01 + row1[o1]*w11
			dRow[d+1] = row0[o0+1]*w00 + row0[o1+1]*w10 + row1[o0+1]*w01 + row1[o1+1]*w11
			dRow[d+2] = row0[o0+2]*w00 + row0[o1+2]*w10 + row1[o0+2]*w01 + row1[o1+2]*w11
		}
	}
	return dst
}
