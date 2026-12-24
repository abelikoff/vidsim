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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/abelikoff/vidsim/v2/util"
)

type fgRequest struct {
	videoFile      string
	frameID        int
	frameImageFile string
}

func (req fgRequest) String() string {
	return fmt.Sprintf("<fgRequest: '%s' -> '%s' >", req.videoFile, req.frameImageFile)
}

// Make sure every file has a frame, generating missing ones. Files for which a frame could not be
// generated are excluded from further processing.

func (proc *Processor) generateFrames(ctx context.Context, files []string) {
	var requests []fgRequest

	for _, path := range files {
		if ctx.Err() != nil {
			return
		}

		frameID, found := proc.state.AddFile(path)
		frameFile := proc.state.GetFrameFile(frameID)

		if _, err := os.Stat(frameFile); found && err == nil {
			proc.frames = append(proc.frames, frameID)
			continue
		}

		proc.logger.Debugf("file '%s' has no frame", path)
		requests = append(requests, fgRequest{frameID: frameID, videoFile: path, frameImageFile: frameFile})
	}

	proc.stats.Update(func(stats *util.Stats) { stats.NumFramesToGenerate = len(requests) })

	var wg sync.WaitGroup
	var framesMutex sync.Mutex
	requestQueue := make(chan fgRequest)

	for ii := 1; ii <= proc.numWorkers; ii++ {
		wg.Add(1)
		go proc.fgWorker(ctx, ii, requestQueue, &framesMutex, &wg)
	}

	for _, req := range requests {
		if !proc.tracker.waitIfPaused(ctx) {
			break
		}

		select {
		case requestQueue <- req:
		case <-ctx.Done():
		}
	}

	close(requestQueue)
	wg.Wait()
	proc.logger.Debugf("Done generating frames")
}

func (proc *Processor) fgWorker(ctx context.Context, workerID int, requestQueue chan fgRequest,
	framesMutex *sync.Mutex, wg *sync.WaitGroup) {
	defer wg.Done()

	for req := range requestQueue {
		err := proc.generateFrame(ctx, workerID, req.videoFile, req.frameImageFile)
		proc.tracker.setWorker(workerID, WorkerStatus{})

		if ctx.Err() != nil { // failures caused by the interruption are not real ones
			continue
		}

		if err != nil {
			proc.logger.Errorf("No readable frame: %s (%s)", req.videoFile, err)
		} else {
			framesMutex.Lock()
			proc.frames = append(proc.frames, req.frameID)
			framesMutex.Unlock()
		}

		proc.stats.Update(func(stats *util.Stats) {
			stats.NumFramesProcessed++

			if err != nil {
				stats.FailedFiles = append(stats.FailedFiles, req.videoFile)
			}
		})
	}
}

// We try to generate a frame at 10s but if it failes (e.g. video is short)
// we fall back to a frame at 3rd second

func (proc *Processor) generateFrame(ctx context.Context, workerID int, path string, frameFile string) error {
	offsets := []string{"00:10", "00:03", "00:01"}
	started := time.Now()
	var err error

	// Generate into a temporary file first, so that an interrupted run doesn't leave
	// an incomplete frame, which would then be used by subsequent runs.

	tempFile := strings.TrimSuffix(frameFile, ".jpg") + ".tmp.jpg"
	defer os.Remove(tempFile)

	for _, offset := range offsets {
		proc.tracker.setWorker(workerID, WorkerStatus{File: path, Offset: offset, Started: started})
		err = proc.generateFrameAtOffset(ctx, path, tempFile, offset)

		if err == nil {
			return os.Rename(tempFile, frameFile)
		}

		if ctx.Err() != nil {
			return err
		}

		proc.logger.Warningf("Failed to generate frame file for '%s' at offset %s", path, offset)
	}

	return err
}

// The actual frame generation logic

func (proc *Processor) generateFrameAtOffset(ctx context.Context, path string, frameFile string, offset string) error {
	proc.logger.Debugf("Generating frame at offset %s: %s -> %s", offset, path, frameFile)

	var args []string
	var program string

	if proc.ExternalFramegenTool != "" {
		program = proc.ExternalFramegenTool
		args = []string{path, frameFile, offset}
	} else {
		program = "ffmpeg"
		args = []string{
			"-loglevel",
			"quiet",
			"-y",
			"-ss",
			offset,
			"-i",
			path,
			"-frames:v",
			"1",
			"-q:v",
			"2",
			"-vf",
			"scale=iw*sar:ih,setsar=1,scale='if(gt(iw,ih),min(800,iw),-2)':'if(gt(iw,ih),-2,min(800,ih))'",
			frameFile}
	}

	// Program output is only used to explain a failure: letting it through would interfere
	// with the UI and the report.

	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Stdout = &output
	cmd.Stderr = &output
	isolateCommand(cmd)
	err := cmd.Run()

	if err != nil {
		var exitError *exec.ExitError

		if errors.As(err, &exitError) {
			if message := lastLine(output.String()); message != "" {
				return fmt.Errorf("frame generation failed: %s", message)
			}

			return fmt.Errorf("frame generation failed (%d)", exitError.ExitCode())
		}

		return fmt.Errorf("failed to run frame generator: %w", err)
	}

	if _, err = os.Stat(frameFile); err != nil {
		return errors.New("failed to generate frame file")
	}

	return nil
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func (proc *Processor) isEligibleFile(path string) bool {
	videoExtensions := map[string]bool{
		".3gp":  true,
		".asf":  true,
		".avi":  true,
		".divx": true,
		".flv":  true,
		".m2t":  true,
		".m4v":  true,
		".mkv":  true,
		".mov":  true,
		".mp4":  true,
		".mpeg": true,
		".mpg":  true,
		".ogg":  true,
		".ogv":  true,
		".rmvb": true,
		".webm": true,
		".wmv":  true,
		".xvid": true,
	}

	ext := strings.ToLower(filepath.Ext(path))

	if !videoExtensions[ext] { // not a video file
		return false
	}

	for _, rx := range proc.exclusionRxList {
		if rx.MatchString(path) {
			return false
		}
	}

	return true
}

func normalizePath(relativePath string) (string, error) {
	if relativePath == "" || filepath.IsAbs(relativePath) {
		return relativePath, nil
	}

	cwd, err := os.Getwd()

	if err != nil {
		return "", fmt.Errorf("error getting working directory: %w", err)
	}

	fullPath := filepath.Join(cwd, relativePath)

	normalizedPath, err := filepath.Abs(fullPath)

	if err != nil {
		return "", fmt.Errorf("error normalizing path: %w", err)
	}

	return normalizedPath, nil
}
