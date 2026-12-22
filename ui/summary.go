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
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/abelikoff/vidsim/v2/processor"
	"github.com/abelikoff/vidsim/v2/util"
	"github.com/charmbracelet/lipgloss"
)

// Results of the run to be shown upon exit

type Summary struct {
	Progress  processor.Progress
	NumGroups int
	Threshold float32
	Report    string // name of the file the report was saved to (if any)
	Graded    bool   // whether the comparison tool can produce scores between 0 and 1
}

func PrintSummary(output io.Writer, summary Summary) {
	style := makeStyles(lipgloss.NewRenderer(output))
	stats := &summary.Progress.Stats
	compared := stats.NumTotalComparisons > 0

	if summary.Progress.Stopped {
		if compared {
			fmt.Fprintln(output, style.alert.Render(fmt.Sprintf("Stopped after comparing %s of the pairs.",
				percentage(stats.NumComparisonsMade, stats.NumTotalComparisons))),
				"Run the same command to continue.")
		} else {
			fmt.Fprintln(output, style.alert.Render("Stopped before comparing began."),
				"Run the same command to continue.")
		}
	}

	if compared || !summary.Progress.Stopped {
		if summary.NumGroups == 0 {
			fmt.Fprintln(output, style.bright.Render("No similar videos found"))
		} else {
			fmt.Fprintln(output, style.match.Render(plural(summary.NumGroups, "group")+" of similar videos"))
		}
	}

	if summary.Report != "" {
		fmt.Fprintf(output, "Report saved to %s\n", summary.Report)
	}

	fmt.Fprintln(output)
	row := func(name string, value int, note string) {
		line := fmt.Sprintf("%-20s %13s", name, count(value))

		if note != "" {
			line += "   " + style.dim.Render(note)
		}

		fmt.Fprintln(output, line)
	}

	row("Videos", stats.NumFilesToProcess, "")
	row("Frames extracted", stats.NumFramesProcessed-len(stats.FailedFiles),
		count(stats.NumFilesToProcess-stats.NumFramesToGenerate)+" from cache")

	if compared {
		row("Pairs compared", stats.NumComparisonsMade, fmt.Sprintf("%s new (%s)",
			count(stats.NumNewComparisons()), percentage(stats.NumNewComparisons(), stats.NumComparisonsMade)))
		row("Similar pairs", stats.NumMatches, "")
		marked := ""

		if stats.NumMarked > 0 {
			marked = count(stats.NumMarked) + " in this run"
		}

		row("Marked not a match", stats.NumFalsePositives, marked)

		if stats.NumErrors > 0 {
			row("Failed to compare", stats.NumErrors, "")
		}
	}

	fmt.Fprintf(output, "%-20s %13s\n", "Time", clock(summary.Progress.Elapsed))

	if compaction := &stats.Compaction; compaction.Compacted {
		fmt.Fprintln(output)
		deleted := func(name string, fraction util.Fraction) {
			row(name, fraction.PartValue, fmt.Sprintf("%d%%", fraction.IntPercentage()))
		}
		deleted("Frames deleted", compaction.FrameRecords)
		deleted("Scores deleted", compaction.ScoreRecords)
		deleted("Images deleted", compaction.FrameFiles)
	}

	if len(stats.FailedFiles) > 0 {
		const maxShown = 10
		fmt.Fprintln(output)
		fmt.Fprintln(output, style.alert.Render(plural(len(stats.FailedFiles), "video")+
			" left out because no frame could be read"))

		for ii, file := range stats.FailedFiles {
			if ii == maxShown {
				fmt.Fprintf(output, "  and %s more\n", count(len(stats.FailedFiles)-maxShown))
				break
			}

			fmt.Fprintf(output, "  %s\n", clean(file))
		}
	}

	if stats.Scores.Total() > 0 {
		fmt.Fprintln(output)

		for _, line := range scoreChart(&stats.Scores, summary.Threshold, summary.Graded, style) {
			fmt.Fprintln(output, line)
		}
	}
}

func percentage(part, whole int) string {
	if whole <= 0 {
		return "0%"
	}

	percent := float64(part) / float64(whole) * 100

	switch {
	case part > 0 && percent < 1:
		return "<1%"
	case part < whole && percent > 99:
		return "99%"
	default:
		return fmt.Sprintf("%.0f%%", percent)
	}
}

// Bar chart with the distribution of comparison scores.
//
// A typical run has a handful of matches and millions of mismatches, so bars are drawn on
// a logarithmic scale: otherwise the interesting part would not be visible at all.

func scoreChart(hist *util.ScoreHistogram, threshold float32, graded bool, style styles) []string {
	const barWidth = 40
	largest := 0

	for _, value := range hist.Bins {
		largest = max(largest, value)
	}

	bar := func(value int) string {
		if value <= 0 {
			return ""
		}

		length := barWidth

		if largest > 1 {
			// a value of 1 still gets a visible bar
			length = 1 + int(math.Round(float64(barWidth-1)*math.Log(float64(value))/math.Log(float64(largest))))
		}

		return strings.Repeat("█", length)
	}
	line := func(label string, value int, isMatch bool) string {
		barStyle := style.cached

		if isMatch {
			barStyle = style.match
		}

		text := count(value)

		if value > 0 {
			text = barStyle.Render(bar(value)) + " " + text
		}

		return fmt.Sprintf("%-11s %s", label, text)
	}

	lines := []string{style.bright.Render("Match scores") + "  " +
		style.dim.Render("pairs per score, logarithmic scale")}

	// The built-in matcher only gives yes or no answers

	if !graded && !hist.Graded {
		return append(lines,
			line("0 different", hist.Bins[0], false),
			line("1 similar", hist.Bins[util.NumScoreBins-1], true),
			style.dim.Render("The built-in matcher only scores 0 or 1. Use -C for a tool with finer scores."))
	}

	thresholdShown := false

	for ii := util.NumScoreBins - 1; ii >= 0; ii-- {
		lower := float32(ii) / util.NumScoreBins
		isMatch := lower >= threshold-1e-5

		// the threshold may well be in the middle of the interval, which then goes below the line

		if !isMatch && !thresholdShown {
			lines = append(lines, style.dim.Render(fmt.Sprintf("----------- threshold %.2f", threshold)))
			thresholdShown = true
		}

		lines = append(lines, line(fmt.Sprintf("%.1f - %.1f", lower, lower+0.1), hist.Bins[ii], isMatch))
	}

	return lines
}
