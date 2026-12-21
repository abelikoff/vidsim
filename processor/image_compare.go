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
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/vitali-fedulov/images4"
)

const (
	ScoreSimilar   float32 = 1 // score to assign for similar images
	ScoreDifferent float32 = 0 // score to assign for different images
)

func (proc *Processor) compareImageFiles(ctx context.Context, imageFile1 string, imageFile2 string) (float32, error) {
	if proc.ExternalComparisonTool == "" {
		return proc.compareImageFilesUsingInternal(imageFile1, imageFile2)
	} else {
		return proc.compareImageFilesUsingExternal(ctx, imageFile1, imageFile2)
	}
}

// iconCache keeps the icon of every frame compared so far, so each frame file is
// decoded once per run rather than once per pair. An icon takes under 1 KB.
type iconCache struct {
	mutex   sync.Mutex
	entries map[string]*iconEntry
}

type iconEntry struct {
	once sync.Once // workers asking for the same frame wait for a single decode
	icon images4.IconT
	err  error
}

func (cache *iconCache) get(imageFile string) (images4.IconT, error) {
	cache.mutex.Lock()

	if cache.entries == nil {
		cache.entries = make(map[string]*iconEntry)
	}

	entry := cache.entries[imageFile]

	if entry == nil {
		entry = new(iconEntry)
		cache.entries[imageFile] = entry
	}

	cache.mutex.Unlock()

	entry.once.Do(func() {
		img, err := images4.Open(imageFile)

		if err != nil {
			entry.err = fmt.Errorf("failed to open image file %s: %w", imageFile, err)
			return
		}

		// Icons are compact hash-like image representations.
		entry.icon = images4.Icon(img)
	})

	return entry.icon, entry.err
}

func (cache *iconCache) clear() {
	cache.mutex.Lock()
	cache.entries = nil
	cache.mutex.Unlock()
}

func (proc *Processor) compareImageFilesUsingInternal(imageFile1 string, imageFile2 string) (float32, error) {
	icon1, err := proc.icons.get(imageFile1)

	if err != nil {
		return 0, err
	}

	icon2, err := proc.icons.get(imageFile2)

	if err != nil {
		return 0, err
	}

	if images4.CustomSimilar(icon1, icon2,
		images4.CustomCoefficients{Y: proc.ChrTolerance, Cb: proc.ChrTolerance, Cr: proc.ChrTolerance, Prop: proc.PropTolerance}) {
		proc.logger.Debugf("SIMILAR: %s and %s", imageFile1, imageFile2)
		return ScoreSimilar, nil
	}

	return ScoreDifferent, nil
}

func (proc *Processor) compareImageFilesUsingExternal(ctx context.Context, imageFile1 string, imageFile2 string) (float32, error) {

	cmd := exec.CommandContext(ctx, proc.ExternalComparisonTool, imageFile1, imageFile2)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	isolateCommand(cmd)
	err := cmd.Run()

	if err != nil {
		return 0, fmt.Errorf("failed to run %s: %w", proc.ExternalComparisonTool, err)
	}

	output := strings.TrimSpace(outBuf.String())
	floatValue, err := strconv.ParseFloat(output, 32)

	if err != nil || !(floatValue >= 0 && floatValue <= 1) { // this form also rejects NaN
		return 0, fmt.Errorf("bad comparison score '%s' from %s", output, proc.ExternalComparisonTool)
	}

	return float32(floatValue), nil
}
