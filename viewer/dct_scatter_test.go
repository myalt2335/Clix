package main

import (
	"math/rand"
	"testing"
)

func TestScatterDCTMatchesSeparateReconstruction(t *testing.T) {
	rng := rand.New(rand.NewSource(79))
	for _, size := range [][2]int{{1, 1}, {9, 17}, {513, 129}} {
		w, h := size[0], size[1]
		bw, bh := (w+7)/8, (h+7)/8
		blocks := make([]float64, bw*bh*64)
		for i := range blocks {
			blocks[i] = float64(rng.Intn(2049)-1024) / 4
		}
		for _, mode := range [][3]bool{{false, false, false}, {true, false, false}, {false, true, false}, {true, true, false}, {false, true, true}} {
			center, clamp, add := mode[0], mode[1], mode[2]
			got, want := make([]float64, w*h), make([]float64, w*h)
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					i := y*w + x
					got[i] = float64(rng.Intn(1021)) / 4
					v := blocks[((y/8)*bw+x/8)*64+(y%8)*8+x%8]
					if center {
						v += 128
					}
					if add {
						v = got[i] + v
					}
					if clamp {
						if v < 0 {
							v = 0
						} else if v > 255 {
							v = 255
						}
						v = float64(int(v + 0.5))
					}
					want[i] = v
				}
			}
			scatterDCTBlocks(blocks, got, w, h, center, clamp, add)
			for i, v := range want {
				if got[i] != v {
					t.Fatalf("size %v mode %v pixel %d: %v != %v", size, mode, i, got[i], v)
				}
			}
		}
	}
}

func TestScatterFloat32Chunks(t *testing.T) {
	const w, h = 513, 129
	bw, bh := (w+7)/8, (h+7)/8
	in := make([]float32, bw*bh*64)
	rng := rand.New(rand.NewSource(90))
	for i := range in {
		in[i] = float32(rng.Intn(4097)-2048) / 7
	}
	for _, mode := range [][3]bool{{false, false, false}, {true, true, false}, {false, true, true}} {
		got, want := make([]float64, w*h), make([]float64, w*h)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				i := y*w + x
				got[i] = float64(rng.Intn(1021)) / 4
				v := float64(in[((y/8)*bw+x/8)*64+(y%8)*8+x%8])
				if mode[2] {
					v = got[i] + v
				} else if mode[0] {
					v += 128
				}
				if mode[1] {
					if v < 0 {
						v = 0
					} else if v > 255 {
						v = 255
					}
					v = float64(int(v + 0.5))
				}
				want[i] = v
			}
		}
		for first := 0; first < bw*bh; first += 257 {
			end := min(bw*bh, first+257)
			scatterDCTBlockRange(in[first*64:end*64], got, w, h, first, mode[0], mode[1], mode[2])
		}
		for i, v := range want {
			if got[i] != v {
				t.Fatalf("mode %v sample %d: %.17g != %.17g", mode, i, got[i], v)
			}
		}
	}
}
