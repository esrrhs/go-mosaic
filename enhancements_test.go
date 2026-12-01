package main

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestLabReferences(t *testing.T) {
	// Published sRGB/D65 reference values, rounded to 4 decimal places.
	cases := []struct {
		c    color.RGBA
		want [3]float64
	}{
		{color.RGBA{}, [3]float64{0, 0, 0}},
		{color.RGBA{R: 255, G: 255, B: 255}, [3]float64{100, 0, 0}},
		{color.RGBA{R: 255}, [3]float64{53.2408, 80.0925, 67.2032}},
		{color.RGBA{G: 255}, [3]float64{87.7347, -86.1827, 83.1793}},
		{color.RGBA{B: 255}, [3]float64{32.2970, 79.1875, -107.8602}},
	}
	for _, tc := range cases {
		got := rgbToLab(tc.c)
		for i := range got {
			if math.Abs(got[i]-tc.want[i]) > 0.001 {
				t.Fatalf("%v: Lab %v, want %v", tc.c, got, tc.want)
			}
		}
	}
	d := math.Sqrt(distanceSquared(rgbToLab(color.RGBA{R: 255}), rgbToLab(color.RGBA{G: 255})))
	if math.Abs(d-170.5652) > 0.001 {
		t.Fatalf("red-green CIE76 = %v", d)
	}
	d = math.Sqrt(distanceSquared(rgbToLab(color.RGBA{}), rgbToLab(color.RGBA{R: 255, G: 255, B: 255})))
	if math.Abs(d-100) > 0.001 {
		t.Fatalf("black-white CIE76 = %v", d)
	}
}

func TestColorTreeAgainstBruteForce(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	files := make([]FileInfo, 251)
	for i := range files {
		files[i] = FileInfo{Filename: fmt.Sprintf("%04d.png", i), R: uint8(rng.Intn(256)), G: uint8(rng.Intn(256)), B: uint8(rng.Intn(256))}
	}
	// Include coincident colors and unsorted names to exercise stable tie handling.
	files[2] = files[1]
	files[2].Filename = "0000-tie.png"
	for _, lab := range []bool{false, true} {
		tree := newColorTree(files, lab)
		for trial := 0; trial < 300; trial++ {
			c := color.RGBA{R: uint8(rng.Intn(256)), G: uint8(rng.Intn(256)), B: uint8(rng.Intn(256))}
			if trial == 0 {
				c = color.RGBA{R: files[1].R, G: files[1].G, B: files[1].B}
			}
			q := colorPoint(c, lab)
			banned := map[string]bool{}
			for _, fi := range files {
				if trial == 299 || rng.Intn(3) == 0 {
					banned[fi.Filename] = true
				}
			}
			if trial == 0 {
				banned = nil
			}
			got, ok := tree.nearest(q, banned)
			best := math.Inf(1)
			var want FileInfo
			found := false
			for _, fi := range files {
				if banned[fi.Filename] {
					continue
				}
				d := distanceSquared(q, colorPoint(color.RGBA{R: fi.R, G: fi.G, B: fi.B}, lab))
				if !found || d < best || (d == best && fi.Filename < want.Filename) {
					best, want, found = d, fi, true
				}
			}
			if ok != found || got != want {
				t.Fatalf("lab=%v trial=%d: got %v,%v want %v,%v", lab, trial, got, ok, want, found)
			}
		}
	}
	if _, ok := (*colorNode)(nil).nearest([3]float64{}, nil); ok {
		t.Fatal("nil tree matched")
	}
}

func solidImage(bounds image.Rectangle, c color.Color) *image.NRGBA {
	im := image.NewNRGBA(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			im.Set(x, y, c)
		}
	}
	return im
}
func fixtureInfos(n int) []FileInfo {
	files := make([]FileInfo, n)
	for i := range files {
		files[i] = FileInfo{Filename: fmt.Sprintf("tile-%02d.png", i), R: uint8(100 + i), G: 100, B: 100}
	}
	return files
}
func TestPlanDedupAcrossColorsAndRadius(t *testing.T) {
	src := solidImage(image.Rect(7, 9, 14, 14), color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	for _, lab := range []string{"rgb", "lab"} {
		for _, radius := range []int{1, 2} {
			files := fixtureInfos((radius + 1) * (radius + 1))
			opts := MosaicOptions{AvoidRepeat: radius, ColorSpace: lab}
			plans, fallbacks, err := planTiles(src, NewColorIndex(files), opts)
			if err != nil || fallbacks != 0 {
				t.Fatalf("%s radius=%d: err=%v fallbacks=%d", lab, radius, err, fallbacks)
			}
			for i, p := range plans {
				if p.x != i%7 || p.y != i/7 {
					t.Fatal("nonzero source origin not normalized")
				}
				for _, prev := range plans[:i] {
					if absInt(prev.x-p.x) <= radius && absInt(prev.y-p.y) <= radius && prev.filename == p.filename {
						t.Fatalf("duplicate %s near (%d,%d)", p.filename, p.x, p.y)
					}
				}
			}
			// Choices (not random flip) must not depend on worker timing or RNG state.
			again, _, _ := planTiles(src, NewColorIndex(files), opts)
			for i := range plans {
				if plans[i].filename != again[i].filename {
					t.Fatal("unstable dedup")
				}
			}
			if plans[0].filename == plans[1].filename {
				t.Fatal("failed to choose alternative RGB")
			}
		}
	}
	// Distinct filenames at the same RGB are also eligible alternatives.
	same := fixtureInfos(4)
	for i := range same {
		same[i].R = 100
	}
	plans, n, err := planTiles(src, NewColorIndex(same), MosaicOptions{AvoidRepeat: 1})
	if err != nil || n != 0 || plans[0].filename == plans[1].filename {
		t.Fatalf("same RGB alternatives failed: %v %d", err, n)
	}
}

// Black is closer in Euclidean RGB to very dark blue, but perceptually
// closer in Lab to dark gray: assert the selected mode actually changes lookup.
func TestLabNearestDiffersFromRGB(t *testing.T) {
	files := []FileInfo{
		{Filename: "blue", R: 0, G: 0, B: 10},
		{Filename: "gray", R: 10, G: 10, B: 10},
	}
	c := color.RGBA{}
	rgb, _ := newColorTree(files, false).nearest(colorPoint(c, false), nil)
	lab, _ := newColorTree(files, true).nearest(colorPoint(c, true), nil)
	if rgb.Filename != "blue" || lab.Filename != "gray" {
		t.Fatalf("RGB=%s Lab=%s", rgb.Filename, lab.Filename)
	}
}

func TestIndependentFeaturePlanning(t *testing.T) {
	files := []FileInfo{{Filename: "blue", B: 10}, {Filename: "gray", R: 10, G: 10, B: 10}}
	idx := NewColorIndex(files)
	src := solidImage(image.Rect(0, 0, 3, 2), color.NRGBA{A: 255})
	for _, tc := range []struct {
		opts MosaicOptions
		want string
	}{
		{MosaicOptions{ColorSpace: "lab"}, "gray"},
		{MosaicOptions{ColorAdjust: 0.25}, "blue"},
	} {
		plans, fallbacks, err := planTiles(src, idx, tc.opts)
		if err != nil || fallbacks != 0 {
			t.Fatalf("independent feature: %v %d", err, fallbacks)
		}
		for _, p := range plans {
			if p.filename != tc.want {
				t.Fatalf("%+v selected %s want %s", tc.opts, p.filename, tc.want)
			}
		}
	}
}

func TestPlanScarceAndEmptyLibrary(t *testing.T) {
	src := solidImage(image.Rect(0, 0, 3, 2), color.NRGBA{A: 255})
	plans, n, err := planTiles(src, NewColorIndex(fixtureInfos(1)), MosaicOptions{AvoidRepeat: 1})
	if err != nil || n != 5 || len(plans) != 6 {
		t.Fatalf("scarce fallback: %d %v %v", n, err, plans)
	}
	for _, p := range plans {
		if p.filename != "tile-00.png" {
			t.Fatal("wrong fallback")
		}
	}
	_, _, err = planTiles(src, NewColorIndex(nil), MosaicOptions{AvoidRepeat: 1})
	if err == nil {
		t.Fatal("empty library should fail")
	}
	_, _, err = planTiles(src, NewColorIndex(fixtureInfos(1)), MosaicOptions{AvoidRepeat: math.MaxInt})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOptionsValidationAndDefaults(t *testing.T) {
	for _, o := range []MosaicOptions{{}, {ColorSpace: "rgb"}} {
		if o.enabled() || o.validate() != nil {
			t.Fatalf("default changed: %v", o)
		}
	}
	for _, o := range []MosaicOptions{{AvoidRepeat: -1}, {ColorSpace: "xyz"}, {ColorAdjust: -0.1}, {ColorAdjust: 1.1}, {ColorAdjust: math.NaN()}, {ColorAdjust: math.Inf(1)}} {
		if o.validate() == nil {
			t.Fatalf("accepted invalid options %v", o)
		}
	}
}
func TestAdjustmentZeroClampingAlphaAndNoMutation(t *testing.T) {
	src := image.NewNRGBA(image.Rect(5, 6, 9, 7))
	src.SetNRGBA(5, 6, color.NRGBA{R: 250, G: 5, B: 100, A: 255})
	src.SetNRGBA(6, 6, color.NRGBA{R: 50, G: 200, B: 100, A: 255})
	src.SetNRGBA(7, 6, color.NRGBA{R: 100, G: 100, B: 100, A: 128})
	src.SetNRGBA(8, 6, color.NRGBA{R: 255, G: 255, B: 255, A: 0})
	before := append([]byte(nil), src.Pix...)
	if got := adjustTile(src, color.RGBA{R: 255}, 0); got != src {
		t.Fatal("zero must be identity")
	}
	target := color.RGBA{R: 255, G: 0, B: 110}
	out := adjustTile(src, target, 1).(*image.NRGBA)
	if got := out.NRGBAAt(5, 6); got.R != 255 || got.G != 0 {
		t.Fatalf("clamping failed: %v", got)
	}
	if got := out.NRGBAAt(7, 6); got.A != 128 || got.B != 110 {
		t.Fatalf("alpha/mean adjustment: %v", got)
	}
	if got := out.NRGBAAt(8, 6); got != (color.NRGBA{}) {
		t.Fatalf("invisible pixel gained color: %v", got)
	}
	half := adjustTile(src, target, 0.5).(*image.NRGBA)
	if got := half.NRGBAAt(7, 6); got.R != 116 || got.G != 84 || got.B != 105 {
		t.Fatalf("strength/cap: %v", got)
	}
	if !bytes.Equal(before, src.Pix) {
		t.Fatal("mutated cached source")
	}
	// Concurrent adjustment of a shared cached tile must remain read-only.
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = adjustTile(src, target, 0.3) }()
	}
	wg.Wait()
	if !bytes.Equal(before, src.Pix) {
		t.Fatal("concurrent mutation")
	}
	transparent := solidImage(image.Rect(0, 0, 2, 2), color.NRGBA{R: 255, A: 0})
	got := adjustTile(transparent, target, 1)
	if _, _, _, a := got.At(0, 0).RGBA(); a != 0 {
		t.Fatal("transparent tile became opaque")
	}
	// RGBA input must stay valid premultiplied alpha after correction.
	premul := image.NewRGBA(image.Rect(0, 0, 1, 1))
	premul.Set(0, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 128})
	corrected := adjustTile(premul, target, 1)
	r, g, b, a := corrected.At(0, 0).RGBA()
	if r > a || g > a || b > a || a != 32896 {
		t.Fatalf("invalid premultiplication %d %d %d %d", r, g, b, a)
	}
}

func writePNG(t *testing.T, path string, im image.Image) {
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
func testDatabase(t *testing.T, files []FileInfo) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "library.db")
	db, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		b, e := tx.CreateBucket([]byte("FileInfotest4"))
		if e != nil {
			return e
		}
		for _, fi := range files {
			var buf bytes.Buffer
			if e := gob.NewEncoder(&buf).Encode(fi); e != nil {
				return e
			}
			if e := b.Put([]byte(fi.Filename), buf.Bytes()); e != nil {
				return e
			}
		}
		return nil
	})
	closeErr := db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	return path
}
func readPNG(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	im, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return im
}
func TestEnhancedIntegrationAndDefaults(t *testing.T) {
	dir := t.TempDir()
	files := fixtureInfos(4)
	for i := range files {
		files[i].R = uint8(100 + i*10)
		files[i].Filename = filepath.Join(dir, files[i].Filename)
		writePNG(t, files[i].Filename, solidImage(image.Rect(0, 0, 4, 4), color.NRGBA{R: files[i].R, G: 100, B: 100, A: 255}))
	}
	db := testDatabase(t, files)
	src := solidImage(image.Rect(0, 0, 4, 3), color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	// Explicit defaults and legacy calls both retain the same RGB path/effects.
	for i, options := range [][]MosaicOptions{nil, {{ColorSpace: "rgb"}}} {
		out := filepath.Join(dir, fmt.Sprintf("default%d.png", i))
		if err := genTarget(src, out, 4, db, 4, 1, "NearestNeighbor", "test", &sync.Map{}, options...); err != nil {
			t.Fatal(err)
		}
		im := readPNG(t, out)
		for y := 0; y < 12; y++ {
			for x := 0; x < 16; x++ {
				if c := color.NRGBAModel.Convert(im.At(x, y)).(color.NRGBA); c != (color.NRGBA{R: 100, G: 100, B: 100, A: 255}) {
					t.Fatalf("default pixel changed: %v", c)
				}
			}
		}
	}
	// Non-zero source origin, Lab, radius dedup, correction, worker independence.
	src = solidImage(image.Rect(8, 9, 12, 12), color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	opts := MosaicOptions{AvoidRepeat: 1, ColorSpace: "lab", ColorAdjust: 0.25}
	plan, _, err := planTiles(src, NewColorIndex(files), opts)
	if err != nil {
		t.Fatal(err)
	}
	var prior []color.NRGBA
	for _, workers := range []int{1, 6} {
		out := filepath.Join(dir, fmt.Sprintf("enhanced%d.png", workers))
		if err := genTarget(src, out, workers, db, 4, 1, "NearestNeighbor", "test", &sync.Map{}, opts); err != nil {
			t.Fatal(err)
		}
		im := readPNG(t, out)
		var pixels []color.NRGBA
		for _, p := range plan {
			tile, err := renderPlannedTile(p, 4, "NearestNeighbor", opts.ColorAdjust, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := color.NRGBAModel.Convert(im.At(p.x*4, p.y*4)).(color.NRGBA)
			want := color.NRGBAModel.Convert(tile.At(0, 0)).(color.NRGBA)
			if got != want {
				t.Fatalf("plan not rendered: got %v want %v", got, want)
			}
			pixels = append(pixels, got)
		}
		if prior != nil && !reflect.DeepEqual(prior, pixels) {
			t.Fatal("render depends on worker count")
		}
		prior = pixels
	}
	// Scarce library falls back to the sole original filename and fills every tile.
	scarceDB := testDatabase(t, files[:1])
	scarceOut := filepath.Join(dir, "scarce.png")
	if err := genTarget(src, scarceOut, 4, scarceDB, 4, 1, "NearestNeighbor", "test", &sync.Map{}, MosaicOptions{AvoidRepeat: 2}); err != nil {
		t.Fatal(err)
	}
	scarce := readPNG(t, scarceOut)
	for y := 0; y < 12; y++ {
		for x := 0; x < 16; x++ {
			if got := color.NRGBAModel.Convert(scarce.At(x, y)).(color.NRGBA); got != (color.NRGBA{R: 100, G: 100, B: 100, A: 255}) {
				t.Fatalf("scarce output hole: %v", got)
			}
		}
	}

	// Missing image is reported rather than silently writing a partial target.
	bad := NewColorIndex([]FileInfo{{Filename: filepath.Join(dir, "missing.png")}})
	if err := renderPlanned(src, image.NewRGBA(image.Rect(0, 0, 16, 12)), bad, 2, 4, "NearestNeighbor", opts); err == nil {
		t.Fatal("missing tile not reported")
	}
}
func TestWarmLibraryConcurrentValidation(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib")
	if err := os.Mkdir(lib, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		writePNG(t, filepath.Join(lib, fmt.Sprintf("%d.png", i)), solidImage(image.Rect(0, 0, 4, 4), color.NRGBA{R: uint8(i * 30), A: 255}))
	}
	for i := 0; i < 2; i++ {
		if err := loadLib(lib, 4, filepath.Join(dir, "cache.db"), 4, "NearestNeighbor", true, "warm"); err != nil {
			t.Fatal(err)
		}
	}
}
