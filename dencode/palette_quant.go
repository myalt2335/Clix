package main

import (
	"image"
	"image/color"
	"image/draw"
)

func weightedRGBPalette(img *image.NRGBA, n int) color.Palette {
	type bin struct {
		key              int
		count            int64
		rsum, gsum, bsum int64
	}
	const bins = 32 * 32 * 32
	counts := make([]int64, bins)
	rsum, gsum, bsum := make([]int64, bins), make([]int64, bins), make([]int64, bins)
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		o := img.PixOffset(b.Min.X, y)
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, a := img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3]
			if a == 0 {
				r, g, bl = 0, 0, 0
			}
			key := int(r>>3)<<10 | int(g>>3)<<5 | int(bl>>3)
			counts[key]++
			rsum[key] += int64(r)
			gsum[key] += int64(g)
			bsum[key] += int64(bl)
			o += 4
		}
	}
	active := make([]bin, 0, bins)
	for key, count := range counts {
		if count > 0 {
			active = append(active, bin{key, count, rsum[key], gsum[key], bsum[key]})
		}
	}
	if n > len(active) {
		n = len(active)
	}
	if n <= 0 {
		return nil
	}
	type center struct{ r, g, b int64 }
	centers := make([]center, 0, n)
	first := 0
	for i := 1; i < len(active); i++ {
		if active[i].count > active[first].count {
			first = i
		}
	}
	avg := func(v bin) center { return center{v.rsum / v.count, v.gsum / v.count, v.bsum / v.count} }
	centers = append(centers, avg(active[first]))
	dist := func(v bin, c center) int64 {
		r, g, bl := v.rsum/v.count, v.gsum/v.count, v.bsum/v.count
		dr, dg, db := r-c.r, g-c.g, bl-c.b
		return dr*dr + dg*dg + db*db
	}
	nearest := make([]int64, len(active))
	for i, v := range active {
		nearest[i] = dist(v, centers[0])
	}
	for len(centers) < n {
		pick, score := 0, int64(-1)
		for i := range active {
			if s := nearest[i]; s > score {
				pick, score = i, s
			}
		}
		c := avg(active[pick])
		centers = append(centers, c)
		for i, v := range active {
			if d := dist(v, c); d < nearest[i] {
				nearest[i] = d
			}
		}
	}
	assign := make([]int, len(active))
	for iteration := 0; iteration < 5; iteration++ {
		cr, cg, cb, cw := make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n)
		changed := false
		for i, v := range active {
			best, bestD := 0, dist(v, centers[0])
			for j := 1; j < n; j++ {
				if d := dist(v, centers[j]); d < bestD {
					best, bestD = j, d
				}
			}
			if iteration == 0 || assign[i] != best {
				changed = true
				assign[i] = best
			}
			cr[best] += v.rsum
			cg[best] += v.gsum
			cb[best] += v.bsum
			cw[best] += v.count
		}
		for i := range centers {
			if cw[i] > 0 {
				centers[i] = center{cr[i] / cw[i], cg[i] / cw[i], cb[i] / cw[i]}
			}
		}
		if !changed {
			break
		}
	}
	pal := make(color.Palette, len(centers))
	for i, c := range centers {
		pal[i] = color.NRGBA{uint8(c.r), uint8(c.g), uint8(c.b), 255}
	}
	return pal
}

func paletteQuantizeNRGBA(img *image.NRGBA, paletteSize int, dither bool) *image.NRGBA {
	bounds := img.Bounds()
	pal := weightedRGBPalette(img, paletteSize)
	paletted := image.NewPaletted(bounds, pal)
	if dither {
		opaque := image.NewNRGBA(bounds)
		copy(opaque.Pix, img.Pix)
		for i := 3; i < len(opaque.Pix); i += 4 {
			opaque.Pix[i] = 255
		}
		draw.FloydSteinberg.Draw(paletted, bounds, opaque, bounds.Min)
	} else {
		var lut [32 * 32 * 32]uint8
		var set [32 * 32 * 32]bool
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			src := img.PixOffset(bounds.Min.X, y)
			dst := paletted.PixOffset(bounds.Min.X, y)
			for x := 0; x < bounds.Dx(); x++ {
				r, g, b := img.Pix[src], img.Pix[src+1], img.Pix[src+2]
				key := int(r>>3)<<10 | int(g>>3)<<5 | int(b>>3)
				if !set[key] {
					best, bestD := 0, int64(1<<62)
					for i, pc := range pal {
						c := color.NRGBAModel.Convert(pc).(color.NRGBA)
						dr, dg, db := int64(r)-int64(c.R), int64(g)-int64(c.G), int64(b)-int64(c.B)
						if d := dr*dr + dg*dg + db*db; d < bestD {
							best, bestD = i, d
						}
					}
					lut[key], set[key] = uint8(best), true
				}
				paletted.Pix[dst+x] = lut[key]
				src += 4
			}
		}
	}
	out := imageToNRGBA(paletted)
	if !dither {
		for y := bounds.Min.Y + 1; y < bounds.Max.Y-1; y++ {
			for x := bounds.Min.X + 1; x < bounds.Max.X-1; x++ {
				minR, minG, minB := uint8(255), uint8(255), uint8(255)
				maxR, maxG, maxB := uint8(0), uint8(0), uint8(0)
				for yy := y - 1; yy <= y+1; yy++ {
					o := img.PixOffset(x-1, yy)
					for xx := x - 1; xx <= x+1; xx++ {
						r, g, b := img.Pix[o], img.Pix[o+1], img.Pix[o+2]
						minR, minG, minB = min(minR, r), min(minG, g), min(minB, b)
						maxR, maxG, maxB = max(maxR, r), max(maxG, g), max(maxB, b)
						o += 4
					}
				}
				if maxR-minR > 12 || maxG-minG > 12 || maxB-minB > 12 {
					continue
				}
				s, d := img.PixOffset(x, y), out.PixOffset(x, y)
				dr, dg, db := int(img.Pix[s])-int(out.Pix[d]), int(img.Pix[s+1])-int(out.Pix[d+1]), int(img.Pix[s+2])-int(out.Pix[d+2])
				if dr*dr+dg*dg+db*db > 12 {
					copy(out.Pix[d:d+3], img.Pix[s:s+3])
				}
			}
		}
	}
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		src, dst := img.PixOffset(bounds.Min.X, y), out.PixOffset(bounds.Min.X, y)
		for x := 0; x < bounds.Dx(); x++ {
			out.Pix[dst+3] = img.Pix[src+3]
			src += 4
			dst += 4
		}
	}
	return out
}
