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

//go:build !unix

package processor

import (
	"os/exec"
	"time"
)

func isolateCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = time.Second
}
