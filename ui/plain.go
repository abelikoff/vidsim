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

package ui

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/abelikoff/vidsim/v2/processor"
)

// Process directories writing occasional progress lines, which is suitable for logs.

func RunPlain(ctx context.Context, proc *processor.Processor, directories []string, output io.Writer, quiet bool) error {
	if quiet {
		return proc.Process(ctx, directories)
	}

	done := make(chan error, 1)
	go func() { done <- proc.Process(ctx, directories) }()
	reporter := plainReporter{output: output}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case err := <-done:
			reporter.report(proc.Progress())
			return err
		case <-ticker.C:
			reporter.report(proc.Progress())
		}
	}
}

type plainReporter struct {
	output         io.Writer
	scanReported   bool
	framesReported bool
	startReported  bool
	doneReported   bool
	lastStep       int
	lastLine       time.Time
}

func (reporter *plainReporter) line(stage, format string, args ...any) {
	reporter.lastLine = time.Now()
	fmt.Fprintf(reporter.output, "%s  %-8s %s\n", reporter.lastLine.Format(time.TimeOnly), stage,
		fmt.Sprintf(format, args...))
}

func (reporter *plainReporter) report(progress processor.Progress) {
	const step = 10                     // report progress every 10%
	const maxSilence = 10 * time.Minute // ...or this often if it takes longer
	stats := &progress.Stats

	if progress.Stage > processor.StageScan && !reporter.scanReported {
		reporter.scanReported = true
		reporter.line("scan", "%s in %s", plural(stats.NumFilesToProcess, "video"), plural(len(stats.Folders), "folder"))
	}

	if progress.Stage > processor.StageFrames && !reporter.framesReported {
		reporter.framesReported = true
		reporter.line("frames", "%s extracted, %s from cache, %s failed",
			count(stats.NumFramesProcessed-len(stats.FailedFiles)),
			count(stats.NumFilesToProcess-stats.NumFramesToGenerate), count(len(stats.FailedFiles)))
	} else if progress.Stage == processor.StageFrames && time.Since(reporter.lastLine) > maxSilence {
		reporter.line("frames", "%s of %s extracted", count(stats.NumFramesProcessed), count(stats.NumFramesToGenerate))
	}

	if progress.Stage < processor.StageCompare || reporter.doneReported {
		return
	}

	if !reporter.startReported {
		reporter.startReported = true
		reporter.line("compare", "%s", plural(stats.NumTotalComparisons, "pair"))
	}

	if progress.Stage == processor.StageDone {
		reporter.doneReported = true
		reporter.line("compare", "done, %s, %s failed", plural(stats.NumMatches, "similar pair"), count(stats.NumErrors))
		return
	}

	if progress.Stopped {
		reporter.doneReported = true
		reporter.line("compare", "stopped at %s, %s",
			percentage(stats.NumComparisonsMade, stats.NumTotalComparisons), plural(stats.NumMatches, "similar pair"))
		return
	}

	if stats.NumTotalComparisons > 0 {
		percent := int(float64(stats.NumComparisonsMade) / float64(stats.NumTotalComparisons) * 100)

		if percent/step > reporter.lastStep || time.Since(reporter.lastLine) > maxSilence {
			reporter.lastStep = percent / step
			reporter.line("compare", "%d%%, %s", percent, plural(stats.NumMatches, "similar pair"))
		}
	}
}
