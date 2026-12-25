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
	"sort"
	"sync"

	"github.com/abelikoff/vidsim/v3/match"
	"github.com/abelikoff/vidsim/v3/util"
)

type framePair [2]int // frame IDs, the smaller one goes first

func makeFramePair(frameID1, frameID2 int) framePair {
	if frameID1 > frameID2 {
		frameID1, frameID2 = frameID2, frameID1
	}

	return framePair{frameID1, frameID2}
}

type matchInfo struct {
	score float32
	order int // position in the order of discovery
}

// All matching pairs found so far

type matchBook struct {
	mutex     sync.Mutex
	pairs     map[framePair]matchInfo
	marked    []map[framePair]matchInfo // pairs marked as false positives, one entry per user action
	nextOrder int
	revision  int
}

func (book *matchBook) add(pair framePair, score float32) {
	book.mutex.Lock()
	defer book.mutex.Unlock()
	book.pairs[pair] = matchInfo{score: score, order: book.nextOrder}
	book.nextOrder++
	book.revision++
}

func (book *matchBook) size() (numPairs int, revision int) {
	book.mutex.Lock()
	defer book.mutex.Unlock()
	return len(book.pairs), book.revision
}

func (book *matchBook) snapshot() (map[framePair]matchInfo, int) {
	book.mutex.Lock()
	defer book.mutex.Unlock()
	pairs := make(map[framePair]matchInfo, len(book.pairs))

	for pair, info := range book.pairs {
		pairs[pair] = info
	}

	return pairs, book.revision
}

// A group of similar videos

type Group struct {
	FrameIDs []int
	Files    []string // in the same order as FrameIDs
	MinScore float32  // lowest score among the matching pairs in the group
	Latest   int      // the higher the value, the more recently the group has changed
}

// Group the matches found so far. The result is ordered by filename.
//
// Also returns the revision of the match set that the groups are based on.

func (proc *Processor) Groups() ([]Group, int) {
	pairs, revision := proc.matches.snapshot()
	clusterer := match.NewClusterer(proc.ClusteringMethod, proc.logger)
	ordered := make([]framePair, 0, len(pairs))

	for pair := range pairs {
		ordered = append(ordered, pair)
	}

	// Feed pairs in a fixed order, so that the same matches always produce the same groups

	sort.Slice(ordered, func(ii, jj int) bool {
		if ordered[ii][0] != ordered[jj][0] {
			return ordered[ii][0] < ordered[jj][0]
		}

		return ordered[ii][1] < ordered[jj][1]
	})

	for _, pair := range ordered {
		clusterer.AddMatch(pair[0], pair[1])
	}

	clusters := clusterer.Groups()

	if proc.DebugMode {
		clusterer.DebugDump()
	}

	groups := make([]Group, 0, len(clusters))

	for _, frameIDs := range clusters {
		if len(frameIDs) < 2 {
			continue
		}

		groups = append(groups, proc.makeGroup(frameIDs, pairs))
	}

	sort.Slice(groups, func(ii, jj int) bool {
		files1, files2 := groups[ii].Files, groups[jj].Files

		for kk := 0; kk < len(files1) && kk < len(files2); kk++ {
			if files1[kk] != files2[kk] {
				return files1[kk] < files2[kk]
			}
		}

		return len(files1) < len(files2)
	})

	return groups, revision
}

func (proc *Processor) makeGroup(frameIDs []int, pairs map[framePair]matchInfo) Group {
	group := Group{FrameIDs: append([]int(nil), frameIDs...), MinScore: 1}
	names := make(map[int]string, len(frameIDs))

	for _, frameID := range frameIDs {
		names[frameID], _ = proc.state.GetVideoFile(frameID)
	}

	sort.Slice(group.FrameIDs, func(ii, jj int) bool {
		return names[group.FrameIDs[ii]] < names[group.FrameIDs[jj]]
	})

	for ii, frameID := range group.FrameIDs {
		group.Files = append(group.Files, names[frameID])

		for _, otherID := range group.FrameIDs[:ii] {
			if info, found := pairs[makeFramePair(frameID, otherID)]; found {
				group.MinScore = min(group.MinScore, info.score)
				group.Latest = max(group.Latest, info.order)
			}
		}
	}

	return group
}

// Mark one file in the group as a false positive match with the rest of the group.
// Returns the number of pairs marked.

func (proc *Processor) MarkFile(group Group, frameID int) int {
	pairs := make([]framePair, 0, len(group.FrameIDs))

	for _, otherID := range group.FrameIDs {
		if otherID != frameID {
			pairs = append(pairs, makeFramePair(frameID, otherID))
		}
	}

	return proc.markPairs(pairs)
}

// Mark all files in the group as false positive matches with each other.

func (proc *Processor) MarkGroup(group Group) int {
	var pairs []framePair

	for ii, frameID := range group.FrameIDs {
		for _, otherID := range group.FrameIDs[:ii] {
			pairs = append(pairs, makeFramePair(frameID, otherID))
		}
	}

	return proc.markPairs(pairs)
}

// Only the pairs that currently match are affected: others don't contribute to grouping.

func (proc *Processor) markPairs(pairs []framePair) int {
	book := &proc.matches
	book.mutex.Lock()
	defer book.mutex.Unlock()
	marked := make(map[framePair]matchInfo)

	for _, pair := range pairs {
		if info, found := book.pairs[pair]; found {
			proc.state.SetComparisonScore(pair[0], pair[1], info.score, true) // the score is kept for --ignore_false_positives
			marked[pair] = info
			delete(book.pairs, pair)
		}
	}

	if len(marked) == 0 {
		return 0
	}

	book.marked = append(book.marked, marked)
	book.revision++
	proc.stats.Update(func(stats *util.Stats) {
		stats.NumMatches -= len(marked)
		stats.NumFalsePositives += len(marked)
		stats.NumMarked += len(marked)

		for _, info := range marked {
			stats.Scores.Remove(info.score)
		}
	})
	return len(marked)
}

// Revert the most recent marking. Returns false if there is nothing to revert.

func (proc *Processor) UndoMark() bool {
	book := &proc.matches
	book.mutex.Lock()
	defer book.mutex.Unlock()

	if len(book.marked) == 0 {
		return false
	}

	marked := book.marked[len(book.marked)-1]
	book.marked = book.marked[:len(book.marked)-1]

	for pair, info := range marked {
		proc.state.SetComparisonScore(pair[0], pair[1], info.score, false)
		book.pairs[pair] = info
	}

	book.revision++
	proc.stats.Update(func(stats *util.Stats) {
		stats.NumMatches += len(marked)
		stats.NumFalsePositives -= len(marked)
		stats.NumMarked -= len(marked)

		for _, info := range marked {
			stats.Scores.Add(info.score)
		}
	})
	return true
}
