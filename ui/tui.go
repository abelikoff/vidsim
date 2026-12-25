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
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/abelikoff/vidsim/v3/processor"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type Options struct {
	Directories []string
	Version     string
	ReportFile  string // where to save the report; empty if it goes to standard output upon exit
	Viewer      string // custom command for viewing frames
	Player      string // custom command for playing videos
	Problems    *processor.ProblemCollector
	Output      *os.File // terminal to draw on
}

type screen int

const (
	screenProgress screen = iota
	screenReview
	screenProblems
	screenHelp
	screenFiles // full names of the files in the selected group
)

const refreshInterval = 200 * time.Millisecond
const statusDuration = 5 * time.Second // how long the progress screen shows the status

type tickMsg time.Time

type processedMsg struct{ err error }

type groupsMsg struct {
	groups   []processor.Group
	revision int
	took     time.Duration
}

type savedMsg struct {
	revision int
	err      error
	asked    bool // whether the user asked for it
}

type openedMsg struct {
	what string
	err  error
}

type fileInfo struct {
	size     int64
	modified time.Time
	exists   bool
}

type model struct {
	cancel    context.CancelFunc
	processed chan error // receives the outcome of processing
	proc      *processor.Processor
	options   Options
	style     styles
	tempDir   string

	width, height int
	screen        screen
	previous      screen // to go back to from problems, help and files
	progress      processor.Progress
	finished      bool // processing is over, one way or another
	stopping      bool
	err           error

	groups          []processor.Group // ordered by filename
	recent          []processor.Group // the same groups, the latest ones first
	groupsRevision  int
	groupsPending   bool
	groupsNotSooner time.Time
	selectedGroup   int
	selectedFile    int
	files           map[string]fileInfo

	problemsTop   int
	filesTop      int  // first line shown in the file list
	savedRevision int  // revision of the last saved report (-1 if there was none)
	saving        bool // a report is being saved
	quitting      bool // quit as soon as the report is saved
	status        string
	statusIsError bool
	statusTime    time.Time // the progress screen shows the status only for a while

	samples    []rateSample
	speeds     []float64 // new comparisons per second, one value per second
	lastSecond rateSample
}

type rateSample struct {
	elapsed   time.Duration
	done      int
	newlyDone int
}

// Process directories showing the full-screen UI until the user quits.
//
// Returns the revision of matches in the last saved report (-1 if none was saved).

func Run(ctx context.Context, proc *processor.Processor, options Options) (int, error) {
	tempDir, err := os.MkdirTemp("", "vidsim-view")

	if err != nil {
		return -1, err
	}

	defer os.RemoveAll(tempDir)
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	renderer := lipgloss.NewRenderer(options.Output)
	initial := &model{
		cancel: cancel, processed: make(chan error, 1), proc: proc, options: options, tempDir: tempDir,
		style: makeStyles(renderer), files: make(map[string]fileInfo),
		savedRevision: -1, groupsRevision: -1, width: 80, height: 24,
	}
	program := tea.NewProgram(initial, tea.WithAltScreen(), tea.WithOutput(options.Output), tea.WithoutSignalHandler())

	// Upon a termination signal stop gracefully, so that the report is still generated

	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-ctx.Done():
			program.Send(tea.KeyMsg{Type: tea.KeyCtrlC})
		case <-finished:
		}
	}()

	go func() {
		initial.processed <- proc.Process(workCtx, options.Directories)
		close(initial.processed)
	}()

	_, err = program.Run()

	if err != nil { // the UI has failed, e.g. because the terminal is gone
		cancel()

		for range initial.processed { // wait for processing to stop
		}

		return initial.savedRevision, fmt.Errorf("terminal UI failed: %w", err)
	}

	return initial.savedRevision, initial.err
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(tick(), func() tea.Msg {
		return processedMsg{err: <-m.processed}
	})
}

func tick() tea.Cmd {
	return tea.Tick(refreshInterval, func(now time.Time) tea.Msg { return tickMsg(now) })
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height

	case tickMsg:
		m.refresh()
		return m, tea.Batch(tick(), m.updateGroups())

	case processedMsg:
		m.finished = true
		m.err = msg.err
		m.refresh()

		if msg.err != nil || m.stopping {
			return m, tea.Quit
		}

		if m.screen == screenProgress {
			m.screen = screenReview
		}

		// Don't wait for the user to quit: they might not be around

		return m, tea.Batch(m.updateGroups(), m.saveReport(false))

	case groupsMsg:
		m.groupsPending = false
		m.groupsRevision = msg.revision
		m.groupsNotSooner = time.Now().Add(max(500*time.Millisecond, 10*msg.took))
		m.setGroups(msg.groups)

	case savedMsg:
		m.saving = false

		if msg.err != nil {
			m.fail(fmt.Sprintf("Failed to save the report: %s", msg.err))
		} else {
			m.savedRevision = msg.revision

			if msg.asked {
				m.note("Report saved to " + m.options.ReportFile)
			}
		}

		if m.quitting {
			return m, tea.Quit
		}

	case openedMsg:
		if msg.err != nil {
			m.fail(fmt.Sprintf("Cannot open %s: %s", msg.what, msg.err))
		} else {
			m.note("Opened " + msg.what)
		}

	case tea.KeyMsg:
		return m, m.handleKey(msg.String())
	}

	return m, nil
}

func (m *model) note(text string) {
	m.status, m.statusIsError, m.statusTime = text, false, time.Now()
}

func (m *model) fail(text string) {
	m.status, m.statusIsError, m.statusTime = text, true, time.Now()
}

// Get up to date information about the progress.

func (m *model) refresh() {
	const window = 30 * time.Second // period used to estimate the speed
	previousStage := m.progress.Stage
	m.progress = m.proc.Progress()
	stats := &m.progress.Stats

	if m.progress.Stage != previousStage && m.progress.Stage != processor.StageDone {
		m.samples, m.speeds, m.lastSecond = nil, nil, rateSample{}
	}

	if m.progress.Paused || m.finished {
		return
	}

	sample := rateSample{elapsed: m.progress.Elapsed, done: stats.NumComparisonsMade, newlyDone: stats.NumNewComparisons()}

	if m.progress.Stage == processor.StageFrames {
		sample.done = stats.NumFramesProcessed
	}

	m.samples = append(m.samples, sample)

	for len(m.samples) > 2 && sample.elapsed-m.samples[0].elapsed > window {
		m.samples = m.samples[1:]
	}

	if len(m.samples) == 1 {
		m.lastSecond = sample
	} else if passed := sample.elapsed - m.lastSecond.elapsed; passed >= time.Second {
		m.speeds = append(m.speeds, float64(sample.newlyDone-m.lastSecond.newlyDone)/passed.Seconds())
		m.lastSecond = sample

		if len(m.speeds) > 200 {
			m.speeds = m.speeds[1:]
		}
	}
}

// Estimate remaining time based on the recent speed.

func (m *model) timeLeft(remaining int) (time.Duration, bool) {
	const minPeriod = 3 * time.Second

	if len(m.samples) < 2 {
		return 0, false
	}

	first, last := m.samples[0], m.samples[len(m.samples)-1]
	period, done := last.elapsed-first.elapsed, last.done-first.done

	if period < minPeriod || done <= 0 {
		return 0, false
	}

	return time.Duration(float64(period) / float64(done) * float64(remaining)), true
}

// Regroup matches if they have changed. This might take a while, so it is done in background and not too often.

func (m *model) updateGroups() tea.Cmd {
	if m.groupsPending || m.progress.Revision == m.groupsRevision || time.Now().Before(m.groupsNotSooner) {
		return nil
	}

	m.groupsPending = true
	return func() tea.Msg {
		started := time.Now()
		groups, revision := m.proc.Groups()
		return groupsMsg{groups: groups, revision: revision, took: time.Since(started)}
	}
}

// Use new groups, keeping the selection on the same file if possible.

func (m *model) setGroups(groups []processor.Group) {
	selectedID := -1
	var selectedMembers map[int]bool

	if group, found := m.currentGroup(); found {
		selectedID = group.FrameIDs[m.selectedFile]
		selectedMembers = make(map[int]bool)

		for _, frameID := range group.FrameIDs {
			selectedMembers[frameID] = true
		}
	}

	m.groups = groups
	m.recent = append([]processor.Group(nil), groups...)
	sort.SliceStable(m.recent, func(ii, jj int) bool { return m.recent[ii].Latest > m.recent[jj].Latest })

	// A file can be in more than one group: choose the one that is the most similar to the old one.
	// If there are none, stay at the same position.

	bestOverlap := 0

	for ii, group := range groups {
		overlap, position := 0, -1

		for jj, frameID := range group.FrameIDs {
			if selectedMembers[frameID] {
				overlap++
			}

			if frameID == selectedID {
				position = jj
			}
		}

		if position >= 0 {
			overlap += len(selectedMembers) // having the selected file matters the most
		}

		if overlap > bestOverlap {
			bestOverlap = overlap
			m.selectedGroup, m.selectedFile = ii, max(0, position)
		}
	}

	if bestOverlap == 0 {
		m.selectedFile = 0
	}

	m.selectedGroup = max(0, min(m.selectedGroup, len(groups)-1))
}

func (m *model) currentGroup() (processor.Group, bool) {
	if m.selectedGroup >= len(m.groups) {
		return processor.Group{}, false
	}

	return m.groups[m.selectedGroup], true
}

func (m *model) saveReport(asked bool) tea.Cmd {
	if m.options.ReportFile == "" || m.saving {
		return nil
	}

	m.saving = true
	revision := m.progress.Revision
	return func() tea.Msg {
		return savedMsg{revision: revision, err: m.proc.SaveReport(m.options.ReportFile), asked: asked}
	}
}

// Save the report with the matches found so far, at the user's request.

func (m *model) askToSave() tea.Cmd {
	switch {
	case m.options.ReportFile == "":
		m.note("The report goes to standard output when you quit")
	case m.progress.Stage < processor.StageCompare:
		m.note("Nothing to save yet: comparing hasn't started")
	case m.saving:
		m.note("Saving the report...")
	default:
		m.note("Saving the report...")
		return m.saveReport(true)
	}

	return nil
}

func (m *model) handleKey(key string) tea.Cmd {
	switch key {
	case "ctrl+c", "q":
		if key == "q" && (m.screen == screenProblems || m.screen == screenHelp || m.screen == screenFiles) {
			m.screen = m.previous
			return nil
		}

		if m.finished {
			if m.saving { // leaving now could result in an incomplete report
				m.quitting = true
				return nil
			}

			return tea.Quit
		}

		m.stopping = true
		m.cancel() // we'll quit once processing stops
		return nil

	case "?":
		m.openOverlay(screenHelp)
		return nil

	case "e":
		m.openOverlay(screenProblems)
		return nil

	case "p":
		if !m.finished && !m.stopping {
			m.proc.SetPaused(!m.progress.Paused)
			m.refresh()
		}

		return nil

	case "s", "w": // w is how it was done in version 2.7
		if m.screen == screenProgress || m.screen == screenReview {
			return m.askToSave()
		}
	}

	switch m.screen {
	case screenProgress:
		if key == "r" || key == "enter" {
			m.status = ""
			m.screen = screenReview
		}
	case screenReview:
		return m.handleReviewKey(key)
	case screenProblems:
		m.handleProblemsKey(key)
	case screenFiles:
		m.handleFilesKey(key)
	case screenHelp:
		if key == "esc" || key == "enter" {
			m.screen = m.previous
		}
	}

	return nil
}

// Show the overlay, or hide it if it is already there.

func (m *model) openOverlay(overlay screen) {
	if m.screen == overlay {
		m.screen = m.previous
		return
	}

	if m.screen == screenProgress || m.screen == screenReview {
		m.previous = m.screen
	}

	m.screen = overlay
	m.problemsTop = 0
	m.filesTop = 0
}

func (m *model) handleFilesKey(key string) {
	switch key {
	case "up", "k":
		m.filesTop--
	case "down", "j":
		m.filesTop++
	case "pgup":
		m.filesTop -= 10
	case "pgdown", " ":
		m.filesTop += 10
	case "home", "g":
		m.filesTop = 0
	case "end", "G":
		m.filesTop = len(m.fileList(m.width))
	case "esc", "enter", "l":
		m.screen = m.previous
	}

	m.filesTop = max(0, min(m.filesTop, len(m.fileList(m.width))-m.fileListHeight()))
}

func (m *model) handleProblemsKey(key string) {
	switch key {
	case "up", "k":
		m.problemsTop--
	case "down", "j":
		m.problemsTop++
	case "pgup":
		m.problemsTop -= 10
	case "pgdown", " ":
		m.problemsTop += 10
	case "esc", "enter":
		m.screen = m.previous
	}

	m.problemsTop = max(0, min(m.problemsTop, len(m.options.Problems.Problems())-1))
}

func (m *model) handleReviewKey(key string) tea.Cmd {
	move := func(offset int) {
		m.status = ""
		m.selectedGroup = max(0, min(m.selectedGroup+offset, len(m.groups)-1))
		m.selectedFile = 0
	}

	switch key {
	case "up", "k":
		move(-1)
	case "down", "j":
		move(1)
	case "pgup":
		move(-10)
	case "pgdown":
		move(10)
	case "home", "g":
		move(-len(m.groups))
	case "end", "G":
		move(len(m.groups))
	case "r", "esc":
		m.status = ""
		m.screen = screenProgress
		return nil
	case "u":
		if !m.proc.UndoMark() {
			m.note("Nothing to undo")
			return nil
		}

		m.note("Restored the last match you marked")
		return m.regroup()
	}

	group, found := m.currentGroup()

	if !found {
		return nil
	}

	switch key {
	case "tab", "right":
		m.selectedFile = (m.selectedFile + 1) % len(group.Files)
	case "shift+tab", "left":
		m.selectedFile = (m.selectedFile + len(group.Files) - 1) % len(group.Files)
	case "l":
		m.openOverlay(screenFiles)
	case "v", "enter":
		m.note("Opening frames...")
		return m.viewFrames(group)
	case "o":
		m.note("Opening videos...")
		return func() tea.Msg {
			return openedMsg{what: plural(len(group.Files), "video"),
				err: openFiles(m.options.Player, knownPlayers, absolutePaths(group.Files))}
		}
	case "x":
		if m.proc.MarkFile(group, group.FrameIDs[m.selectedFile]) > 0 {
			m.note(fmt.Sprintf("%s is not a match any more (u to undo)",
				clean(filepath.Base(group.Files[m.selectedFile]))))
			return m.regroup()
		}
	case "X":
		if m.proc.MarkGroup(group) > 0 {
			m.note(fmt.Sprintf("These %d videos are not a match any more (u to undo)", len(group.Files)))
			return m.regroup()
		}
	}

	return nil
}

// Update groups right after the user has changed them.

func (m *model) regroup() tea.Cmd {
	m.groupsNotSooner = time.Time{}
	m.refresh()
	return m.updateGroups()
}

func (m *model) viewFrames(group processor.Group) tea.Cmd {
	return func() tea.Msg {
		frames := make([]string, len(group.FrameIDs))

		for ii, frameID := range group.FrameIDs {
			frames[ii] = m.proc.FrameFile(frameID)
		}

		result := openedMsg{what: plural(len(frames), "frame")}
		frames, result.err = linkFrames(m.tempDir, frames, group.Files)

		if result.err == nil {
			result.err = openFiles(m.options.Viewer, knownViewers, frames)
		}

		return result
	}
}

// Absolute paths can't be mistaken for command line options.

func absolutePaths(files []string) []string {
	paths := make([]string, len(files))

	for ii, file := range files {
		if path, err := filepath.Abs(file); err == nil {
			paths[ii] = path
		} else {
			paths[ii] = file
		}
	}

	return paths
}

func (m *model) fileInfo(file string) fileInfo {
	info, found := m.files[file]

	if !found {
		if stat, err := os.Stat(file); err == nil {
			info = fileInfo{size: stat.Size(), modified: stat.ModTime(), exists: true}
		}

		m.files[file] = info
	}

	return info
}

func (m *model) View() string {
	var lines []string

	switch m.screen {
	case screenProgress:
		lines = m.progressView()
	case screenReview:
		lines = m.reviewView()
	case screenProblems:
		lines = m.problemsView()
	case screenHelp:
		lines = m.helpView()
	case screenFiles:
		lines = m.filesView()
	}

	// Never exceed the terminal, otherwise its contents would be garbled

	bodyHeight := max(1, m.height-1)

	if len(lines) > bodyHeight {
		lines = lines[:bodyHeight]
	}

	for len(lines) < bodyHeight {
		lines = append(lines, "")
	}

	// The progress screen has no room of its own for the status: it borrows the last line for a while

	if m.screen == screenProgress && m.status != "" && time.Since(m.statusTime) < statusDuration {
		if m.statusIsError {
			lines[bodyHeight-1] = m.style.alert.Render(clean(m.status))
		} else {
			lines[bodyHeight-1] = m.status
		}
	}

	lines = append(lines, m.footer())

	for ii, line := range lines {
		lines[ii] = fit(line, m.width)
	}

	return strings.Join(lines, "\n")
}
