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
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/abelikoff/vidsim/v2/processor"
	"github.com/abelikoff/vidsim/v2/ui"
	"github.com/sirupsen/logrus"
	"golang.org/x/term"
)

// Name of the report file when the full-screen UI is used and no other destination is specified
const defaultReportFile = "vidsim-report.json"

// Exit code used when plain-mode processing was interrupted (same as shells use for Ctrl-C)
const interruptedExitCode = 130

// Choose the terminal to show the full-screen UI on. Returns nil if plain output has to be used.
//
// When standard output is redirected, it only receives the report and the UI uses standard error.

func chooseTerminal() (*os.File, error) {
	var terminal *os.File

	if term.IsTerminal(int(os.Stdin.Fd())) && os.Getenv("TERM") != "dumb" {
		if term.IsTerminal(int(os.Stdout.Fd())) {
			terminal = os.Stdout
		} else if term.IsTerminal(int(os.Stderr.Fd())) {
			terminal = os.Stderr
		}
	}

	switch *uiMode {
	case "plain":
		return nil, nil
	case "full":
		if terminal == nil {
			return nil, errors.New("full-screen UI requires a terminal")
		}

		return terminal, nil
	case "auto":
		if *quietMode || *verboseMode || *debugMode { // these are all about the text output
			return nil, nil
		}

		return terminal, nil
	default:
		return nil, fmt.Errorf("unknown UI mode: %s", *uiMode)
	}
}

// Do all the processing and present the results.

func runProcessing(proc *processor.Processor, directories []string, logger *logrus.Logger) error {
	terminal, err := chooseTerminal()

	if err != nil {
		return err
	}

	// When interrupted, stop gracefully and still generate the report

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stopSignals()
	reportFile := *outputFile
	savedRevision := -1

	if terminal != nil {
		if reportFile == "" && terminal == os.Stdout {
			reportFile = defaultReportFile
		}

		problems := new(processor.ProblemCollector)
		logger.AddHook(problems)
		logger.SetOutput(io.Discard) // messages would ruin the screen
		savedRevision, err = ui.Run(ctx, proc, ui.Options{
			Directories: directories,
			Version:     VersionString,
			ReportFile:  reportFile,
			Viewer:      *viewerCommand,
			Player:      *playerCommand,
			Problems:    problems,
			Output:      terminal,
		})
		logger.SetOutput(os.Stderr)
	} else {
		err = ui.RunPlain(ctx, proc, directories, os.Stderr, *quietMode)
	}

	stopSignals() // let the user interrupt what is left the hard way
	progress := proc.Progress()

	if err != nil && progress.Stats.NumTotalComparisons == 0 {
		proc.CompactAndClose(false)
		return err
	}

	// Don't replace an existing report if we were stopped before there was anything to report

	haveResults := progress.Stage >= processor.StageCompare

	if haveResults {
		var reportErr error

		if reportFile == "" {
			reportErr = proc.WriteReport(os.Stdout)
		} else if savedRevision != progress.Revision {
			reportErr = proc.SaveReport(reportFile)
		}

		if reportErr != nil {
			reportFile = ""
			err = errors.Join(err, fmt.Errorf("failed to write the report: %w", reportErr))
		}
	} else {
		reportFile = ""
	}

	groups, _ := proc.Groups()

	if *compactState && !progress.Stopped {
		fmt.Fprintln(os.Stderr, "Compacting the state...")
	}

	proc.CompactAndClose(*compactState && !progress.Stopped)
	progress = proc.Progress()

	if statsErr := progress.Stats.Validate(); haveResults && statsErr != nil {
		logger.Errorf("inconsistent statistics: %s", statsErr)
	}

	// Keep the summary away from the report

	summaryOutput := os.Stdout

	if reportFile == "" {
		summaryOutput = os.Stderr
	}

	fmt.Fprintln(summaryOutput)
	ui.PrintSummary(summaryOutput, ui.Summary{
		Progress:  progress,
		NumGroups: len(groups),
		Threshold: proc.SimilarityThreshold,
		Report:    reportFile,
		Graded:    proc.ExternalComparisonTool != "",
	})

	if err == nil && terminal == nil && progress.Stopped {
		os.Exit(interruptedExitCode) // let the calling script know
	}

	return err
}
