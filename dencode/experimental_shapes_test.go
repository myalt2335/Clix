package main

import (
	"strings"
	"testing"
)

func TestExperimentalRoundedRectanglePrimitive(t *testing.T) {
	w, h, radius := 13, 9, 3
	mask := make([]bool, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			mask[y*w+x] = clixRoundedRectContains(x, y, w, h, radius)
		}
	}
	got, ok := clixMatchRoundedRectMask(mask, w, h)
	if !ok {
		t.Fatalf("rounded rectangle was not matched")
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if mask[y*w+x] != clixRoundedRectContains(x, y, w, h, got) {
				t.Fatalf("matched radius %d does not reproduce source mask", got)
			}
		}
	}
}

func TestExperimentalDiagonalLinePrimitiveAndConnectivity(t *testing.T) {
	const w, h = 15, 11
	base, ink := RGBA{255, 255, 255, 255}, RGBA{12, 34, 56, 255}
	pixels := make([]RGBA, w*h)
	for i := range pixels {
		pixels[i] = base
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if clixLineContains(x, y, 2, 2, 12, 8, 1) {
				pixels[y*w+x] = ink
			}
		}
	}
	components := buildCLIXComponentsForBase(pixels, w, h, base)
	if len(components) != 1 {
		t.Fatalf("diagonal stroke split into %d components; want 1", len(components))
	}
	tokens, _ := buildCLIXShapeTokensForBase(pixels, w, h, base, rgbaToCLIXToken(base), false, false)
	if !strings.Contains(strings.Join(tokens, " "), "@L,") {
		t.Fatalf("shape plan did not select a line primitive: %v", tokens)
	}
}
