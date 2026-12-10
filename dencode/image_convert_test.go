package main

import (
	"image"
	"testing"
)

func TestImageToNRGBAPremultipliedRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3, 1))
	copy(src.Pix, []byte{128, 0, 64, 128, 1, 1, 1, 2, 9, 8, 7, 255})
	got := imageToNRGBA(src)
	for x := 0; x < 3; x++ {
		if want := image.NewNRGBA(src.Bounds()).ColorModel().Convert(src.At(x, 0)); got.At(x, 0) != want {
			t.Fatalf("pixel %d: got %v, want %v", x, got.At(x, 0), want)
		}
	}
}
