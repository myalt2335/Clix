package main

import (
	"runtime"
	"sync"
	"unsafe"
)

func scatterDCTBlocks(blocks, out []float64, w, h int, center, clamp, add bool) {
	scatterDCTBlockRange(blocks, out, w, h, 0, center, clamp, add)
}

func scatterDCTBlockRange[T float32 | float64](blocks []T, out []float64, w, h, firstBlock int, center, clamp, add bool) {
	bw, count := (w+7)/8, len(blocks)/64
	process := func(first, last int) {
		if w > 0 && h > 0 && firstBlock >= 0 && firstBlock+last <= bw*((h+7)/8) && len(out) >= w*h && len(blocks) > 0 {
			if scatterDCTNativeRaw(unsafe.Pointer(&blocks[0]), unsafe.Sizeof(blocks[0]) == 4, out, w, h, firstBlock, first, last, center, clamp, add) {
				return
			}
		}
		for block := first; block < last; block++ {
			absolute := firstBlock + block
			by, bx := absolute/bw, absolute%bw
			hh, ww := min(8, h-by*8), min(8, w-bx*8)
			base := block * 64
			for y := 0; y < hh; y++ {
				src := blocks[base+y*8 : base+y*8+ww]
				off := (by*8+y)*w + bx*8
				dst := out[off : off+ww]
				switch {
				case add:
					for x, sample := range src {
						v := float64(sample)
						v = dst[x] + v
						if v < 0 {
							v = 0
						} else if v > 255 {
							v = 255
						}
						dst[x] = float64(int(v + 0.5))
					}
				case clamp:
					for x, sample := range src {
						v := float64(sample)
						if center {
							v += 128
						}
						if v < 0 {
							v = 0
						} else if v > 255 {
							v = 255
						}
						dst[x] = float64(int(v + 0.5))
					}
				case center:
					for x, sample := range src {
						v := float64(sample)
						dst[x] = v + 128
					}
				default:
					for x, sample := range src {
						dst[x] = float64(sample)
					}
				}
			}
		}
	}
	workers := min(runtime.GOMAXPROCS(0), max(1, count*64/32768))
	if workers <= 1 {
		process(0, count)
		return
	}
	chunk := (count + workers - 1) / workers
	var wg sync.WaitGroup
	for first := 0; first < count; first += chunk {
		last := min(count, first+chunk)
		wg.Add(1)
		go func(first, last int) { defer wg.Done(); process(first, last) }(first, last)
	}
	wg.Wait()
}
