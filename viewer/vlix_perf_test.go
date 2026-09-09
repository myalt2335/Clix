package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestDCTScratchReuse(t *testing.T) {
	var scratch dctDecodeScratch
	var q [64]int
	for i := range q {
		q[i] = 1
	}
	for _, size := range []int{8, 17, 9, 32, 8} {
		blocks := ((size + 7) / 8) * ((size + 7) / 8)
		// With Rice k=0, +1 is 001, while zero is 1.
		var data []byte
		var cur byte
		var n uint
		for i := 0; i < blocks*64*3; i++ {
			cur = cur << 1
			if i%3 == 2 {
				cur |= 1
			}
			n++
			if n == 8 {
				data = append(data, cur)
				cur, n = 0, 0
			}
		}
		if n != 0 {
			data = append(data, cur<<(8-n))
		}
		if _, err := decodePlaneDCTRiceScratch(newBitReader(data), size, size, q, false, false, 0, false, false, false, false, &scratch); err != nil {
			t.Fatal(err)
		}
		for _, skip := range []bool{false, true} {
			out, err := decodePlaneDCTRiceScratch(newBitReader(bytes.Repeat([]byte{255}, blocks*8)), size, size, q, true, true, 0, true, false, skip, false, &scratch)
			if err != nil {
				t.Fatal(err)
			}
			for i, v := range out {
				if v != 128 {
					t.Fatalf("size %d skip %v pixel %d: %v", size, skip, i, v)
				}
			}
		}
		if _, err := decodePlaneDCTRiceScratch(newBitReader(nil), size, size, q, false, false, 0, false, false, false, false, &scratch); err == nil {
			t.Fatal("expected truncated stream error")
		}
	}
}

func TestIDCTBatchMatchesSingle(t *testing.T) {
	const blocks = 1024
	rng := rand.New(rand.NewSource(42))
	in, out := make([]float64, blocks*64), make([]float64, blocks*64)
	for b := 0; b < blocks; b++ {
		for i := 0; i < 64; i++ {
			if b%4 == 0 || (b%4 == 1 && i != 0) || (b%4 == 2 && rng.Intn(8) != 0) {
				continue
			}
			in[b*64+i] = float64(rng.Intn(65537) - 32768)
		}
	}
	idct8x8DecodeMany(in, out)
	for b := 0; b < blocks; b++ {
		var coeff [64]float64
		copy(coeff[:], in[b*64:(b+1)*64])
		want := idct8x8Decode(coeff)
		for i, v := range want {
			if out[b*64+i] != v {
				t.Fatalf("block %d sample %d: got %.17g want %.17g", b, i, out[b*64+i], v)
			}
		}
	}
}

func TestVLIXVideoHashes(t *testing.T) {
	dir := os.Getenv("CLIX_TEST_VIDEO_DIR")
	if dir == "" {
		t.Skip("set CLIX_TEST_VIDEO_DIR to exercise encoded videos")
	}
	if backend := os.Getenv("CLIX_TEST_COMPUTE"); backend != "" {
		previous := activeComputeBackend
		defer func() { activeComputeBackend = previous }()
		if err := setComputeBackend(backend); err != nil {
			t.Fatal(err)
		}
		if note := computeBackendNote(); note != "" {
			t.Fatal(note)
		}
		t.Logf("compute=%s", computeBackendName())
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.vlix"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("videos: %v (%d found)", err, len(paths))
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			vs, err := openVlixStream(path)
			if err != nil {
				t.Fatal(err)
			}
			defer vs.Close()
			h := vs.hdr
			if h.codec != "VLIX2" {
				t.Fatalf("expected VLIX2, got %q", h.codec)
			}
			digest := sha256.New()
			count := 0
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			_, err = decodeVlixV2Stream(vs.br, h.width, h.height, h.framesExpected, h.audioBytes, h.chromaMode, h.dctQuality, h.dctResQuality, h.blockDim, h.alphaEnabled, h.dctPred, h.dctZeroRun, h.dctBlockSkip, h.dctAcMag, h.dctPlaneMask, h.dctRiceK, h.dctResRiceK, h.mvRiceK, func(idx int, img image.Image) error {
				fmt.Fprintf(digest, "%d:", idx)
				digest.Write(img.(*image.RGBA).Pix)
				count++
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if count == 0 {
				t.Fatal("no frames decoded")
			}
			runtime.ReadMemStats(&after)
			t.Logf("%dx%d frames=%d sha256=%x elapsed=%s allocated/frame=%d", h.width, h.height, count, digest.Sum(nil), time.Since(start), (after.TotalAlloc-before.TotalAlloc)/uint64(count))
		})
	}
}
