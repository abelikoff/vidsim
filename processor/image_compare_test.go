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

package processor

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/abelikoff/vidsim/v3/imgsim"
	"github.com/sirupsen/logrus"
)

// writeTestFrames writes numFrames 640x360 JPEG frames with distinct geometric structures.
// Every fourth frame is a photometrically shifted and slightly cropped/zoomed variant of
// the preceding frame, so true matches exercise imgsim's illumination and alignment invariance.
func writeTestFrames(tb testing.TB, numFrames int) []string {
	tb.Helper()
	dir := tb.TempDir()
	rng := rand.New(rand.NewSource(1))
	files := make([]string, numFrames)

	type sceneSpec struct {
		rx0, ry0, rx1, ry1 int
		cx, cy, cr         int
		freqX, freqY       float64
		phase              float64
	}
	var prevSpec sceneSpec

	renderScene := func(s sceneSpec, fx, fy float64) float64 {
		v := 120.0 + 35.0*math.Sin(fx*s.freqX+s.phase)*math.Cos(fy*s.freqY)
		ix, iy := int(fx), int(fy)
		if ix >= s.rx0 && ix <= s.rx1 && iy >= s.ry0 && iy <= s.ry1 {
			v += 65.0
			if ix >= s.rx0+18 && ix <= s.rx1-18 && iy >= s.ry0+18 && iy <= s.ry1-18 {
				v -= 95.0
			}
		}
		dx, dy := ix-s.cx, iy-s.cy
		if dx*dx+dy*dy <= s.cr*s.cr {
			v -= 70.0
		}
		return v
	}

	clampByte := func(v float64) uint8 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v)
	}

	const w, h = 640, 360
	for ii := range numFrames {
		img := image.NewRGBA(image.Rect(0, 0, w, h))

		if ii%4 == 3 {
			// Similar frame: harsh lighting contrast shift + slight zoom (1.06x) and pan
			for y := range h {
				for x := range w {
					fx := (float64(x)-18.0)/1.06 + 10.0
					fy := (float64(y)-10.0)/1.06 + 6.0
					v := renderScene(prevSpec, fx, fy)*0.72 + 30.0
					c := clampByte(v)
					img.SetRGBA(x, y, color.RGBA{R: c, G: c, B: c, A: 255})
				}
			}
		} else {
			rx0 := 40 + rng.Intn(220)
			ry0 := 30 + rng.Intn(100)
			spec := sceneSpec{
				rx0:   rx0,
				ry0:   ry0,
				rx1:   rx0 + 140 + rng.Intn(120),
				ry1:   ry0 + 110 + rng.Intn(90),
				cx:    80 + rng.Intn(480),
				cy:    60 + rng.Intn(240),
				cr:    35 + rng.Intn(45),
				freqX: 0.015 + float64(ii%7)*0.009,
				freqY: 0.018 + float64((ii*3)%7)*0.008,
				phase: float64(ii) * 1.13,
			}
			prevSpec = spec
			for y := range h {
				for x := range w {
					v := renderScene(spec, float64(x), float64(y))
					img.SetRGBA(x, y, color.RGBA{
						R: clampByte(v + 10),
						G: clampByte(v),
						B: clampByte(v - 10),
						A: 255,
					})
				}
			}
		}

		files[ii] = filepath.Join(dir, fmt.Sprintf("frame%03d.jpg", ii))
		out, err := os.Create(files[ii])
		if err != nil {
			tb.Fatal(err)
		}
		if err := jpeg.Encode(out, img, &jpeg.Options{Quality: 90}); err != nil {
			out.Close()
			tb.Fatal(err)
		}
		out.Close()
	}

	return files
}

func makeTestProcessor(tb testing.TB) *Processor {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	proc := MakeProcessor(1, tb.TempDir(), "", logger)
	tb.Cleanup(func() { proc.state.Close() })
	return proc
}

// BenchmarkInternalCompare compares every pair of 24 frames, as one run would.
func BenchmarkInternalCompare(b *testing.B) {
	files := writeTestFrames(b, 24)
	ctx := context.Background()
	proc := makeTestProcessor(b)

	b.ResetTimer()
	for range b.N {
		proc.matcher.Clear() // every iteration starts with empty RAM caches

		for ii := range files {
			for jj := range ii {
				if _, err := proc.compareImageFiles(ctx, files[ii], files[jj]); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
}

// Cached stateful comparisons must match direct standalone descriptor comparisons,
// separate true matches from unrelated pairs, and remember decode errors on broken files.
func TestMatcherCacheMatchesDirectComparison(t *testing.T) {
	files := writeTestFrames(t, 8)
	proc := makeTestProcessor(t)
	numSimilar := 0

	directDescs := make([]*imgsim.Descriptor, len(files))
	for i, f := range files {
		g, err := imgsim.LoadCanonicalGray(f, imgsim.DiagTarget)
		if err != nil {
			t.Fatal(err)
		}
		directDescs[i] = imgsim.NewDescriptorFromGray(g, f)
	}

	for ii := range files {
		for jj := range ii {
			score, err := proc.compareImageFiles(context.Background(), files[ii], files[jj])
			if err != nil {
				t.Fatal(err)
			}

			wantScore, _ := imgsim.CompareDescriptors(directDescs[ii], directDescs[jj])
			if math.Abs(float64(score)-wantScore) > 0.002 {
				t.Errorf("%s vs %s: cached score %.4f != direct score %.4f",
					filepath.Base(files[ii]), filepath.Base(files[jj]), score, wantScore)
			}

			if score >= proc.SimilarityThreshold {
				numSimilar++
			}
		}
	}

	if numSimilar < 2 {
		t.Errorf("test frames should include at least 2 similar pairs, found %d", numSimilar)
	}

	broken := filepath.Join(t.TempDir(), "broken.jpg")
	if err := os.WriteFile(broken, []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}

	for range 2 { // a failure is remembered, and reported again
		if _, err := proc.compareImageFiles(context.Background(), files[0], broken); err == nil {
			t.Error("comparing with a broken frame should fail")
		}
	}
}

// BenchmarkProcessInternal runs the whole pipeline on 40 frames with all CPUs, from an
// empty state each time. The "videos" are the frames themselves, copied by framegen.
func BenchmarkProcessInternal(b *testing.B) {
	frames := writeTestFrames(b, 40)
	videos := filepath.Dir(frames[0])

	for _, frame := range frames {
		if err := os.Rename(frame, frame[:len(frame)-len(".jpg")]+".mp4"); err != nil {
			b.Fatal(err)
		}
	}

	framegen := filepath.Join(b.TempDir(), "framegen")
	if err := os.WriteFile(framegen, []byte("#!/bin/sh\ncp \"$1\" \"$2\"\n"), 0o755); err != nil {
		b.Fatal(err)
	}
	logger := logrus.New()
	logger.SetOutput(io.Discard)

	b.ResetTimer()
	for range b.N {
		proc := MakeProcessor(min(runtime.NumCPU(), 64), b.TempDir(), "", logger)
		proc.ExternalFramegenTool = framegen

		if err := proc.Process(context.Background(), []string{videos}); err != nil {
			b.Fatal(err)
		}

		if stats := proc.Progress().Stats; stats.NumComparisonsMade != 40*39/2 || stats.NumErrors != 0 {
			b.Fatalf("unexpected stats: %+v", stats)
		}

		proc.CompactAndClose(false)
	}
}
