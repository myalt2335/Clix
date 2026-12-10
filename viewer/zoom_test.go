package main

import (
	"math"
	"testing"
)

func TestZoomAtAllowsLargeImageFitScale(t *testing.T) {
	scale, offsetX, offsetY := 0.04, 189.4, 0.0
	cx, cy := 300.0, 200.0

	scale, offsetX, offsetY = zoomTransform(scale, offsetX, offsetY, cx, cy, 1.1, 0.04)
	scale, offsetX, offsetY = zoomTransform(scale, offsetX, offsetY, cx, cy, 1/1.1, 0.04)

	assertClose(t, "scale", scale, 0.04)
	assertClose(t, "offsetX", offsetX, 189.4)
	assertClose(t, "offsetY", offsetY, 0)
}

func TestZoomAtClampUsesActualFactor(t *testing.T) {
	cx, cy := 300.0, 200.0

	scale, offsetX, offsetY := zoomTransform(0.105, 100, 50, cx, cy, 0.5, 0.1)

	assertClose(t, "scale", scale, 0.1)
	assertClose(t, "offsetX", offsetX, cx-(cx-100)*(0.1/0.105))
	assertClose(t, "offsetY", offsetY, cy-(cy-50)*(0.1/0.105))
}

func assertClose(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}
