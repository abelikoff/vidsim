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
	"sync"
	"time"

	"github.com/abelikoff/vidsim/v2/util"
	"github.com/sirupsen/logrus"
)

type Stage int

const (
	StageScan Stage = iota
	StageFrames
	StageCompare
	StageDone
)

// What a frame generation worker is busy with (File is empty for an idle worker)

type WorkerStatus struct {
	File    string
	Offset  string
	Started time.Time
}

// State of the processing at a given moment

type Progress struct {
	Stage      Stage
	Stopped    bool // processing was interrupted before completion
	Paused     bool
	Elapsed    time.Duration // not counting the time spent paused
	Workers    []WorkerStatus
	NumMatches int // number of currently matching pairs
	Revision   int // incremented every time the set of matches changes
	Stats      util.Stats
}

type progressTracker struct {
	mutex      sync.Mutex
	stage      Stage
	stopped    bool
	started    time.Time
	finished   time.Time
	pausedAt   time.Time     // zero when not paused
	pausedTime time.Duration // total length of completed pauses
	resume     chan struct{} // closed upon resuming; nil when not paused
	workers    []WorkerStatus
}

func (tracker *progressTracker) setStage(stage Stage) {
	tracker.mutex.Lock()
	defer tracker.mutex.Unlock()
	tracker.stage = stage

	if tracker.started.IsZero() {
		tracker.started = time.Now()
	}
}

func (tracker *progressTracker) finish(stopped bool) {
	tracker.mutex.Lock()
	defer tracker.mutex.Unlock()
	tracker.stopped = stopped
	tracker.finished = time.Now()

	if !stopped {
		tracker.stage = StageDone
	}
}

func (tracker *progressTracker) setWorker(workerID int, status WorkerStatus) {
	tracker.mutex.Lock()
	defer tracker.mutex.Unlock()
	tracker.workers[workerID-1] = status
}

func (tracker *progressTracker) elapsed() time.Duration {
	if tracker.started.IsZero() {
		return 0
	}

	end := time.Now()

	if !tracker.finished.IsZero() {
		end = tracker.finished
	}

	elapsed := end.Sub(tracker.started) - tracker.pausedTime

	if !tracker.pausedAt.IsZero() && tracker.pausedAt.Before(end) {
		elapsed -= end.Sub(tracker.pausedAt)
	}

	return elapsed
}

// Block while processing is paused. Returns false if processing has been cancelled.

func (tracker *progressTracker) waitIfPaused(ctx context.Context) bool {
	tracker.mutex.Lock()
	resume := tracker.resume
	tracker.mutex.Unlock()

	if resume != nil {
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}

	return ctx.Err() == nil
}

// Pause or resume processing. Jobs that are already running are allowed to complete.

func (proc *Processor) SetPaused(paused bool) {
	tracker := &proc.tracker
	tracker.mutex.Lock()
	defer tracker.mutex.Unlock()

	if paused == (tracker.resume != nil) {
		return
	}

	if paused {
		tracker.resume = make(chan struct{})
		tracker.pausedAt = time.Now()
	} else {
		close(tracker.resume)
		tracker.resume = nil
		tracker.pausedTime += time.Since(tracker.pausedAt)
		tracker.pausedAt = time.Time{}
	}
}

// Get the current state of processing. Safe to call at any time from any goroutine.

func (proc *Processor) Progress() Progress {
	progress := Progress{Stats: proc.stats.Snapshot()}
	progress.NumMatches, progress.Revision = proc.matches.size()

	tracker := &proc.tracker
	tracker.mutex.Lock()
	defer tracker.mutex.Unlock()
	progress.Stage = tracker.stage
	progress.Stopped = tracker.stopped
	progress.Paused = tracker.resume != nil
	progress.Elapsed = tracker.elapsed()
	progress.Workers = append([]WorkerStatus(nil), tracker.workers...)
	return progress
}

// Logger hook that collects errors so that UI can display them

type ProblemCollector struct {
	mutex    sync.Mutex
	problems []string
	count    int
}

const maxStoredProblems = 1000

func (collector *ProblemCollector) Levels() []logrus.Level {
	return []logrus.Level{logrus.PanicLevel, logrus.FatalLevel, logrus.ErrorLevel}
}

func (collector *ProblemCollector) Fire(entry *logrus.Entry) error {
	collector.mutex.Lock()
	defer collector.mutex.Unlock()
	collector.count++

	if len(collector.problems) < maxStoredProblems {
		collector.problems = append(collector.problems, entry.Message)
	}

	return nil
}

// Total number of problems so far

func (collector *ProblemCollector) Count() int {
	collector.mutex.Lock()
	defer collector.mutex.Unlock()
	return collector.count
}

// Problem descriptions (only the first maxStoredProblems are kept)

func (collector *ProblemCollector) Problems() []string {
	collector.mutex.Lock()
	defer collector.mutex.Unlock()
	return append([]string(nil), collector.problems...)
}
