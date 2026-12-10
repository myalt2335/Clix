package main

func nativeSADI16(a []int16, ai, as int, b []int16, bi, bs, w, h int) int {
	s := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			d := int(a[ai+y*as+x]) - int(b[bi+y*bs+x])
			if d < 0 {
				d = -d
			}
			s += d
		}
	}
	return s
}
func nativeSADBiI16(c []int16, ci, cs int, a []int16, ai, as int, b []int16, bi, bs, w, h int) int {
	s := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := (int(a[ai+y*as+x]) + int(b[bi+y*bs+x])) / 2
			d := int(c[ci+y*cs+x]) - p
			if d < 0 {
				d = -d
			}
			s += d
		}
	}
	return s
}
func nativeCopyBlock(d []float64, di, ds int, s []float64, si, ss, w, h int) {
	for y := 0; y < h; y++ {
		copy(d[di+y*ds:di+y*ds+w], s[si+y*ss:si+y*ss+w])
	}
}
func nativeCopyBlockBi(d []float64, di, ds int, a []float64, ai, as int, b []float64, bi, bs, w, h int) {
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			d[di+y*ds+x] = (a[ai+y*as+x] + b[bi+y*bs+x]) / 2
		}
	}
}
func nativeQuantDequant(c []float64, blocks int, q *[64]int) {
	for i := 0; i < blocks*64; i++ {
		v := intRound(c[i] / float64(q[i%64]))
		c[i] = float64(v * q[i%64])
	}
}
func nativeQuant(c []float64, blocks int, q *[64]int) []int32 {
	out := make([]int32, blocks*64)
	for i := range out {
		out[i] = int32(intRound(c[i] / float64(q[i%64])))
	}
	return out
}
func intRound(v float64) int {
	if v < 0 {
		return int(v - 0.5)
	}
	return int(v + 0.5)
}
func nativeALIXAnalyze(x []int32) (int, uint8, []int32, int) {
	p := alix2PlanChannelGo(x, make([]int32, len(x)))
	return p.order, p.k, p.res, p.cost
}
func nativeBuildYCbCr(p []byte, stride, w, h, sx, sy int, y, cb, cr, a []float64) {
	cw := (w + sx - 1) / sx
	counts := make([]int, len(cb))
	clamp := func(v int) int {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return v
	}
	for yy := 0; yy < h; yy++ {
		for x := 0; x < w; x++ {
			o := yy*stride + x*4
			r, g, b := int(p[o]), int(p[o+1]), int(p[o+2])
			yv := (19595*r + 38470*g + 7471*b + (1 << 15)) >> 16
			cv := (-11056*r - 21712*g + 32768*b + (257 << 15)) >> 16
			rv := (32768*r - 27440*g - 5328*b + (257 << 15)) >> 16
			i := yy*w + x
			ci := (yy/sy)*cw + x/sx
			y[i] = float64(clamp(yv))
			a[i] = float64(p[o+3])
			cb[ci] += float64(clamp(cv))
			cr[ci] += float64(clamp(rv))
			counts[ci]++
		}
	}
	for i := range cb {
		cb[i] /= float64(counts[i])
		cr[i] /= float64(counts[i])
	}
}
