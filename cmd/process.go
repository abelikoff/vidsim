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

package cmd

import (
	"runtime"

	"github.com/abelikoff/vidsim/v3/match"
	"github.com/abelikoff/vidsim/v3/processor"
	"github.com/spf13/cobra"
)

var clusteringMode *string        // Clustering mode
var externalFramegenPgm *string   // External program for frame generation
var externalComparisonPgm *string // External program for image comparison
var similarityThreshold *float32  // Custom similarity threshold
var useAbsolutePaths *bool        // Whether to store filenames with absolute paths
var ignoreFalsePositives *bool    // Tread false positives as matches
var compactState *bool            // Flag to drive state compaction
var uiMode *string                // User interface to use
var viewerCommand *string         // Command to view frames with
var playerCommand *string         // Command to play videos with

// processCmd represents the process command
var processCmd = &cobra.Command{
	Use:   "process",
	Short: "Scan video files and report similar ones.",
	Long: `This command makes vidsim scan all video files in specified directories and reports those
it consideres similar. The report is output in JSON format.

When run in a terminal, it shows a full-screen UI, which displays the progress and allows reviewing
similar videos. In this case the report is saved to a file (` + defaultReportFile + ` unless specified otherwise).

Processing can be stopped at any time: the report is then generated for the matches found so far.
`,
	Run: func(cmd *cobra.Command, args []string) {
		logger := MakeLogger()
		nWorkers := *numWorkers

		if nWorkers <= 0 {
			nWorkers = runtime.NumCPU()
		}

		logger.Infof("Running with %d parallel workers", nWorkers)

		proc := processor.MakeProcessor(nWorkers, *stateDirectory, *scorePrefix, logger)
		proc.UseAbsolutePaths = *useAbsolutePaths
		proc.IgnoreFalsePositives = *ignoreFalsePositives
		proc.ExternalFramegenTool = *externalFramegenPgm
		proc.ExternalComparisonTool = *externalComparisonPgm
		proc.CompactState = *compactState
		proc.DebugMode = *debugMode

		switch *clusteringMode {
		case "none":
			proc.ClusteringMethod = match.None

		case "union":
			proc.ClusteringMethod = match.Loose

		case "strict":
			proc.ClusteringMethod = match.Strict

		default:
			logger.Fatalf("Unknown clustering mode: %s", *clusteringMode)
		}

		if *similarityThreshold < 0 || *similarityThreshold > 1 {
			logger.Fatalf("Bad similarity threshold: %f", *similarityThreshold)
		}

		proc.SimilarityThreshold = *similarityThreshold

		err := proc.SetExclusionPattern(*excludePattern)

		if err != nil {
			logger.Fatalf("Failed to set exclusion pattern: %v", err)
		}

		err = proc.SetExclusionPatternFile(*excludePatternFile)

		if err != nil {
			logger.Fatalf("Failed to read exclusion patterns: %v", err)
		}

		if err = proc.CheckDirectories(args); err != nil {
			logger.Fatal(err)
		}

		if err = runProcessing(proc, args, logger); err != nil {
			logger.Fatal(err)
		}
	},
}

func init() {
	rootCmd.AddCommand(processCmd)

	clusteringMode = processCmd.Flags().StringP("clustering_mode", "m", "strict",
		"Clustering mode (none, union, strict [default])")
	externalFramegenPgm = processCmd.Flags().StringP("framegen_tool", "G", "",
		"External frame generation tool")
	externalComparisonPgm = processCmd.Flags().StringP("comparison_tool", "C", "",
		"External image comparison tool")
	similarityThreshold = processCmd.Flags().Float32P("similarity_threshold", "T", processor.DefaultSimilarityThreshold,
		"Lowest similarity score for images to be considered a match")
	useAbsolutePaths = processCmd.Flags().BoolP("abs_paths", "",
		false, "Store filenames with absolute paths")
	compactState = processCmd.Flags().BoolP("compact", "",
		false, "Compact state after processing")
	ignoreFalsePositives = processCmd.Flags().BoolP("ignore_false_positives", "",
		false, "Treat false positives as matches")
	uiMode = processCmd.Flags().StringP("ui", "", "auto",
		"User interface: full (full-screen), plain (progress lines), or auto (full in a terminal)")
	viewerCommand = processCmd.Flags().StringP("viewer", "", "",
		"Command to view frames of similar videos with (chosen automatically by default)")
	playerCommand = processCmd.Flags().StringP("player", "", "",
		"Command to play similar videos with (chosen automatically by default)")
}
