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
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"strconv"
)

// GrayImage holds normalized perceptual luminance in [0.0, 1.0].
type GrayImage struct {
	W    int
	H    int
	Data []float32
}

// LoadCanonicalGray decodes an image file (preserving 16-bit PNG dynamic range
// and fast-pathing JPEG Y-plane luminance) and isotropically resamples it with
// an anti-aliased separable Keys bicubic filter so its diagonal equals diagTarget.
func LoadCanonicalGray(path string, diagTarget float32) (*GrayImage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read '%s': %w", path, err)
	}
	return DecodeCanonicalGrayBytes(raw, path, diagTarget)
}

// DecodeCanonicalGrayBytes decodes in-memory image bytes into canonical diagonal-normalized luminance.
func DecodeCanonicalGrayBytes(raw []byte, label string, diagTarget float32) (*GrayImage, error) {
	decoded, err := decodeGrayBytes(raw, label)
	if err != nil {
		return nil, err
	}
	hypot := float32(math.Sqrt(float64(decoded.W*decoded.W + decoded.H*decoded.H)))
	if hypot <= 0 {
		return nil, fmt.Errorf("invalid image dimensions in '%s'", label)
	}
	scale := diagTarget / hypot
	w := max(64, int(math.Round(float64(float32(decoded.W)*scale))))
	h := max(64, int(math.Round(float64(float32(decoded.H)*scale))))
	return ResizeBicubic(decoded, w, h), nil
}

func decodeGrayBytes(raw []byte, label string) (*GrayImage, error) {
	if len(raw) >= 8 && string(raw[:8]) == "\x89PNG\r\n\x1a\n" {
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("failed to decode PNG '%s': %w", label, err)
		}
		return imageToGray(img)
	}
	if len(raw) >= 3 && raw[0] == 0xff && raw[1] == 0xd8 && raw[2] == 0xff {
		img, err := jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("failed to decode JPEG '%s': %w", label, err)
		}
		return imageToGray(img)
	}
	if len(raw) >= 2 && raw[0] == 'P' && (raw[1] == '5' || raw[1] == '6') {
		if g := parsePNM(raw); g != nil {
			return g, nil
		}
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("failed to decode image '%s': %w", label, err)
	}
	return imageToGray(img)
}

// imageToGray converts a decoded Go image.Image to normalized float32 luminance,
// preserving full 16-bit precision for Gray16/NRGBA64/RGBA64 and matching Pillow's
// non-alpha-premultiplied 0.299*R + 0.587*G + 0.114*B RGB conversion.
func imageToGray(img image.Image) (*GrayImage, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("empty image bounds %dx%d", w, h)
	}
	gray := make([]float32, w*h)

	switch src := img.(type) {
	case *image.YCbCr:
		// JFIF Y plane is already 0.299*R + 0.587*G + 0.114*B perceptual luminance.
		const inv = 1.0 / 255.0
		for y := 0; y < h; y++ {
			yOff := (b.Min.Y+y-src.Rect.Min.Y)*src.YStride + (b.Min.X - src.Rect.Min.X)
			yRow := src.Y[yOff : yOff+w]
			dRow := gray[y*w : (y+1)*w]
			_ = yRow[w-1]
			_ = dRow[w-1]
			for x := 0; x < w; x++ {
				dRow[x] = float32(yRow[x]) * inv
			}
		}

	case *image.Gray:
		const inv = 1.0 / 255.0
		for y := 0; y < h; y++ {
			sOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X - src.Rect.Min.X)
			sRow := src.Pix[sOff : sOff+w]
			dRow := gray[y*w : (y+1)*w]
			_ = sRow[w-1]
			_ = dRow[w-1]
			for x := 0; x < w; x++ {
				dRow[x] = float32(sRow[x]) * inv
			}
		}

	case *image.Gray16:
		const inv = 1.0 / 65535.0
		for y := 0; y < h; y++ {
			sOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*2
			sRow := src.Pix[sOff : sOff+w*2]
			dRow := gray[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				v := uint16(sRow[x*2])<<8 | uint16(sRow[x*2+1])
				dRow[x] = float32(v) * inv
			}
		}

	case *image.RGBA:
		// Note: png.Decode only returns *image.RGBA when the image is opaque (A == 255).
		const inv = 1.0 / 255.0
		for y := 0; y < h; y++ {
			sOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
			sRow := src.Pix[sOff : sOff+w*4]
			dRow := gray[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				o := x * 4
				a := sRow[o+3]
				var r, g, bl float32
				if a == 255 {
					r = float32(sRow[o])
					g = float32(sRow[o+1])
					bl = float32(sRow[o+2])
				} else if a > 0 {
					// Un-premultiply to match non-premultiplied RGB invariance.
					scale := 255.0 / float32(a)
					r = min(255.0, float32(sRow[o])*scale)
					g = min(255.0, float32(sRow[o+1])*scale)
					bl = min(255.0, float32(sRow[o+2])*scale)
				}
				dRow[x] = (0.299*r + 0.587*g + 0.114*bl) * inv
			}
		}

	case *image.NRGBA:
		const inv = 1.0 / 255.0
		for y := 0; y < h; y++ {
			sOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
			sRow := src.Pix[sOff : sOff+w*4]
			dRow := gray[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				o := x * 4
				r := float32(sRow[o])
				g := float32(sRow[o+1])
				bl := float32(sRow[o+2])
				dRow[x] = (0.299*r + 0.587*g + 0.114*bl) * inv
			}
		}

	case *image.NRGBA64:
		const inv = 1.0 / 65535.0
		for y := 0; y < h; y++ {
			sOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*8
			sRow := src.Pix[sOff : sOff+w*8]
			dRow := gray[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				o := x * 8
				r := float32(uint16(sRow[o])<<8 | uint16(sRow[o+1]))
				g := float32(uint16(sRow[o+2])<<8 | uint16(sRow[o+3]))
				bl := float32(uint16(sRow[o+4])<<8 | uint16(sRow[o+5]))
				dRow[x] = (0.299*r + 0.587*g + 0.114*bl) * inv
			}
		}

	case *image.RGBA64:
		const inv = 1.0 / 65535.0
		for y := 0; y < h; y++ {
			sOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*8
			sRow := src.Pix[sOff : sOff+w*8]
			dRow := gray[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				o := x * 8
				a := uint16(sRow[o+6])<<8 | uint16(sRow[o+7])
				var r, g, bl float32
				if a == 65535 {
					r = float32(uint16(sRow[o])<<8 | uint16(sRow[o+1]))
					g = float32(uint16(sRow[o+2])<<8 | uint16(sRow[o+3]))
					bl = float32(uint16(sRow[o+4])<<8 | uint16(sRow[o+5]))
				} else if a > 0 {
					scale := 65535.0 / float32(a)
					r = min(65535.0, float32(uint16(sRow[o])<<8|uint16(sRow[o+1]))*scale)
					g = min(65535.0, float32(uint16(sRow[o+2])<<8|uint16(sRow[o+3]))*scale)
					bl = min(65535.0, float32(uint16(sRow[o+4])<<8|uint16(sRow[o+5]))*scale)
				}
				dRow[x] = (0.299*r + 0.587*g + 0.114*bl) * inv
			}
		}

	case *image.Paletted:
		const inv = 1.0 / 255.0
		lut := make([]float32, len(src.Palette))
		for i, c := range src.Palette {
			nc := color.NRGBAModel.Convert(c).(color.NRGBA)
			lut[i] = (0.299*float32(nc.R) + 0.587*float32(nc.G) + 0.114*float32(nc.B)) * inv
		}
		for y := 0; y < h; y++ {
			sOff := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X - src.Rect.Min.X)
			sRow := src.Pix[sOff : sOff+w]
			dRow := gray[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				idx := int(sRow[x])
				if idx < len(lut) {
					dRow[x] = lut[idx]
				}
			}
		}

	default:
		const inv = 1.0 / 65535.0
		for y := 0; y < h; y++ {
			dRow := gray[y*w : (y+1)*w]
			for x := 0; x < w; x++ {
				nc := color.NRGBA64Model.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64)
				dRow[x] = (0.299*float32(nc.R) + 0.587*float32(nc.G) + 0.114*float32(nc.B)) * inv
			}
		}
	}

	return &GrayImage{W: w, H: h, Data: gray}, nil
}

func parsePNM(buf []byte) *GrayImage {
	if len(buf) < 10 || buf[0] != 'P' || (buf[1] != '6' && buf[1] != '5') {
		return nil
	}
	isRGB := buf[1] == '6'
	i := 2
	var tokens [3]int
	tIdx := 0
	for tIdx < 3 && i < len(buf) {
		for i < len(buf) && isASCIIWhitespace(buf[i]) {
			i++
		}
		if i < len(buf) && buf[i] == '#' {
			for i < len(buf) && buf[i] != '\n' {
				i++
			}
			continue
		}
		start := i
		for i < len(buf) && buf[i] >= '0' && buf[i] <= '9' {
			i++
		}
		if i == start {
			return nil
		}
		val, err := strconv.Atoi(string(buf[start:i]))
		if err != nil {
			return nil
		}
		tokens[tIdx] = val
		tIdx++
	}
	if i >= len(buf) || !isASCIIWhitespace(buf[i]) {
		return nil
	}
	i++ // single whitespace byte before binary raster
	w, h, maxv := tokens[0], tokens[1], tokens[2]
	if w <= 0 || h <= 0 || maxv <= 0 {
		return nil
	}
	inv := 1.0 / float32(maxv)
	pix := buf[i:]
	gray := make([]float32, w*h)
	if isRGB {
		if len(pix) < w*h*3 {
			return nil
		}
		for idx := 0; idx < w*h; idx++ {
			o := idx * 3
			gray[idx] = (0.299*float32(pix[o]) + 0.587*float32(pix[o+1]) + 0.114*float32(pix[o+2])) * inv
		}
	} else {
		if len(pix) < w*h {
			return nil
		}
		for idx := 0; idx < w*h; idx++ {
			gray[idx] = float32(pix[idx]) * inv
		}
	}
	return &GrayImage{W: w, H: h, Data: gray}
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

func keysCubic(x float32) float32 {
	ax := x
	if ax < 0 {
		ax = -ax
	}
	if ax < 1.0 {
		return ((1.5*ax-2.5)*ax)*ax + 1.0
	}
	if ax < 2.0 {
		return ((-0.5*ax+2.5)*ax-4.0)*ax + 2.0
	}
	return 0.0
}

func precomputeResampleWeights(inSize, outSize int) (int, []int, []float32) {
	scale := float32(inSize) / float32(outSize)
	filterScale := scale
	if filterScale < 1.0 {
		filterScale = 1.0
	}
	support := float32(2.0) * filterScale
	kmax := int(math.Ceil(float64(support)))*2 + 2
	starts := make([]int, outSize)
	weights := make([]float32, outSize*kmax)

	for o := 0; o < outSize; o++ {
		center := (float32(o)+0.5)*scale - 0.5
		leftF := float32(math.Floor(float64(center - support + 0.5)))
		if leftF < 0 {
			leftF = 0
		}
		left := int(leftF)
		rightI := int(math.Floor(float64(center + support + 0.5)))
		if rightI > inSize-1 {
			rightI = inSize - 1
		}
		if rightI < left {
			rightI = left
		}
		starts[o] = left
		count := rightI - left + 1
		if count > kmax {
			count = kmax
		}
		var sum float32
		row := weights[o*kmax : (o+1)*kmax]
		for k := 0; k < count; k++ {
			w := keysCubic((float32(left+k) - center) / filterScale)
			row[k] = w
			sum += w
		}
		if sum > 1e-8 || sum < -1e-8 {
			inv := 1.0 / sum
			for k := 0; k < count; k++ {
				row[k] *= inv
			}
		}
	}
	return kmax, starts, weights
}

// ResizeBicubic performs anti-aliased separable Catmull-Rom bicubic resampling
// matching Pillow's Image.Resampling.BICUBIC and imgsim-rs.
func ResizeBicubic(src *GrayImage, outW, outH int) *GrayImage {
	if src.W == outW && src.H == outH {
		cp := make([]float32, len(src.Data))
		copy(cp, src.Data)
		return &GrayImage{W: outW, H: outH, Data: cp}
	}

	kx, startsX, weightsX := precomputeResampleWeights(src.W, outW)
	temp := make([]float32, src.H*outW)
	for y := 0; y < src.H; y++ {
		sRow := src.Data[y*src.W : (y+1)*src.W]
		dRow := temp[y*outW : (y+1)*outW]
		for ox := 0; ox < outW; ox++ {
			st := startsX[ox]
			wSlice := weightsX[ox*kx : (ox+1)*kx]
			maxK := kx
			if rem := src.W - st; rem < maxK {
				maxK = rem
			}
			sSub := sRow[st : st+maxK]
			var acc0, acc1, acc2, acc3 float32
			k := 0
			for ; k+3 < maxK; k += 4 {
				acc0 += sSub[k] * wSlice[k]
				acc1 += sSub[k+1] * wSlice[k+1]
				acc2 += sSub[k+2] * wSlice[k+2]
				acc3 += sSub[k+3] * wSlice[k+3]
			}
			acc := (acc0 + acc1) + (acc2 + acc3)
			for ; k < maxK; k++ {
				acc += sSub[k] * wSlice[k]
			}
			dRow[ox] = acc
		}
	}

	ky, startsY, weightsY := precomputeResampleWeights(src.H, outH)
	out := make([]float32, outH*outW)
	for oy := 0; oy < outH; oy++ {
		st := startsY[oy]
		wSlice := weightsY[oy*ky : (oy+1)*ky]
		maxK := ky
		if rem := src.H - st; rem < maxK {
			maxK = rem
		}
		dRow := out[oy*outW : (oy+1)*outW]
		for k := 0; k < maxK; k++ {
			wk := wSlice[k]
			if wk == 0.0 {
				continue
			}
			tRow := temp[(st+k)*outW : (st+k+1)*outW]
			axpyRow(dRow, tRow, wk, outW)
		}
		for ox := 0; ox < outW; ox++ {
			v := dRow[ox]
			if v < 0.0 {
				dRow[ox] = 0.0
			} else if v > 1.0 {
				dRow[ox] = 1.0
			}
		}
	}

	return &GrayImage{W: outW, H: outH, Data: out}
}

// axpyRow computes dst[0:n] += src[0:n] * w with 4-way unrolling and BCE hints.
func axpyRow(dst, src []float32, w float32, n int) {
	if n <= 0 {
		return
	}
	_ = dst[n-1]
	_ = src[n-1]
	i := 0
	for ; i+3 < n; i += 4 {
		dst[i] += src[i] * w
		dst[i+1] += src[i+1] * w
		dst[i+2] += src[i+2] * w
		dst[i+3] += src[i+3] * w
	}
	for ; i < n; i++ {
		dst[i] += src[i] * w
	}
}
