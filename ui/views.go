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
	"path/filepath"
	"strings"
	"time"

	"github.com/abelikoff/vidsim/v2/processor"
	"github.com/dustin/go-humanize"
)

const wideLayout = 100 // minimal terminal width for the two-column layout

func (m *model) header() []string {
	names := make([]string, len(m.options.Directories))

	for ii, dir := range m.options.Directories {
		names[ii] = clean(dir)
	}

	progress := &m.progress
	stats := &progress.Stats
	title := m.style.bright.Render("vidsim") + " " + m.style.dim.Render(m.options.Version+"  "+strings.Join(names, "  "))
	elapsed := clock(progress.Elapsed) + " elapsed"

	if m.finished {
		elapsed = "finished in " + clock(progress.Elapsed)
	}

	stages := []struct {
		name   string
		result string
	}{
		{"Scan", plural(stats.NumFilesToProcess, "video")},
		{"Frames", count(stats.NumFilesToProcess-len(stats.FailedFiles)) + " ready"},
		{"Compare", plural(stats.NumTotalComparisons, "pair")},
		{"Review", ""},
	}
	var parts []string

	for ii, stage := range stages {
		label := fmt.Sprintf("%d %s", ii+1, stage.name)

		switch {
		case ii == int(progress.Stage):
			parts = append(parts, m.style.selected.Render(" "+label+" "))
		case ii < int(progress.Stage) && m.width >= wideLayout:
			parts = append(parts, m.style.dim.Render(label)+" "+stage.result)
		default:
			parts = append(parts, m.style.dim.Render(label))
		}
	}

	lines := []string{spread(title, m.style.dim.Render(elapsed), m.width), ""}

	if m.height >= 20 {
		lines = append(lines, strings.Join(parts, "   "), "")
	}

	return lines
}

func (m *model) heading(title, note string, width int) []string {
	return []string{spread(title, note, width), m.style.dim.Render(strings.Repeat("─", max(0, width)))}
}

// A part of the progress bar

type barSegment struct {
	value int
	char  string
	style func(...string) string
}

func (m *model) bar(total int, segments []barSegment) string {
	var line strings.Builder
	used, value := 0, 0

	for _, segment := range segments {
		value += segment.value
		end := 0

		if total > 0 {
			end = min(m.width, int(float64(value)/float64(total)*float64(m.width)))
		}

		if end > used {
			line.WriteString(segment.style(strings.Repeat(segment.char, end-used)))
			used = end
		}
	}

	line.WriteString(m.style.dim.Render(strings.Repeat("░", max(0, m.width-used))))
	return line.String()
}

func (m *model) progressView() []string {
	lines := m.header()

	switch m.progress.Stage {
	case processor.StageScan:
		lines = append(lines, m.style.bright.Render("Looking for videos"), "")
		return append(lines, m.foldersTable(min(m.width, 80))...)
	case processor.StageFrames:
		return append(lines, m.framesView(m.height-1-len(lines))...)
	default:
		return append(lines, m.compareView(m.height-1-len(lines))...)
	}
}

func (m *model) foldersTable(width int) []string {
	lines := m.heading(m.style.bright.Render("Folders"), "", width)

	for _, folder := range m.progress.Stats.Folders {
		value := count(folder.NumFiles)
		lines = append(lines, spread(fitPath(folder.Path, width-len(value)-2), value, width))
	}

	return lines
}

// Tell how much time is left (or why it is not known).

func (m *model) timeNote(remaining int) string {
	if m.stopping {
		return "stopping..."
	}

	if m.progress.Paused {
		return m.style.match.Render("paused")
	}

	if m.finished {
		return ""
	}

	if left, known := m.timeLeft(remaining); known {
		return "about " + m.style.bright.Render(roughly(left)) + " left"
	}

	return ""
}

func (m *model) framesView(height int) []string {
	stats := &m.progress.Stats
	lines := []string{
		spread(m.style.bright.Render(fmt.Sprintf("%s of %s new frames extracted",
			count(stats.NumFramesProcessed), count(stats.NumFramesToGenerate))),
			m.timeNote(stats.NumFramesToGenerate-stats.NumFramesProcessed), m.width),
		m.bar(stats.NumFramesToGenerate, []barSegment{{stats.NumFramesProcessed, "█", m.style.accent.Render}}),
		m.style.dim.Render(fmt.Sprintf("The other %s already have a frame in the cache.",
			plural(stats.NumFilesToProcess-stats.NumFramesToGenerate, "video"))),
		"",
	}
	height -= len(lines)
	leftWidth := m.width

	if m.width >= wideLayout {
		leftWidth = m.width * 6 / 10
	}

	const offsetWidth, timeWidth = 10, 9
	fileWidth := leftWidth - 4 - offsetWidth - timeWidth
	workers := m.heading(m.style.bright.Render("Workers"), "", leftWidth)
	workers = append(workers, m.style.dim.Render(fit("#", 4)+fit("Video", fileWidth)+
		fit("Frame at", offsetWidth)+fitRight("Running", timeWidth)))

	for ii, worker := range m.progress.Workers {
		number := m.style.dim.Render(fit(fmt.Sprint(ii+1), 4))

		if worker.File == "" {
			workers = append(workers, number+m.style.dim.Render("idle"))
			continue
		}

		running := time.Since(worker.Started)
		offset, elapsed := m.style.plain, m.style.plain

		if worker.Offset != "00:10" { // had to fall back to an earlier frame
			offset = m.style.match
		}

		if running > 10*time.Second {
			elapsed = m.style.match
		}

		workers = append(workers, number+fit(fitPath(worker.File, fileWidth-1), fileWidth)+
			offset.Render(fit(worker.Offset, offsetWidth))+
			elapsed.Render(fitRight(fmt.Sprintf("%.1f s", running.Seconds()), timeWidth)))
	}

	if len(workers) > height && height > 1 {
		hidden := len(workers) - height + 1
		workers = append(workers[:height-1], m.style.dim.Render(fmt.Sprintf("%d more workers", hidden)))
	}

	if m.width < wideLayout {
		return append(lines, workers...)
	}

	const gap = 4
	rightWidth := m.width - leftWidth - gap
	right := m.foldersTable(rightWidth)

	if failed := stats.FailedFiles; len(failed) > 0 {
		right = append(right, "")
		right = append(right, m.heading(m.style.alert.Render(plural(len(failed), "video")+" without a readable frame"), "", rightWidth)...)
		available := max(1, height-len(right)-2)

		for _, file := range failed[max(0, len(failed)-available):] {
			right = append(right, fitPath(file, rightWidth))
		}

		right = append(right, "", m.style.dim.Render("These are left out of the comparison."))
	}

	return append(lines, columns(workers, leftWidth, gap, right)...)
}

func (m *model) compareView(height int) []string {
	stats := &m.progress.Stats
	remaining := stats.NumTotalComparisons - stats.NumComparisonsMade
	legend := fmt.Sprintf("%s %s already in cache   %s %s newly compared   %s %s to go",
		m.style.cached.Render("▓"), count(stats.NumCacheHits),
		m.style.accent.Render("█"), count(stats.NumNewComparisons()),
		m.style.dim.Render("░"), count(remaining))

	if m.width < wideLayout {
		legend = fmt.Sprintf("%s cached, %s new", count(stats.NumCacheHits), count(stats.NumNewComparisons()))
	}

	speed := ""

	if len(m.speeds) > 0 && !m.finished {
		recent := m.speeds[max(0, len(m.speeds)-5):]
		total := 0.0

		for _, value := range recent {
			total += value
		}

		speed = count(int(total/float64(len(recent)))) + " new pairs/s"
	}

	legendNote := ""

	if m.width < wideLayout {
		legendNote = m.style.dim.Render(speed)
	}

	lines := []string{
		spread(m.style.bright.Render(fmt.Sprintf("%s of %s compared",
			percentage(stats.NumComparisonsMade, stats.NumTotalComparisons), plural(stats.NumTotalComparisons, "pair"))),
			m.timeNote(remaining), m.width),
		m.bar(stats.NumTotalComparisons, []barSegment{
			{stats.NumCacheHits, "▓", m.style.cached.Render},
			{stats.NumNewComparisons(), "█", m.style.accent.Render},
		}),
		spread(m.style.dim.Render(legend), legendNote, m.width),
		"",
	}
	height -= len(lines)
	leftWidth := m.width

	if m.width >= wideLayout {
		leftWidth = m.width * 6 / 10
	}

	title := plural(len(m.groups), "group") + " of similar videos"

	if !m.finished {
		title += " so far"
	}

	groups := m.heading(m.style.match.Render(title), m.style.dim.Render("newest first"), leftWidth)
	const filesWidth = 7
	nameWidth := (leftWidth - filesWidth) * 6 / 10

	if len(m.recent) > 0 {
		groups = append(groups, m.style.dim.Render(fit("Files", filesWidth)+fit("First file", nameWidth)+"Also in"))
	}

	for _, group := range m.recent {
		if len(groups) >= height {
			break
		}

		groups = append(groups, m.style.match.Render(fit(fmt.Sprint(len(group.Files)), filesWidth))+
			fit(fitPath(group.Files[0], nameWidth-2), nameWidth)+
			m.style.dim.Render(fit(otherFolders(group), leftWidth-filesWidth-nameWidth)))
	}

	if m.width < wideLayout {
		return append(lines, groups...)
	}

	const gap = 4
	rightWidth := m.width - leftWidth - gap
	right := m.heading(m.style.bright.Render("Speed"), speed, rightWidth)
	right = append(right, sparkline(m.speeds, rightWidth, 3, m.style.accent.Render)...)
	right = append(right, "")
	right = append(right, m.heading(m.style.bright.Render("Results"), "", rightWidth)...)
	right = append(right,
		spread(m.style.match.Render("Similar pairs"), m.style.match.Render(count(stats.NumMatches)), rightWidth),
		spread("Different", count(stats.NumMismatches), rightWidth),
		spread("Marked not a match", count(stats.NumFalsePositives), rightWidth))

	if stats.NumErrors > 0 {
		right = append(right, spread(m.style.alert.Render("Failed to compare"),
			m.style.alert.Render(count(stats.NumErrors)), rightWidth))
	}

	setting := func(name, value string) string {
		return spread(m.style.dim.Render(name), fitPath(value, rightWidth-len(name)-2), rightWidth)
	}
	settings := m.proc.Settings()
	right = append(right, "")
	right = append(right, m.heading(m.style.bright.Render("Settings"), "", rightWidth)...)
	right = append(right, setting("Matcher", settings.Matcher), setting("Threshold", settings.Threshold),
		setting("Grouping", settings.Grouping), setting("Cache", settings.StateDirectory),
		setting("Workers", settings.Workers))
	return append(lines, columns(groups, leftWidth, gap, right)...)
}

// List folders of all files in the group but the first one.

func otherFolders(group processor.Group) string {
	var folders []string
	seen := make(map[string]bool)

	for _, file := range group.Files[1:] {
		folder := filepath.Dir(file)

		if folder == filepath.Dir(group.Files[0]) {
			folder = "same folder"
		}

		if !seen[folder] {
			seen[folder] = true
			folders = append(folders, clean(folder))
		}
	}

	return strings.Join(folders, ", ")
}

// Draw a chart of given height with the latest values.

func sparkline(values []float64, width, height int, style func(...string) string) []string {
	blocks := []rune(" ▁▂▃▄▅▆▇█")
	values = values[max(0, len(values)-width):]
	largest := 0.0

	for _, value := range values {
		largest = max(largest, value)
	}

	lines := make([]string, height)

	for row := range lines {
		var line strings.Builder

		for _, value := range values {
			level := 0

			if largest > 0 {
				level = int(value / largest * float64(height*8))
			}

			line.WriteRune(blocks[max(0, min(level-(height-1-row)*8, 8))])
		}

		lines[row] = style(line.String())
	}

	return lines
}

func (m *model) reviewView() []string {
	lines := m.header()
	height := m.height - 1 - len(lines) - 2 // leave space for the status line

	if len(m.groups) == 0 {
		text := "No similar videos found."

		if !m.finished {
			text = "No similar videos found yet."
		} else if m.groupsPending || m.progress.Revision != m.groupsRevision {
			text = "Grouping similar videos..."
		}

		return append(lines, text)
	}

	marked := ""

	if numMarked := m.progress.Stats.NumMarked; numMarked > 0 {
		marked = m.style.dim.Render(plural(numMarked, "pair") + " marked")
	}

	const gap = 3
	listWidth := m.width

	if m.width >= wideLayout {
		listWidth = m.width * 36 / 100
	}

	title := plural(len(m.groups), "group")

	if !m.finished {
		title += " so far"
	}

	list := m.heading(m.style.match.Render(title), marked, listWidth)
	details := m.groupDetails(m.width)
	listHeight := height - len(list)

	if m.width >= wideLayout {
		details = m.groupDetails(m.width - listWidth - gap)
	} else {
		// Give the details at most a half of the screen
		details = details[:min(len(details), max(4, height/2))]
		listHeight -= len(details) + 1
	}

	list = append(list, m.groupList(listWidth, max(1, listHeight))...)

	if m.width >= wideLayout {
		lines = append(lines, columns(list, listWidth, gap, details)...)
	} else {
		lines = append(append(append(lines, list...), ""), details...)
	}

	// Status goes to the line above the key hints

	statusLine := m.height - 2
	lines = lines[:min(len(lines), max(0, statusLine))]

	for len(lines) < statusLine {
		lines = append(lines, "")
	}

	if m.statusIsError {
		return append(lines, m.style.alert.Render(clean(m.status)))
	}

	return append(lines, m.status)
}

func (m *model) groupList(width, height int) []string {
	rows := height

	if len(m.groups) > height {
		rows = max(1, height-1) // for the line telling how many more there are
	}

	top := max(0, min(m.selectedGroup-rows/2, len(m.groups)-rows))
	var lines []string

	for ii := top; ii < min(len(m.groups), top+rows); ii++ {
		group := m.groups[ii]
		number := fmt.Sprintf(" %-3d", len(group.Files))
		name := fit(fitPath(group.Files[0], width-len(number)-1), width-len(number))

		if ii == m.selectedGroup {
			lines = append(lines, m.style.selected.Render(number+name))
		} else {
			lines = append(lines, m.style.match.Render(number)+name)
		}
	}

	if below := len(m.groups) - top - rows; below > 0 && len(m.groups) > height {
		lines = append(lines, m.style.dim.Render(fmt.Sprintf(" %s more below", count(below))))
	}

	return lines
}

func (m *model) groupDetails(width int) []string {
	group, found := m.currentGroup()

	if !found {
		return nil
	}

	note := fmt.Sprintf("group %s of %s", count(m.selectedGroup+1), count(len(m.groups)))

	if m.progress.Stats.Scores.Graded {
		note = fmt.Sprintf("lowest score %.2f   %s", group.MinScore, note)
	}

	const markWidth, sizeWidth, dateWidth = 5, 10, 13
	nameWidth := width - markWidth - sizeWidth - dateWidth
	lines := m.heading(m.style.bright.Render(plural(len(group.Files), "similar video")), m.style.dim.Render(note), width)
	lines = append(lines, m.style.dim.Render(fit("  #", markWidth)+fit("Video", nameWidth)+
		fitRight("Size", sizeWidth)+fitRight("Modified", dateWidth)))
	available := max(1, m.height-len(lines)-13)
	top := max(0, min(m.selectedFile-available/2, len(group.Files)-available))

	for ii := top; ii < min(len(group.Files), top+available); ii++ {
		file := group.Files[ii]
		info := m.fileInfo(file)
		size, date := "missing", ""

		if info.exists {
			size, date = humanize.Bytes(uint64(info.size)), info.modified.Format(time.DateOnly)
		}

		mark := fmt.Sprintf("  %-3d", ii+1)
		row := fit(fitPath(file, nameWidth-1), nameWidth) + fitRight(size, sizeWidth) + fitRight(date, dateWidth)

		if ii == m.selectedFile {
			mark = fmt.Sprintf("> %-3d", ii+1)
			lines = append(lines, m.style.accent.Bold(true).Render(mark+row))
		} else {
			lines = append(lines, m.style.dim.Render(mark)+row)
		}
	}

	if len(group.Files) > available {
		lines = append(lines, m.style.dim.Render(fmt.Sprintf("     showing %d-%d of %d", top+1,
			min(len(group.Files), top+available), len(group.Files))))
	}

	hint := func(key, text string) string { return m.style.bright.Render(fit(key, 5)) + text }
	return append(lines, "",
		hint("v", "view the frames of all these videos"),
		hint("o", "play all these videos"),
		hint("l", "list the full names of these videos"),
		hint("x", "the selected video doesn't belong here"),
		hint("X", "none of these videos match each other"))
}

// File list lines for the selected group: names are never shortened, long ones continue
// on the next line.

func (m *model) fileList(width int) []string {
	group, found := m.currentGroup()

	if !found {
		return nil
	}

	const markWidth = 5
	var lines []string

	for ii, file := range group.Files {
		mark := fmt.Sprintf("  %-3d", ii+1)
		style := func(text string) string { return text }

		if ii == m.selectedFile {
			mark = fmt.Sprintf("> %-3d", ii+1)
			style = func(text string) string { return m.style.accent.Bold(true).Render(text) }
		}

		if width <= markWidth+1 {
			lines = append(lines, mark+fitPath(file, width-markWidth))
			continue
		}

		for jj, part := range wrapPath(file, width-markWidth) {
			if jj > 0 {
				mark = strings.Repeat(" ", markWidth)
			}

			lines = append(lines, style(mark+part))
		}
	}

	return lines
}

// How many file list lines fit on the screen.

func (m *model) fileListHeight() int {
	return max(1, m.height-1-len(m.header())-2-1) // heading, and a line for scrolling hints
}

func (m *model) filesView() []string {
	lines := m.header()
	group, found := m.currentGroup()

	if !found {
		return append(lines, "No similar videos found yet.")
	}

	note := fmt.Sprintf("group %s of %s", count(m.selectedGroup+1), count(len(m.groups)))
	lines = append(lines, m.heading(m.style.bright.Render(plural(len(group.Files), "similar video")),
		m.style.dim.Render(note), m.width)...)
	list := m.fileList(m.width)
	height := m.fileListHeight()
	top := max(0, min(m.filesTop, len(list)-height))
	lines = append(lines, list[top:min(len(list), top+height)]...)

	if len(list) > height {
		lines = append(lines, m.style.dim.Render(fmt.Sprintf("     lines %d-%d of %d", top+1,
			min(len(list), top+height), len(list))))
	}

	return lines
}

func (m *model) problemsView() []string {
	problems := m.options.Problems.Problems()
	total := m.options.Problems.Count()
	lines := append(m.header(), m.heading(m.style.alert.Render(plural(total, "problem")), "", m.width)...)

	if len(problems) == 0 {
		return append(lines, "Everything is fine so far.")
	}

	for _, problem := range problems[min(m.problemsTop, len(problems)-1):] {
		lines = append(lines, clean(problem))
	}

	if total > len(problems) {
		lines = append(lines, m.style.dim.Render(fmt.Sprintf("and %s more", count(total-len(problems)))))
	}

	return lines
}

func (m *model) helpView() []string {
	lines := append(m.header(), m.heading(m.style.bright.Render("Keys"), "", min(m.width, 80))...)
	section := func(title string, keys ...string) {
		lines = append(lines, m.style.dim.Render(title))

		for ii := 0; ii < len(keys); ii += 2 {
			lines = append(lines, "  "+m.style.bright.Render(fit(keys[ii], 18))+keys[ii+1])
		}
	}
	section("Anywhere",
		"p", "pause or resume",
		"e", "show problems",
		"s", "save the report with the matches found so far",
		"q", "stop and save the matches found so far; quit when finished")
	section("While comparing",
		"r", "review the groups found so far")
	section("Reviewing",
		"up, down", "choose a group",
		"tab, left, right", "choose a video in the group",
		"v", "view frames of all videos in the group",
		"o", "play all videos in the group",
		"l", "list the full names of the videos in the group",
		"x", "the selected video is not a match for the others",
		"X", "none of the videos in the group match",
		"u", "undo the last x or X",
		"r", "back to progress")
	return lines
}

func (m *model) footer() string {
	var parts []string
	hint := func(key, text string) {
		parts = append(parts, m.style.bright.Render(key)+" "+text)
	}

	if m.stopping {
		return m.style.dim.Render("Stopping. Everything compared so far is kept.")
	}

	switch m.screen {
	case screenProblems, screenHelp:
		hint("esc", "back")
		return strings.Join(parts, "   ")
	case screenFiles:
		if len(m.fileList(m.width)) > m.fileListHeight() {
			hint("↑↓", "scroll")
		}

		hint("esc", "back")
		return strings.Join(parts, "   ")
	case screenReview:
		if len(m.groups) > 0 {
			hint("↑↓", "group")
			hint("tab", "video")
			hint("u", "undo")
		}

		if m.options.ReportFile != "" {
			hint("s", "save")
		}

		if !m.finished {
			hint("r", "progress")
		}
	case screenProgress:
		hint("r", "review")

		if m.options.ReportFile != "" && m.progress.Stage >= processor.StageCompare {
			hint("s", "save")
		}
	}

	if problems := m.options.Problems.Count(); problems > 0 {
		hint("e", m.style.alert.Render(plural(problems, "problem")))
	}

	if m.finished {
		hint("q", "quit")
	} else {
		if m.progress.Paused {
			hint("p", "resume")
		} else {
			hint("p", "pause")
		}

		hint("q", "stop and save")
	}

	hint("?", "help")
	return strings.Join(parts, "   ")
}
