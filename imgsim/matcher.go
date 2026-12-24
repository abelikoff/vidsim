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
	"cmp"
	"math"
	"slices"
)

// SimDetails exposes diagnostic sub-scores and recovered 4-DOF alignment parameters.
type SimDetails struct {
	FineScore   float64
	MediumScore float64
	Overlap     float64
	Scale       float64
	AngleDeg    float64
	Tx          float64
	Ty          float64
}

type simTransform struct {
	a, b, tx, ty float64
}

type scaleVote struct {
	score, sEff, tx, ty float64
}

func centerToTopLeft(a, b, dx, dy float64, w1, h1, w2, h2 int) simTransform {
	cx1, cy1 := 0.5*float64(w1), 0.5*float64(h1)
	cx2, cy2 := 0.5*float64(w2), 0.5*float64(h2)
	return simTransform{
		a:  a,
		b:  b,
		tx: cx2 - a*cx1 + b*cy1 + dx,
		ty: cy2 - b*cx1 - a*cy1 + dy,
	}
}

func topLeftToCenter(t simTransform, w1, h1, w2, h2 int) [4]float64 {
	cx1, cy1 := 0.5*float64(w1), 0.5*float64(h1)
	cx2, cy2 := 0.5*float64(w2), 0.5*float64(h2)
	return [4]float64{
		t.a,
		t.b,
		t.tx - cx2 + t.a*cx1 - t.b*cy1,
		t.ty - cy2 + t.b*cx1 + t.a*cy1,
	}
}

func invertSim(t simTransform) simTransform {
	s2 := t.a*t.a + t.b*t.b
	ai := t.a / s2
	bi := -t.b / s2
	return simTransform{
		a:  ai,
		b:  bi,
		tx: -(ai*t.tx - bi*t.ty),
		ty: -(bi*t.tx + ai*t.ty),
	}
}

func patchVariance3Ch(src []float32, ws, x0, y0, ph, pw int) float32 {
	n := float64(ph * pw * 3)
	var s, q float64
	rowLen := pw * 3
	for y := 0; y < ph; y++ {
		base := ((y0+y)*ws + x0) * 3
		row := src[base : base+rowLen]
		for i := 0; i < rowLen; i++ {
			v := float64(row[i])
			s += v
			q += v * v
		}
	}
	return float32((q - s*s/n) / n)
}

func extractSubCoords(d *Descriptor, ph, pw int) [][2]int {
	h1, w1 := d.HH, d.HW
	if ph+4 >= h1 || pw+4 >= w1 {
		return nil
	}
	xEnd := max(4, w1-pw-3)
	xs := [3]int{3, (3 + xEnd) / 2, xEnd}
	yEnd := max(3, h1-ph-2)
	ys := [2]int{2, yEnd}

	coords := make([][2]int, 0, 6)
	for _, y0 := range ys {
		for _, x0 := range xs {
			if y0+ph <= h1 && x0+pw <= w1 && patchVariance3Ch(d.Half3Ch, w1, x0, y0, ph, pw) > 0.01 {
				coords = append(coords, [2]int{x0, y0})
			}
		}
	}
	return coords
}

type scoredCorner struct {
	score  float32
	x0, y0 int
}

func extractCornerCands(d *Descriptor, cph, cpw int) [][2]int {
	h1, w1 := d.HH, d.HW
	if cph+4 >= h1 || cpw+4 >= w1 || len(d.HalfCorners) < h1*w1 {
		return nil
	}
	stepY := max(6, (h1-cph)/4)
	stepX := max(10, (w1-cpw)/10)

	var cands []scoredCorner
	for y0 := 2; y0+cph+1 < h1; y0 += stepY {
		for x0 := 2; x0+cpw+1 < w1; x0 += stepX {
			var sumC float32
			cnt := 0
			for yy := y0 + 2; yy < y0+cph-2; yy++ {
				row := d.HalfCorners[yy*w1 : (yy+1)*w1]
				for xx := x0 + 2; xx < x0+cpw-2; xx++ {
					sumC += row[xx]
					cnt++
				}
			}
			var meanC float32
			if cnt > 0 {
				meanC = sumC / float32(cnt)
			}
			if meanC > 0.008 {
				cands = append(cands, scoredCorner{score: meanC, x0: x0, y0: y0})
			}
		}
	}

	slices.SortStableFunc(cands, func(a, b scoredCorner) int {
		return cmp.Compare(b.score, a.score)
	})
	if len(cands) > 12 {
		cands = cands[:12]
	}
	out := make([][2]int, len(cands))
	for i, c := range cands {
		out[i] = [2]int{c.x0, c.y0}
	}
	return out
}

func evalSingleScalePrecomp(
	d1 *Descriptor,
	pack1 *fftImagePack,
	pack2 *fftImagePack,
	sIdx int,
	ph, pw int,
	subCoords [][2]int,
	usePrecompSub bool,
	cph, cpw int,
	cornerCands [][2]int,
	usePrecompCorner bool,
	sc *fftScratch,
	votesOut []scaleVote,
) ([]scaleVote, simTransform, bool) {
	tf := &pack2.targets[sIdx]
	if !tf.valid || tf.hs <= ph+4 || tf.ws <= pw+4 {
		return votesOut, simTransform{}, false
	}

	var denomSub []float32
	if ph == tf.stdPH && pw == tf.stdPW && tf.denomSub != nil {
		denomSub = tf.denomSub
	} else {
		sc.dynDenom = computeDenomFromF2S(tf.f2s, tf.hs, tf.ws, ph, pw, sc, sc.dynDenom)
		denomSub = sc.dynDenom
	}

	var scaleCands [6]scaleVote
	nCands := 0
	gk := gridKey{fh: tf.fh, fw: tf.fw}

	if len(denomSub) > 0 && len(subCoords) > 0 {
		var prePatches []precompPatch3Ch
		if usePrecompSub && pack1 != nil {
			prePatches = pack1.subPatches[gk]
		}
		if len(prePatches) == len(subCoords) {
			for i := range prePatches {
				ix, iy, corr, ok := tf.matchPatchPrecomp(&prePatches[i], ph, pw, denomSub, sc)
				if ok {
					txFull := 2.0 * tf.sEff * float64(ix-prePatches[i].x0)
					tyFull := 2.0 * tf.sEff * float64(iy-prePatches[i].y0)
					scaleCands[nCands] = scaleVote{score: float64(corr), sEff: tf.sEff, tx: txFull, ty: tyFull}
					nCands++
				}
			}
		} else {
			for _, pt := range subCoords {
				ix, iy, corr, ok := tf.matchPatchDynamic(d1.Half3Ch, d1.HW, pt[0], pt[1], ph, pw, denomSub, sc)
				if ok {
					txFull := 2.0 * tf.sEff * float64(ix-pt[0])
					tyFull := 2.0 * tf.sEff * float64(iy-pt[1])
					scaleCands[nCands] = scaleVote{score: float64(corr), sEff: tf.sEff, tx: txFull, ty: tyFull}
					nCands++
				}
			}
		}
	}

	for i := 0; i < nCands; i++ {
		ca := scaleCands[i]
		consensus := ca.score
		for j := 0; j < nCands; j++ {
			if i != j {
				cb := scaleCands[j]
				if math.Hypot(ca.tx-cb.tx, ca.ty-cb.ty) < 12.0 && cb.score > 0 {
					consensus += 0.5 * cb.score
				}
			}
		}
		votesOut = append(votesOut, scaleVote{score: consensus, sEff: ca.sEff, tx: ca.tx, ty: ca.ty})
	}

	var ransacHyp simTransform
	hasRansac := false

	if isRansacScaleIdx(sIdx) && len(cornerCands) >= 4 && tf.hs > cph+4 && tf.ws > cpw+4 {
		var denomCorner []float32
		if cph == tf.stdCPH && cpw == tf.stdCPW && tf.denomCorner != nil {
			denomCorner = tf.denomCorner
		} else {
			sc.dynDenom = computeDenomFromF2S(tf.f2s, tf.hs, tf.ws, cph, cpw, sc, sc.dynDenom)
			denomCorner = sc.dynDenom
		}

		if len(denomCorner) > 0 {
			var pts1, pts2 [12][2]float64
			nPts := 0
			var preCorners []precompPatch3Ch
			if usePrecompCorner && pack1 != nil {
				preCorners = pack1.cornerPatches[gk]
			}
			halfCPW := float64(cpw) * 0.5
			halfCPH := float64(cph) * 0.5

			if len(preCorners) == len(cornerCands) {
				for i := range preCorners {
					ix, iy, corr, ok := tf.matchPatchPrecomp(&preCorners[i], cph, cpw, denomCorner, sc)
					if ok && corr > 0.26 {
						pts1[nPts] = [2]float64{2.0 * (float64(preCorners[i].x0) + halfCPW), 2.0 * (float64(preCorners[i].y0) + halfCPH)}
						pts2[nPts] = [2]float64{2.0 * tf.sEff * (float64(ix) + halfCPW), 2.0 * tf.sEff * (float64(iy) + halfCPH)}
						nPts++
					}
				}
			} else {
				for _, pt := range cornerCands {
					ix, iy, corr, ok := tf.matchPatchDynamic(d1.Half3Ch, d1.HW, pt[0], pt[1], cph, cpw, denomCorner, sc)
					if ok && corr > 0.26 {
						pts1[nPts] = [2]float64{2.0 * (float64(pt[0]) + halfCPW), 2.0 * (float64(pt[1]) + halfCPH)}
						pts2[nPts] = [2]float64{2.0 * tf.sEff * (float64(ix) + halfCPW), 2.0 * tf.sEff * (float64(iy) + halfCPH)}
						nPts++
					}
				}
			}

			if nPts >= 3 {
				bestInl := 0
				var bestP simTransform
				const maxRad = 18.0 * math.Pi / 180.0
				for i := 0; i < nPts; i++ {
					for j := i + 1; j < nPts; j++ {
						dpx := pts1[j][0] - pts1[i][0]
						dpy := pts1[j][1] - pts1[i][1]
						lp2 := dpx*dpx + dpy*dpy
						if lp2 < 1600.0 {
							continue
						}
						dqx := pts2[j][0] - pts2[i][0]
						dqy := pts2[j][1] - pts2[i][1]
						a := (dqx*dpx + dqy*dpy) / lp2
						b := (dqy*dpx - dqx*dpy) / lp2
						scSim := math.Hypot(a, b)
						if scSim < 0.72 || scSim > 1.38 || math.Abs(math.Atan2(b, a)) > maxRad {
							continue
						}
						tx := pts2[i][0] - (a*pts1[i][0] - b*pts1[i][1])
						ty := pts2[i][1] - (b*pts1[i][0] + a*pts1[i][1])
						inl := 0
						for k := 0; k < nPts; k++ {
							ex := a*pts1[k][0] - b*pts1[k][1] + tx - pts2[k][0]
							ey := b*pts1[k][0] + a*pts1[k][1] + ty - pts2[k][1]
							if math.Hypot(ex, ey) < 10.0 {
								inl++
							}
						}
						if inl > bestInl {
							bestInl = inl
							bestP = simTransform{a: a, b: b, tx: tx, ty: ty}
						}
					}
				}
				if bestInl >= 3 {
					ransacHyp = bestP
					hasRansac = true
				}
			}
		}
	}

	return votesOut, ransacHyp, hasRansac
}

func generateHypothesesOneWay(
	d1, d2 *Descriptor,
	pack1, pack2 *fftImagePack,
	sc *fftScratch,
) []simTransform {
	h1, w1 := d1.HH, d1.HW
	h2, w2 := d2.HH, d2.HW
	hyps := make([]simTransform, 0, 8)
	hyps = append(hyps, simTransform{a: 1.0, b: 0.0, tx: 0.0, ty: 0.0})

	pw := max(22, min(int(float32(w1)*0.34), max(0, w2-6)))
	ph := max(16, min(int(float32(h1)*0.50), max(0, h2-6)))
	if ph+4 >= h1 || pw+4 >= w1 || ph+4 >= h2 || pw+4 >= w2 {
		return hyps
	}

	var subCoords [][2]int
	usePrecompSub := false
	if pack1 != nil && pw == pack1.stdPW && ph == pack1.stdPH {
		subCoords = pack1.subCoords
		usePrecompSub = true
	} else {
		subCoords = extractSubCoords(d1, ph, pw)
	}

	cpw := max(16, min(28, min(w1/8, w2/4)))
	cph := max(14, min(20, min(h1/3, h2/3)))
	var cornerCands [][2]int
	usePrecompCorner := false
	if pack1 != nil && cpw == pack1.stdCPW && cph == pack1.stdCPH {
		cornerCands = pack1.cornerCands
		usePrecompCorner = true
	} else {
		cornerCands = extractCornerCands(d1, cph, cpw)
	}

	votes := make([]scaleVote, 0, 42)
	for sIdx := 0; sIdx < 7; sIdx++ {
		var rHyp simTransform
		var hasR bool
		votes, rHyp, hasR = evalSingleScalePrecomp(
			d1, pack1, pack2, sIdx,
			ph, pw, subCoords, usePrecompSub,
			cph, cpw, cornerCands, usePrecompCorner,
			sc, votes,
		)
		if hasR {
			hyps = append(hyps, rHyp)
		}
	}

	slices.SortStableFunc(votes, func(a, b scaleVote) int {
		return cmp.Compare(b.score, a.score)
	})
	for _, v := range votes {
		distinct := true
		for _, h := range hyps {
			if math.Hypot(v.tx-h.tx, v.ty-h.ty) <= 10.0 && math.Abs(v.sEff-math.Hypot(h.a, h.b)) <= 0.06 {
				distinct = false
				break
			}
		}
		if distinct {
			hyps = append(hyps, simTransform{a: v.sEff, b: 0.0, tx: v.tx, ty: v.ty})
			if len(hyps) >= 6 {
				break
			}
		}
	}
	return hyps
}

// rowBounds solves uLo <= af*x + uBase <= uHi and vLo <= bf*x + vBase <= vHi for integer x in [0, w1).
func rowBounds(w1 int, af, uBase, uLo, uHi, bf, vBase, vLo, vHi float32) (int, int) {
	lo := 0.0
	hi := float64(w1 - 1)

	clipAxis := func(slope, base, minV, maxV float32) bool {
		if slope > 1e-7 {
			inv := 1.0 / float64(slope)
			x0 := float64(minV-base) * inv
			x1 := float64(maxV-base) * inv
			if x0 > lo {
				lo = x0
			}
			if x1 < hi {
				hi = x1
			}
		} else if slope < -1e-7 {
			inv := 1.0 / float64(slope)
			x0 := float64(maxV-base) * inv
			x1 := float64(minV-base) * inv
			if x0 > lo {
				lo = x0
			}
			if x1 < hi {
				hi = x1
			}
		} else if base < minV || base > maxV {
			return false
		}
		return lo <= hi
	}

	if !clipAxis(af, uBase, uLo, uHi) || !clipAxis(bf, vBase, vLo, vHi) {
		return 1, 0
	}
	xStart := max(0, int(math.Ceil(lo))-1)
	xEnd := min(w1-1, int(math.Floor(hi))+1)
	// Tighten exact float32 endpoints so boundary inclusion matches per-pixel float32 checks 100%.
	for xStart <= xEnd {
		xf := float32(xStart)
		u := af*xf + uBase
		v := bf*xf + vBase
		if u >= uLo && u <= uHi && v >= vLo && v <= vHi {
			break
		}
		xStart++
	}
	for xEnd >= xStart {
		xf := float32(xEnd)
		u := af*xf + uBase
		v := bf*xf + vBase
		if u >= uLo && u <= uHi && v >= vLo && v <= vHi {
			break
		}
		xEnd--
	}
	return xStart, xEnd + 1
}

// fastHalfScore evaluates the zero-allocation single-pass half-resolution objective.
// All variance/covariance accumulators remain in register-resident float64.
func fastHalfScore(d1, d2 *Descriptor, a, b, tx, ty float64) float64 {
	s := math.Hypot(a, b)
	const maxAng = 20.0 * math.Pi / 180.0
	if s < 0.70 || s > 1.42 || math.Abs(math.Atan2(b, a)) > maxAng {
		return -1.0
	}
	w1, h1 := d1.HW, d1.HH
	w2, h2 := d2.HW, d2.HH
	minTot := int(0.28 * float64(w1*h1))

	af := float32(a)
	bf := float32(b)
	txf := float32(tx * 0.5)
	tyf := float32(ty * 0.5)
	const uvLo = float32(1.5)
	uHi := float32(w2) - 2.5
	vHi := float32(h2) - 2.5

	src1 := d1.Half3Ch
	dst2 := d2.Half3Ch
	rowStride2 := w2 * 3
	if len(src1) < w1*h1*3 || len(dst2) < w2*h2*3 {
		return -1.0
	}

	nValid := 0
	var s1_0, s1_1, s1_2 float64
	var s2_0, s2_1, s2_2 float64
	var sumS11, sumS22, sumS12 float64

	_ = dst2[len(dst2)-1]

	if bf == 0 {
		for y := 0; y < h1; y++ {
			v := af*float32(y) + tyf
			if v < uvLo || v > vHi {
				continue
			}
			xStart, xLim := rowBounds(w1, af, txf, uvLo, uHi, 0, v, uvLo, vHi)
			if xStart >= xLim {
				continue
			}
			nValid += xLim - xStart
			iy := int(v)
			fy := v - float32(iy)
			fy0 := 1.0 - fy
			qRow0 := dst2[iy*rowStride2 : (iy+1)*rowStride2]
			qRow1 := dst2[(iy+1)*rowStride2 : (iy+2)*rowStride2]
			row1 := src1[y*w1*3 : (y+1)*w1*3]

			for x := xStart; x < xLim; x++ {
				u := af*float32(x) + txf
				ix := int(u)
				fx := u - float32(ix)
				fx0 := 1.0 - fx
				w00, w10 := fx0*fy0, fx*fy0
				w01, w11 := fx0*fy, fx*fy

				o := ix * 3
				r0 := qRow0[o : o+6]
				r1 := qRow1[o : o+6]
				p := row1[x*3 : x*3+3]

				v10 := float64(p[0])
				v20 := float64(r0[0]*w00 + r0[3]*w10 + r1[0]*w01 + r1[3]*w11)
				v11 := float64(p[1])
				v21 := float64(r0[1]*w00 + r0[4]*w10 + r1[1]*w01 + r1[4]*w11)
				v12 := float64(p[2])
				v22 := float64(r0[2]*w00 + r0[5]*w10 + r1[2]*w01 + r1[5]*w11)

				s1_0 += v10
				s1_1 += v11
				s1_2 += v12
				s2_0 += v20
				s2_1 += v21
				s2_2 += v22
				sumS11 += v10*v10 + v11*v11 + v12*v12
				sumS22 += v20*v20 + v21*v21 + v22*v22
				sumS12 += v10*v20 + v11*v21 + v12*v22
			}
		}
	} else {
		for y := 0; y < h1; y++ {
			yf := float32(y)
			uBase := -bf*yf + txf
			vBase := af*yf + tyf
			xStart, xLim := rowBounds(w1, af, uBase, uvLo, uHi, bf, vBase, uvLo, vHi)
			if xStart >= xLim {
				continue
			}
			nValid += xLim - xStart
			row1 := src1[y*w1*3 : (y+1)*w1*3]
			for x := xStart; x < xLim; x++ {
				xf := float32(x)
				u := af*xf + uBase
				v := bf*xf + vBase
				ix := int(u)
				iy := int(v)
				fx := u - float32(ix)
				fy := v - float32(iy)
				fx0 := 1.0 - fx
				fy0 := 1.0 - fy
				w00, w10 := fx0*fy0, fx*fy0
				w01, w11 := fx0*fy, fx*fy

				o00 := iy*rowStride2 + ix*3
				q := dst2[o00 : o00+rowStride2+6]
				p := row1[x*3 : x*3+3]

				v10 := float64(p[0])
				v20 := float64(q[0]*w00 + q[3]*w10 + q[rowStride2]*w01 + q[rowStride2+3]*w11)
				v11 := float64(p[1])
				v21 := float64(q[1]*w00 + q[4]*w10 + q[rowStride2+1]*w01 + q[rowStride2+4]*w11)
				v12 := float64(p[2])
				v22 := float64(q[2]*w00 + q[5]*w10 + q[rowStride2+2]*w01 + q[rowStride2+5]*w11)

				s1_0 += v10
				s1_1 += v11
				s1_2 += v12
				s2_0 += v20
				s2_1 += v21
				s2_2 += v22
				sumS11 += v10*v10 + v11*v11 + v12*v12
				sumS22 += v20*v20 + v21*v21 + v22*v22
				sumS12 += v10*v20 + v11*v21 + v12*v22
			}
		}
	}

	if nValid < minTot {
		return -1.0
	}
	o1 := float64(nValid) / float64(w1*h1)
	o2 := min(1.0, o1*(s*s*float64(w1*h1))/float64(w2*h2))
	ov := math.Sqrt(o1 * o2)
	if ov < 0.28 {
		return -1.0
	}

	invN := 1.0 / float64(nValid)
	dot := sumS12 - (s1_0*s2_0+s1_1*s2_1+s1_2*s2_2)*invN
	n1 := max(0.0, sumS11-(s1_0*s1_0+s1_1*s1_1+s1_2*s1_2)*invN)
	n2 := max(0.0, sumS22-(s2_0*s2_0+s2_1*s2_1+s2_2*s2_2)*invN)
	denom := math.Sqrt(n1 * n2)
	if denom < 1e-5 {
		return 0.0
	}
	return (dot / denom) * min(1.0, math.Pow(ov/0.55, 0.30))
}

// fastFullGlobalScore evaluates the zero-allocation single-pass full-resolution 6-channel
// alignment objective on an isotropic checkerboard grid ((x+y)&1 == 0, Nyquist-exact for
// sigma >= 1.15) using 15 register-resident float64 accumulators and per-row bounds clamping.
func fastFullGlobalScore(w1, h1 int, align1 []float32, w2, h2 int, align2 []float32, a, b, tx, ty float64) float64 {
	s := math.Hypot(a, b)
	const maxAng = 20.0 * math.Pi / 180.0
	if s < 0.70 || s > 1.42 || math.Abs(math.Atan2(b, a)) > maxAng {
		return -1.0
	}
	minTot := int(0.14 * float64(w1*h1))

	af := float32(a)
	bf := float32(b)
	txf := float32(tx)
	tyf := float32(ty)
	const uvLo = float32(2.0)
	uHi := float32(w2) - 3.0
	vHi := float32(h2) - 3.0
	rowStride2 := w2 * 6

	nValid := 0
	var s1_0, s1_1, s1_2, s1_3, s1_4, s1_5 float64
	var s2_0, s2_1, s2_2, s2_3, s2_4, s2_5 float64
	var sumS11, sumS22, sumS12 float64

	_ = align2[w2*h2*6-1]

	if bf == 0 {
		for y := 0; y < h1; y++ {
			v := af*float32(y) + tyf
			if v < uvLo || v > vHi {
				continue
			}
			xStart, xLim := rowBounds(w1, af, txf, uvLo, uHi, 0, v, uvLo, vHi)
			if xStart >= xLim {
				continue
			}
			iy := int(v)
			fy := v - float32(iy)
			fy0 := 1.0 - fy
			qRow0 := align2[iy*rowStride2 : (iy+1)*rowStride2]
			qRow1 := align2[(iy+1)*rowStride2 : (iy+2)*rowStride2]
			row1 := align1[y*w1*6 : (y+1)*w1*6]

			for x := xStart + ((y ^ xStart) & 1); x < xLim; x += 2 {
				nValid++
				u := af*float32(x) + txf
				ix := int(u)
				fx := u - float32(ix)
				fx0 := 1.0 - fx
				w00, w10 := fx0*fy0, fx*fy0
				w01, w11 := fx0*fy, fx*fy

				o := ix * 6
				r0 := qRow0[o : o+12]
				r1 := qRow1[o : o+12]
				p := row1[x*6 : x*6+6]

				v10 := float64(p[0])
				v20 := float64(r0[0]*w00 + r0[6]*w10 + r1[0]*w01 + r1[6]*w11)
				v11 := float64(p[1])
				v21 := float64(r0[1]*w00 + r0[7]*w10 + r1[1]*w01 + r1[7]*w11)
				v12 := float64(p[2])
				v22 := float64(r0[2]*w00 + r0[8]*w10 + r1[2]*w01 + r1[8]*w11)
				v13 := float64(p[3])
				v23 := float64(r0[3]*w00 + r0[9]*w10 + r1[3]*w01 + r1[9]*w11)
				v14 := float64(p[4])
				v24 := float64(r0[4]*w00 + r0[10]*w10 + r1[4]*w01 + r1[10]*w11)
				v15 := float64(p[5])
				v25 := float64(r0[5]*w00 + r0[11]*w10 + r1[5]*w01 + r1[11]*w11)

				s1_0 += v10
				s1_1 += v11
				s1_2 += v12
				s1_3 += v13
				s1_4 += v14
				s1_5 += v15

				s2_0 += v20
				s2_1 += v21
				s2_2 += v22
				s2_3 += v23
				s2_4 += v24
				s2_5 += v25

				sumS11 += v10*v10 + v11*v11 + v12*v12 + v13*v13 + v14*v14 + v15*v15
				sumS22 += v20*v20 + v21*v21 + v22*v22 + v23*v23 + v24*v24 + v25*v25
				sumS12 += v10*v20 + v11*v21 + v12*v22 + v13*v23 + v14*v24 + v15*v25
			}
		}
	} else {
		for y := 0; y < h1; y++ {
			yf := float32(y)
			uBase := -bf*yf + txf
			vBase := af*yf + tyf
			xStart, xLim := rowBounds(w1, af, uBase, uvLo, uHi, bf, vBase, uvLo, vHi)
			if xStart >= xLim {
				continue
			}
			row1 := align1[y*w1*6 : (y+1)*w1*6]
			for x := xStart + ((y ^ xStart) & 1); x < xLim; x += 2 {
				nValid++
				xf := float32(x)
				u := af*xf + uBase
				v := bf*xf + vBase
				ix := int(u)
				iy := int(v)
				fx := u - float32(ix)
				fy := v - float32(iy)
				fx0 := 1.0 - fx
				fy0 := 1.0 - fy
				w00, w10 := fx0*fy0, fx*fy0
				w01, w11 := fx0*fy, fx*fy

				o00 := iy*rowStride2 + ix*6
				q := align2[o00 : o00+rowStride2+12]
				p := row1[x*6 : x*6+6]

				v10 := float64(p[0])
				v20 := float64(q[0]*w00 + q[6]*w10 + q[rowStride2]*w01 + q[rowStride2+6]*w11)
				v11 := float64(p[1])
				v21 := float64(q[1]*w00 + q[7]*w10 + q[rowStride2+1]*w01 + q[rowStride2+7]*w11)
				v12 := float64(p[2])
				v22 := float64(q[2]*w00 + q[8]*w10 + q[rowStride2+2]*w01 + q[rowStride2+8]*w11)
				v13 := float64(p[3])
				v23 := float64(q[3]*w00 + q[9]*w10 + q[rowStride2+3]*w01 + q[rowStride2+9]*w11)
				v14 := float64(p[4])
				v24 := float64(q[4]*w00 + q[10]*w10 + q[rowStride2+4]*w01 + q[rowStride2+10]*w11)
				v15 := float64(p[5])
				v25 := float64(q[5]*w00 + q[11]*w10 + q[rowStride2+5]*w01 + q[rowStride2+11]*w11)

				s1_0 += v10
				s1_1 += v11
				s1_2 += v12
				s1_3 += v13
				s1_4 += v14
				s1_5 += v15

				s2_0 += v20
				s2_1 += v21
				s2_2 += v22
				s2_3 += v23
				s2_4 += v24
				s2_5 += v25

				sumS11 += v10*v10 + v11*v11 + v12*v12 + v13*v13 + v14*v14 + v15*v15
				sumS22 += v20*v20 + v21*v21 + v22*v22 + v23*v23 + v24*v24 + v25*v25
				sumS12 += v10*v20 + v11*v21 + v12*v22 + v13*v23 + v14*v24 + v15*v25
			}
		}
	}

	if nValid < minTot {
		return -1.0
	}
	o1 := min(1.0, float64(nValid*2)/float64(w1*h1))
	o2 := min(1.0, o1*(s*s*float64(w1*h1))/float64(w2*h2))
	ov := math.Sqrt(o1 * o2)
	if ov < 0.28 {
		return -1.0
	}

	invN := 1.0 / float64(nValid)
	dot := sumS12 - (s1_0*s2_0+s1_1*s2_1+s1_2*s2_2+s1_3*s2_3+s1_4*s2_4+s1_5*s2_5)*invN
	n1 := max(0.0, sumS11-(s1_0*s1_0+s1_1*s1_1+s1_2*s1_2+s1_3*s1_3+s1_4*s1_4+s1_5*s1_5)*invN)
	n2 := max(0.0, sumS22-(s2_0*s2_0+s2_1*s2_1+s2_2*s2_2+s2_3*s2_3+s2_4*s2_4+s2_5*s2_5)*invN)
	denom := math.Sqrt(n1 * n2)
	if denom < 1e-5 {
		return 0.0
	}
	return (dot / denom) * min(1.0, math.Pow(ov/0.58, 0.35))
}

type scaleGlobalAcc struct {
	s1, s2, s11, s22, s12 [5]float64
}

type blockScaleAcc struct {
	s1, s2, s11, s22, s12 [3]float64
}

// evaluateFullSimilarity computes the multi-scale centered global + 32-block trimmed consensus score.
func evaluateFullSimilarity(
	d1 *Descriptor, align1, sgrad1 []float32,
	d2 *Descriptor, align2, sgrad2 []float32,
	a, b, tx, ty float64,
) (float64, SimDetails) {
	def := SimDetails{Scale: 1.0}
	s := math.Hypot(a, b)
	const maxAng = 20.0 * math.Pi / 180.0
	if s < 0.70 || s > 1.42 || math.Abs(math.Atan2(b, a)) > maxAng {
		return 0.0, def
	}
	w1, h1 := d1.W, d1.H
	w2, h2 := d2.W, d2.H
	minTot := int(0.28 * float64(w1*h1))

	af := float32(a)
	bf := float32(b)
	txf := float32(tx)
	tyf := float32(ty)
	uHi := float32(w2) - 3.0
	vHi := float32(h2) - 3.0

	var nValid int
	var gFine, gMed scaleGlobalAcc
	var bCounts [32]uint32
	var bFine, bMed [32]blockScaleAcc

	aStride2 := w2 * 6
	sStride2 := w2 * 4
	_ = align2[w2*h2*6-1]
	_ = sgrad2[w2*h2*4-1]

	blockID := d1.blockGrid.blockID

	for y := 0; y < h1; y++ {
		yf := float32(y)
		uBase := -bf*yf + txf
		vBase := af*yf + tyf
		xStart, xLim := rowBounds(w1, af, uBase, 2.0, uHi, bf, vBase, 2.0, vHi)
		if xStart >= xLim {
			continue
		}
		nValid += xLim - xStart
		aRow1 := align1[y*w1*6 : (y+1)*w1*6]
		sRow1 := sgrad1[y*w1*4 : (y+1)*w1*4]
		bidRow := blockID[y*w1 : (y+1)*w1]

		for x := xStart; x < xLim; x++ {
			xf := float32(x)
			u := af*xf + uBase
			v := bf*xf + vBase
			if true {
				ix := int(u)
				iy := int(v)
				fx := u - float32(ix)
				fy := v - float32(iy)
				fx0 := 1.0 - fx
				fy0 := 1.0 - fy
				w00 := fx0 * fy0
				w10 := fx * fy0
				w01 := fx0 * fy
				w11 := fx * fy

				bid := bidRow[x] & 31
				bCounts[bid]++

				// Signed gradient channels: [f_ngx, f_ngy, m_ngx, m_ngy] -> global channels 0, 1
				so0 := iy*sStride2 + ix*4
				sq0 := sgrad2[so0 : so0+8]
				sq1 := sgrad2[so0+sStride2 : so0+sStride2+8]
				sp1 := sRow1[x*4 : x*4+4]

				for c := 0; c < 2; c++ {
					v1 := float64(sp1[c])
					v2 := float64(sq0[c]*w00 + sq0[c+4]*w10 + sq1[c]*w01 + sq1[c+4]*w11)
					gFine.s1[c] += v1
					gFine.s2[c] += v2
					gFine.s11[c] += v1 * v1
					gFine.s22[c] += v2 * v2
					gFine.s12[c] += v1 * v2
				}
				for c := 0; c < 2; c++ {
					cc := c + 2
					v1 := float64(sp1[cc])
					v2 := float64(sq0[cc]*w00 + sq0[cc+4]*w10 + sq1[cc]*w01 + sq1[cc+4]*w11)
					gMed.s1[c] += v1
					gMed.s2[c] += v2
					gMed.s11[c] += v1 * v1
					gMed.s22[c] += v2 * v2
					gMed.s12[c] += v1 * v2
				}

				// Alignment/prominence channels: [f_c2, f_s2, f_m, m_c2, m_s2, m_m] -> global 2..4 & blocks 0..2
				ao0 := iy*aStride2 + ix*6
				aq0 := align2[ao0 : ao0+12]
				aq1 := align2[ao0+aStride2 : ao0+aStride2+12]
				ap1 := aRow1[x*6 : x*6+6]

				bfAcc := &bFine[bid]
				for bc := 0; bc < 3; bc++ {
					gc := bc + 2
					v1 := float64(ap1[bc])
					v2 := float64(aq0[bc]*w00 + aq0[bc+6]*w10 + aq1[bc]*w01 + aq1[bc+6]*w11)
					gFine.s1[gc] += v1
					gFine.s2[gc] += v2
					gFine.s11[gc] += v1 * v1
					gFine.s22[gc] += v2 * v2
					gFine.s12[gc] += v1 * v2
					bfAcc.s1[bc] += v1
					bfAcc.s2[bc] += v2
					bfAcc.s11[bc] += v1 * v1
					bfAcc.s22[bc] += v2 * v2
					bfAcc.s12[bc] += v1 * v2
				}

				bmAcc := &bMed[bid]
				for bc := 0; bc < 3; bc++ {
					ac := bc + 3
					gc := bc + 2
					v1 := float64(ap1[ac])
					v2 := float64(aq0[ac]*w00 + aq0[ac+6]*w10 + aq1[ac]*w01 + aq1[ac+6]*w11)
					gMed.s1[gc] += v1
					gMed.s2[gc] += v2
					gMed.s11[gc] += v1 * v1
					gMed.s22[gc] += v2 * v2
					gMed.s12[gc] += v1 * v2
					bmAcc.s1[bc] += v1
					bmAcc.s2[bc] += v2
					bmAcc.s11[bc] += v1 * v1
					bmAcc.s22[bc] += v2 * v2
					bmAcc.s12[bc] += v1 * v2
				}
			}
		}
	}

	if nValid < minTot {
		return 0.0, def
	}
	o1 := float64(nValid) / float64(w1*h1)
	o2 := min(1.0, o1*(s*s*float64(w1*h1))/float64(w2*h2))
	ov := math.Sqrt(o1 * o2)
	if ov < 0.28 {
		return 0.0, def
	}

	fineScore := finishScaleScore(&gFine, &bFine, &bCounts, &d1.blockGrid.blockCounts, nValid)
	medScore := finishScaleScore(&gMed, &bMed, &bCounts, &d1.blockGrid.blockCounts, nValid)

	raw := 0.65*math.Sqrt(fineScore*medScore) + 0.35*(0.5*fineScore+0.5*medScore)
	ovFactor := min(1.0, math.Pow(ov/0.58, 0.35))
	score := raw * ovFactor
	if score < 0.0 {
		score = 0.0
	} else if score > 1.0 {
		score = 1.0
	}

	return score, SimDetails{
		FineScore:   fineScore,
		MediumScore: medScore,
		Overlap:     ov,
		Scale:       s,
		AngleDeg:    math.Atan2(b, a) * (180.0 / math.Pi),
		Tx:          tx,
		Ty:          ty,
	}
}

func finishScaleScore(
	g *scaleGlobalAcc,
	blocks *[32]blockScaleAcc,
	bCounts *[32]uint32,
	fullBlockCounts *[32]uint32,
	nValid int,
) float64 {
	invN := 1.0 / float64(nValid)

	// 1. Signed gradient coherence |corr(sg1, sg2)| (channels 0, 1)
	sgDot := (g.s12[0] - g.s1[0]*g.s2[0]*invN) + (g.s12[1] - g.s1[1]*g.s2[1]*invN)
	sgN1 := max(0.0, g.s11[0]-g.s1[0]*g.s1[0]*invN) + max(0.0, g.s11[1]-g.s1[1]*g.s1[1]*invN)
	sgN2 := max(0.0, g.s22[0]-g.s2[0]*g.s2[0]*invN) + max(0.0, g.s22[1]-g.s2[1]*g.s2[1]*invN)
	sgDenom := math.Sqrt(sgN1 * sgN2)
	var sgCoh float64
	if sgDenom > 1e-5 {
		sgCoh = math.Abs(sgDot / sgDenom)
	}

	// 2. Spatial-mean centered double-angle vector correlation (channels 2, 3)
	daDot := (g.s12[2] - g.s1[2]*g.s2[2]*invN) + (g.s12[3] - g.s1[3]*g.s2[3]*invN)
	daN1 := max(0.0, g.s11[2]-g.s1[2]*g.s1[2]*invN) + max(0.0, g.s11[3]-g.s1[3]*g.s1[3]*invN)
	daN2 := max(0.0, g.s22[2]-g.s2[2]*g.s2[2]*invN) + max(0.0, g.s22[3]-g.s2[3]*g.s2[3]*invN)
	daDenom := math.Sqrt(daN1 * daN2)
	var daCov float64
	if daDenom > 1e-5 {
		daCov = daDot / daDenom
	}

	// 3. Spatial-mean centered contour prominence correlation (channel 4)
	mcDot := g.s12[4] - g.s1[4]*g.s2[4]*invN
	mcN1 := max(0.0, g.s11[4]-g.s1[4]*g.s1[4]*invN)
	mcN2 := max(0.0, g.s22[4]-g.s2[4]*g.s2[4]*invN)
	mcDenom := math.Sqrt(mcN1 * mcN2)
	var magCorr float64
	if mcDenom > 1e-5 {
		magCorr = mcDot / mcDenom
	}

	// 4. Trimmed 4x8 spatial block consensus
	var bsims [32]float64
	nBsims := 0
	for bid := 0; bid < 32; bid++ {
		cnt := bCounts[bid]
		if float64(cnt) < 0.45*float64(fullBlockCounts[bid]) || cnt < 4 {
			continue
		}
		bInv := 1.0 / float64(cnt)
		ba := &blocks[bid]

		bv1Sq := max(0.0, ba.s11[0]-ba.s1[0]*ba.s1[0]*bInv) + max(0.0, ba.s11[1]-ba.s1[1]*ba.s1[1]*bInv)
		bv2Sq := max(0.0, ba.s22[0]-ba.s2[0]*ba.s2[0]*bInv) + max(0.0, ba.s22[1]-ba.s2[1]*ba.s2[1]*bInv)
		bm1Sq := max(0.0, ba.s11[2]-ba.s1[2]*ba.s1[2]*bInv)
		bm2Sq := max(0.0, ba.s22[2]-ba.s2[2]*ba.s2[2]*bInv)

		var1 := (0.5*bv1Sq + 0.5*bm1Sq) * bInv
		var2 := (0.5*bv2Sq + 0.5*bm2Sq) * bInv
		if var1 < 0.015 && var2 < 0.015 {
			continue
		}

		bDaDot := (ba.s12[0] - ba.s1[0]*ba.s2[0]*bInv) + (ba.s12[1] - ba.s1[1]*ba.s2[1]*bInv)
		bMcDot := ba.s12[2] - ba.s1[2]*ba.s2[2]*bInv
		bDa := bDaDot / (math.Sqrt(bv1Sq*bv2Sq) + 1e-3)
		bMc := bMcDot / (math.Sqrt(bm1Sq*bm2Sq) + 1e-3)
		bsims[nBsims] = 0.55*bDa + 0.45*bMc
		nBsims++
	}

	var blk float64
	if nBsims >= 4 {
		sl := bsims[:nBsims]
		slices.Sort(sl)
		kDrop := max(1, nBsims/5)
		rem := sl[kDrop:]
		var sum float64
		for _, v := range rem {
			sum += v
		}
		blk = sum / float64(len(rem))
	}

	return max(0.0, 0.14*sgCoh+0.32*daCov+0.24*magCorr+0.30*blk)
}

var (
	halfRefineSteps = [3][4]float64{
		{0.025, 0.015, 5.0, 4.0},
		{0.008, 0.005, 1.8, 1.5},
		{0.003, 0.002, 0.6, 0.6},
	}
	fullRefineSteps = [2][4]float64{
		{0.003, 0.002, 0.7, 0.7},
		{0.001, 0.001, 0.25, 0.25},
	}
)

func refineCenter(
	fnTL func(a, b, tx, ty float64) float64,
	p0TL simTransform,
	w1, h1, w2, h2 int,
	steps [][4]float64,
) (simTransform, float64) {
	bestC := topLeftToCenter(p0TL, w1, h1, w2, h2)
	bestVal := fnTL(p0TL.a, p0TL.b, p0TL.tx, p0TL.ty)
	signs := [2]float64{1.0, -1.0}

	for _, deltas := range steps {
		for iter := 0; iter < 4; iter++ {
			anyStep := false
			for k := 0; k < 4; k++ {
				step := deltas[k]
				for _, sign := range signs {
					cand := bestC
					cand[k] += sign * step
					tl := centerToTopLeft(cand[0], cand[1], cand[2], cand[3], w1, h1, w2, h2)
					val := fnTL(tl.a, tl.b, tl.tx, tl.ty)
					if val > bestVal+1e-4 {
						bestVal = val
						bestC = cand
						anyStep = true
						break
					}
				}
			}
			if !anyStep {
				break
			}
		}
	}

	return centerToTopLeft(bestC[0], bestC[1], bestC[2], bestC[3], w1, h1, w2, h2), bestVal
}

type scoredHyp struct {
	score float64
	hyp   simTransform
}

func bestTransformOneDir(
	d1, d2 *Descriptor,
	getFull func() (align1, align2 []float32),
	pool []simTransform,
) simTransform {
	var scoredBuf [16]scoredHyp
	scored := scoredBuf[:0]

	for _, h := range pool {
		dup := false
		hScale := math.Hypot(h.a, h.b)
		for _, u := range scored {
			if math.Hypot(h.tx-u.hyp.tx, h.ty-u.hyp.ty) < 8.0 &&
				math.Abs(hScale-math.Hypot(u.hyp.a, u.hyp.b)) < 0.04 {
				dup = true
				break
			}
		}
		if !dup {
			sc := fastHalfScore(d1, d2, h.a, h.b, h.tx, h.ty)
			scored = append(scored, scoredHyp{score: sc, hyp: h})
		}
	}

	slices.SortStableFunc(scored, func(a, b scoredHyp) int {
		return cmp.Compare(b.score, a.score)
	})

	w1, h1, w2, h2 := d1.W, d1.H, d2.W, d2.H
	bestHalfP := scored[0].hyp
	bestHalfSc := scored[0].score

	topK := min(2, len(scored))
	for i := 0; i < topK; i++ {
		sc0, h0 := scored[i].score, scored[i].hyp
		if sc0 < bestHalfSc-0.15 && sc0 < 0.10 {
			continue
		}
		pRef, scRef := refineCenter(
			func(a, b, tx, ty float64) float64 {
				return fastHalfScore(d1, d2, a, b, tx, ty)
			},
			h0, w1, h1, w2, h2, halfRefineSteps[:],
		)
		if scRef > bestHalfSc {
			bestHalfSc = scRef
			bestHalfP = pRef
		}
	}

	if bestHalfSc > 0.22 {
		align1, align2 := getFull()
		bestP, _ := refineCenter(
			func(a, b, tx, ty float64) float64 {
				return fastFullGlobalScore(w1, h1, align1, w2, h2, align2, a, b, tx, ty)
			},
			bestHalfP, w1, h1, w2, h2, fullRefineSteps[:],
		)
		return bestP
	}
	return bestHalfP
}

func sameTransform(t1, t2 simTransform) bool {
	return math.Abs(t1.a-t2.a) < 1e-9 &&
		math.Abs(t1.b-t2.b) < 1e-9 &&
		math.Abs(t1.tx-t2.tx) < 1e-9 &&
		math.Abs(t1.ty-t2.ty) < 1e-9
}

// coarseAlignmentScreen runs a fast quarter-resolution (~142x80) 4-scale + 2D-corner
// alignment probe (~20 tiny IRFFTs instead of 156 half-res IRFFTs) to identify whether
// two images with low identity score (< 0.16) show ANY plausible zoomed, panned, or
// rotated correspondence. Returns (shouldPromoteToFull, bestCoarseTransform12).
func coarseAlignmentScreen(
	d1, d2 *Descriptor,
	idSc12, idSc21 float64,
	cp1, cp2 *coarseFftPack,
	sc *fftScratch,
) (bool, simTransform) {
	idT := simTransform{a: 1.0, b: 0.0, tx: 0.0, ty: 0.0}
	if idSc12 >= 0.16 || idSc21 >= 0.16 || cp1 == nil || cp2 == nil {
		return true, idT
	}

	bestHalf := max(idSc12, idSc21)
	bestT := idT

	probeOneDir := func(srcD, dstD *Descriptor, srcCP, dstCP *coarseFftPack, invertResult bool) bool {
		pw := srcCP.stdPW
		ph := srcCP.stdPH
		if ph+2 >= dstCP.qh || pw+2 >= dstCP.qw {
			return true // extreme aspect ratio difference: be conservative and promote
		}
		sameSub := pw == dstCP.stdPW && ph == dstCP.stdPH
		sameCorner := srcCP.stdCPW == dstCP.stdCPW && srcCP.stdCPH == dstCP.stdCPH

		// Full-res pixel scale factor relative to quarter-res coordinates
		qToFullX := float64(srcD.W) / float64(srcCP.qw)
		qToFullY := float64(srcD.H) / float64(srcCP.qh)
		qToFull := 0.5 * (qToFullX + qToFullY)

		var allVotesBuf [24]scaleVote
		allVotes := allVotesBuf[:0]

		for sIdx := 0; sIdx < 4; sIdx++ {
			tf := &dstCP.targets[sIdx]
			if !tf.valid || tf.hs <= ph+2 || tf.ws <= pw+2 {
				continue
			}
			var denomSub []float32
			if sameSub && tf.denomSub != nil {
				denomSub = tf.denomSub
			} else {
				sc.dynDenom = computeDenomFromF2S(tf.f2s, tf.hs, tf.ws, ph, pw, sc, sc.dynDenom)
				denomSub = sc.dynDenom
			}
			if len(denomSub) == 0 {
				continue
			}

			gk := gridKey{fh: tf.fh, fw: tf.fw}
			pre := srcCP.subPatches[gk]
			var cands [6]scaleVote
			nC := 0

			if len(pre) == len(srcCP.subCoords) && len(pre) > 0 {
				for i := range pre {
					ix, iy, corr, ok := tf.matchPatchPrecomp(&pre[i], ph, pw, denomSub, sc)
					if ok {
						txF := qToFull * tf.sEff * float64(ix-pre[i].x0)
						tyF := qToFull * tf.sEff * float64(iy-pre[i].y0)
						cands[nC] = scaleVote{score: float64(corr), sEff: tf.sEff, tx: txF, ty: tyF}
						nC++
					}
				}
			} else {
				for _, pt := range srcCP.subCoords {
					ix, iy, corr, ok := tf.matchPatchDynamic(srcCP.quarter3Ch, srcCP.qw, pt[0], pt[1], ph, pw, denomSub, sc)
					if ok {
						txF := qToFull * tf.sEff * float64(ix-pt[0])
						tyF := qToFull * tf.sEff * float64(iy-pt[1])
						cands[nC] = scaleVote{score: float64(corr), sEff: tf.sEff, tx: txF, ty: tyF}
						nC++
					}
				}
			}

			for i := 0; i < nC; i++ {
				cons := cands[i].score
				agree := 0
				for j := 0; j < nC; j++ {
					if i != j && math.Hypot(cands[i].tx-cands[j].tx, cands[i].ty-cands[j].ty) < 16.0 && cands[j].score > 0 {
						cons += 0.5 * cands[j].score
						if cands[j].score > 0.25 {
							agree++
						}
					}
				}
				// Promote immediately if 2+ distinct regions agree strongly on the same shift!
				if agree >= 1 && cons >= 0.68 {
					return true
				}
				allVotes = append(allVotes, scaleVote{score: cons, sEff: cands[i].sEff, tx: cands[i].tx, ty: cands[i].ty})
			}

			// Quarter-res 2D corner rotation probe at scales 0.94 (1) and 1.07 (2)
			cph, cpw := srcCP.stdCPH, srcCP.stdCPW
			if (sIdx == 1 || sIdx == 2) && len(srcCP.cornerCands) >= 3 && tf.hs > cph+2 && tf.ws > cpw+2 {
				var denomC []float32
				if sameCorner && tf.denomCorner != nil {
					denomC = tf.denomCorner
				} else {
					sc.dynDenom = computeDenomFromF2S(tf.f2s, tf.hs, tf.ws, cph, cpw, sc, sc.dynDenom)
					denomC = sc.dynDenom
				}
				if len(denomC) > 0 {
					var pts1, pts2 [8][2]float64
					nPts := 0
					hCPW := float64(cpw) * 0.5
					hCPH := float64(cph) * 0.5
					preC := srcCP.cornerPatches[gk]
					if len(preC) == len(srcCP.cornerCands) {
						for i := range preC {
							ix, iy, corr, ok := tf.matchPatchPrecomp(&preC[i], cph, cpw, denomC, sc)
							if ok && corr > 0.25 {
								pts1[nPts] = [2]float64{qToFull * (float64(preC[i].x0) + hCPW), qToFull * (float64(preC[i].y0) + hCPH)}
								pts2[nPts] = [2]float64{qToFull * tf.sEff * (float64(ix) + hCPW), qToFull * tf.sEff * (float64(iy) + hCPH)}
								nPts++
							}
						}
					} else {
						for _, pt := range srcCP.cornerCands {
							ix, iy, corr, ok := tf.matchPatchDynamic(srcCP.quarter3Ch, srcCP.qw, pt[0], pt[1], cph, cpw, denomC, sc)
							if ok && corr > 0.25 {
								pts1[nPts] = [2]float64{qToFull * (float64(pt[0]) + hCPW), qToFull * (float64(pt[1]) + hCPH)}
								pts2[nPts] = [2]float64{qToFull * tf.sEff * (float64(ix) + hCPW), qToFull * tf.sEff * (float64(iy) + hCPH)}
								nPts++
							}
						}
					}
					if nPts >= 3 {
						const maxRad = 20.0 * math.Pi / 180.0
						for i := 0; i < nPts; i++ {
							for j := i + 1; j < nPts; j++ {
								dpx := pts1[j][0] - pts1[i][0]
								dpy := pts1[j][1] - pts1[i][1]
								lp2 := dpx*dpx + dpy*dpy
								if lp2 < 1200.0 {
									continue
								}
								dqx := pts2[j][0] - pts2[i][0]
								dqy := pts2[j][1] - pts2[i][1]
								a := (dqx*dpx + dqy*dpy) / lp2
								b := (dqy*dpx - dqx*dpy) / lp2
								scSim := math.Hypot(a, b)
								if scSim < 0.70 || scSim > 1.42 || math.Abs(math.Atan2(b, a)) > maxRad {
									continue
								}
								tx := pts2[i][0] - (a*pts1[i][0] - b*pts1[i][1])
								ty := pts2[i][1] - (b*pts1[i][0] + a*pts1[i][1])
								inl := 0
								for k := 0; k < nPts; k++ {
									ex := a*pts1[k][0] - b*pts1[k][1] + tx - pts2[k][0]
									ey := b*pts1[k][0] + a*pts1[k][1] + ty - pts2[k][1]
									if math.Hypot(ex, ey) < 14.0 {
										inl++
									}
								}
								if inl >= 3 {
									// Verify full-viewport half-res score on this 3-corner similarity hypothesis
									if fastHalfScore(srcD, dstD, a, b, tx, ty) >= 0.12 || inl >= 4 {
										return true
									}
								}
							}
						}
					}
				}
			}
		}

		// Verify full-viewport half-res consistency on top 3 distinct coarse votes
		slices.SortStableFunc(allVotes, func(a, b scaleVote) int {
			return cmp.Compare(b.score, a.score)
		})
		var checked [3]scaleVote
		nChecked := 0
		for _, v := range allVotes {
			dup := false
			for k := 0; k < nChecked; k++ {
				if math.Hypot(v.tx-checked[k].tx, v.ty-checked[k].ty) < 14.0 {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			checked[nChecked] = v
			nChecked++

			cand := simTransform{a: v.sEff, b: 0, tx: v.tx, ty: v.ty}
			hsc := fastHalfScore(srcD, dstD, cand.a, cand.b, cand.tx, cand.ty)
			if hsc >= 0.15 {
				return true
			}
			if hsc > bestHalf {
				bestHalf = hsc
				if invertResult {
					bestT = invertSim(cand)
				} else {
					bestT = cand
				}
			}
			if nChecked >= 3 {
				break
			}
		}
		return false
	}

	// Probe both directions at quarter-res so asymmetric crops (small crop inside full frame) are caught too!
	if probeOneDir(d1, d2, cp1, cp2, false) || probeOneDir(d2, d1, cp2, cp1, true) {
		return true, bestT
	}
	return false, bestT
}
