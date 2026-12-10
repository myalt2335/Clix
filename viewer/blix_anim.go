package main

import (
	"bufio"
	"bytes"
	"clix/archivecodec"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"io"
)

const (
	blixAnimSame    = 0
	blixAnimKey     = 1
	blixAnimDelta   = 2
	blixBlockSame   = 0
	blixBlockMotion = 1
	blixBlockRaw    = 2
	blixBlockPatch  = 3
)

func blixAnimMin(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func isAnimatedBLIXRaw(raw []byte) bool {
	return bytes.HasPrefix(raw, []byte("BLIX 3.0\nANIM=1\n")) || bytes.HasPrefix(raw, []byte("BLIX 3.0\nANIM1\n"))
}
func rgbaPixels(img image.Image, w, h int) []color.RGBA {
	p := make([]color.RGBA, w*h)
	b := img.Bounds()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p[y*w+x] = color.RGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.RGBA)
		}
	}
	return p
}
func rgbaImage(p []color.RGBA, w, h int) *image.RGBA {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for i, v := range p {
		o := i * 4
		im.Pix[o] = v.R
		im.Pix[o+1] = v.G
		im.Pix[o+2] = v.B
		im.Pix[o+3] = v.A
	}
	return im
}

func decodeAnimatedBLIXRaw(raw []byte) ([]image.Image, []int, int, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	line, e := br.ReadString('\n')
	if e != nil || line != "BLIX 3.0\n" {
		return nil, nil, 0, fmt.Errorf("not animated BLIX 3.0")
	}
	line, e = br.ReadString('\n')
	if e != nil || (line != "ANIM=1\n" && line != "ANIM1\n") {
		return nil, nil, 0, fmt.Errorf("missing animation marker")
	}
	var w, h, n uint32
	var loop int32
	for _, v := range []any{&w, &h, &n, &loop} {
		if e = binary.Read(br, binary.LittleEndian, v); e != nil {
			return nil, nil, 0, e
		}
	}
	mode, e := br.ReadByte()
	if e != nil || mode > 4 {
		return nil, nil, 0, fmt.Errorf("invalid mode")
	}
	block, e := br.ReadByte()
	if e != nil || block == 0 {
		return nil, nil, 0, fmt.Errorf("invalid block size")
	}
	if _, e = br.ReadByte(); e != nil {
		return nil, nil, 0, e
	}
	if w == 0 || h == 0 || uint64(w)*uint64(h) > 1<<28 || n == 0 {
		return nil, nil, 0, fmt.Errorf("invalid dimensions/count")
	}
	var frames []image.Image
	var delays []int
	var prev []color.RGBA
	for fi := 0; fi < int(n); fi++ {
		d, e := binary.ReadUvarint(br)
		if e != nil || d == 0 {
			return nil, nil, 0, fmt.Errorf("frame %d invalid delay", fi)
		}
		kind, e := br.ReadByte()
		if e != nil {
			return nil, nil, 0, e
		}
		var pix []color.RGBA
		switch kind {
		case blixAnimSame:
			if prev == nil {
				return nil, nil, 0, fmt.Errorf("same frame without predecessor")
			}
			pix = append([]color.RGBA(nil), prev...)
		case blixAnimKey:
			ln, e := binary.ReadUvarint(br)
			if e != nil || ln > 1<<34 {
				return nil, nil, 0, fmt.Errorf("bad key length")
			}
			payload := make([]byte, int(ln))
			if _, e = io.ReadFull(br, payload); e != nil {
				return nil, nil, 0, e
			}
			img, _, e := archivecodec.DecodeBinaryImage(payload)
			if e != nil {
				return nil, nil, 0, e
			}
			if img.Bounds().Dx() != int(w) || img.Bounds().Dy() != int(h) {
				return nil, nil, 0, fmt.Errorf("key dimensions mismatch")
			}
			pix = rgbaPixels(img, int(w), int(h))
		case blixAnimDelta:
			if prev == nil {
				return nil, nil, 0, fmt.Errorf("delta without predecessor")
			}
			ln, e := binary.ReadUvarint(br)
			if e != nil || ln > 1<<34 {
				return nil, nil, 0, fmt.Errorf("bad delta length")
			}
			payload := make([]byte, int(ln))
			if _, e = io.ReadFull(br, payload); e != nil {
				return nil, nil, 0, e
			}
			r := bytes.NewReader(payload)
			pix = make([]color.RGBA, int(w)*int(h))
			for by := 0; by < int(h); by += int(block) {
				bh := blixAnimMin(int(block), int(h)-by)
				for bx := 0; bx < int(w); bx += int(block) {
					bw := blixAnimMin(int(block), int(w)-bx)
					op, e := r.ReadByte()
					if e != nil {
						return nil, nil, 0, e
					}
					dx, dy := 0, 0
					if op == blixBlockMotion {
						x, e1 := r.ReadByte()
						y, e2 := r.ReadByte()
						if e1 != nil || e2 != nil {
							return nil, nil, 0, io.ErrUnexpectedEOF
						}
						dx, dy = int(int8(x)), int(int8(y))
					}
					switch op {
					case blixBlockSame, blixBlockMotion:
						if bx+dx < 0 || by+dy < 0 || bx+dx+bw > int(w) || by+dy+bh > int(h) {
							return nil, nil, 0, fmt.Errorf("motion out of bounds")
						}
						for y := 0; y < bh; y++ {
							for x := 0; x < bw; x++ {
								pix[(by+y)*int(w)+bx+x] = prev[(by+y+dy)*int(w)+bx+x+dx]
							}
						}
					case blixBlockRaw:
						for y := 0; y < bh; y++ {
							for x := 0; x < bw; x++ {
								var q [4]byte
								if _, e = io.ReadFull(r, q[:]); e != nil {
									return nil, nil, 0, e
								}
								pix[(by+y)*int(w)+bx+x] = color.RGBA{q[0], q[1], q[2], q[3]}
							}
						}
					case blixBlockPatch:
						mask := make([]byte, (bw*bh+7)/8)
						if _, e = io.ReadFull(r, mask); e != nil {
							return nil, nil, 0, e
						}
						for y := 0; y < bh; y++ {
							for x := 0; x < bw; x++ {
								li := y*bw + x
								i := (by+y)*int(w) + bx + x
								if mask[li>>3]&(1<<uint(li&7)) == 0 {
									pix[i] = prev[i]
									continue
								}
								var q [4]byte
								if _, e = io.ReadFull(r, q[:]); e != nil {
									return nil, nil, 0, e
								}
								pix[i] = color.RGBA{q[0], q[1], q[2], q[3]}
							}
						}
					default:
						return nil, nil, 0, fmt.Errorf("invalid block opcode %d", op)
					}
				}
			}
			if r.Len() != 0 {
				return nil, nil, 0, fmt.Errorf("trailing delta data")
			}
		default:
			return nil, nil, 0, fmt.Errorf("invalid frame kind %d", kind)
		}
		frames = append(frames, rgbaImage(pix, int(w), int(h)))
		delays = append(delays, int(d))
		prev = pix
	}
	if _, e = br.ReadByte(); e != io.EOF {
		return nil, nil, 0, fmt.Errorf("trailing animation data")
	}
	return frames, delays, int(loop), nil
}

func loadAnimatedBLIX(path string) ([]image.Image, float64, bool, bool, error) {
	raw, e := clixRawFile(path)
	if e != nil {
		return nil, 0, false, false, e
	}
	if !isAnimatedBLIXRaw(raw) {
		return nil, 0, false, false, nil
	}
	frames, delays, loop, e := decodeAnimatedBLIXRaw(raw)
	if e != nil {
		return nil, 0, true, false, e
	}
	tick := 0
	for _, d := range delays {
		if tick == 0 {
			tick = d
		} else {
			tick = gcdAnim(tick, d)
		}
	}
	if tick < 1 {
		tick = 1
	}
	var expanded []image.Image
	for i, f := range frames {
		for n := 0; n < delays[i]/tick; n++ {
			expanded = append(expanded, f)
		}
	}
	return expanded, 100 / float64(tick), true, loop == 0, nil
}
