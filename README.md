# vidsim - find similar/duplicate videos in your collection

`vidsim` is a tool that scans a set of video files and identifies videos that are "similar." Since frame-by-frame video comparison is prohibitively slow and doesn't scale well for large collections, this tool takes a pragmatic approach, in that it extracts a single frame from erach video and compares those frames. While this is not as reliable, it works well on typical personal video collections (i.e. not requiring months to run).

![vidsim in action](screenshot.png)



## Installation

```sh
go install github.com/abelikoff/vidsim/v3@latest
```

> [!NOTE]
> Each major version has its own module path. `go install github.com/abelikoff/vidsim@latest` stays on 1.16.4 and `.../vidsim/v2@latest` stays on 2.x; use the command above to get version 3.

> [!NOTE] > `vidsim` uses `ffmpeg` tool for frame generation, so make sure the latter is installed as well.

## Operation

The `vidsim` command supports multiple actions described below.

### Find similar videos

In its basic form, `vidsim` scans specified directories and compares all video files, producting a JSON report for all files considered "similar:"

```sh
vidsim process <dir1> <dir2> ...
```

While processing data, `vidsim` cahces the computed artifacts, using cached values in future re-runs. By default state is kept in `.vidsim` directory. One can customize the name with `-d` option:

```sh
vidsim -d .my.cache.dir process <dir1> <dir2> ...
```

### Full-screen UI

When run in a terminal, `vidsim process` shows a full-screen UI with the progress and the groups of similar videos found so far. The JSON report is saved to the file specified with `-o`, or to `vidsim-report.json` in the current directory, **replacing the existing file**. If standard output is redirected, the report goes there when you quit.

You can review similar videos as soon as they are found (press `r`) or once processing is over:

| Key             | Action                                                                    |
| --------------- | ------------------------------------------------------------------------- |
| `↑` `↓`         | Choose a group                                                            |
| `Tab` `←` `→`   | Choose a video in the group                                               |
| `v`             | View frames of all videos in the group in an image viewer                 |
| `o`             | Play all videos in the group in a video player                            |
| `l`             | List the full names of all videos in the group                            |
| `x`             | Mark the chosen video as a false positive match for the rest of the group |
| `X`             | Mark all videos in the group as false positive matches                    |
| `u`             | Undo the last marking                                                     |
| `s`             | Save the report with the matches found so far (also while comparing)      |
| `p`             | Pause or resume processing                                                |
| `e`             | Show problems, e.g. files that could not be read                          |
| `q`             | Stop processing or quit                                                   |

Image viewer and video player are picked automatically. Use `--viewer` and `--player` options to choose others, e.g. `--viewer "feh --scale-down"`. The command gets all files of the group as arguments.

When output is not a terminal, or when `-q`, `-v`, or `--debug` is used, `vidsim` writes simple progress lines to the standard error instead. Use `--ui plain` or `--ui full` to choose explicitly.

### Stopping early

Processing can be stopped at any time with `q` or `Ctrl-C`. The report is then generated for the matches found so far (unless comparing has not started yet, in which case an existing report is left alone). Running the same command again continues from where it stopped.

### Summary

At the end `vidsim` prints a summary and a logarithmic chart with the distribution of comparison scores, which helps choosing the similarity threshold.

## Controlling frame generation

By default `vidsim` calls `ffmpeg` to extract a single image frame from each video file. This behavior can be cusomized by specifying another external program or script via `-G` option. Such program is passed 3 command line arguments:

- A video file to extract the frame from.
- Name of the output frame file.
- A time offset (in format _MM:SS_) at which to extract.

Upon normal completion terminate the program should exit with code 0.

## Controlling the matching logic

By default `vidsim` uses a built-in structural image similarity matcher (`imgsim`) that aligns and compares multi-scale locally contrast-normalized contour and orientation maps. It produces continuous similarity scores between `0` and `1` and is resilient to lighting changes, monochrome/night-vision conversions, contrast inversions, resolution differences, and moderate camera zoom, pan/crop, and rotation. See [PERFORMANCE.md](PERFORMANCE.md) for architecture details, benchmarks, and `GOAMD64=v3` build/tuning notes.

### Using external program for comparison

One can instead use any external program of choice by passing it to `vidsim` using `--comparison_tool` (or `-C`) option. The program is expected to adhere to the following protocol:

- Take two image files as command line parameters.
- Upon normal completion terminate with exit code 0.
- The result of the program execution is a comparison score which the program should output to `stdout`.
- The score is a floating point number between `0` and `1`, where `0` means that the two images don't match at all and `1` means that they match fully.

## Controlling matching logic

### Similarity threshold

Both internal logic and external comparison programs return a _comparison score_ for a pair of images which is a floating point value between `0` (images don't match at all) and `1` (images match fully). Similarity threshold is the lowest score value at which two images are considered a match. By default it is `0.4` (calibrated for the built-in structural matcher) and can be customized via `--similarity_threshold` (or `-T`) option.

## Match grouping logic

When `vidsim` computes pairwise matches of files, it can group matching videos based on different heuristics. This is controlled by `--clustering_mode` (or `-m`) parameter. Currently, `vidsim` offers 3 different heuristics:

- **Strict matching** (`-m strict`) - files are grouped as long as they all match in a pairwise fashion (this is the default behavior).

- **Weak matching** (`-m union`) - assuming match property is transitive, files are groups as long as there is a transitive match between any two files (in other words, as long as `A ^ B, B ^ C, C ^ D` and so on, where `^` denotes the match property)

- **No clustering** (`-m none`) - No grouping happens (each matching pair is reported separately).

### Handling false positives

Since the comparison logic is imprecise, the will inevitably false positive matches: videos identified as similar, which are not. Running the tool repeatedly and revisiting those false positives again and again is annoying and distracting. To address this, `vidsim` allows marking pairs of videos as false positive matches, so that when it runs next time, this pair of videos will not be reported as a match. Naturally, this is only supported with caching on.

To mark a set of video files as pairwise false positives, use the `unmatch` command:

```sh
vidsim -d .my.cache.dir unmatch <video_file1> <video_file2> ...
```

Videos can also be marked in the full-screen UI's review mode (`x` and `X`).

To see marked pairs again, as if they were never marked, pass `--ignore_false_positives`. The marks themselves stay in place for later runs. Older versions did not keep the score of a marked pair, so this option compares such pairs again.

## State management

### Multiple runs with different image comparison parameters

One can do multiple runs using different parameters or tools governing image comparison. To save and use comparison scores for such runs side by side, one can use a "prefix" which is stored along with comparison scores via `--score_prefix` (or `-p`) option, for example:

```bash
# First run with default threshold:
vidsim -d .my.cache.dir process --score_prefix run1 <dir1> <dir2> ...

# Second run with a custom external comparison tool:
vidsim -d .my.cache.dir process --score_prefix run2 -C ./my_matcher <dir1> <dir2> ...
```

Comparison scores for both runs will be stored in the state without intermixing with each other.

### Compacting the state

State can be compacted, removing data for files that no longer exist, by passing `--compact` option:

```sh
vidsim -d .my.cache.dir process --compact mydir
```

### Exploring the state

The `peek` command allows extracting different data from the state:

```sh
vidsim -d .my.state.dir peek file <filename>                  - show file ID for the file
vidsim -d .my.state.dir peek score <filename> <filename>      - show match score for 2 files
vidsim -d .my.state.dir peek score <id> <id>                  - show match score for 2 files (represented by IDs)
```

### Dumping the state

You can dump the accumulated state (frame information, comparison scores):

```sh
vidsim -d .my.cache.dir dump
```

### Considerations about filenames

By default `vidsim` saves filenames using relative (to the top directories specified) paths. This has two implications:

- When operating on files (e.g. marking false positives), paths have to be specified precisely using that convention.
- When compacting the state, the command should be run _in the same directory where `process` command was run_, otherwise `vidsim` will not find the files listed in the state and will think those files have been deleted (it does have a sanity check agains mass deletion however).

Alternatively, one can specify a `--abs_paths` option to make `vidsim` store absolute paths. This takes more space but it avoids the problem above.
