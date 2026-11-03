package main

import (
	"image/color"
	"math"
	"path/filepath"
	"sort"
	"testing"

	"github.com/esrrhs/gohome/common"
)

func bruteNearestFilenames(files []FileInfo, src color.RGBA) []string {
	mindiff := math.MaxFloat64
	var best FileInfo
	found := false
	for _, fi := range files {
		diff := common.ColorDistance(src, color.RGBA{R: fi.R, G: fi.G, B: fi.B, A: 0})
		if !found || diff < mindiff || (diff == mindiff && fi.Filename < best.Filename) {
			mindiff = diff
			best = fi
			found = true
		}
	}
	if !found {
		return nil
	}
	var out []string
	for _, fi := range files {
		if fi.R == best.R && fi.G == best.G && fi.B == best.B {
			out = append(out, fi.Filename)
		}
	}
	sort.Strings(out)
	return out
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestColorIndexNearestExactAndNeighbors(t *testing.T) {
	files := []FileInfo{
		{Filename: "a.png", R: 10, G: 10, B: 10},
		{Filename: "b.png", R: 10, G: 10, B: 10}, // same color, both must be returned
		{Filename: "c.png", R: 200, G: 10, B: 10},
		{Filename: "d.png", R: 10, G: 200, B: 10},
		{Filename: "e.png", R: 10, G: 10, B: 200},
		{Filename: "f.png", R: 128, G: 128, B: 128},
	}
	idx := NewColorIndex(files)

	got := sortedCopy(idx.NearestFilenames(color.RGBA{R: 12, G: 11, B: 9, A: 0}))
	want := []string{"a.png", "b.png"}
	if len(got) != len(want) {
		t.Fatalf("exact-ish nearest: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("exact-ish nearest: got %v want %v", got, want)
		}
	}

	got = sortedCopy(idx.NearestFilenames(color.RGBA{R: 255, G: 0, B: 0, A: 0}))
	want = []string{"c.png"}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("far red nearest: got %v want %v", got, want)
	}

	got = sortedCopy(idx.NearestFilenames(color.RGBA{R: 120, G: 130, B: 125, A: 0}))
	want = []string{"f.png"}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("gray nearest: got %v want %v", got, want)
	}
}

func TestColorIndexMatchesBruteForce(t *testing.T) {
	files := []FileInfo{
		{Filename: "n0.png", R: 0, G: 0, B: 0},
		{Filename: "n1.png", R: 255, G: 255, B: 255},
		{Filename: "n2.png", R: 255, G: 0, B: 0},
		{Filename: "n3.png", R: 0, G: 255, B: 0},
		{Filename: "n4.png", R: 0, G: 0, B: 255},
		{Filename: "n5.png", R: 64, G: 64, B: 64},
		{Filename: "n6.png", R: 64, G: 64, B: 64},
		{Filename: "n7.png", R: 7, G: 200, B: 90},
		{Filename: "n8.png", R: 190, G: 20, B: 240},
		{Filename: "n9.png", R: 40, G: 180, B: 220},
		{Filename: "n10.png", R: 1, G: 2, B: 3},
		{Filename: "n11.png", R: 250, G: 128, B: 64},
	}
	idx := NewColorIndex(files)

	queries := []color.RGBA{
		{R: 0, G: 0, B: 0, A: 0},
		{R: 255, G: 255, B: 255, A: 0},
		{R: 250, G: 5, B: 5, A: 0},
		{R: 70, G: 60, B: 65, A: 0},
		{R: 10, G: 190, B: 100, A: 0},
		{R: 100, G: 100, B: 100, A: 0},
		{R: 3, G: 3, B: 3, A: 0},
		{R: 240, G: 130, B: 70, A: 0},
		{R: 128, G: 0, B: 128, A: 0},
	}

	for _, q := range queries {
		got := sortedCopy(idx.NearestFilenames(q))
		want := bruteNearestFilenames(files, q)
		if len(got) != len(want) {
			t.Fatalf("query %+v: got %v want %v", q, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("query %+v: got %v want %v", q, got, want)
			}
		}
	}
}

func TestColorIndexEmpty(t *testing.T) {
	idx := NewColorIndex(nil)
	if got := idx.NearestFilenames(color.RGBA{R: 1, G: 2, B: 3, A: 0}); got != nil {
		t.Fatalf("expected nil for empty index, got %v", got)
	}
	if NewColorIndex(nil).Len() != 0 {
		t.Fatalf("expected Len 0")
	}
}

func TestColorIndexTieBreakByFilename(t *testing.T) {
	// Two different colors at identical distance from mid gray along different axes.
	// Distance from (128,128,128) to (118,128,128) and (138,128,128) are equal.
	files := []FileInfo{
		{Filename: "z-later.png", R: 138, G: 128, B: 128},
		{Filename: "a-earlier.png", R: 118, G: 128, B: 128},
	}
	idx := NewColorIndex(files)
	got := idx.NearestFilenames(color.RGBA{R: 128, G: 128, B: 128, A: 0})
	if len(got) != 1 || got[0] != "a-earlier.png" {
		t.Fatalf("tie break: got %v, want [a-earlier.png]", got)
	}
}

func TestColorIndexSameColorMultipleFiles(t *testing.T) {
	files := []FileInfo{
		{Filename: filepath.Join("lib", "one.png"), R: 50, G: 60, B: 70},
		{Filename: filepath.Join("lib", "two.png"), R: 50, G: 60, B: 70},
		{Filename: filepath.Join("lib", "other.png"), R: 0, G: 0, B: 0},
	}
	idx := NewColorIndex(files)
	got := sortedCopy(idx.NearestFilenames(color.RGBA{R: 51, G: 61, B: 69, A: 0}))
	want := sortedCopy([]string{files[0].Filename, files[1].Filename})
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v want %v", got, want)
	}
}
