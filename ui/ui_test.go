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
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/abelikoff/vidsim/v2/processor"
	"github.com/abelikoff/vidsim/v2/util"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func TestFit(t *testing.T) {
	cases := []struct {
		text     string
		width    int
		expected string
	}{{"abc", 5, "abc  "}, {"abcdef", 4, "abc…"}, {"abc", 0, ""}, {"日本語", 5, "日本…"}}

	for _, tc := range cases {
		if got := fit(tc.text, tc.width); got != tc.expected {
			t.Errorf("fit(%q, %d) = %q, expected %q", tc.text, tc.width, got, tc.expected)
		}
	}

	if got := fitPath("some/long/path/file.mp4", 10); got != "…/file.mp4" || ansi.StringWidth(got) != 10 {
		t.Errorf("fitPath: %q", got)
	}

	if got := clean("a\x1b[31mb\nc"); got != "a?[31mb?c" {
		t.Errorf("clean: %q", got)
	}
}

func TestDurations(t *testing.T) {
	cases := map[time.Duration]string{
		4 * time.Second: "a few seconds", 47 * time.Second: "45 s", 206 * time.Second: "3 min 20 s",
		2 * time.Minute: "2 min", 25 * time.Minute: "25 min", 90 * time.Minute: "1 h 30 min", 72 * time.Hour: "3 days",
	}

	for duration, expected := range cases {
		if got := roughly(duration); got != expected {
			t.Errorf("roughly(%v) = %q, expected %q", duration, got, expected)
		}
	}
}

func chartLines(hist util.ScoreHistogram, graded bool) []string {
	style := makeStyles(lipgloss.NewRenderer(new(bytes.Buffer)))
	return scoreChart(&hist, 0.7, graded, style)
}

func TestScoreChart(t *testing.T) {
	var hist util.ScoreHistogram
	hist.Bins = [util.NumScoreBins]int{1000000, 0, 0, 0, 0, 0, 1000, 0, 0, 1}
	lines := chartLines(hist, true)

	if len(lines) != 12 {
		t.Fatalf("unexpected chart:\n%s", strings.Join(lines, "\n"))
	}

	bars := func(line string) int { return strings.Count(line, "█") }

	if bars(lines[1]) != 1 || !strings.HasSuffix(lines[1], " 1") {
		t.Errorf("a single match has to be visible: %q", lines[1])
	}

	if !strings.Contains(lines[4], "threshold 0.70") {
		t.Errorf("threshold is in the wrong place:\n%s", strings.Join(lines, "\n"))
	}

	if bars(lines[11]) != 40 || bars(lines[5]) <= 10 || bars(lines[5]) >= 30 || bars(lines[2]) != 0 {
		t.Errorf("unexpected bars:\n%s", strings.Join(lines, "\n"))
	}

	// Built-in matcher

	hist.Bins[6] = 0

	if lines = chartLines(hist, false); len(lines) != 4 || !strings.HasPrefix(lines[2], "1 similar") {
		t.Errorf("unexpected chart:\n%s", strings.Join(lines, "\n"))
	}
}

func TestOpenCommands(t *testing.T) {
	files := []string{"a b.jpg", "c.jpg"}
	installed := func(names ...string) func(string) (string, error) {
		return func(program string) (string, error) {
			for _, name := range names {
				if name == program {
					return "/bin/" + name, nil
				}
			}

			return "", errors.New("not found")
		}
	}

	commands, err := openCommands("myviewer --all", knownViewers, files, installed("myviewer"))

	if expected := [][]string{{"myviewer", "--all", "a b.jpg", "c.jpg"}}; err != nil || !reflect.DeepEqual(commands, expected) {
		t.Errorf("custom command: %v, %v", commands, err)
	}

	if _, err = openCommands("missing", knownViewers, files, installed("feh")); err == nil {
		t.Error("missing custom command was accepted")
	}

	opener, _ := systemOpener()

	if opener[0] != "xdg-open" {
		return
	}

	commands, _ = openCommands("", knownViewers, files, installed("eog", "nsxiv"))

	if expected := [][]string{{"nsxiv", "a b.jpg", "c.jpg"}}; !reflect.DeepEqual(commands, expected) {
		t.Errorf("known viewer: %v", commands)
	}

	commands, _ = openCommands("", knownViewers, files, installed("xdg-open"))

	if expected := [][]string{{"xdg-open", "a b.jpg"}, {"xdg-open", "c.jpg"}}; !reflect.DeepEqual(commands, expected) {
		t.Errorf("system opener: %v", commands)
	}
}

// Rendering must fill the terminal exactly, whatever its size is.

func TestViewSize(t *testing.T) {
	group := processor.Group{FrameIDs: []int{1, 2}, Files: []string{"dir/first \x1b.mp4", "other/" + strings.Repeat("long", 40) + ".mp4"}}
	problems := new(processor.ProblemCollector)

	for _, size := range [][2]int{{200, 60}, {120, 36}, {100, 30}, {80, 24}, {40, 10}, {10, 3}, {1, 1}} {
		for _, shown := range []screen{screenReview, screenProblems, screenHelp} {
			for _, groups := range [][]processor.Group{nil, {group}} {
				m := &model{style: makeStyles(lipgloss.NewRenderer(new(bytes.Buffer))), width: size[0], height: size[1],
					screen: shown, files: make(map[string]fileInfo), options: Options{Problems: problems, Directories: []string{"dir"}}}
				m.setGroups(groups)
				lines := strings.Split(m.View(), "\n")

				if len(lines) != max(2, size[1]) {
					t.Errorf("%v, screen %d: %d lines", size, shown, len(lines))
				}

				for _, line := range lines {
					if ansi.StringWidth(line) != size[0] {
						t.Errorf("%v, screen %d: bad line %q", size, shown, line)
					}
				}
			}
		}
	}
}

func TestSelectionIsKept(t *testing.T) {
	makeGroup := func(ids ...int) processor.Group {
		return processor.Group{FrameIDs: ids, Files: make([]string, len(ids))}
	}
	m := &model{}
	m.setGroups([]processor.Group{makeGroup(1, 2), makeGroup(3, 4, 5)})
	m.selectedGroup, m.selectedFile = 1, 2
	m.setGroups([]processor.Group{makeGroup(1, 2), makeGroup(8, 9), makeGroup(3, 5)})

	if m.selectedGroup != 2 || m.selectedFile != 1 {
		t.Errorf("selection has moved to %d, %d", m.selectedGroup, m.selectedFile)
	}

	m.setGroups([]processor.Group{makeGroup(1, 2)})

	if m.selectedGroup != 0 || m.selectedFile != 0 {
		t.Errorf("selection has moved to %d, %d", m.selectedGroup, m.selectedFile)
	}

	m.setGroups(nil)

	if _, found := m.currentGroup(); found {
		t.Error("nothing is supposed to be selected")
	}
}
