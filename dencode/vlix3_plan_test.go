package main

import (
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildVLIX3Plan(t *testing.T) {
	for _, tc := range []struct {
		total, keyint, bframes int
		cuts, anchors          []int
	}{{300, 250, 2, nil, nil}, {300, 250, 3, []int{48, 72, 114}, []int{1, 2, 5, 47, 50, 299}}, {17, 5, 3, []int{3}, []int{4, 16}},
		{10, 250, 0, []int{9}, nil}, {1, 250, 2, nil, nil}, {64, 30, 7, []int{1, 2, 40}, []int{10, 11, 12, 39}}} {
		plans, coding := buildVLIX3Plan(tc.total, tc.keyint, tc.bframes, tc.cuts, tc.anchors)
		for _, c := range tc.cuts {
			if plans[c].ftype != vlxFrameKey {
				t.Fatalf("%+v: cut %d is not a keyframe", tc, c)
			}
		}
		if len(coding) != tc.total {
			t.Fatalf("%+v: %d frames coded, want %d", tc, len(coding), tc.total)
		}
		done := map[int]bool{}
		for _, idx := range coding {
			if done[idx] {
				t.Fatalf("%+v: frame %d coded twice", tc, idx)
			}
			p := plans[idx]
			if p.ftype != vlxFrameKey && (!done[p.refPrev] || (p.ftype != vlxFrameDelta && !done[p.refNext])) {
				t.Fatalf("%+v: frame %d coded before its references %d/%d", tc, idx, p.refPrev, p.refNext)
			}
			done[idx] = true
		}
	}
}

func TestVLIX3FileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	const n, w, h = 11, 48, 40
	src := make([]*image.NRGBA, n)
	for i := range src {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o := img.PixOffset(x, y)
				img.Pix[o] = uint8(128 + 90*math.Sin(float64(x+2*i)*0.2))
				img.Pix[o+1] = uint8(128 + 90*math.Cos(float64(y-i)*0.15))
				img.Pix[o+2] = uint8((x*5 + y*3 + i*7) & 255)
				img.Pix[o+3] = 255
			}
		}
		src[i] = img
		f, err := os.Create(filepath.Join(in, fmt.Sprintf("frame_%06d.png", i)))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	st, _, _ := buildEncodeSettings("lossless", false, 0, 0, 12, -1, -1, false, 3, map[string]bool{}, true)
	out := filepath.Join(dir, "clip.vlix")
	if err := encodeVLIX3(in, out, st, 30, 6, nil, "", "420", 20, 16, 3, true, nil); err != nil {
		t.Fatal(err)
	}
	dec := filepath.Join(dir, "dec")
	if _, err := decodeVLIX(out, dec); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		f, err := os.Open(filepath.Join(dec, fmt.Sprintf("frame_%06d.png", i)))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		se := 0.0
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, b, _ := img.At(x, y).RGBA()
				o := src[i].PixOffset(x, y)
				for c, v := range [3]uint32{r >> 8, g >> 8, b >> 8} {
					d := float64(v) - float64(src[i].Pix[o+c])
					se += d * d
				}
			}
		}
		if psnr := 10 * math.Log10(255*255*3*w*h/se); psnr < 25 {
			t.Fatalf("frame %d: %.1f dB", i, psnr)
		}
	}
}
