package main

import "math"

func zoomTransform(scale, offsetX, offsetY, cx, cy, factor, minScale float64) (float64, float64, float64) {
	if scale <= 0 || factor <= 0 {
		return scale, offsetX, offsetY
	}
	newScale := math.Max(minScale, scale*factor)
	actualFactor := newScale / scale
	return newScale,
		cx - (cx-offsetX)*actualFactor,
		cy - (cy-offsetY)*actualFactor
}
