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
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/vitali-fedulov/images4"
)

// writeTestFrames writes numFrames 500x500 JPEG frames (the size framegen.ffmpeg
// produces). Every fourth frame is a slightly noisier copy of the one before it, so
// some pairs are similar and most are not.
func writeTestFrames(tb testing.TB, numFrames int) []string {
	tb.Helper()
	dir := tb.TempDir()
	rng := rand.New(rand.NewSource(1))
	files := make([]string, numFrames)
	var base *image.RGBA

	for ii := range numFrames {
		img := image.NewRGBA(image.Rect(0, 0, 500, 500))

		if ii%4 == 3 {
			copy(img.Pix, base.Pix)

			for jj := 0; jj < len(img.Pix); jj += 97 {
				img.Pix[jj] ^= 3
			}
		} else {
			r, g, b := rng.Intn(256), rng.Intn(256), rng.Intn(256)
			cx, cy := rng.Intn(500), rng.Intn(500)

			for y := range 500 {
				for x := range 500 {
					d := (x-cx)*(x-cx) + (y-cy)*(y-cy)
					shade := uint8(255 * d / (500 * 500 * 2))
					img.Set(x, y, color.RGBA{uint8(r) ^ shade, uint8(g) + shade, uint8(b) - shade, 255})
				}
			}
			base = img
		}

		files[ii] = filepath.Join(dir, fmt.Sprintf("frame%03d.jpg", ii))
		out, err := os.Create(files[ii])

		if err != nil {
			tb.Fatal(err)
		}

		if err := jpeg.Encode(out, img, &jpeg.Options{Quality: 90}); err != nil {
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

// BenchmarkInternalCompare compares every pair of 40 frames, as one run would.
func BenchmarkInternalCompare(b *testing.B) {
	files := writeTestFrames(b, 40)
	ctx := context.Background()
	proc := makeTestProcessor(b)

	for range b.N {
		proc.icons.clear() // every iteration starts cold, like a new run

		for ii := range files {
			for jj := range ii {
				if _, err := proc.compareImageFiles(ctx, files[ii], files[jj]); err != nil {
					b.Fatal(err)
				}
			}
		}
	}
}

// The icon cache must not change any result.
func TestIconCacheMatchesDirectDecoding(t *testing.T) {
	files := writeTestFrames(t, 12)
	proc := makeTestProcessor(t)
	coeffs := images4.CustomCoefficients{Y: proc.ChrTolerance, Cb: proc.ChrTolerance, Cr: proc.ChrTolerance, Prop: proc.PropTolerance}
	numSimilar := 0

	for ii := range files {
		for jj := range ii {
			score, err := proc.compareImageFiles(context.Background(), files[ii], files[jj])

			if err != nil {
				t.Fatal(err)
			}

			img1, _ := images4.Open(files[ii])
			img2, _ := images4.Open(files[jj])
			expected := ScoreDifferent

			if images4.CustomSimilar(images4.Icon(img1), images4.Icon(img2), coeffs) {
				expected = ScoreSimilar
				numSimilar++
			}

			if score != expected {
				t.Errorf("%s vs %s: got %v, expected %v", files[ii], files[jj], score, expected)
			}
		}
	}

	if numSimilar < 3 {
		t.Errorf("test frames should include at least 3 similar pairs, found %d", numSimilar)
	}

	broken := filepath.Join(t.TempDir(), "broken.jpg")
	os.WriteFile(broken, []byte("not an image"), 0o644)

	for range 2 { // a failure is remembered, and reported again
		if _, err := proc.compareImageFiles(context.Background(), files[0], broken); err == nil {
			t.Error("comparing with a broken frame should fail")
		}
	}
}

// BenchmarkProcessInternal runs the whole pipeline on 120 frames with all CPUs, from an
// empty state each time. The "videos" are the frames themselves, copied by framegen.
func BenchmarkProcessInternal(b *testing.B) {
	frames := writeTestFrames(b, 120)
	videos := filepath.Dir(frames[0])

	for _, frame := range frames {
		os.Rename(frame, frame[:len(frame)-len(".jpg")]+".mp4")
	}

	framegen := filepath.Join(b.TempDir(), "framegen")
	os.WriteFile(framegen, []byte("#!/bin/sh\ncp \"$1\" \"$2\"\n"), 0o755)
	logger := logrus.New()
	logger.SetOutput(io.Discard)

	for range b.N {
		proc := MakeProcessor(min(runtime.NumCPU(), 64), b.TempDir(), "", logger)
		proc.ExternalFramegenTool = framegen

		if err := proc.Process(context.Background(), []string{videos}); err != nil {
			b.Fatal(err)
		}

		if stats := proc.Progress().Stats; stats.NumComparisonsMade != 120*119/2 || stats.NumErrors != 0 {
			b.Fatalf("unexpected stats: %+v", stats)
		}

		proc.CompactAndClose(false)
	}
}
