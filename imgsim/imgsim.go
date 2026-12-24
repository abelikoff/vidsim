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

// Package imgsim implements fast, stateful, illumination- and framing-robust
// structural image similarity matching.
package imgsim

import (
	"container/list"
	"math"
	"os"
	"sync"
	"sync/atomic"
)

const (
	// DiagTarget is the canonical isotropic pixel diagonal used across all aspect ratios.
	DiagTarget float32 = 651.0

	// DefaultThreshold is the default similarity score cutoff for a positive match.
	DefaultThreshold float64 = 0.40

	defaultMaxCachedFftPacks   = 96
	defaultMaxCachedFullPlanes = 256
)

var globalDescSeq atomic.Uint64

func nextDescID() uint64 {
	return globalDescSeq.Add(1)
}

type blockGrid struct {
	blockID     []uint8
	blockCounts [32]uint32
}

var (
	blockGridsMu sync.RWMutex
	blockGrids   = make(map[[2]int]*blockGrid)
)

func getBlockGrid(w, h int) *blockGrid {
	key := [2]int{w, h}
	blockGridsMu.RLock()
	bg := blockGrids[key]
	blockGridsMu.RUnlock()
	if bg != nil {
		return bg
	}

	bg = &blockGrid{blockID: make([]uint8, w*h)}
	for y := 0; y < h; y++ {
		by := min(3, (y*4)/h)
		row := bg.blockID[y*w : (y+1)*w]
		for x := 0; x < w; x++ {
			bx := min(7, (x*8)/w)
			bid := uint8(by*8 + bx)
			row[x] = bid
			bg.blockCounts[bid]++
		}
	}

	blockGridsMu.Lock()
	if existing := blockGrids[key]; existing != nil {
		bg = existing
	} else {
		blockGrids[key] = bg
	}
	blockGridsMu.Unlock()
	return bg
}

type fullResPlanes struct {
	align6 []float32 // n * 6: [f_c2, f_s2, f_m, m_c2, m_s2, m_m]
	sgrad4 []float32 // n * 4: [f_ngx, f_ngy, m_ngx, m_ngy]
}

// Descriptor holds multi-scale illumination-invariant structural features for one image.
type Descriptor struct {
	id          uint64
	Path        string
	W, H        int
	HW, HH      int
	Half3Ch     []float32
	HalfCorners []float32
	IsBlank     bool

	blockGrid   *blockGrid
	inlineFull  *fullResPlanes // non-nil when not backed by disk sidecar
	sidecarPath string
}

type workerScratch struct {
	filter  filterScratch
	fft     fftScratch
	fine5Ch []float32
	med5Ch  []float32
}

var scratchPool = sync.Pool{
	New: func() any {
		return new(workerScratch)
	},
}

// NewDescriptorFromGray extracts multi-scale structural features from a canonical GrayImage.
func NewDescriptorFromGray(img *GrayImage, path string) *Descriptor {
	sc := scratchPool.Get().(*workerScratch)
	defer scratchPool.Put(sc)
	desc, full := buildDescriptorWithScratch(img, path, sc)
	desc.inlineFull = full
	return desc
}

func buildDescriptorWithScratch(img *GrayImage, path string, sc *workerScratch) (*Descriptor, *fullResPlanes) {
	w, h := img.W, img.H
	n := w * h
	hw := int(math.Round(float64(float32(w) * 0.5)))
	hh := int(math.Round(float64(float32(h) * 0.5)))
	nh := hw * hh

	sc.fine5Ch = ensureF32(sc.fine5Ch, n*5)
	sc.med5Ch = ensureF32(sc.med5Ch, n*5)

	// Full-resolution scales (wantCorners = false on both: corners are only used at half-res!)
	computeScaleFeatures(img.Data, w, h, 1.15, 7.5, false, sc.fine5Ch, nil, &sc.filter)
	computeScaleFeatures(img.Data, w, h, 2.7, 12.0, false, sc.med5Ch, nil, &sc.filter)

	// Half-resolution scales
	sc.filter.gh = zoom2D1Ch(img.Data, w, h, hw, hh, sc.filter.gh)
	sc.filter.fhFeat = ensureF32(sc.filter.fhFeat, nh*5)
	sc.filter.mhFeat = ensureF32(sc.filter.mhFeat, nh*5)
	halfCorners := make([]float32, nh)
	computeScaleFeatures(sc.filter.gh, hw, hh, 1.1, 5.5, true, sc.filter.fhFeat, halfCorners, &sc.filter)
	computeScaleFeatures(sc.filter.gh, hw, hh, 2.2, 8.5, false, sc.filter.mhFeat, nil, &sc.filter)

	align6 := make([]float32, n*6)
	sgrad4 := make([]float32, n*4)
	fine := sc.fine5Ch
	med := sc.med5Ch
	_ = fine[n*5-1]
	_ = med[n*5-1]
	_ = align6[n*6-1]
	_ = sgrad4[n*4-1]

	for i := 0; i < n; i++ {
		fo := i * 5
		ao := i * 6
		so := i * 4
		sgrad4[so] = fine[fo]
		sgrad4[so+1] = fine[fo+1]
		sgrad4[so+2] = med[fo]
		sgrad4[so+3] = med[fo+1]

		align6[ao] = fine[fo+2]
		align6[ao+1] = fine[fo+3]
		align6[ao+2] = fine[fo+4]
		align6[ao+3] = med[fo+2]
		align6[ao+4] = med[fo+3]
		align6[ao+5] = med[fo+4]
	}

	half3Ch := make([]float32, nh*3)
	fh := sc.filter.fhFeat
	mh := sc.filter.mhFeat
	var energy float64
	for i := 0; i < nh; i++ {
		fo := i * 5
		ho := i * 3
		v0 := 0.6*fh[fo+2] + 0.4*mh[fo+2]
		v1 := 0.6*fh[fo+3] + 0.4*mh[fo+3]
		v2 := 0.6*fh[fo+4] + 0.4*mh[fo+4]
		half3Ch[ho] = v0
		half3Ch[ho+1] = v1
		half3Ch[ho+2] = v2
		energy += float64(v0*v0 + v1*v1 + v2*v2)
	}

	desc := &Descriptor{
		id:          nextDescID(),
		Path:        path,
		W:           w,
		H:           h,
		HW:          hw,
		HH:          hh,
		Half3Ch:     half3Ch,
		HalfCorners: halfCorners,
		IsBlank:     energy < 1e-6,
		blockGrid:   getBlockGrid(w, h),
	}
	return desc, &fullResPlanes{align6: align6, sgrad4: sgrad4}
}

// CompareDescriptors aligns and scores two standalone Descriptors without an Engine.
func CompareDescriptors(d1, d2 *Descriptor) (float64, SimDetails) {
	if d1.IsBlank || d2.IsBlank {
		return 0.0, SimDetails{Scale: 1.0}
	}
	sc := scratchPool.Get().(*workerScratch)
	defer scratchPool.Put(sc)

	idSc12 := fastHalfScore(d1, d2, 1.0, 0.0, 0.0, 0.0)
	idSc21 := fastHalfScore(d2, d1, 1.0, 0.0, 0.0, 0.0)

	var pack1, pack2 *fftImagePack
	if !(idSc12 >= 0.52 && idSc21 >= 0.52) {
		pack1 = buildFftImagePack(d1, &sc.fft)
		if d1.id == d2.id {
			pack2 = pack1
		} else {
			pack2 = buildFftImagePack(d2, &sc.fft)
		}
	}
	f1 := d1.inlineFull
	f2 := d2.inlineFull
	return compareWithPacks(d1, d2, idSc12, idSc21, pack1, pack2, false, func() (*fullResPlanes, *fullResPlanes) {
		return f1, f2
	}, &sc.fft)
}

func compareWithPacks(
	d1, d2 *Descriptor,
	idSc12, idSc21 float64,
	pack1, pack2 *fftImagePack,
	enableCoarseScreen bool,
	loadFull func() (*fullResPlanes, *fullResPlanes),
	sc *fftScratch,
) (float64, SimDetails) {
	var pool12, pool21 []simTransform
	if idSc12 >= 0.52 && idSc21 >= 0.52 {
		id := simTransform{a: 1.0, b: 0.0, tx: 0.0, ty: 0.0}
		pool12 = []simTransform{id}
		pool21 = []simTransform{id}
	} else {
		if enableCoarseScreen && pack1 != nil && pack2 != nil {
			promote, coarseT12 := coarseAlignmentScreen(d1, d2, idSc12, idSc21, pack1.coarse, pack2.coarse, sc)
			if !promote {
				p1, p2 := loadFull()
				if p1 == nil || p2 == nil {
					return 0.0, SimDetails{Scale: 1.0}
				}
				if s := math.Hypot(coarseT12.a, coarseT12.b); s < 0.70 || s > 1.42 {
					coarseT12 = simTransform{a: 1.0, b: 0.0, tx: 0.0, ty: 0.0}
				}
				sc12, info12 := evaluateFullSimilarity(d1, p1.align6, p1.sgrad4, d2, p2.align6, p2.sgrad4, coarseT12.a, coarseT12.b, coarseT12.tx, coarseT12.ty)
				inv12 := invertSim(coarseT12)
				sc21, _ := evaluateFullSimilarity(d2, p2.align6, p2.sgrad4, d1, p1.align6, p1.sgrad4, inv12.a, inv12.b, inv12.tx, inv12.ty)
				return round6(0.5 * (sc12 + sc21)), info12
			}
		}

		if pack1 != nil {
			pack1.ensureFull7Scale(d1)
		}
		if pack2 != nil && pack2 != pack1 {
			pack2.ensureFull7Scale(d2)
		}

		raw12 := generateHypothesesOneWay(d1, d2, pack1, pack2, sc)
		raw21 := generateHypothesesOneWay(d2, d1, pack2, pack1, sc)

		pool12 = make([]simTransform, 0, len(raw12)+len(raw21))
		pool12 = append(pool12, raw12...)
		for _, h := range raw21 {
			inv := invertSim(h)
			if s := math.Hypot(inv.a, inv.b); s >= 0.70 && s <= 1.42 {
				pool12 = append(pool12, inv)
			}
		}

		pool21 = make([]simTransform, 0, len(raw21)+len(raw12))
		pool21 = append(pool21, raw21...)
		for _, h := range raw12 {
			inv := invertSim(h)
			if s := math.Hypot(inv.a, inv.b); s >= 0.70 && s <= 1.42 {
				pool21 = append(pool21, inv)
			}
		}
	}

	var f1, f2 *fullResPlanes
	ensureFull := func() (*fullResPlanes, *fullResPlanes) {
		if f1 == nil || f2 == nil {
			f1, f2 = loadFull()
		}
		return f1, f2
	}

	best12 := bestTransformOneDir(d1, d2, func() ([]float32, []float32) {
		p1, p2 := ensureFull()
		return p1.align6, p2.align6
	}, pool12)

	best21 := bestTransformOneDir(d2, d1, func() ([]float32, []float32) {
		p1, p2 := ensureFull()
		return p2.align6, p1.align6
	}, pool21)

	p1, p2 := ensureFull()
	if p1 == nil || p2 == nil {
		return 0.0, SimDetails{Scale: 1.0}
	}

	sc12A, info12A := evaluateFullSimilarity(d1, p1.align6, p1.sgrad4, d2, p2.align6, p2.sgrad4, best12.a, best12.b, best12.tx, best12.ty)
	inv12 := invertSim(best12)
	sc21A, _ := evaluateFullSimilarity(d2, p2.align6, p2.sgrad4, d1, p1.align6, p1.sgrad4, inv12.a, inv12.b, inv12.tx, inv12.ty)
	symA := 0.5 * (sc12A + sc21A)

	p12From21 := invertSim(best21)
	if sameTransform(best12, p12From21) {
		return round6(symA), info12A
	}

	sc12B, info12B := evaluateFullSimilarity(d1, p1.align6, p1.sgrad4, d2, p2.align6, p2.sgrad4, p12From21.a, p12From21.b, p12From21.tx, p12From21.ty)
	sc21B, _ := evaluateFullSimilarity(d2, p2.align6, p2.sgrad4, d1, p1.align6, p1.sgrad4, best21.a, best21.b, best21.tx, best21.ty)
	symB := 0.5 * (sc12B + sc21B)

	if symA >= symB {
		return round6(symA), info12A
	}
	return round6(symB), info12B
}

func round6(v float64) float64 {
	return math.Round(v*1_000_000.0) / 1_000_000.0
}

// Options configures a stateful Engine.
type Options struct {
	// CacheDir enables persistent .imgsim binary descriptor sidecars on disk.
	CacheDir string

	// MaxCachedFftPacks bounds the number of precomputed 7-scale 2D RFFT packs kept in RAM.
	// Defaults to 96 (matching 32x32 tiled matrix traversal across worker pools).
	MaxCachedFftPacks int

	// MaxCachedFullPlanes bounds full-resolution float32 feature planes kept in RAM
	// when CacheDir sidecars back descriptors on disk. Defaults to 256.
	MaxCachedFullPlanes int

	// DisableCoarseScreen forces exhaustive 7-scale half-res FFT search on every
	// negative pair instead of using the recall-safe quarter-res 4-scale + corner screen.
	DisableCoarseScreen bool
}

type descEntry struct {
	once sync.Once
	desc *Descriptor
	err  error
}

type fftPackEntry struct {
	once sync.Once
	pack *fftImagePack
}

type lruCache[V any] struct {
	mu    sync.Mutex
	cap   int
	items map[uint64]*list.Element
	ll    *list.List
}

type lruItem[V any] struct {
	key uint64
	val V
}

func newLRUCache[V any](capacity int) *lruCache[V] {
	return &lruCache[V]{
		cap:   max(8, capacity),
		items: make(map[uint64]*list.Element, capacity),
		ll:    list.New(),
	}
}

func (c *lruCache[V]) getOrInsert(key uint64, create func() V) V {
	c.mu.Lock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		val := el.Value.(lruItem[V]).val
		c.mu.Unlock()
		return val
	}
	val := create()
	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		val = elem.Value.(lruItem[V]).val
		c.mu.Unlock()
		return val
	}
	el := c.ll.PushFront(lruItem[V]{key: key, val: val})
	c.items[key] = el
	if c.ll.Len() > c.cap {
		tail := c.ll.Back()
		if tail != nil {
			c.ll.Remove(tail)
			delete(c.items, tail.Value.(lruItem[V]).key)
		}
	}
	c.mu.Unlock()
	return val
}

func (c *lruCache[V]) put(key uint64, val V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		el.Value = lruItem[V]{key: key, val: val}
		return
	}
	el := c.ll.PushFront(lruItem[V]{key: key, val: val})
	c.items[key] = el
	if c.ll.Len() > c.cap {
		tail := c.ll.Back()
		if tail != nil {
			c.ll.Remove(tail)
			delete(c.items, tail.Value.(lruItem[V]).key)
		}
	}
}

func (c *lruCache[V]) get(key uint64) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return el.Value.(lruItem[V]).val, true
	}
	var zero V
	return zero, false
}

func (c *lruCache[V]) clear() {
	c.mu.Lock()
	c.items = make(map[uint64]*list.Element, c.cap)
	c.ll.Init()
	c.mu.Unlock()
}

// Engine is a concurrency-safe, stateful structural image matcher that caches
// extracted descriptors, precomputed multi-scale 2D RFFT targets/patches, and
// optional on-disk .imgsim sidecar files across pairwise comparisons.
type Engine struct {
	cacheDir            string
	disableCoarseScreen bool

	descMu  sync.Mutex
	descs   map[string]*descEntry
	fftLRU  *lruCache[*fftPackEntry]
	fullLRU *lruCache[*fullResPlanes]
}

// NewEngine creates a stateful Engine with the given options.
func NewEngine(opts Options) *Engine {
	maxFft := opts.MaxCachedFftPacks
	if maxFft <= 0 {
		maxFft = defaultMaxCachedFftPacks
	}
	maxFull := opts.MaxCachedFullPlanes
	if maxFull <= 0 {
		maxFull = defaultMaxCachedFullPlanes
	}
	return &Engine{
		cacheDir:            opts.CacheDir,
		disableCoarseScreen: opts.DisableCoarseScreen,
		descs:               make(map[string]*descEntry),
		fftLRU:              newLRUCache[*fftPackEntry](maxFft),
		fullLRU:             newLRUCache[*fullResPlanes](maxFull),
	}
}

// Clear drops all in-memory descriptor and FFT caches.
func (e *Engine) Clear() {
	e.descMu.Lock()
	e.descs = make(map[string]*descEntry)
	e.descMu.Unlock()
	e.fftLRU.clear()
	e.fullLRU.clear()
}

// LoadOrPrepare loads or builds the Descriptor for imagePath once across all concurrent callers.
func (e *Engine) LoadOrPrepare(imagePath string) (*Descriptor, error) {
	e.descMu.Lock()
	entry := e.descs[imagePath]
	if entry == nil {
		entry = new(descEntry)
		e.descs[imagePath] = entry
	}
	e.descMu.Unlock()

	entry.once.Do(func() {
		entry.desc, entry.err = e.buildOrReadDescriptor(imagePath)
	})
	return entry.desc, entry.err
}

func (e *Engine) buildOrReadDescriptor(imagePath string) (*Descriptor, error) {
	sidecar := SidecarPathFor(e.cacheDir, imagePath)
	var srcInfo os.FileInfo
	if sidecar != "" {
		info, err := os.Stat(imagePath)
		if err != nil {
			return nil, err
		}
		srcInfo = info
		if desc, full, err := readDescriptorSidecar(sidecar, imagePath, srcInfo, true); err == nil {
			e.fullLRU.put(desc.id, full)
			return desc, nil
		}
	}

	gray, err := LoadCanonicalGray(imagePath, DiagTarget)
	if err != nil {
		return nil, err
	}
	sc := scratchPool.Get().(*workerScratch)
	desc, full := buildDescriptorWithScratch(gray, imagePath, sc)
	scratchPool.Put(sc)

	if sidecar != "" && srcInfo != nil {
		if err := writeDescriptorSidecar(sidecar, srcInfo, desc, full); err == nil {
			desc.sidecarPath = sidecar
			e.fullLRU.put(desc.id, full)
			return desc, nil
		}
	}
	desc.inlineFull = full
	return desc, nil
}

func (e *Engine) getFftPack(d *Descriptor, sc *fftScratch) *fftImagePack {
	pe := e.fftLRU.getOrInsert(d.id, func() *fftPackEntry {
		return new(fftPackEntry)
	})
	pe.once.Do(func() {
		if e.disableCoarseScreen {
			pe.pack = buildFftImagePack(d, sc)
		} else {
			pe.pack = newLazyFftImagePack(d, sc)
		}
	})
	return pe.pack
}

func (e *Engine) getFullPlanes(d *Descriptor) *fullResPlanes {
	if d.inlineFull != nil {
		return d.inlineFull
	}
	if fp, ok := e.fullLRU.get(d.id); ok {
		return fp
	}
	if d.sidecarPath != "" {
		if fp, err := readFullPlanesOnlyFromSidecar(d.sidecarPath, d.W, d.H, d.HW, d.HH); err == nil {
			e.fullLRU.put(d.id, fp)
			return fp
		}
	}
	// Fallback: re-decode source file if sidecar was removed mid-run
	if gray, err := LoadCanonicalGray(d.Path, DiagTarget); err == nil {
		sc := scratchPool.Get().(*workerScratch)
		_, full := buildDescriptorWithScratch(gray, d.Path, sc)
		scratchPool.Put(sc)
		e.fullLRU.put(d.id, full)
		return full
	}
	return nil
}

// Compare aligns and compares two prepared Descriptors using cached FFT packs and pooled scratch buffers.
func (e *Engine) Compare(d1, d2 *Descriptor) (float64, SimDetails) {
	if d1.IsBlank || d2.IsBlank {
		return 0.0, SimDetails{Scale: 1.0}
	}
	sc := scratchPool.Get().(*workerScratch)
	defer scratchPool.Put(sc)

	idSc12 := fastHalfScore(d1, d2, 1.0, 0.0, 0.0, 0.0)
	idSc21 := fastHalfScore(d2, d1, 1.0, 0.0, 0.0, 0.0)

	var pack1, pack2 *fftImagePack
	if !(idSc12 >= 0.52 && idSc21 >= 0.52) {
		pack1 = e.getFftPack(d1, &sc.fft)
		if d1.id == d2.id {
			pack2 = pack1
		} else {
			pack2 = e.getFftPack(d2, &sc.fft)
		}
	}

	return compareWithPacks(d1, d2, idSc12, idSc21, pack1, pack2, !e.disableCoarseScreen, func() (*fullResPlanes, *fullResPlanes) {
		f1 := e.getFullPlanes(d1)
		var f2 *fullResPlanes
		if d1.id == d2.id {
			f2 = f1
		} else {
			f2 = e.getFullPlanes(d2)
		}
		return f1, f2
	}, &sc.fft)
}

// CompareFiles loads/prepares both image files via the Engine's caches and returns their similarity score.
func (e *Engine) CompareFiles(path1, path2 string) (float64, SimDetails, error) {
	d1, err := e.LoadOrPrepare(path1)
	if err != nil {
		return 0, SimDetails{}, err
	}
	d2, err := e.LoadOrPrepare(path2)
	if err != nil {
		return 0, SimDetails{}, err
	}
	score, details := e.Compare(d1, d2)
	return score, details, nil
}
