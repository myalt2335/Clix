package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func writeVLIX3TestClip(t *testing.T, dir string, n, w, h int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o := img.PixOffset(x, y)
				img.Pix[o] = uint8(128 + 90*math.Sin(float64(x+3*i)*0.11)*math.Cos(float64(y)*0.07))
				img.Pix[o+1] = uint8(128 + 90*math.Cos(float64(y-2*i)*0.09))
				img.Pix[o+2] = uint8((x*5 + y*3 + i*7) & 255)
				img.Pix[o+3] = 255
			}
		}
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("frame_%06d.png", i)))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

func TestVLIX3Deterministic(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	writeVLIX3TestClip(t, in, 24, 320, 240)
	st, _, _ := buildEncodeSettings("lossless", false, 0, 0, 12, -1, -1, false, 3, map[string]bool{}, true)

	prev := vlx3TargetKbps
	defer func() { vlx3TargetKbps = prev }()
	for _, kbps := range []float64{0, 400} {
		vlx3TargetKbps = kbps
		var files [2][]byte
		for run := range files {
			out := filepath.Join(dir, fmt.Sprintf("clip_%v_%d.vlix", kbps, run))
			if err := encodeVLIX3(in, out, st, 30, 250, nil, "", "420", 28, 16, 3, false, nil); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			files[run] = b
		}
		if !bytes.Equal(files[0], files[1]) {
			t.Fatalf("target %v kbit/s: two encodes differ (%d vs %d bytes)", kbps, len(files[0]), len(files[1]))
		}
	}
}
