package main

import (
	"bytes"
	"encoding/gob"
	"image/color"
	"math"

	"github.com/esrrhs/gohome/common"
	"github.com/esrrhs/gohome/loggo"
	bolt "go.etcd.io/bbolt"
)

// Color index parameters: 32 bins per RGB axis (bin size 8).
// Ephemeral acceleration structure; bolt remains source of truth on disk.
const (
	colorIndexShift = 3 // 256 >> 3 == 32 bins per axis
	colorIndexNBin  = 256 >> colorIndexShift
	colorIndexStep  = 1 << colorIndexShift
)

// ColorIndex holds FileInfo in memory and maps quantized RGB bins to entries
// so nearest-color lookup avoids a full O(N) scan for every source pixel.
type ColorIndex struct {
	files []FileInfo
	// bins maps quantized bin id -> indices into files
	bins [][]int
	// byRGB maps packed RGB -> filenames sharing that exact average color
	byRGB map[int][]string
}

func rgbKey(r, g, b uint8) int {
	return makeKey(r, g, b)
}

func quantizeRGB(r, g, b uint8) (int, int, int) {
	return int(r >> colorIndexShift), int(g >> colorIndexShift), int(b >> colorIndexShift)
}

func binID(qi, qj, qk int) int {
	return (qi*colorIndexNBin+qj)*colorIndexNBin + qk
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func chebyshev(di, dj, dk int) int {
	m := absInt(di)
	if a := absInt(dj); a > m {
		m = a
	}
	if a := absInt(dk); a > m {
		m = a
	}
	return m
}

// NewColorIndex builds an in-memory color index from a FileInfo slice.
func NewColorIndex(files []FileInfo) *ColorIndex {
	idx := &ColorIndex{
		files: files,
		bins:  make([][]int, colorIndexNBin*colorIndexNBin*colorIndexNBin),
		byRGB: make(map[int][]string, len(files)),
	}
	for i, fi := range files {
		qi, qj, qk := quantizeRGB(fi.R, fi.G, fi.B)
		id := binID(qi, qj, qk)
		idx.bins[id] = append(idx.bins[id], i)
		k := rgbKey(fi.R, fi.G, fi.B)
		idx.byRGB[k] = append(idx.byRGB[k], fi.Filename)
	}
	return idx
}

// Len returns how many FileInfo entries are indexed.
func (idx *ColorIndex) Len() int {
	if idx == nil {
		return 0
	}
	return len(idx.files)
}

// NearestFilenames returns all library filenames whose average RGB equals the
// nearest color to src (Euclidean ColorDistance). Among different RGBs that
// tie on distance, the lexicographically smallest filename wins so results are
// stable regardless of bin visit order.
func (idx *ColorIndex) NearestFilenames(src color.RGBA) []string {
	if idx == nil || len(idx.files) == 0 {
		return nil
	}

	qr, qg, qb := quantizeRGB(src.R, src.G, src.B)
	mindiff := math.MaxFloat64
	var best FileInfo
	found := false

	// Expand Chebyshev radius in bin space. After finishing radius r, any
	// unsearched point has L∞ distance >= r*step, hence Euclidean >= r*step.
	maxRadius := colorIndexNBin
	for radius := 0; radius < maxRadius; radius++ {
		for di := -radius; di <= radius; di++ {
			for dj := -radius; dj <= radius; dj++ {
				for dk := -radius; dk <= radius; dk++ {
					if chebyshev(di, dj, dk) != radius {
						continue
					}
					qi, qj, qk := qr+di, qg+dj, qb+dk
					if qi < 0 || qj < 0 || qk < 0 || qi >= colorIndexNBin || qj >= colorIndexNBin || qk >= colorIndexNBin {
						continue
					}
					for _, fiIdx := range idx.bins[binID(qi, qj, qk)] {
						fi := idx.files[fiIdx]
						diff := common.ColorDistance(src, color.RGBA{R: fi.R, G: fi.G, B: fi.B, A: 0})
						if !found || diff < mindiff || (diff == mindiff && fi.Filename < best.Filename) {
							mindiff = diff
							best = fi
							found = true
						}
					}
				}
			}
		}
		if found && float64(radius)*float64(colorIndexStep) >= mindiff {
			break
		}
	}

	if !found {
		return nil
	}
	// Same RGB always shares one bin; byRGB collects every filename with that color.
	out := idx.byRGB[rgbKey(best.R, best.G, best.B)]
	if len(out) == 0 {
		return []string{best.Filename}
	}
	return out
}

// loadFileInfosFromDB reads every FileInfo from the bolt bucket into memory.
func loadFileInfosFromDB(db *bolt.DB, bucketName string) ([]FileInfo, error) {
	var files []FileInfo
	err := db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketName))
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			dec := gob.NewDecoder(bytes.NewBuffer(v))
			var fi FileInfo
			if err := dec.Decode(&fi); err != nil {
				loggo.Error("loadFileInfosFromDB Decode fail %s %s", string(k), err)
				return nil
			}
			files = append(files, fi)
			return nil
		})
	})
	return files, err
}

// buildColorIndexFromDB loads FileInfo rows and builds the color index.
func buildColorIndexFromDB(db *bolt.DB, bucketName string) (*ColorIndex, error) {
	files, err := loadFileInfosFromDB(db, bucketName)
	if err != nil {
		return nil, err
	}
	return NewColorIndex(files), nil
}
