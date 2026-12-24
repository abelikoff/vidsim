# Performance, Tuning, and Matcher Architecture (`vidsim`)

This document covers:
1. **Building and Running `vidsim` for Maximum Performance**
2. **Performance Notes & Benchmarks vs. `imgsim-rs`**
3. **Design and Implementation of the Built-In Structural Matcher (`imgsim`)**

---

## 1. Building and Running

### Building on `amd64` (x86-64)

By default, Go compiles `amd64` binaries with `GOAMD64=v1` (baseline year-2003 SSE2—no FMA3 and no 3-operand AVX VEX instructions). Because the built-in `imgsim` matcher spends most of its CPU budget in floating-point multiply-accumulate inner loops (separable Gaussian filters, bicubic resampling, 2D FFT butterflies, and multi-channel bilinear interpolation), compiling with **`GOAMD64=v3`** is the single most impactful build flag on x86-64 hardware:

* **`GOAMD64=v3`** enables x86-64-v3 (**AVX2, FMA3, BMI1/BMI2, LZCNT/TZCNT**), supported by Intel CPUs since Haswell (2013) and AMD CPUs since Zen 1 (2017). It allows the Go compiler to emit 3-operand hardware `VFMADD*` instructions instead of `MUL + MOV + ADD` sequences and accelerates bit-reversal/leading-zero operations.
* **`GOAMD64=v4`** further enables AVX-512 instructions on supported CPUs (AMD Zen 4/5, Intel Skylake-X / Ice Lake / Sapphire Rapids and newer).

#### Native build on an `amd64` Linux/macOS host:
```bash
CGO_ENABLED=0 GOARCH=amd64 GOAMD64=v3 go build -trimpath -ldflags="-s -w" -o vidsim .
```

#### Cross-compiling a static Linux `amd64` binary from macOS/another host:
```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v3 go build -trimpath -ldflags="-s -w" -o vidsim-linux-amd64 .
```

> [!TIP]
> On Linux, you can verify `GOAMD64=v3` CPU support with:
> ```bash
> grep -m1 -E 'avx2.*fma|fma.*avx2' /proc/cpuinfo
> ```
> When building for Apple Silicon (`M1`/`M2`/`M3`/`M4`), ensure you build natively with `GOARCH=arm64` rather than an `amd64` Go toolchain running under Rosetta 2 emulation (`~1.7×–2.0×` difference).

### Running `vidsim` for Peak Performance and Reliability

```bash
# Interactive terminal UI (recommended when running directly in a terminal):
GOMEMLIMIT=8GiB ./vidsim -d /fast/local/ssd/.vidsim -o report.json process /path/to/videos

# Unattended / SSH / batch execution (avoids TUI redraw overhead):
GOMEMLIMIT=8GiB ./vidsim -d /fast/local/ssd/.vidsim -o report.json process --ui plain /path/to/videos
```

#### Operational Best Practices

1. **Use a fresh `-d` state directory when migrating from older `images4`-based `vidsim` versions:**
   * Earlier versions of `vidsim` invoked `ffmpeg -s 400x400` (squashing `16:9` and portrait videos into `400×400` squares, which breaks 1:1 pixel isotropy for rotation and cross-aspect crop matching) and stored binary `0`/`1` `images4` scores in BadgerDB.
   * Starting with a clean `-d` directory lets `vidsim` extract aspect- and SAR-normalized frames (`<= 800 px` long edge) and populate persistent `.imgsim` descriptor sidecars cleanly.
2. **Place `-d <state_dir>` on local NVMe/SSD storage:**
   * If your video collection resides on a NAS, spinning HDD array, or NFS/SMB mount, keep `-d` on a local SSD. Video files are only read once during `ffmpeg` frame extraction, whereas `-d` serves BadgerDB score transactions (`db/`) and `.imgsim` descriptor sidecar files.
3. **Leave `-C` and `-G` unset unless intentionally overriding:**
   * Leaving `-C` unset runs the built-in stateful `imgsim` engine (`32×32` cache-tiled matrix scheduling, precomputed multi-scale 2D RFFT caches, `.imgsim` disk sidecars, and `0-alloc` pooled scratch arenas).
   * Leaving `-G` unset runs the built-in `ffmpeg` JPEG extractor, which feeds directly into `imgsim`'s zero-RGB-conversion `*image.YCbCr` `.Y` luma fast path.
4. **Worker parallelism (`-P` / `--workers`):**
   * Leaving `-P` unset (`0`) defaults to `runtime.NumCPU()` (all logical CPU threads), which is optimal on machines up to 64 threads.
   * On large servers with **more than 64 logical threads** (e.g., 96-thread EPYC/Threadripper), explicitly pass **`-P 64`** (`Processor` caps worker count at `64`).
5. **Memory tuning (`GOMEMLIMIT`):**
   * `vidsim` bounds its in-memory descriptor and FFT caches (`256` full-resolution feature planes + `96` multi-scale FFT packs, peaking around `~2.5 GB` regardless of collection size). Setting `GOMEMLIMIT=8GiB` (or ~50% of available RAM) minimizes background Go GC cycles while caches warm up.
6. **Instant threshold re-tuning (`-T` / `--similarity_threshold`):**
   * Default `-T` is **`0.4`** (`0.40`). Because every continuous `[0.0, 1.0]` pairwise score is stored in BadgerDB and summarized in a logarithmic 10-bin score histogram at the end of a run, you can re-run `vidsim` with `-T 0.45` (stricter) or `-T 0.35` (more permissive) against the same `-d` directory to re-cluster in seconds with 100% cache hits.

---

## 2. Performance Notes

### Why a Naive "Stateless" Go Port Would Be Slower Than `imgsim-rs`

Before designing the stateful engine, we analyzed what happens if `imgsim-rs` is ported to Go as a naive stateless function `Compare(frame1, frame2) -> score` invoked per pair by `vidsim`'s workers:

* **What a stateless in-process port gains:**
  * Saves `~1.5–3.8 ms` of OS `fork/exec` + stdout pipe overhead per pair (`< 3%` of a `120–220 ms` comparison).
  * Eliminates severe **$O(W \times 14)$ thread oversubscription**: in 2-image CLI mode (`imgsim -q A B`), `imgsim-rs` spawns up to 14 internal worker threads per process; when `vidsim` runs $W$ parallel workers, hundreds of threads contend for the same cores and thrash L2/L3 caches.
  * Eliminates `imgsim-rs`'s `ImageMagick` (`magick`) subprocess fallback on JPEG inputs when `libgdk_pixbuf-2.0.so.0` is absent (such as on macOS or minimal Linux containers).
* **What a naive stateless pure-Go port loses:**
  * **No compiler SIMD auto-vectorization:** `imgsim-rs` compiles with `-C target-cpu=native`, enabling 8-wide AVX2+FMA3 or 4-wide ARM64 NEON auto-vectorization in LLVM across Gaussian convolutions, bicubic resampling, FFT butterflies, and bilinear warps (`~2.1×–2.7×` faster per instruction stream than scalar Go `gc`).
  * **Slower pure-Go PNG decompression:** Go's stdlib `compress/flate` is `~2.5×–3.5×` slower than C `libz`.
  * **GC allocation churn:** Allocating temporary feature maps, integral images, and FFT buffers per call churns `~45–65 MB/pair` (`> 1 GB/s` across workers), adding a `~15–25%` Go garbage-collection and page-zeroing tax.
  * **Still $O(N^2)$ redundant per-frame work:** For $N$ videos ($\frac{N(N-1)}{2}$ pairs), every frame is still decoded, resampled, and Gaussian-filtered $N - 1$ redundant times.
* **Net result of a naive stateless port:** **`~1.8× to 2.5×` slower** overall throughput than calling `imgsim-rs` externally on PNG frames.

### How the Stateful Go Architecture Turns This into a `2.5×`–`8.0×+` Speedup

To beat not only external `imgsim-rs` CLI calls (`vidsim -C`) but also **`imgsim-rs`'s own in-process multi-threaded Rust matrix mode**, the built-in Go implementation exploits five stateful and algorithmic advantages tailored to `vidsim`:

1. **$O(N^2) \to O(N)$ Image Decode, Bicubic Resampling, & Multi-Scale Filtering** (`Engine.LoadOrPrepare` with `sync.Once` per frame, persisted to `.imgsim` sidecar files in `-d`).
2. **$O(N^2) \to O(N)$ Per-Image Multi-Scale 2D Forward RFFTs & Summed-Area Tables**, paired with **`32×32` 2D cache-tiled matrix scheduling** in `processor/framecmp.go` so active workers touch at most `~64` distinct frames at any moment (`>99%` hit rate inside a bounded `96`-entry FFT pack LRU and `256`-entry full-res feature LRU).
3. **`0 B/op` (`0 allocs/op`) Steady-State Pairwise Execution** via `sync.Pool` worker scratch arenas (`workerScratch`) and immutable global 1D FFT twiddle/swap plans.
4. **Recall-Safe Quarter-Resolution (`~142×80`) Coarse Alignment Screening**:
   `imgsim-rs` only fast-paths easy *positive* static matches (`id_sc >= 0.52`), meaning **>98% of pairs in `vidsim` (unrelated videos)** fall through to an exhaustive 2-direction × 7-scale half-res FFT + corner RANSAC search (up to **684 2D FFTs** per negative pair). Our quarter-res 4-scale + 2D-corner screen (~20 tiny `256×128` IRFFTs verified against full-viewport `fastHalfScore`) filters out clearly unrelated pairs `~12×` faster while promoting every plausible zoomed, panned, or rotated match to the full 7-scale pipeline.
5. **Eliminating Two Algorithmic Redundancies Found in `imgsim-rs`**:
   * Dropped an unused full-resolution Shi-Tomasi corner computation (`3 × 41`-tap `sigma=5.0` 2D Gaussians + eigenvalues) that accounted for ~34% of feature-extraction FLOPs.
   * Unified sub-window and corner-window variance denominators at RANSAC scales (`0.93, 1.00, 1.08`) so target 2D RFFTs and `float64` Summed-Area Tables are never computed twice for the same resampled map.

### Measured Benchmarks (Quiet Apple M1 Mac mini, Native `arm64`, `800×450` `16:9` Frames)

#### Single-Core Micro-Benchmarks (`Engine.Compare` on prepared descriptors, 3 × 1s trials)

| Pair Scenario | Median Latency (1 Core) | Run-to-Run Jitter | Heap Allocations |
| :--- | :---: | :---: | :---: |
| **Unrelated natural scenes** *(>98% of `vidsim` pairs)* | **`19.47 ms / op`** | `±0.18%` | **`0 B/op` (`0 allocs/op`)** |
| **Adversarial periodic vertical stripes** *(negative)* | **`17.00 ms / op`** | `±0.05%` | **`0 B/op` (`0 allocs/op`)** |
| **Static-camera match** *(contrast inversion + lamp glare)* | **`71.13 ms / op`** | `±0.04%` | **`0 B/op` (`0 allocs/op`)** |
| **Full 7-scale zoomed (`1.11×`) + panned match** | **`218.61 ms / op`** | `±0.18%` | `5 allocs/op` |

#### End-to-End 8-Worker All-Pairs Benchmarks (`N = 24` videos = `276` pairs, `-P 8`)

*Note: Rust baselines below were given **PNG** frames so `imgsim-rs` used its fastest native C-`libz` + ARM64 NEON SIMD path rather than its `ImageMagick` JPEG fallback. We also benchmarked `imgsim-rs`'s own single-process multi-threaded matrix mode (`imgsim-rs frame1..frame24`) as an in-process Rust reference.*

##### Scenario A: Realistic Video Collection (`~1.5%` match rate — 2 duplicate groups with contrast inversion, glare, `1.10×` zoom+pan, and `8°` rotation among 24 distinct videos)

| Mode (8 Workers) | Median Total Time | Per-Pair Throughput | Speedup vs. `vidsim -C imgsim-rs` | Discovered Groups |
| :--- | :---: | :---: | :---: | :---: |
| **`vidsim -C ./cmp_rs.sh`** *(`exec imgsim -q`, External Rust CLI, PNG)* | `32.17 s` | `116.57 ms / pair` | `1.0×` *(baseline)* | `2/2` exact |
| **`imgsim-rs` In-Process Matrix CLI** *(Stateful Rust + NEON, PNG)* | `27.17 s` | `98.44 ms / pair` | `1.18×` | `4/4` exact pairs |
| **`vidsim` Built-in Go `imgsim` — Cold** *(PNG)* | `4.65 s` | `16.84 ms / pair` | **`6.9×` faster** | `2/2` exact |
| **`vidsim` Built-in Go `imgsim` — Cold** *(JPEG, default `.vidsim` format)* | `4.29 s` | `15.56 ms / pair` | **`7.5×` faster** | `2/2` exact |
| **`vidsim` Built-in Go `imgsim` — Warm `.imgsim` sidecars** | **`4.00 s`** | **`14.51 ms / pair`** | **`8.0×` faster** *(**`6.8×`** vs. in-process Rust)* | `2/2` exact |

*Scaling note:* As collection size grows from $N = 24$ ($276$ pairs) to $N = 1,000$ ($499,500$ pairs), reducing per-pair cost from `116.6 ms/pair` to `14.5 ms/pair` cuts total runtime on an 8-core M1 Mac mini from **`~16.2 hours` down to `~2.0 hours`** (and proportionally faster on 16–64 thread `amd64` servers).

##### Scenario B: Adversarial Dense-Match Stress Test (`39%` positive match rate — `108 / 276` pairs share shifted/scaled structures, forcing full 7-scale alignment across much of the matrix)

| Mode (8 Workers) | Median Total Time | Per-Pair Throughput | Speedup vs. `vidsim -C imgsim-rs` | Group Parity |
| :--- | :---: | :---: | :---: | :---: |
| **`vidsim -C ./cmp_rs.sh`** *(`exec imgsim -q`, External Rust CLI, PNG)* | `41.08 s` | `148.85 ms / pair` | `1.0×` | `16` groups |
| **`imgsim-rs` In-Process Matrix CLI** *(Stateful Rust + NEON, PNG)* | `36.16 s` | `131.01 ms / pair` | `1.14×` | `108` pairs |
| **`vidsim` Built-in Go `imgsim` — Cold** *(JPEG / PNG)* | `16.53 s` / `16.80 s` | `59.90 ms / pair` | **`2.48×` faster** | **`16/16` identical** |
| **`vidsim` Built-in Go `imgsim` — Warm `.imgsim` sidecars** | **`16.32 s`** | **`59.13 ms / pair`** | **`2.52×` faster** *(**`2.22×`** vs. in-process Rust)* | **`16/16` identical** |

---

## 3. Design and Implementation of the Matcher

The `imgsim` package (`imgsim/`) is designed to identify whether two video frames depict the **same physical scene** across severe photometric and geometric transformations where pixel metrics (`RMSE`, `PSNR`, `DSSIM`) and compact perceptual hashes (`pHash`, `dHash`, `images4`) break down:
* Harsh directional lighting changes, deep shadows, and lamp glare
* RGB color vs. monochrome / IR night-vision footage
* $180^\circ$ edge contrast-polarity inversions (bright-on-dark flipping to dark-on-bright)
* Different video resolutions, aspect ratios, and anamorphic sample aspect ratios (`SAR`)
* Camera zoom (`0.70×–1.42×`), pan/crop (down to `28%` viewport overlap), and rotation (`±20°`)
* Localized clutter (timestamps/OSD overlays, open/closed doors, specular reflections)

Every stage of the pipeline is built around specific mathematical and systems invariants:

### Stage 1: Aspect- & SAR-Preserving Canonical Luminance (`DiagTarget = 651 px`)

1. **Square-Pixel Display Geometry in `ffmpeg` (`processor/framegen.go`):**
   Anamorphic videos (e.g., `720×480` DVD rips with `16:9` display aspect ratio, `SAR = 32:27`) must match square-pixel re-encodes (`1920×1080` or `854×480`, `SAR = 1:1`) without anisotropic horizontal stretching. `vidsim` extracts frames with:
   ```text
   -vf "scale=iw*sar:ih,setsar=1,scale='if(gt(iw,ih),min(800,iw),-2)':'if(gt(iw,ih),-2,min(800,ih))'"
   ```
   This normalizes any non-square `SAR` to `1:1` display pixels, preserves true aspect ratio for landscape and portrait videos alike, avoids upscaling low-resolution clips, and provides clean oversampled pixels above `DiagTarget = 651`.
2. **Precision-Preserving Luminance Decoding (`imgsim/image_io.go`):**
   * **JPEGs (`*image.YCbCr`):** Reads the JFIF `.Y` plane directly (`0.299R + 0.587G + 0.114B` BT.601 luminance), bypassing chroma upsampling and RGB buffer allocation.
   * **16-Bit PNGs (`*image.Gray16`, `*image.NRGBA64`, `*image.RGBA64`):** Scales full 16-bit samples directly to `float32` (`1.0 / 65535.0`) without alpha premultiplication, preserving structural gradients in dark low-light/night-vision frames that 8-bit quantization would crush to zero.
3. **Isotropic Diagonal Resampling & Kernel-Widened Keys Bicubic:**
   Images are resampled so $\sqrt{w^2 + h^2} = 651$ (e.g., `16:9` $\to$ `567×319`, `4:3` $\to$ `521×391`, `1:1` $\to$ `460×460`). Keeping `1:1` isotropic pixels ensures 2D rotations remain orthogonal and angle-preserving. During downsampling (`scale = inSize / outSize > 1`), the separable Keys cubic kernel ($a = -0.5$) widens its support to `2.0 * scale` and divides tap distances by `scale` to prevent Moiré aliasing on periodic textures (blinds, siding, fluted walls).

### Stage 2: Multi-Scale Locally Contrast-Normalized Structural Maps (`imgsim/filter.go`)

At both **fine** ($\sigma = 1.15$, local energy window $\sigma_{\text{norm}} = 7.5$) and **medium** ($\sigma = 2.7$, $\sigma_{\text{norm}} = 12.0$) scales—plus a half-resolution pyramid ($\sigma = 1.1 / 5.5$ and $\sigma = 2.2 / 8.5$) for fast alignment—unnormalized Sobel gradients $(g_x, g_y)$ are normalized by local gradient energy:

$$E = g_x^2 + g_y^2, \qquad D = (G_{\sigma_{\text{norm}}} * E) + \epsilon_{\text{noise}}, \qquad \epsilon_{\text{noise}} = 2 \cdot \text{percentile}_{55}(E) + 10^{-5}$$

* **Why the 55th-Percentile Adaptive Sensor-Noise Floor:** Indoor and night scenes frequently contain 25%–45% dark or flat regions filled with subtle sensor/compression noise. Without $\epsilon_{\text{noise}}$, dividing by $G_{\sigma_{\text{norm}}} * E \approx 0$ amplifies random dark noise to unit magnitude and corrupts correlation. An in-place $O(N)$ pooled Quickselect computes $\text{percentile}_{55}(E)$ with zero allocations.
* **Five Structural Channels per Scale:**
  1. **Signed normalized gradient** $(n_x, n_y) = (g_x, g_y) / \sqrt{D}$
  2. **Polarity-invariant double-angle orientation** $(c_2, s_2) = (g_x^2 - g_y^2,\; 2 g_x g_y) / D = \frac{E}{D}(\cos 2\theta, \sin 2\theta)$ — when lighting changes direction or themes invert, edge polarity flips ($\theta \to \theta + \pi$), negating $(n_x, n_y)$ while leaving $2\theta$ completely invariant.
  3. **Contour prominence** $m = \sqrt{E / D}$ — encodes *where* structural ridges sit regardless of sign.
* **Memory Layout Without Duplication:** Rather than storing a 10-channel array alongside a duplicate 6-channel alignment copy, full-resolution features are split into contiguous `align6` (`[f_c2, f_s2, f_m, m_c2, m_s2, m_m]`, `6 × float32`) and `sgrad4` (`[f_nx, f_ny, m_nx, m_ny]`, `4 × float32`), cutting full-res RAM by 35% while keeping 6-channel refinement sequential in cache.

### Stage 3: Multi-Tier Symmetric 4-DOF Geometric Alignment (`imgsim/fft.go`, `imgsim/matcher.go`)

1. **Why 4-DOF Similarity + Shi-Tomasi 2D Corners (Avoiding the Aperture Problem):**
   1D periodic structures (vertical blinds, stripes) constrain shift perpendicular to stripes while shift parallel to stripes is ambiguous; an unconstrained 6-DOF affine fit hallucinates severe aspect squashing. Constraining transforms to **4-DOF isotropic similarity** (`u = a*x - b*y + tx`, `v = b*x + a*y + ty` with `scale = hypot(a, b) ∈ [0.70, 1.42]` and `|angle| <= 20°`) and selecting RANSAC patches via **Shi-Tomasi minimum eigenvalue** ($\lambda_{\min}$ of the $2\times 2$ structure tensor, which vanishes on 1D stripes and peaks only at true 2D corners) eliminates aperture-problem collapse.
2. **Tier 0 — Blank-Frame Gate & Static-Camera Fast-Path:**
   Zero-energy blank/fade frames short-circuit in nanoseconds. Identity alignment `(1, 0, 0, 0)` is tested first via `fastHalfScore` in both directions; if both score $\ge 0.52$, all FFT searches are skipped.
3. **Tier 1 — Recall-Safe Quarter-Resolution (`~142×80`) Coarse Screen:**
   When `id_sc < 0.16`, a lightweight quarter-res 4-scale (`0.82, 0.94, 1.07, 1.22`) regional sub-window + 2D-corner probe runs ~20 tiny `256×128` IRFFTs. Because maximizing single-patch NCC across ~200,000 spatial/scale lags exhibits heavy extreme-value tails (`~0.42–0.48`) on unrelated natural textures, candidate coarse shifts and 3-inlier corner-RANSAC transforms are validated against full-viewport `fastHalfScore` (promoting if `fastHalfScore >= 0.15`, multi-region consensus `>= 0.68`, or validated 3+ corner RANSAC agrees). Unrelated pairs exit early and compute a single symmetric graded score without ever allocating or building the 7-scale half-res FFT pack.
4. **Tier 2 — Precomputed 7-Scale Half-Spectrum 2D RFFT Voting + Corner RANSAC:**
   Promoted candidate pairs evaluate up to 6 sub-windows across 7 scales (`0.80×–1.25×`) plus up to 12 Shi-Tomasi corner patches across 3 scales (`0.93, 1.00, 1.08`) using 2-row-packed Real-to-Complex half-spectrum 2D FFTs and integral-image Normalized Cross-Correlation. Forward RFFTs of resampled targets, `float64` Summed-Area Table denominators, and standard patch RFFTs are cached per frame in `fftLRU`, leaving only fused 3-channel `mul_conj` dot-products and inverse 2D IRFFTs during pairwise matching.
5. **Tier 3 — Center-Origin Refinement & Checkerboard Nyquist Subsampling:**
   Top-left coordinates tightly couple scale `a` with translation `tx` (`+0.01` scale shifts the image center by `+3 px`, trapping coordinate search in local minima). `refineCenter` optimizes `(a, b, dx_center, dy_center)` around `(w/2, h/2)` where scale/rotation and translation are orthogonal—first on half-res `Half3Ch`, then (when `bestHalfSc > 0.22`) on full-res `align6` sampled on an isotropic checkerboard grid (`(x + y) & 1 == 0`, exact up to Nyquist for $\sigma \ge 1.15$).

### Stage 4: Spatial-Mean Centered Multi-Scale & Trimmed Block Scoring (`imgsim/matcher.go`)

1. **Mandatory Spatial-Mean Centering:**
   Architectural and indoor video frames have a strong global vertical/horizontal edge bias ($\overline{c_2} \approx +0.35\text{ to }+0.55$). An uncentered dot product awards `+0.25 to +0.45` false similarity to any unrelated image containing vertical blinds, trees, or stripes. Every correlation subtracts the spatial mean over the exact valid overlap ($\mathbf{v} - \bar{\mathbf{v}}$), forcing uniform periodic stripes to near-zero covariance (`~0.02`).
2. **Register-Resident `float64` Single-Pass Accumulators:**
   Summing `180,873` products in `float32` (24-bit mantissa) causes catastrophic cancellation in $\sum x^2 - \frac{1}{n}(\sum x)^2$. All variance/covariance and integral-image accumulators use `float64`. In `fastHalfScore` and `fastFullGlobalScore`, cross-channel sums $\sum_c s_{11}[c]$, $\sum_c s_{22}[c]$, and $\sum_c s_{12}[c]$ are algebraically collapsed into 3 scalar `float64` registers alongside scalar per-channel sums (`9` registers for 3-channel, `15` registers for 6-channel), fitting entirely in hardware FP registers without stack spills. Per-row valid `x` intervals (`rowBounds`) eliminate 4 bounds branches per pixel, and zero-rotation (`b == 0`) probes hoist vertical interpolation weights outside the `x` loop.
3. **Trimmed `4×8` Spatial Block Consensus & Exact Symmetry:**
   Each scale combines signed-gradient coherence (`14%`), centered double-angle correlation (`32%`), centered contour-prominence correlation (`24%`), and a **trimmed `4×8` (32-block) spatial consensus** (`30%`) that drops the lowest 20% of active blocks so localized lamp glare, open/closed doors, or OSD timestamps do not penalize true matches. Fine and medium scale scores combine via $0.65\sqrt{S_f S_m} + 0.35\frac{S_f + S_m}{2}$, weighted by symmetric viewport overlap $\bar{o} = \sqrt{o_1 o_2}$, and averaged across $(I_1 \to I_2, T)$ and $(I_2 \to I_1, T^{-1})$ to guarantee `Compare(A, B) == Compare(B, A)` and `Compare(A, A) == 1.0`.

### Stage 5: Caching, Bounded RAM, and Pure-Go Execution Details (`imgsim/imgsim.go`, `imgsim/cache.go`)

* **2D Cache-Tiled Matrix Scheduling (`processor/framecmp.go`):** Iterating over the lower-triangular pair matrix in `32×32` tiles ensures all worker goroutines operate on at most `~64` active frames simultaneously, achieving `>99%` cache hit rates inside `Engine`'s `96`-slot `fftLRU` and `256`-slot `fullLRU` even on multi-thousand-video archives.
* **Atomic `.imgsim` Binary Sidecars & Compaction:** `cache.go` persists `Half3Ch`/`HalfCorners` (`float32`) and full-res `align6`/`sgrad4` (IEEE-754 `float16` via a 64K lookup table on load) with source file `size` + `mtime` validation and IEEE CRC-32 integrity checks, written atomically via temp-file rename. Running `vidsim process --compact` (`state/badger_state.go`) automatically prunes stale `*.imgsim` files alongside deleted `frame*.jpg` images.
* **Pure-Go Superscalar Optimization (`CGO_ENABLED=0`):** Custom `cpx{re, im float32}` arithmetic avoids Go's C99 `complex64` infinity/NaN branch checks inside FFT butterflies, while 4-way unrolled independent accumulators in convolutions and FFT stages break 3–4 cycle FP addition latency chains across superscalar FPU execution ports without requiring CGo or platform-specific assembly.
