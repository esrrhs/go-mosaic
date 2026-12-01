package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"sort"
	"sync"

	"github.com/esrrhs/gohome/common"
	"github.com/esrrhs/gohome/loggo"
	"golang.org/x/image/draw"
)

// Zero options preserve the original RGB matching, caching and random choices.
type MosaicOptions struct {
	AvoidRepeat int
	ColorSpace  string
	ColorAdjust float64
}

func (o MosaicOptions) validate() error {
	if o.AvoidRepeat < 0 {
		return fmt.Errorf("avoid-repeat must be >= 0")
	}
	if o.ColorSpace != "" && o.ColorSpace != "rgb" && o.ColorSpace != "lab" {
		return fmt.Errorf("color-space must be rgb or lab")
	}
	if math.IsNaN(o.ColorAdjust) || math.IsInf(o.ColorAdjust, 0) || o.ColorAdjust < 0 || o.ColorAdjust > 1 {
		return fmt.Errorf("color-adjust must be between 0 and 1")
	}
	return nil
}
func (o MosaicOptions) enabled() bool {
	return o.AvoidRepeat > 0 || o.ColorSpace == "lab" || o.ColorAdjust > 0
}

// sRGB (D65) -> CIELAB. Lab distance is CIE76 (Euclidean Delta E), not CIEDE2000.
func rgbToLab(c color.RGBA) [3]float64 {
	linear := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	r, g, b := linear(c.R), linear(c.G), linear(c.B)
	f := func(t float64) float64 {
		const d = 6.0 / 29
		if t > d*d*d {
			return math.Cbrt(t)
		}
		return t/(3*d*d) + 4.0/29
	}
	x := f((0.4124564*r + 0.3575761*g + 0.1804375*b) / 0.95047)
	y := f(0.2126729*r + 0.7151522*g + 0.0721750*b)
	z := f((0.0193339*r + 0.1191920*g + 0.9503041*b) / 1.08883)
	return [3]float64{116*y - 16, 500 * (x - y), 200 * (y - z)}
}
func colorPoint(c color.RGBA, lab bool) [3]float64 {
	if lab {
		return rgbToLab(c)
	}
	return [3]float64{float64(c.R), float64(c.G), float64(c.B)}
}
func distanceSquared(a, b [3]float64) float64 {
	d0, d1, d2 := a[0]-b[0], a[1]-b[1], a[2]-b[2]
	return d0*d0 + d1*d1 + d2*d2
}

type colorNode struct {
	fi          FileInfo
	point       [3]float64
	axis        int
	left, right *colorNode
}

// Balanced k-d tree in the selected space. Filtering by original filename lets
// dedup choose the nearest *available* color, not just another exact RGB match.
func newColorTree(files []FileInfo, lab bool) *colorNode {
	points := make([]colorNode, len(files))
	for i, fi := range files {
		points[i] = colorNode{fi: fi, point: colorPoint(color.RGBA{R: fi.R, G: fi.G, B: fi.B}, lab)}
	}
	var build func([]colorNode, int) *colorNode
	build = func(p []colorNode, depth int) *colorNode {
		if len(p) == 0 {
			return nil
		}
		axis := depth % 3
		sort.Slice(p, func(i, j int) bool {
			if p[i].point[axis] == p[j].point[axis] {
				return p[i].fi.Filename < p[j].fi.Filename
			}
			return p[i].point[axis] < p[j].point[axis]
		})
		mid := len(p) / 2
		n := &p[mid]
		n.axis = axis
		n.left = build(p[:mid], depth+1)
		n.right = build(p[mid+1:], depth+1)
		return n
	}
	return build(points, 0)
}
func (tree *colorNode) nearest(q [3]float64, banned map[string]bool) (FileInfo, bool) {
	bestDistance := math.Inf(1)
	var best FileInfo
	found := false
	var search func(*colorNode)
	search = func(n *colorNode) {
		if n == nil {
			return
		}
		if !banned[n.fi.Filename] {
			d := distanceSquared(q, n.point)
			if !found || d < bestDistance || (d == bestDistance && n.fi.Filename < best.Filename) {
				best, bestDistance, found = n.fi, d, true
			}
		}
		delta := q[n.axis] - n.point[n.axis]
		near, far := n.left, n.right
		if delta > 0 {
			near, far = far, near
		}
		search(near)
		// Inclusive bound keeps all equal-distance candidates eligible for tie-break.
		if delta*delta <= bestDistance {
			search(far)
		}
	}
	search(tree)
	return best, found
}

type tilePlan struct {
	x, y     int    // output tile coordinates, relative to source bounds
	filename string // identity never changes on flip or color correction
	src      color.RGBA
	flip     bool
}

// Plan in row-major order before starting workers: no concurrent neighbor reads
// or schedule-dependent dedup decisions. Radius is Chebyshev (includes diagonals).
func planTiles(src image.Image, idx *ColorIndex, opts MosaicOptions) ([]tilePlan, int, error) {
	if err := opts.validate(); err != nil {
		return nil, 0, err
	}
	if idx.Len() == 0 {
		return nil, 0, fmt.Errorf("no images in library")
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	plans := make([]tilePlan, 0, w*h)
	lab := opts.ColorSpace == "lab"
	var tree *colorNode
	if lab || opts.AvoidRepeat > 0 {
		tree = newColorTree(idx.files, lab)
	}
	fallbacks := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, b, _ := src.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			c := color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8)}
			var filename string
			if tree != nil {
				banned := make(map[string]bool)
				// Clip radius before arithmetic to avoid overflow for very large CLI values.
				rx, ry := min(opts.AvoidRepeat, w), min(opts.AvoidRepeat, h)
				for ny := max(0, y-ry); ny <= y; ny++ {
					for nx := max(0, x-rx); nx <= min(w-1, x+rx); nx++ {
						i := ny*w + nx
						if i < len(plans) {
							banned[plans[i].filename] = true
						}
					}
				}
				q := colorPoint(c, lab)
				fi, ok := tree.nearest(q, banned)
				if !ok {
					fi, ok = tree.nearest(q, nil)
					fallbacks++
				}
				if !ok {
					return nil, fallbacks, fmt.Errorf("no available library image")
				}
				filename = fi.Filename
			} else {
				// Correction alone still uses the existing fast RGB bin index and tie pool.
				names := idx.NearestFilenames(c)
				filename = names[common.RandInt31n(len(names))]
			}
			plans = append(plans, tilePlan{x: x, y: y, filename: filename, src: c, flip: common.RandInt()%2 == 0})
		}
	}
	return plans, fallbacks, nil
}

// Shift straight sRGB channels toward the target's color, capped at 32 levels
// per channel before applying strength. Alpha-weighted means ignore invisible
// RGB; preserve alpha and never modify a shared/cached source image.
func adjustTile(src image.Image, target color.RGBA, strength float64) image.Image {
	if strength <= 0 || math.IsNaN(strength) {
		return src
	}
	strength = math.Min(strength, 1)
	bounds := src.Bounds()
	var sum [3]float64
	var weight float64
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBA64Model.Convert(src.At(x, y)).(color.NRGBA64)
			a := float64(c.A)
			weight += a
			sum[0] += float64(c.R) / 257 * a
			sum[1] += float64(c.G) / 257 * a
			sum[2] += float64(c.B) / 257 * a
		}
	}
	var delta [3]float64
	if weight > 0 {
		for i, t := range []uint8{target.R, target.G, target.B} {
			delta[i] = math.Max(-32, math.Min(32, float64(t)-sum[i]/weight)) * strength
		}
	}
	clamp := func(v uint8, d float64) uint8 { return uint8(math.Round(math.Max(0, math.Min(255, float64(v)+d)))) }
	dst := image.NewNRGBA(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(src.At(x, y)).(color.NRGBA)
			if c.A == 0 {
				c = color.NRGBA{}
			} else {
				c.R = clamp(c.R, delta[0])
				c.G = clamp(c.G, delta[1])
				c.B = clamp(c.B, delta[2])
			}
			dst.SetNRGBA(x, y, c)
		}
	}
	return dst
}

func renderPlannedTile(plan tilePlan, pixelsize int, scalealg string, strength float64, cache *decodedTileCache) (image.Image, error) {
	var (
		tile image.Image
		err  error
	)
	if cache != nil {
		tile, err = cache.get(plan.filename)
	} else {
		tile, err = loadPreparedTile(plan.filename, pixelsize, scalealg)
	}
	if err != nil {
		return nil, err
	}
	tile = adjustTile(tile, plan.src, strength)
	if plan.flip {
		bounds := tile.Bounds()
		flipped := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
		for y := 0; y < bounds.Dy(); y++ {
			for x := 0; x < bounds.Dx(); x++ {
				flipped.Set(bounds.Dx()-1-x, y, tile.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
		tile = flipped
	}
	return tile, nil
}

func renderPlanned(src image.Image, dst *image.RGBA, idx *ColorIndex, workers, pixelsize int, scalealg string, opts MosaicOptions) error {
	return renderPlannedWithCache(src, dst, idx, workers, pixelsize, scalealg, opts, defaultTileCacheMaxBytes)
}

func renderPlannedWithCache(src image.Image, dst *image.RGBA, idx *ColorIndex, workers, pixelsize int, scalealg string, opts MosaicOptions, cacheBytes int64) error {
	plans, fallbacks, err := planTiles(src, idx, opts)
	if err != nil {
		return err
	}
	cache := newDecodedTileCache(pixelsize, scalealg, cacheBytes)
	loggo.Info("gen_target planned tiles=%d repeat-fallbacks=%d tile-cache-max=%dM", len(plans), fallbacks, cacheBytes/1024/1024)
	var firstErr error
	var once sync.Once
	// Shared cache of prepared tiles; each job copies before adjust/flip.
	// Writes to dst occupy disjoint pixel rectangles.
	wp := NewWorkerPool(workers, max(1, workers)*4, func(p tilePlan) {
		tile, err := renderPlannedTile(p, pixelsize, scalealg, opts.ColorAdjust, cache)
		if err != nil {
			once.Do(func() { firstErr = fmt.Errorf("render %s: %w", p.filename, err) })
			return
		}
		draw.Copy(dst, image.Pt(p.x*pixelsize, p.y*pixelsize), tile, tile.Bounds(), draw.Over, nil)
	})
	for _, p := range plans {
		wp.Submit(p)
	}
	wp.Stop()
	hits, misses, evictions, used := cache.stats()
	loggo.Info("gen_target tile cache hits=%d misses=%d evictions=%d used=%dK", hits, misses, evictions, used/1024)
	return firstErr
}
