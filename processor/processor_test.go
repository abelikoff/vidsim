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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

// Uses external tools instead of real videos: a frame is a copy of the "video" and
// two frames are similar if their contents are the same.

const framegenScript = "#!/bin/sh\ngrep -q broken \"$1\" && { echo no frame; exit 1; }\ncp \"$1\" \"$2\"\n"
const compareScript = "#!/bin/sh\ncmp -s \"$1\" \"$2\" && echo 0.9 || echo 0.2\n"

type fixture struct {
	videos, state, framegen, compare string
}

func makeFixture(t *testing.T, contents map[string]string) fixture {
	t.Helper()
	dir := t.TempDir()
	fix := fixture{
		videos: filepath.Join(dir, "videos"), state: filepath.Join(dir, "state"),
		framegen: filepath.Join(dir, "framegen"), compare: filepath.Join(dir, "compare"),
	}

	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(name, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.MkdirAll(fix.videos, 0o755); err != nil {
		t.Fatal(err)
	}

	write(fix.framegen, framegenScript, 0o755)
	write(fix.compare, compareScript, 0o755)

	for name, text := range contents {
		write(filepath.Join(fix.videos, name), text, 0o644)
	}

	return fix
}

func (fix fixture) processor(t *testing.T) *Processor {
	t.Helper()
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	proc := MakeProcessor(4, fix.state, "", logger)
	proc.ExternalFramegenTool = fix.framegen
	proc.ExternalComparisonTool = fix.compare
	return proc
}

func groupNames(proc *Processor) [][]string {
	var names [][]string
	groups, _ := proc.Groups()

	for _, group := range groups {
		var files []string

		for _, file := range group.Files {
			files = append(files, filepath.Base(file))
		}

		names = append(names, files)
	}

	return names
}

func process(t *testing.T, proc *Processor, dirs ...string) {
	t.Helper()

	if err := proc.Process(context.Background(), dirs); err != nil {
		t.Fatal(err)
	}

	stats := proc.Progress().Stats

	if err := stats.Validate(); err != nil {
		t.Errorf("%s: %+v", err, stats)
	}
}

var sampleVideos = map[string]string{
	"a1.mp4": "A", "a2.mp4": "A", "a \"3\" & <x>.mp4": "A", "b1.mkv": "B", "b2.mkv": "B", "c.avi": "C",
	"bad.avi": "broken", "notes.txt": "A",
}

func TestProcessAndCache(t *testing.T) {
	fix := makeFixture(t, sampleVideos)
	expected := [][]string{{"a \"3\" & <x>.mp4", "a1.mp4", "a2.mp4"}, {"b1.mkv", "b2.mkv"}}

	for run := range 2 {
		proc := fix.processor(t)
		process(t, proc, fix.videos, fix.videos) // the same directory twice shouldn't matter
		stats := proc.Progress().Stats

		if names := groupNames(proc); !reflect.DeepEqual(names, expected) {
			t.Errorf("run %d: unexpected groups: %q", run, names)
		}

		if stats.NumFilesToProcess != 7 || stats.NumFrames != 6 || len(stats.FailedFiles) != 1 || stats.NumTotalComparisons != 15 {
			t.Errorf("run %d: unexpected stats: %+v", run, stats)
		}

		if cached := []int{0, 15}[run]; stats.NumCacheHits != cached {
			t.Errorf("run %d: expected %d cache hits, got %d", run, cached, stats.NumCacheHits)
		}

		if stats.Scores.Bins[9] != 4 || stats.Scores.Bins[2] != 11 {
			t.Errorf("run %d: unexpected scores: %v", run, stats.Scores.Bins)
		}

		var output bytes.Buffer
		var report []struct {
			Bucket int
			Files  []string
		}

		if err := proc.WriteReport(&output); err != nil {
			t.Fatal(err)
		}

		if err := json.Unmarshal(output.Bytes(), &report); err != nil {
			t.Fatalf("bad report: %s\n%s", err, output.String())
		}

		if len(report) != 2 || report[0].Bucket != 1 || filepath.Base(report[0].Files[0]) != expected[0][0] {
			t.Errorf("unexpected report: %+v", report)
		}

		proc.CompactAndClose(false)
	}

	if leftovers, _ := filepath.Glob(filepath.Join(fix.state, "*.tmp.jpg")); len(leftovers) > 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

func TestMarkAndUndo(t *testing.T) {
	fix := makeFixture(t, sampleVideos)
	proc := fix.processor(t)
	process(t, proc, fix.videos)
	groups, _ := proc.Groups()

	if marked := proc.MarkFile(groups[0], groups[0].FrameIDs[0]); marked != 2 {
		t.Errorf("expected 2 pairs to be marked, got %d", marked)
	}

	if marked := proc.MarkGroup(groups[1]); marked != 1 {
		t.Errorf("expected 1 pair to be marked, got %d", marked)
	}

	if marked := proc.MarkGroup(groups[1]); marked != 0 {
		t.Errorf("already marked pairs were marked again")
	}

	expected := [][]string{{"a1.mp4", "a2.mp4"}}

	if names := groupNames(proc); !reflect.DeepEqual(names, expected) {
		t.Errorf("unexpected groups after marking: %q", names)
	}

	stats := proc.Progress().Stats

	if err := stats.Validate(); err != nil || stats.NumMarked != 3 || stats.NumFalsePositives != 3 || stats.NumMatches != 1 {
		t.Errorf("unexpected stats after marking (%v): %+v", err, stats)
	}

	proc.CompactAndClose(false)

	// Marks survive a restart

	proc = fix.processor(t)
	process(t, proc, fix.videos)

	if names := groupNames(proc); !reflect.DeepEqual(names, expected) {
		t.Errorf("unexpected groups after a restart: %q", names)
	}

	// Undo restores everything, including the original scores

	groups, _ = proc.Groups()
	restarted := proc.Progress().Stats
	proc.MarkGroup(groups[0])

	if !proc.UndoMark() || proc.UndoMark() {
		t.Error("expected exactly one mark to undo")
	}

	if stats := proc.Progress().Stats; !reflect.DeepEqual(stats, restarted) {
		t.Errorf("undo did not restore stats:\n%+v\n%+v", stats, restarted)
	}

	if score, falsePositive, found := proc.state.GetComparisonScore(groups[0].FrameIDs[0], groups[0].FrameIDs[1]); !found || falsePositive || score != 0.9 {
		t.Errorf("score was not restored: %v %v %v", score, falsePositive, found)
	}

	proc.CompactAndClose(false)
}

func TestIgnoreFalsePositives(t *testing.T) {
	fix := makeFixture(t, sampleVideos)
	all := [][]string{{"a \"3\" & <x>.mp4", "a1.mp4", "a2.mp4"}, {"b1.mkv", "b2.mkv"}}
	withoutB := all[:1]

	run := func(ignore bool, expected [][]string, expectedCacheHits int) *Processor {
		t.Helper()
		proc := fix.processor(t)
		proc.IgnoreFalsePositives = ignore
		process(t, proc, fix.videos)

		if names := groupNames(proc); !reflect.DeepEqual(names, expected) {
			t.Errorf("ignore=%v: unexpected groups: %q", ignore, names)
		}

		if hits := proc.Progress().Stats.NumCacheHits; hits != expectedCacheHits {
			t.Errorf("ignore=%v: expected %d cache hits, got %d", ignore, expectedCacheHits, hits)
		}

		return proc
	}

	checkScore := func(proc *Processor, pair []int, expected float32) {
		t.Helper()

		if score, falsePositive, found := proc.state.GetComparisonScore(pair[0], pair[1]); !found || !falsePositive || score != expected {
			t.Errorf("expected a false positive with score %v, got %v %v %v", expected, score, falsePositive, found)
		}
	}

	// Marking keeps the score

	proc := run(false, all, 0)
	groups, _ := proc.Groups()
	pairB := groups[1].FrameIDs
	proc.MarkGroup(groups[1])
	checkScore(proc, pairB, 0.9)
	proc.CompactAndClose(false)

	proc = run(false, withoutB, 15)
	proc.CompactAndClose(false)
	proc = run(true, all, 15)

	// A pair marked by an older version has no score: it is compared again, and stays marked

	proc.state.SetComparisonScore(pairB[0], pairB[1], 0, true)
	proc.CompactAndClose(false)
	proc = run(false, withoutB, 15)
	proc.CompactAndClose(false)
	proc = run(true, all, 14)
	checkScore(proc, pairB, 0.9)

	// So does the unmatch command

	groups, _ = proc.Groups()

	if err := proc.Unmatch(groups[0].Files[1:]); err != nil {
		t.Fatal(err)
	}

	checkScore(proc, groups[0].FrameIDs[1:], 0.9)
	proc.CompactAndClose(false)
	run(true, all, 15).CompactAndClose(false)
}

func TestStopAndContinue(t *testing.T) {
	contents := make(map[string]string)

	for ii := range 30 {
		contents[fmt.Sprintf("v%02d.mp4", ii)] = fmt.Sprint(ii / 2)
	}

	fix := makeFixture(t, contents)
	proc := fix.processor(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()

		for progress := proc.Progress(); progress.Stats.NumComparisonsMade < 50; progress = proc.Progress() {
			proc.Groups() // make sure that grouping is safe while processing is running
			time.Sleep(time.Millisecond)
		}

		cancel()
	}()

	if err := proc.Process(ctx, []string{fix.videos}); err != nil {
		t.Fatal(err)
	}

	wg.Wait()
	progress := proc.Progress()
	made := progress.Stats.NumComparisonsMade

	if !progress.Stopped || progress.Stage != StageCompare || made < 50 || made >= 435 {
		t.Fatalf("unexpected progress after stopping: %+v", progress)
	}

	if err := progress.Stats.Validate(); err != nil || progress.Stats.NumErrors > 0 {
		t.Errorf("unexpected stats after stopping (%v): %+v", err, progress.Stats)
	}

	proc.CompactAndClose(false)
	proc = fix.processor(t)
	process(t, proc, fix.videos)

	if cached := proc.Progress().Stats.NumCacheHits; cached != made {
		t.Errorf("expected %d cached scores, got %d", made, cached)
	}

	if groups, _ := proc.Groups(); len(groups) != 15 {
		t.Errorf("expected 15 groups, got %d", len(groups))
	}

	proc.CompactAndClose(false)
}

func TestPause(t *testing.T) {
	fix := makeFixture(t, sampleVideos)
	proc := fix.processor(t)
	proc.SetPaused(true)
	done := make(chan error)
	go func() { done <- proc.Process(context.Background(), []string{fix.videos}) }()

	select {
	case <-done:
		t.Fatal("processing completed while paused")
	case <-time.After(300 * time.Millisecond):
	}

	if progress := proc.Progress(); !progress.Paused || progress.Elapsed > 200*time.Millisecond {
		t.Errorf("unexpected progress while paused: %+v", progress)
	}

	proc.SetPaused(false)

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if len(groupNames(proc)) != 2 {
		t.Error("unexpected groups after resuming")
	}

	proc.CompactAndClose(false)
}
