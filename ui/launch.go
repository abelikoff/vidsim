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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Image viewers that can show several files at once, in the order of preference.

var knownViewers = [][]string{
	{"feh"}, {"nsxiv"}, {"sxiv"}, {"imv"}, {"qimgv"}, {"geeqie"}, {"gwenview"}, {"loupe"}, {"eog"},
	{"ristretto"}, {"gthumb"},
}

// Video players, in the order of preference.

var knownPlayers = [][]string{{"mpv", "--force-window"}, {"vlc"}, {"celluloid"}, {"totem"}}

// Programs that open files in whatever application the user has configured.
// The second value tells whether the program accepts several files at once.

func systemOpener() ([]string, bool) {
	switch runtime.GOOS {
	case "darwin":
		return []string{"open"}, true
	case "windows":
		return []string{"explorer"}, false
	default:
		return []string{"xdg-open"}, false
	}
}

// Commands to run in order to open given files.
//
// A custom command always gets all files at once.

func openCommands(custom string, known [][]string, files []string,
	lookPath func(string) (string, error)) ([][]string, error) {
	if fields := strings.Fields(custom); len(fields) > 0 {
		if _, err := lookPath(fields[0]); err != nil {
			return nil, fmt.Errorf("cannot find '%s'", fields[0])
		}

		return [][]string{append(fields, files...)}, nil
	}

	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		for _, command := range known {
			if _, err := lookPath(command[0]); err == nil {
				return [][]string{append(append([]string(nil), command...), files...)}, nil
			}
		}
	}

	opener, acceptsMany := systemOpener()

	if _, err := lookPath(opener[0]); err != nil {
		return nil, errors.New("no suitable program found")
	}

	if acceptsMany {
		return [][]string{append(opener, files...)}, nil
	}

	var commands [][]string

	for _, file := range files {
		commands = append(commands, append(append([]string(nil), opener...), file))
	}

	return commands, nil
}

// Start a program and leave it running. Only reports failures that happen right away.

func launch(command []string) error {
	const startupTime = 700 * time.Millisecond
	var stderr bytes.Buffer
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stderr = &stderr
	detachCommand(cmd)

	if err := cmd.Start(); err != nil {
		return err
	}

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	select {
	case err := <-exited:
		var exitError *exec.ExitError

		if errors.As(err, &exitError) {
			if message := strings.TrimSpace(stderr.String()); message != "" {
				lines := strings.Split(message, "\n")
				return fmt.Errorf("%s: %s", command[0], lines[len(lines)-1])
			}

			return fmt.Errorf("%s exited with code %d", command[0], exitError.ExitCode())
		}

		return err
	case <-time.After(startupTime):
		return nil
	}
}

func openFiles(custom string, known [][]string, files []string) error {
	if custom == "" && !hasDisplay() {
		return errors.New("no graphical display available")
	}

	commands, err := openCommands(custom, known, files, exec.LookPath)

	if err != nil {
		return err
	}

	for _, command := range commands {
		if err := launch(command); err != nil {
			return err
		}
	}

	return nil
}

func hasDisplay() bool {
	switch runtime.GOOS {
	case "darwin", "windows":
		return true
	default:
		return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	}
}

// Frame images have meaningless names (e.g. frame000042.jpg). Create links to them that are
// named after the videos, so that the viewer shows which video each frame belongs to.

func linkFrames(directory string, frames []string, videos []string) ([]string, error) {
	groupDirectory, err := os.MkdirTemp(directory, "group")

	if err != nil {
		return nil, err
	}

	links := make([]string, len(frames))

	for ii, frame := range frames {
		target, err := filepath.Abs(frame)

		if err != nil {
			return nil, err
		}

		links[ii] = filepath.Join(groupDirectory, fmt.Sprintf("%02d %s.jpg", ii+1, filepath.Base(videos[ii])))

		if err = os.Symlink(target, links[ii]); err != nil { // e.g. not permitted or the name is too long
			links[ii] = target
		}
	}

	return links, nil
}
