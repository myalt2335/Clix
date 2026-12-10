package main

import (
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

func TestDecodeRecentColorAfterPaletteReference(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "palette-cache.clix.raw")
	output := filepath.Join(dir, "palette-cache.png")
	raw := "CLIX 2.14\nRES=4x1\nMODE=lossless\nPAL=FF0000FF,0000FFFF\n\nk0 k1 c1 c1\n"
	if err := os.WriteFile(input, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	if err := decodeCLIX(input, output); err != nil {
		t.Fatalf("decodeCLIX: %v", err)
	}
	got := loadNRGBA(t, output)
	want := []color.NRGBA{
		{R: 255, A: 255}, {B: 255, A: 255},
		{R: 255, A: 255}, {B: 255, A: 255},
	}
	for x, px := range want {
		if actual := got.NRGBAAt(x, 0); actual != px {
			t.Fatalf("pixel %d = %#v, want %#v", x, actual, px)
		}
	}
}
