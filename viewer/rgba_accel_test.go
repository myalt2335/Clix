package main

import (
	"image"
	"math/rand"
	"testing"
)

func TestRGBANativeAllColors(t *testing.T) {
	const n = 256 * 256
	p := ycbcrPlanes{w: 256, h: 256, cw: 256, ch: 256, mode: "444", y: make([]float64, n), cb: make([]float64, n), cr: make([]float64, n)}
	img := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for i := range p.y {
		p.y[i] = float64(i % 256)
		p.cr[i] = float64(i / 256)
	}
	for cb := 0; cb < 256; cb++ {
		for i := range p.cb {
			p.cb[i] = float64(cb)
		}
		if !planesToRGBARowsNative(p, img, 0, 256) {
			t.Skip("native AVX2 conversion unavailable")
		}
		for i := 0; i < n; i++ {
			r, g, b := vlxYCbCrToRGB(uint8(i%256), uint8(cb), uint8(i/256))
			if img.Pix[i*4] != r || img.Pix[i*4+1] != g || img.Pix[i*4+2] != b || img.Pix[i*4+3] != 255 {
				t.Fatalf("YCbCr=(%d,%d,%d): got %v want %v", i%256, cb, i/256, img.Pix[i*4:i*4+4], []byte{r, g, b, 255})
			}
		}
	}
}

func TestRGBAMatchesScalar(t *testing.T) {
	rng := rand.New(rand.NewSource(93))
	for _, mode := range []string{"420", "422", "444"} {
		for _, w := range []int{1, 3, 4, 7, 8, 17, 256} {
			for _, alpha := range []bool{false, true} {
				const h = 19
				sx, sy := 1, 1
				if mode != "444" {
					sx = 2
				}
				if mode == "420" {
					sy = 2
				}
				p := ycbcrPlanes{w: w, h: h, cw: (w + sx - 1) / sx, ch: (h + sy - 1) / sy, mode: mode}
				p.y = make([]float64, w*h)
				p.cb, p.cr = make([]float64, p.cw*p.ch), make([]float64, p.cw*p.ch)
				if alpha {
					p.a = make([]float64, w*h)
				}
				for _, plane := range [][]float64{p.y, p.cb, p.cr, p.a} {
					for i := range plane {
						plane[i] = float64(rng.Intn(256)) + 0.25
					}
				}
				got := planesToRGBA(p)
				want := image.NewRGBA(image.Rect(0, 0, w, h))
				for y := 0; y < h; y++ {
					for x := 0; x < w; x++ {
						i, c := y*w+x, (y/sy)*p.cw+x/sx
						r, g, b := vlxYCbCrToRGB(uint8(p.y[i]), uint8(p.cb[c]), uint8(p.cr[c]))
						copy(want.Pix[i*4:i*4+4], []byte{r, g, b, vlxAlphaAt(p.a, i)})
					}
				}
				for i, v := range want.Pix {
					if got.Pix[i] != v {
						t.Fatalf("mode=%s width=%d alpha=%v byte=%d: %d != %d", mode, w, alpha, i, got.Pix[i], v)
					}
				}
			}
		}
	}
}
