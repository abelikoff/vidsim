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
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func clampU8(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v) // truncates toward zero matching Python int(v) for v >= 0
}

// evalRoom evaluates the exact deterministic continuous scene used to generate
// golden reference scores from imgsim-rs.
func evalRoom(fx, fy float64) float64 {
	v := 115.0
	v += 25.0 * math.Sin(fx*0.018) * math.Cos(fy*0.024)
	if fx >= 90.0 && fx <= 230.0 && fy >= 55.0 && fy <= 295.0 {
		v += 55.0
		if fx >= 110.0 && fx <= 210.0 && fy >= 75.0 && fy <= 275.0 {
			v -= 80.0
		}
	}
	if fx >= 310.0 && fx <= 450.0 && fy >= 70.0 && fy <= 185.0 {
		v -= 60.0
		if fx >= 328.0 && fx <= 432.0 && fy >= 88.0 && fy <= 167.0 {
			v += 95.0
		}
	}
	if fx >= 280.0 && fx <= 540.0 && fy >= 225.0 && fy <= 330.0 {
		v -= 45.0
	}
	dx, dy := fx-525.0, fy-115.0
	if dx*dx+dy*dy <= 42.0*42.0 {
		v += 70.0
	}
	if math.Abs((fx*0.45+fy*0.89)-290.0) < 12.0 {
		v -= 50.0
	}
	return v
}

func savePNG8(tb testing.TB, path string, w, h int, fn func(x, y int) (r, g, b float64)) {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, b := fn(x, y)
			o := y*img.Stride + x*4
			img.Pix[o] = clampU8(r)
			img.Pix[o+1] = clampU8(g)
			img.Pix[o+2] = clampU8(b)
			img.Pix[o+3] = 255
		}
	}
	f, err := os.Create(path)
	if err != nil {
		tb.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		tb.Fatal(err)
	}
	if err := f.Close(); err != nil {
		tb.Fatal(err)
	}
}

func savePNG16Gray(tb testing.TB, path string, w, h int, fn func(x, y int) uint16) {
	tb.Helper()
	img := image.NewGray16(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetGray16(x, y, color.Gray16{Y: fn(x, y)})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		tb.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		tb.Fatal(err)
	}
	if err := f.Close(); err != nil {
		tb.Fatal(err)
	}
}

func generateGoldenImages(tb testing.TB, dir string) map[string]string {
	tb.Helper()
	paths := make(map[string]string)
	add := func(name string) string {
		p := filepath.Join(dir, name)
		paths[name] = p
		return p
	}

	// 1. Base 800x450 (16:9)
	savePNG8(tb, add("room_base.png"), 800, 450, func(x, y int) (float64, float64, float64) {
		v := evalRoom(float64(x)*0.8, float64(y)*0.8)
		return v + 8, v, v - 8
	})

	// 2. Inverted contrast + harsh lamp glare at different resolution (640x360)
	savePNG8(tb, add("room_lit_640.png"), 640, 360, func(x, y int) (float64, float64, float64) {
		fx, fy := float64(x), float64(y)
		base := 255.0 - evalRoom(fx, fy)
		dx, dy := fx-180.0, fy-100.0
		glare := 90.0 * math.Exp(-(dx*dx+dy*dy)/(2.0*75.0*75.0))
		v := base*0.65 + 25.0 + glare
		return v, v, v
	})

	// 3. Zoomed 1.11x + panned
	savePNG8(tb, add("room_zoom.png"), 800, 450, func(x, y int) (float64, float64, float64) {
		fx := (float64(x)*0.8-38.0)/1.11 + 25.0
		fy := (float64(y)*0.8-22.0)/1.11 + 15.0
		v := evalRoom(fx, fy)
		return v * 0.9, v, v * 1.05
	})

	// 4. Rotated 8.5 deg + scaled 1.06x around center
	ang := 8.5 * math.Pi / 180.0
	ca, sa := math.Cos(ang), math.Sin(ang)
	savePNG8(tb, add("room_rot.png"), 800, 450, func(x, y int) (float64, float64, float64) {
		ux, uy := float64(x)*0.8-320.0, float64(y)*0.8-180.0
		fx := (ca*ux+sa*uy)/1.06 + 320.0 - 14.0
		fy := (-sa*ux+ca*uy)/1.06 + 180.0 + 10.0
		v := evalRoom(fx, fy)
		return v, v * 0.95, v * 0.9
	})

	// 5. 16-bit dark night-vision PNG (640x360)
	savePNG16Gray(tb, add("room_dark16.png"), 640, 360, func(x, y int) uint16 {
		v := max(0.0, min(255.0, evalRoom(float64(x), float64(y))))
		return uint16(100 + v*8.0)
	})

	// 6. Adversarial periodic vertical blinds / stripes
	savePNG8(tb, add("adv_stripes.png"), 800, 450, func(x, y int) (float64, float64, float64) {
		v := 128.0 + 80.0*math.Sin(float64(x)*0.35)
		return v, v, v
	})

	// 7. Unrelated textured scene
	savePNG8(tb, add("other.png"), 800, 450, func(x, y int) (float64, float64, float64) {
		v := 120.0 + 50.0*math.Cos(float64(x)*0.031)*math.Sin(float64(y)*0.029)
		if ((x/95)+(y/85))%2 == 0 {
			v += 45.0
		}
		dx, dy := x-210, y-290
		if dx*dx+dy*dy < 85*85 {
			v -= 75.0
		}
		return v, v, v
	})

	// 8. Solid black
	savePNG8(tb, add("black.png"), 320, 180, func(x, y int) (float64, float64, float64) {
		return 0, 0, 0
	})

	// 9. Extreme challenge: 16.5 deg rotation + 1.22x zoom + pan + contrast inversion
	angExt := -16.5 * math.Pi / 180.0
	caE, saE := math.Cos(angExt), math.Sin(angExt)
	savePNG8(tb, add("room_extreme_rot_zoom.png"), 800, 450, func(x, y int) (float64, float64, float64) {
		ux, uy := float64(x)*0.8-320.0, float64(y)*0.8-180.0
		fx := (caE*ux+saE*uy)/1.22 + 320.0 + 36.0
		fy := (-saE*ux+caE*uy)/1.22 + 180.0 - 22.0
		v := 255.0 - evalRoom(fx, fy)
		return v * 0.85, v * 0.85, v * 0.85
	})

	return paths
}

// TestGoldenParityWithImgsimRS verifies numerical parity against reference outputs
// captured directly from imgsim-rs --json, plus symmetry, JPEG fast-path, and .imgsim sidecars.
func TestGoldenParityWithImgsimRS(t *testing.T) {
	imgDir := t.TempDir()
	cacheDir := t.TempDir()
	paths := generateGoldenImages(t, imgDir)

	type goldenCase struct {
		img1, img2 string
		wantScore  float64
		tolerance  float64
		wantScale  float64
		scaleTol   float64
		wantAngle  float64
		angleTol   float64
	}

	cases := []goldenCase{
		{"room_base.png", "room_base.png", 1.0000, 1e-6, 1.0000, 0.001, 0.00, 0.05},
		{"room_base.png", "room_lit_640.png", 0.9533, 0.0025, 1.0010, 0.01, 0.00, 0.3},
		{"room_base.png", "room_zoom.png", 0.9851, 0.0025, 1.1105, 0.015, -0.03, 0.5},
		{"room_base.png", "room_rot.png", 0.9692, 0.0030, 1.0597, 0.015, 8.50, 0.5},
		{"room_base.png", "room_dark16.png", 0.9510, 0.0025, 1.0010, 0.01, 0.00, 0.3},
		{"room_base.png", "adv_stripes.png", 0.0214, 0.0050, 0, 0, 0, 0},
		{"room_base.png", "other.png", 0.2344, 0.0050, 0, 0, 0, 0},
		{"room_base.png", "black.png", 0.0000, 1e-6, 1.0000, 0.001, 0.00, 0.01},
	}

	// 1. Exhaustive mode: exact parity with imgsim-rs on every positive AND negative pair
	eng := NewEngine(Options{CacheDir: cacheDir, DisableCoarseScreen: true})

	for _, tc := range cases {
		p1, p2 := paths[tc.img1], paths[tc.img2]
		sc12, det12, err := eng.CompareFiles(p1, p2)
		if err != nil {
			t.Fatalf("CompareFiles(%s, %s) failed: %v", tc.img1, tc.img2, err)
		}
		if math.Abs(sc12-tc.wantScore) > tc.tolerance {
			t.Errorf("%s vs %s: score = %.4f, want %.4f (+-%.4f); details=%+v",
				tc.img1, tc.img2, sc12, tc.wantScore, tc.tolerance, det12)
		}
		if tc.scaleTol > 0 && math.Abs(det12.Scale-tc.wantScale) > tc.scaleTol {
			t.Errorf("%s vs %s: scale = %.4f, want %.4f (+-%.4f)",
				tc.img1, tc.img2, det12.Scale, tc.wantScale, tc.scaleTol)
		}
		if tc.angleTol > 0 && math.Abs(det12.AngleDeg-tc.wantAngle) > tc.angleTol {
			t.Errorf("%s vs %s: angle = %.2f, want %.2f (+-%.2f)",
				tc.img1, tc.img2, det12.AngleDeg, tc.wantAngle, tc.angleTol)
		}

		// Exact symmetry: score(A, B) == score(B, A)
		sc21, _, err := eng.CompareFiles(p2, p1)
		if err != nil {
			t.Fatalf("CompareFiles(%s, %s) failed: %v", tc.img2, tc.img1, err)
		}
		if math.Abs(sc12-sc21) > 1e-6 {
			t.Errorf("asymmetry on %s vs %s: %.6f != %.6f", tc.img1, tc.img2, sc12, sc21)
		}
	}

	// Verify warm reload from .imgsim disk sidecars AND default recall-safe coarse screen
	warmEng := NewEngine(Options{CacheDir: cacheDir, MaxCachedFullPlanes: 8, MaxCachedFftPacks: 8})
	for _, tc := range cases {
		p1, p2 := paths[tc.img1], paths[tc.img2]
		warmScore, _, err := warmEng.CompareFiles(p1, p2)
		if err != nil {
			t.Fatalf("warm CompareFiles(%s, %s) failed: %v", tc.img1, tc.img2, err)
		}
		if tc.wantScore >= DefaultThreshold {
			if math.Abs(warmScore-tc.wantScore) > tc.tolerance+0.001 {
				t.Errorf("warm sidecar+screen positive %s vs %s: score = %.4f, want %.4f", tc.img1, tc.img2, warmScore, tc.wantScore)
			}
		} else if warmScore >= DefaultThreshold {
			t.Errorf("warm sidecar+screen false positive %s vs %s: score = %.4f", tc.img1, tc.img2, warmScore)
		}
	}

	// Verify extreme rotated + zoomed + contrast-inverted match promotes through coarse screen with 0 recall loss!
	extExhaustive, _, err := eng.CompareFiles(paths["room_base.png"], paths["room_extreme_rot_zoom.png"])
	if err != nil {
		t.Fatal(err)
	}
	extScreened, detExt, err := warmEng.CompareFiles(paths["room_base.png"], paths["room_extreme_rot_zoom.png"])
	if err != nil {
		t.Fatal(err)
	}
	if extScreened < 0.70 || math.Abs(extScreened-extExhaustive) > 0.002 {
		t.Errorf("extreme rot+zoom+inv recall regression: screened=%.4f exhaustive=%.4f details=%+v",
			extScreened, extExhaustive, detExt)
	}
}

func TestJPEGYCbCrFastPathAndSidecarInvalidation(t *testing.T) {
	dir := t.TempDir()
	jpg1 := filepath.Join(dir, "frame000001.jpg")
	jpg2 := filepath.Join(dir, "frame000002.jpg")

	writeJPG := func(path string, fn func(x, y int) color.RGBA) {
		img := image.NewRGBA(image.Rect(0, 0, 800, 450))
		for y := 0; y < 450; y++ {
			for x := 0; x < 800; x++ {
				img.SetRGBA(x, y, fn(x, y))
			}
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 92}); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
	}

	writeJPG(jpg1, func(x, y int) color.RGBA {
		v := evalRoom(float64(x)*0.8, float64(y)*0.8)
		return color.RGBA{R: clampU8(v + 20), G: clampU8(v), B: clampU8(v - 15), A: 255}
	})
	writeJPG(jpg2, func(x, y int) color.RGBA {
		fx := (float64(x)*0.8-30.0)/1.08 + 20.0
		fy := (float64(y)*0.8-18.0)/1.08 + 12.0
		v := evalRoom(fx, fy)
		return color.RGBA{R: clampU8(v - 10), G: clampU8(v), B: clampU8(v + 20), A: 255}
	})

	eng := NewEngine(Options{CacheDir: dir})
	sc, det, err := eng.CompareFiles(jpg1, jpg2)
	if err != nil {
		t.Fatal(err)
	}
	if sc < 0.90 || math.Abs(det.Scale-1.08) > 0.02 {
		t.Fatalf("unexpected JPEG zoomed score=%.4f scale=%.4f", sc, det.Scale)
	}

	// Sidecar must sit directly next to frame000001.jpg in dir
	sidecar1 := jpg1 + ".imgsim"
	if _, err := os.Stat(sidecar1); err != nil {
		t.Fatalf("expected sidecar %s to exist: %v", sidecar1, err)
	}

	// Overwrite jpg2 with an unrelated image of different content/size and ensure a fresh Engine invalidates the stale sidecar
	writeJPG(jpg2, func(x, y int) color.RGBA {
		v := 128.0 + 90.0*math.Sin(float64(x)*0.4)
		return color.RGBA{R: clampU8(v), G: clampU8(v), B: clampU8(v), A: 255}
	})
	eng2 := NewEngine(Options{CacheDir: dir})
	scAfter, _, err := eng2.CompareFiles(jpg1, jpg2)
	if err != nil {
		t.Fatal(err)
	}
	if scAfter > 0.15 {
		t.Fatalf("stale sidecar was not invalidated after JPEG modification: score=%.4f", scAfter)
	}
}

func TestConcurrentEngineSafety(t *testing.T) {
	dir := t.TempDir()
	paths := generateGoldenImages(t, dir)
	list := []string{
		paths["room_base.png"],
		paths["room_lit_640.png"],
		paths["room_zoom.png"],
		paths["room_rot.png"],
		paths["adv_stripes.png"],
		paths["other.png"],
	}

	eng := NewEngine(Options{CacheDir: dir})
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < len(list); i++ {
				for j := i + 1; j < len(list); j++ {
					sc, _, err := eng.CompareFiles(list[i], list[j])
					if err != nil {
						t.Errorf("worker %d error: %v", worker, err)
						return
					}
					if sc < 0 || sc > 1 || math.IsNaN(sc) {
						t.Errorf("invalid score %v", sc)
					}
				}
			}
		}(w)
	}
	wg.Wait()
}

var (
	benchOnce  sync.Once
	benchDir   string
	benchPaths map[string]string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if benchDir != "" {
		os.RemoveAll(benchDir)
	}
	os.Exit(code)
}

func getBenchPaths(b *testing.B) map[string]string {
	benchOnce.Do(func() {
		var err error
		benchDir, err = os.MkdirTemp("", "imgsim-bench-*")
		if err != nil {
			b.Fatal(err)
		}
		benchPaths = generateGoldenImages(b, benchDir)
	})
	return benchPaths
}

func BenchmarkComparePreparedStatic(b *testing.B) {
	paths := getBenchPaths(b)
	eng := NewEngine(Options{})
	d1, _ := eng.LoadOrPrepare(paths["room_base.png"])
	d2, _ := eng.LoadOrPrepare(paths["room_lit_640.png"])
	eng.Compare(d1, d2) // warm up pool & caches

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		eng.Compare(d1, d2)
	}
}

func BenchmarkComparePreparedZoomed(b *testing.B) {
	paths := getBenchPaths(b)
	eng := NewEngine(Options{})
	d1, _ := eng.LoadOrPrepare(paths["room_base.png"])
	d2, _ := eng.LoadOrPrepare(paths["room_zoom.png"])
	eng.Compare(d1, d2) // warm up FFT packs & pool

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		eng.Compare(d1, d2)
	}
}

func BenchmarkComparePreparedUnrelated(b *testing.B) {
	paths := getBenchPaths(b)
	eng := NewEngine(Options{})
	d1, _ := eng.LoadOrPrepare(paths["room_base.png"])
	d2, _ := eng.LoadOrPrepare(paths["other.png"])
	eng.Compare(d1, d2) // warm up FFT packs & pool

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		eng.Compare(d1, d2)
	}
}

func BenchmarkComparePreparedStripes(b *testing.B) {
	paths := getBenchPaths(b)
	eng := NewEngine(Options{})
	d1, _ := eng.LoadOrPrepare(paths["room_base.png"])
	d2, _ := eng.LoadOrPrepare(paths["adv_stripes.png"])
	eng.Compare(d1, d2)

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		eng.Compare(d1, d2)
	}
}
