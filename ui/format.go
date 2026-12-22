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
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/dustin/go-humanize"
)

// Styles adapt to light and dark terminals, and are dropped when NO_COLOR is set.

type styles struct {
	plain, bright, dim, accent, match, alert, cached, selected lipgloss.Style
}

func makeStyles(renderer *lipgloss.Renderer) styles {
	color := func(light, dark string) lipgloss.Style {
		return renderer.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: light, Dark: dark})
	}

	return styles{
		plain:    renderer.NewStyle(),
		bright:   renderer.NewStyle().Bold(true),
		dim:      color("#5a6474", "#8a94a6"),
		accent:   color("#1f5fbf", "#7fb2ff"),
		match:    color("#8a5a00", "#f4c95d").Bold(true),
		alert:    color("#b3261e", "#ff8f80"),
		cached:   color("#8fb0e6", "#3f5f94"),
		selected: renderer.NewStyle().Bold(true).Reverse(true),
	}
}

func count(value int) string {
	return humanize.Comma(int64(value))
}

// Number followed by a noun in the right form

func plural(value int, noun string) string {
	if value == 1 {
		return "1 " + noun
	}

	return count(value) + " " + noun + "s"
}

func clock(duration time.Duration) string {
	seconds := int(duration.Seconds())

	if seconds >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}

	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

// Approximate duration, e.g. "3 min 30 s"

func roughly(duration time.Duration) string {
	switch {
	case duration < 10*time.Second:
		return "a few seconds"
	case duration < time.Minute:
		return fmt.Sprintf("%d s", int(duration.Seconds())/5*5)
	case duration < 10*time.Minute:
		seconds := int(duration.Seconds()) / 10 * 10

		if seconds%60 == 0 {
			return fmt.Sprintf("%d min", seconds/60)
		}

		return fmt.Sprintf("%d min %d s", seconds/60, seconds%60)
	case duration < time.Hour:
		return fmt.Sprintf("%d min", int(duration.Minutes()))
	case duration < 48*time.Hour:
		return fmt.Sprintf("%d h %d min", int(duration.Hours()), int(duration.Minutes())%60)
	default:
		return fmt.Sprintf("%d days", int(duration.Hours()/24))
	}
}

// File names can contain anything, including line breaks and terminal control sequences.

func clean(text string) string {
	return strings.Map(func(char rune) rune {
		if char < ' ' || (char >= 0x7f && char < 0xa0) {
			return '?'
		}

		return char
	}, text)
}

// Shorten a path keeping its end, which is the most telling part.

func fitPath(path string, width int) string {
	path = clean(path)

	if excess := ansi.StringWidth(path) - width; excess > 0 && width > 1 {
		return ansi.TruncateLeft(path, excess+1, "…")
	}

	return path
}

// Split a path into lines of at most the given width, breaking after a "/" where it can.

func wrapPath(path string, width int) []string {
	path = clean(path)
	var lines []string

	for ansi.StringWidth(path) > width && width > 0 {
		line := ansi.Truncate(path, width, "")

		// Break after the last slash, unless that leaves the line mostly empty

		if slash := strings.LastIndex(line, "/"); slash >= 0 && ansi.StringWidth(line[:slash+1]) > width/2 {
			line = line[:slash+1]
		}

		lines = append(lines, line)
		path = path[len(line):]
	}

	return append(lines, path)
}

// Make text occupy exactly the given number of cells.

func fit(text string, width int) string {
	if width <= 0 {
		return ""
	}

	text = ansi.Truncate(text, width, "…")
	return text + strings.Repeat(" ", max(0, width-ansi.StringWidth(text)))
}

func fitRight(text string, width int) string {
	return strings.Repeat(" ", max(0, width-ansi.StringWidth(text))) + text
}

// Put two pieces of text at the opposite ends of the line. The left one gets shortened if necessary.

func spread(left, right string, width int) string {
	rightWidth := ansi.StringWidth(right)

	if rightWidth+1 >= width {
		return fit(left, width)
	}

	return fit(left, width-rightWidth-1) + " " + right
}

// Place blocks of lines next to each other.

func columns(left []string, leftWidth int, gap int, right []string) []string {
	lines := make([]string, max(len(left), len(right)))

	for ii := range lines {
		var leftLine, rightLine string

		if ii < len(left) {
			leftLine = left[ii]
		}

		if ii < len(right) {
			rightLine = right[ii]
		}

		lines[ii] = fit(leftLine, leftWidth) + strings.Repeat(" ", gap) + rightLine
	}

	return lines
}
