package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/image/draw"
)

func snapshotNRGBA(img *image.NRGBA) []byte {
	return append([]byte(nil), img.Pix...)
}

func pixelsEqual(a, b image.Image) bool {
	ba, bb := a.Bounds(), b.Bounds()
	if ba.Dx() != bb.Dx() || ba.Dy() != bb.Dy() {
		return false
	}
	for y := 0; y < ba.Dy(); y++ {
		for x := 0; x < ba.Dx(); x++ {
			ca := color.NRGBAModel.Convert(a.At(ba.Min.X+x, ba.Min.Y+y)).(color.NRGBA)
			cb := color.NRGBAModel.Convert(b.At(bb.Min.X+x, bb.Min.Y+y)).(color.NRGBA)
			if ca != cb {
				return false
			}
		}
	}
	return true
}

func writeCachePNG(t testing.TB, path string, im image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	err = png.Encode(f, im)
	closeErr := f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

func writeCacheLib(t testing.TB, dir string, n, size int) []FileInfo {
	t.Helper()
	files := make([]FileInfo, n)
	for i := range files {
		c := color.NRGBA{R: uint8(40 + i*20), G: uint8(80 + i*10), B: uint8(120 - i*5), A: 255}
		im := solidImage(image.Rect(0, 0, size, size), c)
		path := filepath.Join(dir, fmt.Sprintf("lib-%02d.png", i))
		writeCachePNG(t, path, im)
		files[i] = FileInfo{Filename: path, R: c.R, G: c.G, B: c.B}
	}
	return files
}

func TestTileCacheNoMutationAndVisualParity(t *testing.T) {
	dir := t.TempDir()
	files := writeCacheLib(t, dir, 3, 8)
	cache := newDecodedTileCache(8, "NearestNeighbor", defaultTileCacheMaxBytes)

	base, err := cache.get(files[0].Filename)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotNRGBA(base)

	plans := []tilePlan{
		{filename: files[0].Filename, src: color.RGBA{R: 255, G: 0, B: 0}, flip: false},
		{filename: files[0].Filename, src: color.RGBA{R: 0, G: 255, B: 0}, flip: true},
		{filename: files[0].Filename, src: color.RGBA{R: 0, G: 0, B: 255}, flip: false},
	}
	for _, p := range plans {
		cached, err := renderPlannedTile(p, 8, "NearestNeighbor", 1, cache)
		if err != nil {
			t.Fatal(err)
		}
		uncached, err := renderPlannedTile(p, 8, "NearestNeighbor", 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !pixelsEqual(cached, uncached) {
			t.Fatalf("cached and uncached tiles differ for flip=%v target=%v", p.flip, p.src)
		}
	}
	if !equalBytes(before, snapshotNRGBA(base)) {
		t.Fatal("cached tile mutated by adjust/flip")
	}
	hits, misses, evictions, used := cache.stats()
	if misses != 1 || hits < 1 || evictions != 0 || used <= 0 {
		t.Fatalf("stats hits=%d misses=%d evictions=%d used=%d", hits, misses, evictions, used)
	}
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTileCacheConcurrentAdjustFlip(t *testing.T) {
	dir := t.TempDir()
	files := writeCacheLib(t, dir, 2, 8)
	cache := newDecodedTileCache(8, "NearestNeighbor", defaultTileCacheMaxBytes)
	base, err := cache.get(files[0].Filename)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotNRGBA(base)

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := tilePlan{
				filename: files[0].Filename,
				src:      color.RGBA{R: uint8(i * 7), G: 200, B: uint8(255 - i*3)},
				flip:     i%2 == 0,
			}
			strength := 0.25
			if i%3 == 0 {
				strength = 0
			}
			got, err := renderPlannedTile(p, 8, "NearestNeighbor", strength, cache)
			if err != nil {
				errCh <- err
				return
			}
			want, err := renderPlannedTile(p, 8, "NearestNeighbor", strength, nil)
			if err != nil {
				errCh <- err
				return
			}
			if !pixelsEqual(got, want) {
				errCh <- fmt.Errorf("mismatch i=%d", i)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if !equalBytes(before, snapshotNRGBA(base)) {
		t.Fatal("concurrent adjust/flip mutated cache")
	}
}

func TestTileCacheLRUEviction(t *testing.T) {
	dir := t.TempDir()
	files := writeCacheLib(t, dir, 3, 8)
	// 8*8*4 = 256 bytes per tile; cap fits exactly two tiles.
	cache := newDecodedTileCache(8, "NearestNeighbor", 512)
	for i := 0; i < 3; i++ {
		if _, err := cache.get(files[i].Filename); err != nil {
			t.Fatal(err)
		}
	}
	hits, misses, evictions, used := cache.stats()
	if misses != 3 || evictions != 1 || used != 512 {
		t.Fatalf("after fill: hits=%d misses=%d evictions=%d used=%d", hits, misses, evictions, used)
	}
	// First file should have been evicted; reloading it is a miss and evicts another.
	if _, err := cache.get(files[0].Filename); err != nil {
		t.Fatal(err)
	}
	hits, misses, evictions, used = cache.stats()
	if misses != 4 || evictions != 2 || hits != 0 {
		t.Fatalf("after reload: hits=%d misses=%d evictions=%d used=%d", hits, misses, evictions, used)
	}
}

func TestTileCacheDisabledAndOversized(t *testing.T) {
	if cache := newDecodedTileCache(8, "NearestNeighbor", 0); cache != nil {
		t.Fatal("zero cap should disable the cache")
	}
	dir := t.TempDir()
	files := writeCacheLib(t, dir, 1, 8)
	cache := newDecodedTileCache(8, "NearestNeighbor", 1) // smaller than one tile
	img, err := cache.get(files[0].Filename)
	if err != nil || img == nil {
		t.Fatalf("oversized tile should still load: %v", err)
	}
	_, misses, evictions, used := cache.stats()
	if misses != 1 || evictions != 0 || used != 0 || len(cache.entries) != 0 {
		t.Fatalf("oversized tile was cached: misses=%d evictions=%d used=%d entries=%d", misses, evictions, used, len(cache.entries))
	}
}

func TestEnhancedRenderCacheMatchesUncached(t *testing.T) {
	dir := t.TempDir()
	files := writeCacheLib(t, dir, 6, 8)
	idx := NewColorIndex(files)
	src := solidImage(image.Rect(3, 5, 11, 11), color.NRGBA{R: 80, G: 90, B: 100, A: 255})
	opts := MosaicOptions{AvoidRepeat: 1, ColorSpace: "lab", ColorAdjust: 0.25}
	// Freeze planned flips so cached/uncached comparisons are deterministic.
	plans, _, err := planTiles(src, idx, opts)
	if err != nil {
		t.Fatal(err)
	}
	bounds := image.Rect(0, 0, 8*8, 6*8)
	cachedDst := image.NewRGBA(bounds)
	uncachedDst := image.NewRGBA(bounds)
	var firstErr error
	var once sync.Once
	render := func(dst *image.RGBA, cacheBytes int64) {
		cache := newDecodedTileCache(8, "NearestNeighbor", cacheBytes)
		wp := NewWorkerPool(4, 16, func(p tilePlan) {
			tile, err := renderPlannedTile(p, 8, "NearestNeighbor", opts.ColorAdjust, cache)
			if err != nil {
				once.Do(func() { firstErr = err })
				return
			}
			draw.Copy(dst, image.Pt(p.x*8, p.y*8), tile, tile.Bounds(), draw.Over, nil)
		})
		for _, p := range plans {
			wp.Submit(p)
		}
		wp.Stop()
	}
	render(cachedDst, defaultTileCacheMaxBytes)
	render(uncachedDst, 0)
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	if !pixelsEqual(cachedDst, uncachedDst) {
		t.Fatal("cached and uncached mosaics differ")
	}
}

func BenchmarkEnhancedRenderCache(b *testing.B) {
	dir := b.TempDir()
	files := make([]FileInfo, 16)
	for i := range files {
		c := color.NRGBA{R: uint8(30 + i*10), G: uint8(60 + i*8), B: uint8(200 - i*7), A: 255}
		path := filepath.Join(dir, fmt.Sprintf("b-%02d.png", i))
		writeCachePNG(b, path, solidImage(image.Rect(0, 0, 32, 32), c))
		files[i] = FileInfo{Filename: path, R: c.R, G: c.G, B: c.B}
	}
	idx := NewColorIndex(files)
	src := solidImage(image.Rect(0, 0, 24, 24), color.NRGBA{R: 90, G: 100, B: 110, A: 255})
	opts := MosaicOptions{AvoidRepeat: 1, ColorSpace: "lab", ColorAdjust: 0.25}
	const pixelsize = 16
	dstW, dstH := 24*pixelsize, 24*pixelsize

	for _, tc := range []struct {
		name  string
		bytes int64
	}{
		{"uncached", 0},
		{"cached", defaultTileCacheMaxBytes},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
				if err := renderPlannedWithCache(src, dst, idx, 4, pixelsize, "NearestNeighbor", opts, tc.bytes); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestTileCacheSingleflight(t *testing.T) {
	dir := t.TempDir()
	files := writeCacheLib(t, dir, 1, 16)
	cache := newDecodedTileCache(16, "NearestNeighbor", defaultTileCacheMaxBytes)

	var started sync.WaitGroup
	started.Add(1)
	var mid sync.WaitGroup
	mid.Add(8)
	var ids []*image.NRGBA
	var mu sync.Mutex
	// Wrap get via many goroutines; all should share one prepared image pointer.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mid.Done()
			started.Wait()
			img, err := cache.get(files[0].Filename)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			ids = append(ids, img)
			mu.Unlock()
		}()
	}
	mid.Wait()
	started.Done()
	wg.Wait()
	_, misses, _, _ := cache.stats()
	if misses != 1 {
		t.Fatalf("expected a single decode, misses=%d", misses)
	}
	if len(ids) != 8 {
		t.Fatalf("got %d images", len(ids))
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] != ids[0] {
			t.Fatal("concurrent gets did not share the cached image")
		}
	}
}
