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
)

func (proc *Processor) compareImageFiles(ctx context.Context, imageFile1 string, imageFile2 string) (float32, error) {
	if proc.ExternalComparisonTool == "" {
		return proc.compareImageFilesUsingInternal(imageFile1, imageFile2)
	}
	return proc.compareImageFilesUsingExternal(ctx, imageFile1, imageFile2)
}

func (proc *Processor) compareImageFilesUsingInternal(imageFile1 string, imageFile2 string) (float32, error) {
	score, _, err := proc.matcher.CompareFiles(imageFile1, imageFile2)
	if err != nil {
		return 0, fmt.Errorf("failed to compare %s and %s: %w", imageFile1, imageFile2, err)
	}
	return float32(score), nil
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
