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
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Write the JSON report about the groups found so far.
//
// Nothing is written when there are no groups.

func (proc *Processor) WriteReport(output io.Writer) error {
	groups, _ := proc.Groups()

	if len(groups) == 0 {
		return nil
	}

	writer := bufio.NewWriter(output)
	fmt.Fprint(writer, "[")
	bucketsep := "\n  "

	for ii, group := range groups {
		fmt.Fprintf(writer, "%s{\n    \"bucket\": %d,\n    \"files\": [\n", bucketsep, ii+1)
		bucketsep = ",\n  "

		for jj, videoFile := range group.Files {
			filesep := ","

			if jj == len(group.Files)-1 {
				filesep = ""
			}

			fmt.Fprintf(writer, "      %s%s\n", quoteJSON(videoFile), filesep)
		}

		fmt.Fprint(writer, "    ]\n  }")
	}

	fmt.Fprint(writer, "\n]\n")
	return writer.Flush()
}

// Write the report to a file, replacing the file if it exists.

func (proc *Processor) SaveReport(filename string) error {
	file, err := os.Create(filename)

	if err != nil {
		return err
	}

	if err = proc.WriteReport(file); err != nil {
		file.Close()
		return err
	}

	return file.Close()
}

func quoteJSON(text string) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false) // keep characters like '&' in filenames readable

	if err := encoder.Encode(text); err != nil {
		return `""` // cannot happen for strings
	}

	return string(bytes.TrimSpace(buffer.Bytes()))
}
