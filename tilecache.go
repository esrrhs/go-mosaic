package main

import (
	"container/list"
	"image"
	"os"
	"sync"

	"golang.org/x/image/draw"
)

// defaultTileCacheMaxBytes caps decoded, resized tiles kept for enhanced-mode
// rendering. 256 MiB holds thousands of typical 64×64 tiles (16 KiB each) and
// avoids retaining an entire huge library uncompressed. Least-recently used
// entries are evicted; a single tile larger than the cap is served uncached.
const defaultTileCacheMaxBytes int64 = 256 << 20

type cacheEntry struct {
	filename string
	img      *image.NRGBA
	bytes    int64
}

type tileLoad struct {
	done chan struct{}
	img  *image.NRGBA
	err  error
}

// decodedTileCache is a race-safe LRU of prepared library tiles, keyed by
// original filename. pixelsize and scalealg are fixed for the lifetime of a
// generation, so they are not part of the key. Cached images are treated as
// immutable: color adjustment and flipping must copy before writing.
type decodedTileCache struct {
	pixelsize int
	scalealg  string
	maxBytes  int64

	mu        sync.Mutex
	entries   map[string]*list.Element
	lru       *list.List
	used      int64
	inflight  map[string]*tileLoad
	hits      int
	misses    int
	evictions int
}

func newDecodedTileCache(pixelsize int, scalealg string, maxBytes int64) *decodedTileCache {
	if maxBytes <= 0 {
		return nil
	}
	return &decodedTileCache{
		pixelsize: pixelsize,
		scalealg:  scalealg,
		maxBytes:  maxBytes,
		entries:   make(map[string]*list.Element),
		lru:       list.New(),
		inflight:  make(map[string]*tileLoad),
	}
}

func imageBytes(img image.Image) int64 {
	if img == nil {
		return 0
	}
	b := img.Bounds()
	return int64(b.Dx()) * int64(b.Dy()) * 4
}

func cloneNRGBA(src image.Image) *image.NRGBA {
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

func loadPreparedTile(filename string, pixelsize int, scalealg string) (*image.NRGBA, error) {
	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	tile, _, err := image.Decode(f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	tile, err = calcImg(tile, filename, getScaler(scalealg), pixelsize)
	if err != nil {
		return nil, err
	}
	return cloneNRGBA(tile), nil
}

func (c *decodedTileCache) stats() (hits, misses, evictions int, used int64) {
	if c == nil {
		return 0, 0, 0, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses, c.evictions, c.used
}

func (c *decodedTileCache) get(filename string) (*image.NRGBA, error) {
	c.mu.Lock()
	if el, ok := c.entries[filename]; ok {
		c.lru.MoveToFront(el)
		c.hits++
		img := el.Value.(*cacheEntry).img
		c.mu.Unlock()
		return img, nil
	}
	if load, ok := c.inflight[filename]; ok {
		c.mu.Unlock()
		<-load.done
		return load.img, load.err
	}
	load := &tileLoad{done: make(chan struct{})}
	c.inflight[filename] = load
	c.misses++
	c.mu.Unlock()

	img, err := loadPreparedTile(filename, c.pixelsize, c.scalealg)

	c.mu.Lock()
	load.img, load.err = img, err
	delete(c.inflight, filename)
	if err == nil {
		c.storeLocked(filename, img)
	}
	close(load.done)
	c.mu.Unlock()
	return img, err
}

func (c *decodedTileCache) storeLocked(filename string, img *image.NRGBA) {
	if _, ok := c.entries[filename]; ok {
		c.lru.MoveToFront(c.entries[filename])
		return
	}
	size := imageBytes(img)
	if size > c.maxBytes {
		return
	}
	for c.used+size > c.maxBytes && c.lru.Len() > 0 {
		el := c.lru.Back()
		ent := el.Value.(*cacheEntry)
		c.lru.Remove(el)
		delete(c.entries, ent.filename)
		c.used -= ent.bytes
		c.evictions++
	}
	ent := &cacheEntry{filename: filename, img: img, bytes: size}
	c.entries[filename] = c.lru.PushFront(ent)
	c.used += size
}
