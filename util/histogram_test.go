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

package util

import "testing"

func TestScoreHistogram(t *testing.T) {
	cases := []struct {
		score float32
		bin   int
	}{{0, 0}, {0.05, 0}, {0.1, 1}, {0.3, 3}, {0.6999, 6}, {0.7, 7}, {0.99, 9}, {1, 9}}

	for _, tc := range cases {
		var hist ScoreHistogram
		hist.Add(tc.score)

		if hist.Bins[tc.bin] != 1 {
			t.Errorf("score %v: expected bin %d, got %v", tc.score, tc.bin, hist.Bins)
		}

		if graded := tc.score != 0 && tc.score != 1; hist.Graded != graded {
			t.Errorf("score %v: Graded = %v", tc.score, hist.Graded)
		}

		if hist.Remove(tc.score); hist.Total() != 0 {
			t.Errorf("score %v: not removed", tc.score)
		}
	}
}
