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
	"math/rand"
	"sync"

	"github.com/abelikoff/vidsim/v3/util"
)

// internalTileSize tiles the lower-triangular pair matrix into 32x32 blocks so all
// active workers operate on at most ~64 distinct frames at any moment, keeping
// precomputed 7-scale 2D RFFT spectra and full-resolution feature planes hot in cache
// even across tens of thousands of videos.
const internalTileSize = 32
const internalBatchSize = 32

// fcmpRequest asks to compare one frame with each of several others.
type fcmpRequest struct {
	frameID1 int
	others   []fcmpOther
}

type fcmpOther struct {
	frameID       int
	falsePositive bool // marked as not a match: the new score must keep the mark
}

type fcmpResponse struct {
	frameID1      int
	frameID2      int
	falsePositive bool
	score         float32
	err           error
}

func (req fcmpRequest) String() string {
	return fmt.Sprintf("<fcmpRequest: %d <> %v >", req.frameID1, req.others)
}

func (rsp fcmpResponse) String() string {
	if rsp.err == nil {
		return fmt.Sprintf("<cmp result: %d <> %d = %f >", rsp.frameID1, rsp.frameID2, rsp.score)
	}

	return fmt.Sprintf("<cmp ERROR: %d <> %d: %s >", rsp.frameID1, rsp.frameID2, rsp.err)
}

func (proc *Processor) compareFrames(ctx context.Context) {
	var wg sync.WaitGroup
	requestQueue := make(chan fcmpRequest)
	responseQueue := make(chan fcmpResponse)
	numFrames := len(proc.frames)

	proc.stats.Update(func(stats *util.Stats) {
		stats.NumFrames = numFrames
		stats.NumTotalComparisons = numFrames * (numFrames - 1) / 2
	})

	// Shuffling spreads cached scores evenly, which makes time estimates meaningful

	rand.Shuffle(numFrames, func(ii, jj int) {
		proc.frames[ii], proc.frames[jj] = proc.frames[jj], proc.frames[ii]
	})

	for ii := 1; ii <= proc.numWorkers; ii++ {
		wg.Add(1)
		go proc.fcmpWorker(ctx, requestQueue, responseQueue, &wg)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		proc.generateComparisonJobs(ctx, requestQueue)
	}()
	go func() { // wait for workers to finish, then close the response channel
		wg.Wait()
		close(responseQueue)
		proc.logger.Debug("All workers are done")
	}()
	proc.processComparisonResults(responseQueue)
	proc.matcher.Clear()
	proc.logger.Debugf("Done comparing frames")
}

func (proc *Processor) generateComparisonJobs(ctx context.Context, requestQueue chan fcmpRequest) {
	defer close(requestQueue)
	numFrames := len(proc.frames)
	batchSize := internalBatchSize

	if proc.ExternalComparisonTool != "" {
		batchSize = 1
	}

	var batch []fcmpOther

	send := func(frameID1 int) bool {
		if len(batch) == 0 {
			return true
		}

		select {
		case requestQueue <- fcmpRequest{frameID1: frameID1, others: batch}:
			batch = nil
			return true
		case <-ctx.Done():
			return false
		}
	}

	for bi := 0; bi < numFrames; bi += internalTileSize {
		iEnd := min(bi+internalTileSize, numFrames)

		for bj := 0; bj <= bi; bj += internalTileSize {
			jEnd := min(bj+internalTileSize, numFrames)

			for ii := bi; ii < iEnd; ii++ {
				frameID1 := proc.frames[ii]
				jLimit := min(ii, jEnd)

				for jj := bj; jj < jLimit; jj++ {
					if !proc.tracker.waitIfPaused(ctx) {
						return
					}

					frameID2 := proc.frames[jj]
					score, falsePositive, found := proc.state.GetComparisonScore(frameID1, frameID2)

					// Pairs marked by older versions lost their score, which matters when false
					// positives are ignored: compare those again.

					if found && !(falsePositive && proc.IgnoreFalsePositives && score <= 0) {
						proc.recordCachedResult(frameID1, frameID2, score, falsePositive)
						continue
					}

					batch = append(batch, fcmpOther{frameID: frameID2, falsePositive: found && falsePositive})

					if len(batch) == batchSize && !send(frameID1) {
						return
					}
				}

				if !send(frameID1) {
					return
				}
			}
		}
	}

	proc.logger.Debugf("All comparison jobs sent")
}

func (proc *Processor) processComparisonResults(responseQueue chan fcmpResponse) {
	numResponses := 0

	for response := range responseQueue {
		proc.logger.Debugf("Received comp result: %s", response)
		numResponses++

		if response.err == nil {
			proc.state.SetComparisonScore(response.frameID1, response.frameID2, response.score, response.falsePositive)
			proc.recordResult(response.frameID1, response.frameID2, response.score, false)
		} else {
			file1, _ := proc.state.GetVideoFile(response.frameID1)
			file2, _ := proc.state.GetVideoFile(response.frameID2)
			proc.logger.Errorf("Failed to compare %s and %s: %s", file1, file2, response.err)
			proc.stats.Update(func(stats *util.Stats) {
				stats.NumErrors++
				stats.NumComparisonsMade++
			})
		}
	}

	proc.logger.Debugf("Done processing %d responses", numResponses)
}

func (proc *Processor) fcmpWorker(ctx context.Context, requestQueue chan fcmpRequest, responseQueue chan fcmpResponse,
	wg *sync.WaitGroup) {
	defer wg.Done()

	for req := range requestQueue {
		file1 := proc.state.GetFrameFile(req.frameID1)

		for _, other := range req.others {
			if ctx.Err() != nil { // stopping: skip the rest, but keep draining the queue
				break
			}

			file2 := proc.state.GetFrameFile(other.frameID)
			score, err := proc.compareImageFiles(ctx, file1, file2)

			if err != nil && ctx.Err() != nil { // failures caused by the interruption are not real ones
				break
			}

			responseQueue <- fcmpResponse{frameID1: req.frameID1, frameID2: other.frameID,
				falsePositive: other.falsePositive, score: score, err: err}
		}
	}
}

func (proc *Processor) recordCachedResult(frameID1, frameID2 int, score float32, falsePositive bool) {
	if falsePositive && !proc.IgnoreFalsePositives {
		proc.logger.Debugf("Frames %d and %d => false positive", frameID1, frameID2)
		proc.stats.Update(func(stats *util.Stats) {
			stats.NumFalsePositives++
			stats.NumCacheHits++
			stats.NumComparisonsMade++
		})
		return
	}

	proc.recordResult(frameID1, frameID2, score, true)
}

func (proc *Processor) recordResult(frameID1, frameID2 int, score float32, cached bool) {
	isMatch := score >= proc.SimilarityThreshold

	if isMatch {
		proc.logger.Debugf("Bucketing frames %d and %d (score: %.4f)", frameID1, frameID2, score)
	} else {
		proc.logger.Debugf("Frames %d and %d are below threshold (%f)", frameID1, frameID2, score)
	}

	proc.stats.Update(func(stats *util.Stats) {
		stats.NumComparisonsMade++
		stats.Scores.Add(score)

		if cached {
			stats.NumCacheHits++
		}

		if isMatch {
			stats.NumMatches++
		} else {
			stats.NumMismatches++
		}
	})

	// Has to go after the stats update: once the match is there, it can be marked by the user

	if isMatch {
		proc.matches.add(makeFramePair(frameID1, frameID2), score)
	}
}
