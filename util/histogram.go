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

// Number of equal intervals the [0, 1] score range is split into.
const NumScoreBins = 10

// Distribution of comparison scores

type ScoreHistogram struct {
	Bins   [NumScoreBins]int // the last bin includes the score of 1
	Graded bool              // true if any score was other than exactly 0 or 1
}

func (hist *ScoreHistogram) Add(score float32) {
	hist.Bins[scoreBin(score)]++

	if score != 0 && score != 1 {
		hist.Graded = true
	}
}

func (hist *ScoreHistogram) Remove(score float32) {
	hist.Bins[scoreBin(score)]--
}

func (hist *ScoreHistogram) Total() int {
	total := 0

	for _, count := range hist.Bins {
		total += count
	}

	return total
}

func scoreBin(score float32) int {
	const epsilon = 1e-5 // makes sure that e.g. 0.7 is not placed below the 0.7 boundary
	bin := int((score + epsilon) * NumScoreBins)
	return max(0, min(bin, NumScoreBins-1))
}
