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

import (
	"errors"
	"sync"
)

// Convenince type to represent fractions and percentages for stats

type Fraction struct {
	WholeValue int
	PartValue  int
}

func (frac *Fraction) IntPercentage() int {
	if frac.WholeValue > 0 {
		return int(float64(frac.PartValue) / float64(frac.WholeValue) * 100.0)
	}

	return 0
}

// Compaction-related stats

type CompactionStats struct {
	Compacted    bool     // True when compaction occured
	FrameRecords Fraction // Frame records stats
	ScoreRecords Fraction // Score records stats
	FrameFiles   Fraction // Frame files stats
}

// Number of video files found in one of the directories being processed

type FolderCount struct {
	Path     string
	NumFiles int
}

type Stats struct {
	Folders             []FolderCount // Files found, per directory
	NumFilesToProcess   int           // All video files found
	NumFramesToGenerate int           // Files that had no frame in the cache
	NumFramesProcessed  int           // Files for which frame generation has finished (or failed)
	FailedFiles         []string      // Files for which no frame could be generated
	NumFrames           int           // Frames being compared
	NumTotalComparisons int
	NumComparisonsMade  int
	NumCacheHits        int
	NumMismatches       int
	NumMatches          int
	NumFalsePositives   int
	NumMarked           int // False positives marked by the user during this run
	NumErrors           int
	Scores              ScoreHistogram
	Compaction          CompactionStats
}

// Number of comparisons that were not served from the cache.

func (stats *Stats) NumNewComparisons() int {
	return stats.NumComparisonsMade - stats.NumCacheHits
}

// Make sure the numbers add up.

func (stats *Stats) Validate() error {
	if stats.NumFrames*(stats.NumFrames-1)/2 != stats.NumTotalComparisons {
		return errors.New("number of comparisons inconsistent with number of frames")
	}

	if stats.NumMismatches+stats.NumMatches+stats.NumFalsePositives+stats.NumErrors != stats.NumComparisonsMade {
		return errors.New("number of comparisons inconsistent with match statistics")
	}

	return nil
}

// Thread-safe holder of statistics: workers update it while the UI is reading it.

type StatsCollector struct {
	mutex sync.Mutex
	stats Stats
}

func (collector *StatsCollector) Update(update func(stats *Stats)) {
	collector.mutex.Lock()
	defer collector.mutex.Unlock()
	update(&collector.stats)
}

// Return a copy that is safe to use while processing continues.

func (collector *StatsCollector) Snapshot() Stats {
	collector.mutex.Lock()
	defer collector.mutex.Unlock()
	snapshot := collector.stats
	snapshot.Folders = append([]FolderCount(nil), collector.stats.Folders...)
	snapshot.FailedFiles = append([]string(nil), collector.stats.FailedFiles...)
	return snapshot
}
