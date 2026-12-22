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
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/abelikoff/vidsim/v2/match"
	"github.com/abelikoff/vidsim/v2/state"
	"github.com/abelikoff/vidsim/v2/util"
	"github.com/sirupsen/logrus"
)

const (
	DefaultChrominanceTolerance = 1.0
	DefaultProportionTolerance  = 1.0
	DefaultSimilarityThreshold  = 0.7
)

type Processor struct {
	numWorkers             int // number of workers
	stateDirectory         string
	frames                 []int // list of all frame IDs we will be processing
	state                  state.State
	stats                  util.StatsCollector
	logger                 *logrus.Logger
	tracker                progressTracker        // current stage and activity
	matches                matchBook              // matching pairs found so far
	icons                  iconCache              // decoded frames, for the built-in matcher
	exclusionRxList        []*regexp.Regexp       // exclude files matching patterns in this list
	ExternalFramegenTool   string                 // Program to use for frame generation
	ExternalComparisonTool string                 // Program to use for image comparison
	ClusteringMethod       match.ClusteringMethod // Clustering method
	OutputWriter           *bufio.Writer          // where to dump the state (nil means stdout)
	SimilarityThreshold    float32                // images with match score above the threshold are considered a match

	ScorePrefix          string // Prefix to use for score records
	UseAbsolutePaths     bool   // When true filenames will be stored in the state with absolute paths
	IgnoreFalsePositives bool   // Treat false positives as matches
	CompactState         bool   // Whether to compact state after processing
	DebugMode            bool   // Enable debug mode

	// These two parameters govern the image comparison.
	// See https://pkg.go.dev/github.com/vitali-fedulov/images4@v1.3.1#CustomCoefficients for more details.
	//
	// In general, values < 1 mean more strict comparison, whereas > 1 means more lax one.

	ChrTolerance  float64 // Luma and Chrominance tolerance
	PropTolerance float64 // proportion tolerance
}

func MakeProcessor(numWorkers int, stateDirectory string, scorePrefix string, logger *logrus.Logger) *Processor {
	if numWorkers < 1 || numWorkers > 64 {
		logger.Fatalf("Bad number of workers: %d", numWorkers)
	}

	proc := new(Processor)
	proc.numWorkers = numWorkers
	proc.stateDirectory = stateDirectory
	proc.logger = logger
	proc.ChrTolerance = DefaultChrominanceTolerance
	proc.PropTolerance = DefaultProportionTolerance
	proc.SimilarityThreshold = DefaultSimilarityThreshold
	proc.ClusteringMethod = match.Strict
	proc.ScorePrefix = scorePrefix

	proc.matches.pairs = make(map[framePair]matchInfo)
	proc.tracker.workers = make([]WorkerStatus, numWorkers)

	var err error
	//proc.state, err = state.MakeEphemeralState(stateDirectory, logger)
	proc.state, err = state.MakeBadgerBackedState(stateDirectory, logger, proc.ScorePrefix)

	if err != nil {
		logger.Fatalf("Failed to initialize state: %s", err)
	}

	return proc
}

func (proc *Processor) SetExclusionPattern(pattern string) error {
	if pattern == "" {
		return nil
	}

	rx, err := regexp.Compile(pattern)
	proc.exclusionRxList = append(proc.exclusionRxList, rx)
	return err
}

func (proc *Processor) SetExclusionPatternFile(filename string) error {
	if filename == "" {
		return nil
	}

	file, err := os.Open(filename)

	if err != nil {
		return err
	}

	defer file.Close()

	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue // skip empty lines and comments
		}

		var rx *regexp.Regexp
		rx, err = regexp.Compile(line)

		if err != nil {
			return err
		}

		proc.exclusionRxList = append(proc.exclusionRxList, rx)
	}

	return scanner.Err()
}

// Scan directories, generate frames, and compare them.
//
// Processing can be interrupted by cancelling the context. This is not considered an error: everything
// computed up to that point is kept and can be reported.

func (proc *Processor) Process(ctx context.Context, directories []string) (err error) {
	if err = proc.CheckDirectories(directories); err != nil {
		return err
	}

	defer func() { proc.tracker.finish(err != nil || ctx.Err() != nil) }()
	proc.tracker.setStage(StageScan)
	files, err := proc.findVideoFiles(ctx, directories)

	if err != nil || ctx.Err() != nil {
		return err
	}

	proc.tracker.setStage(StageFrames)
	proc.generateFrames(ctx, files)

	if ctx.Err() != nil {
		return nil
	}

	proc.tracker.setStage(StageCompare)
	proc.compareFrames(ctx)
	return nil
}

func (proc *Processor) CheckDirectories(directories []string) error {
	if len(directories) < 1 {
		return errors.New("no directories passed")
	}

	for _, dir := range directories {
		info, err := os.Stat(dir)

		if err != nil || !info.IsDir() {
			return fmt.Errorf("not a proper directory: '%s'", dir)
		}
	}

	return nil
}

// Name of the image file with the frame

func (proc *Processor) FrameFile(frameID int) string {
	return proc.state.GetFrameFile(frameID)
}

// Human-readable description of processing parameters

type Settings struct {
	Matcher        string
	Threshold      string
	Grouping       string
	StateDirectory string
	Workers        string
}

func (proc *Processor) Settings() Settings {
	settings := Settings{
		Matcher:        "built in",
		Threshold:      fmt.Sprintf("%.2f", proc.SimilarityThreshold),
		StateDirectory: proc.stateDirectory,
		Workers:        strconv.Itoa(proc.numWorkers),
	}

	if proc.ExternalComparisonTool != "" {
		settings.Matcher = proc.ExternalComparisonTool
	}

	switch proc.ClusteringMethod {
	case match.None:
		settings.Grouping = "none"
	case match.Strict:
		settings.Grouping = "strict"
	case match.Loose:
		settings.Grouping = "union"
	}

	return settings
}

// Finish working with the state: compact it if requested and close it.

func (proc *Processor) CompactAndClose(compact bool) {
	if compact {
		var compaction util.CompactionStats
		proc.state.Compact(&compaction)
		proc.stats.Update(func(stats *util.Stats) { stats.Compaction = compaction })
	}

	proc.state.Close()
}

func (proc *Processor) Unmatch(files []string) error {
	if len(files) < 2 {
		proc.logger.Fatal("Unmatching requires a list of files")
	}

	failed := false
	numFiles := len(files)

	for ii := 1; ii < numFiles; ii++ { // ii = 0 is meaningless because of the inner loop
		frameID1, found := proc.state.GetFileID(files[ii])

		if !found {
			proc.logger.Errorf("File '%s' is unknown", files[ii])
			failed = true
			continue
		}

		for jj := range ii {
			frameID2, found := proc.state.GetFileID(files[jj])

			if !found {
				proc.logger.Errorf("File '%s' is unknown", files[jj])
				failed = true
				continue
			}

			proc.markFalsePositive(frameID1, frameID2)
		}
	}

	if failed {
		return errors.New("Failed to unmatch files")
	}

	return nil
}

// Mark files specified as false positive vs all other files in the state.
func (proc *Processor) UnmatchAll(files []string) error {
	if len(files) < 1 {
		proc.logger.Fatal("Unmatching requires at least one file")
	}

	failed := false

	// Get all file IDs in the state
	allFileIDs := make(map[int]bool)

	// Collect all files that are going to be marked as false positives
	targetFiles := make(map[int]string)

	for _, file := range files {
		frameID, found := proc.state.GetFileID(file)

		if !found {
			proc.logger.Errorf("File '%s' is unknown", file)
			failed = true
			continue
		}

		targetFiles[frameID] = file
	}

	if failed {
		return errors.New("Failed to unmatch files: some files not found")
	}

	// For each file in the state, scan it to get all frameIDs
	proc.state.ScanFiles(func(id int, path string) bool {
		allFileIDs[id] = true
		return true
	})

	// Mark each target file as false positive with all other files
	for targetID := range targetFiles {
		for otherID := range allFileIDs {
			// Skip self-comparison
			if targetID == otherID {
				continue
			}

			proc.markFalsePositive(targetID, otherID)
		}
	}

	return nil
}

// Mark a pair as not a match, keeping its score (if known) for --ignore_false_positives.
// A pair that was never compared gets 0, which means "unknown" for a false positive.
func (proc *Processor) markFalsePositive(frameID1, frameID2 int) {
	score, _, found := proc.state.GetComparisonScore(frameID1, frameID2)

	if !found {
		score = 0
	}

	proc.state.SetComparisonScore(frameID1, frameID2, score, true)
}

// Peek functionality

func (proc *Processor) Peek(args []string) error {
	if len(args) < 1 {
		proc.logger.Fatal("Bad peek syntax")
	}

	if len(args) == 2 && args[0] == "file" {
		/*if id, err := strconv.Atoi(args[1]); err == nil {
			filename, found := proc.state.GetVideoFile(id)

			if !found {
				proc.logger.Fatalf("File with ID %d is unknown", id)
			}

			fmt.Printf("%d  =>  '%s'\n", id, filename)
		} else { */
		filename := args[1]
		id, found := proc.state.GetFileID(filename)

		if !found {
			proc.logger.Fatalf("File '%s' is unknown", filename)
		}

		fmt.Printf("'%s'  =>  %d\n", filename, id)
		// }
	} else if len(args) == 3 && args[0] == "score" {
		var id1, id2 int
		var err error

		if id1, err = strconv.Atoi(args[1]); err != nil {
			id1 = -1
		}

		if id2, err = strconv.Atoi(args[2]); err != nil {
			id2 = -1
		}

		if id1 >= 0 && id2 >= 0 {
			score, falsePositive, found := proc.state.GetComparisonScore(id1, id2)

			if !found {
				proc.logger.Fatalf("Score for %d / %d not found", id1, id2)
			}

			fmt.Printf("%d %d  => %.4f  %v\n", id1, id2, score, falsePositive)
		} else if id1 < 0 && id2 < 0 {
			id1, found := proc.state.GetFileID(args[1])

			if !found {
				proc.logger.Fatalf("File '%s' is unknown", args[1])
			}

			id2, found := proc.state.GetFileID(args[2])

			if !found {
				proc.logger.Fatalf("File '%s' is unknown", args[2])
			}

			score, falsePositive, found := proc.state.GetComparisonScore(id1, id2)

			if !found {
				proc.logger.Fatalf("Score for %d / %d not found", id1, id2)
			}

			fmt.Printf("%d %d  => %.4f  %v\n", id1, id2, score, falsePositive)
		} else {
			proc.logger.Fatal("Arguments should be both either files or IDs")
		}

	} else {
		proc.logger.Fatal("Bad peek syntax")
	}

	return nil
}

// Dump the state

func (proc *Processor) DumpState() error {
	var writer *bufio.Writer

	if proc.OutputWriter != nil {
		writer = proc.OutputWriter
	} else {
		writer = bufio.NewWriter(os.Stdout)
	}

	defer writer.Flush()
	return proc.state.Dump(writer)
}

// Find all video files in given directories. Files reachable via more than one directory are only listed once.

func (proc *Processor) findVideoFiles(ctx context.Context, directories []string) ([]string, error) {
	var files []string
	seen := make(map[string]bool)

	for idx, dir := range directories {
		proc.stats.Update(func(stats *util.Stats) {
			stats.Folders = append(stats.Folders, util.FolderCount{Path: dir})
		})

		err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}

			if ctx.Err() != nil {
				return filepath.SkipAll
			}

			if info.IsDir() || !proc.isEligibleFile(path) {
				return nil
			}

			if proc.UseAbsolutePaths {
				if path, err = normalizePath(path); err != nil {
					return err
				}
			}

			if seen[path] {
				return nil
			}

			seen[path] = true
			files = append(files, path)
			proc.stats.Update(func(stats *util.Stats) {
				stats.NumFilesToProcess++
				stats.Folders[idx].NumFiles++
			})
			return nil
		})

		if err != nil {
			return nil, fmt.Errorf("failed to traverse directory '%s': %w", dir, err)
		}
	}

	return files, nil
}
