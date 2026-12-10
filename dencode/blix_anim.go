package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color/palette"
	"image/gif"
	"io"
	"os"
	"sync"

	"clix/archivecodec"
	"github.com/klauspost/compress/zstd"
)

const (
	blixAnimSame    = 0
	blixAnimKey     = 1
	blixAnimDelta   = 2
	blixBlockSame   = 0
	blixBlockMotion = 1
	blixBlockRaw    = 2
	blixBlockPatch  = 3
	blixAnimBlock   = 16
)

func writeAnimUvarint(w io.Writer, v uint64) error {
	var b [10]byte
	n := binary.PutUvarint(b[:], v)
	_, e := w.Write(b[:n])
	return e
}

func blixModeByte(mode string) byte {
	switch mode {
	case "lossless":
		return 0
	case "safe":
		return 1
	case "unsafe":
		return 2
	case "experimental":
		return 3
	case "double-unsafe":
		return 4
	}
	return 1
}
func blixModeName(v byte) (string, error) {
	switch v {
	case 0:
		return "lossless", nil
	case 1:
		return "safe", nil
	case 2:
		return "unsafe", nil
	case 3:
		return "experimental", nil
	case 4:
		return "double-unsafe", nil
	}
	return "", fmt.Errorf("invalid BLIX animation mode %d", v)
}

func prepareAnimationFrames(a *clixAnimation, st encodeSettings) ([][]RGBA, error) {
	out := make([][]RGBA, len(a.Frames))
	for i, f := range a.Frames {
		p, e := prepareImageForEncoding(f, st)
		if e != nil {
			return nil, e
		}
		out[i] = imageToPixels(p)
	}
	return out, nil
}
func pixelsEqual(a, b []RGBA) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func pixelsNRGBA(p []RGBA, w, h int) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i, v := range p {
		o := i * 4
		im.Pix[o] = v.R
		im.Pix[o+1] = v.G
		im.Pix[o+2] = v.B
		im.Pix[o+3] = v.A
	}
	return im
}

var blixAnimScoreEncoder = sync.OnceValue(func() *zstd.Encoder {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		return nil
	}
	return enc
})

func blixAnimCompressedScore(raw []byte) int {
	enc := blixAnimScoreEncoder()
	if enc == nil {
		return len(raw)
	}
	return len(enc.EncodeAll(raw, make([]byte, 0, len(raw)/2)))
}

func bestBLIXKeyRaw(p []RGBA, w, h int, st encodeSettings) ([]byte, error) {
	img := pixelsNRGBA(p, w, h)
	var best []byte
	bestScore := int(^uint(0) >> 1)
	for _, c := range blixBinaryCandidates(st.blixCodec, !st.enableSequenceRLE) {
		raw, e := archivecodec.EncodeBinaryImage(img, st.mode, c.options)
		if e != nil {
			return nil, e
		}
		score := blixAnimCompressedScore(raw)
		if best == nil || score < bestScore || (score == bestScore && len(raw) < len(best)) {
			best = raw
			bestScore = score
		}
	}
	if best == nil {
		raw, e := archivecodec.EncodeBinaryImage(img, st.mode, archivecodec.ImageOptions{})
		return raw, e
	}
	return best, nil
}

func blockEqualAt(cur, prev []RGBA, w, h, bx, by, bw, bh, dx, dy int) bool {
	for y := 0; y < bh; y++ {
		sy := by + y + dy
		if sy < 0 || sy >= h {
			return false
		}
		for x := 0; x < bw; x++ {
			sx := bx + x + dx
			if sx < 0 || sx >= w || cur[(by+y)*w+bx+x] != prev[sy*w+sx] {
				return false
			}
		}
	}
	return true
}
func findExactBlockMotion(cur, prev []RGBA, w, h, bx, by, bw, bh, r int) (int, int, bool) {
	if blockEqualAt(cur, prev, w, h, bx, by, bw, bh, 0, 0) {
		return 0, 0, true
	}
	for d := 1; d <= r; d++ {
		for dy := -d; dy <= d; dy++ {
			for dx := -d; dx <= d; dx++ {
				if maxInt(absInt(dx), absInt(dy)) != d {
					continue
				}
				if blockEqualAt(cur, prev, w, h, bx, by, bw, bh, dx, dy) {
					return dx, dy, true
				}
			}
		}
	}
	return 0, 0, false
}

func encodeBLIXDelta(cur, prev []RGBA, w, h, search int) []byte {
	var b bytes.Buffer
	for by := 0; by < h; by += blixAnimBlock {
		bh := minInt(blixAnimBlock, h-by)
		for bx := 0; bx < w; bx += blixAnimBlock {
			bw := minInt(blixAnimBlock, w-bx)
			dx, dy, ok := findExactBlockMotion(cur, prev, w, h, bx, by, bw, bh, search)
			if ok {
				if dx == 0 && dy == 0 {
					b.WriteByte(blixBlockSame)
				} else {
					b.WriteByte(blixBlockMotion)
					b.WriteByte(byte(int8(dx)))
					b.WriteByte(byte(int8(dy)))
				}
				continue
			}
			npix := bw * bh
			mask := make([]byte, (npix+7)/8)
			changed := make([]RGBA, 0, npix)
			for y := 0; y < bh; y++ {
				for x := 0; x < bw; x++ {
					li := y*bw + x
					i := (by+y)*w + bx + x
					if cur[i] != prev[i] {
						mask[li>>3] |= 1 << uint(li&7)
						changed = append(changed, cur[i])
					}
				}
			}
			patchBytes := len(mask) + 4*len(changed)
			var pxBuf [4]byte
			if patchBytes < 4*npix {
				b.WriteByte(blixBlockPatch)
				b.Write(mask)
				for _, p := range changed {
					pxBuf[0], pxBuf[1], pxBuf[2], pxBuf[3] = p.R, p.G, p.B, p.A
					b.Write(pxBuf[:])
				}
			} else {
				b.WriteByte(blixBlockRaw)
				for y := 0; y < bh; y++ {
					for x := 0; x < bw; x++ {
						p := cur[(by+y)*w+bx+x]
						pxBuf[0], pxBuf[1], pxBuf[2], pxBuf[3] = p.R, p.G, p.B, p.A
						b.Write(pxBuf[:])
					}
				}
			}
		}
	}
	return b.Bytes()
}

func encodeAnimatedGIFBLIX(input, output string, st encodeSettings, ffmpegPath string, search int) error {
	a, e := decodeGIFCanvas(input)
	if e != nil {
		return e
	}
	frames, e := prepareAnimationFrames(a, st)
	if e != nil {
		return e
	}
	allSame := true
	for i := 1; i < len(frames); i++ {
		if !pixelsEqual(frames[0], frames[i]) {
			allSame = false
			break
		}
	}
	if allSame {
		return encodeBLIX(input, output, st, ffmpegPath)
	}
	var raw bytes.Buffer
	raw.WriteString(blixAnimHeader)
	binary.Write(&raw, binary.LittleEndian, uint32(a.Width))
	binary.Write(&raw, binary.LittleEndian, uint32(a.Height))
	binary.Write(&raw, binary.LittleEndian, uint32(len(frames)))
	binary.Write(&raw, binary.LittleEndian, int32(a.LoopCount))
	raw.WriteByte(blixModeByte(st.mode))
	raw.WriteByte(blixAnimBlock)
	raw.WriteByte(byte(clampInt(search, 0, 127)))
	var prev []RGBA
	for i, p := range frames {
		if e := writeAnimUvarint(&raw, uint64(a.Delay[i])); e != nil {
			return e
		}
		if prev != nil && pixelsEqual(p, prev) {
			raw.WriteByte(blixAnimSame)
			prev = p
			continue
		}
		key, e := bestBLIXKeyRaw(p, a.Width, a.Height, st)
		if e != nil {
			return e
		}
		kind := byte(blixAnimKey)
		payload := key
		if prev != nil {
			delta := encodeBLIXDelta(p, prev, a.Width, a.Height, clampInt(search, 0, 127))
			if blixAnimCompressedScore(delta) < blixAnimCompressedScore(key) {
				kind = blixAnimDelta
				payload = delta
			}
		}
		raw.WriteByte(kind)
		if e := writeAnimUvarint(&raw, uint64(len(payload))); e != nil {
			return e
		}
		raw.Write(payload)
		prev = p
	}
	packed, e := compressImageCandidate(raw.Bytes(), st, output)
	if e != nil {
		return e
	}
	return os.WriteFile(output, packed, 0o644)
}

func decodeAnimatedBLIX(raw []byte) (*clixAnimation, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	h1, e := br.ReadString('\n')
	if e != nil || h1 != "BLIX 3.0\n" {
		return nil, fmt.Errorf("not animated BLIX 3.0")
	}
	h2, e := br.ReadString('\n')
	if e != nil || (h2 != "ANIM=1\n" && h2 != "ANIM1\n") {
		return nil, fmt.Errorf("missing BLIX animation marker")
	}
	var w, h, n uint32
	var loop int32
	for _, v := range []any{&w, &h, &n, &loop} {
		if e = binary.Read(br, binary.LittleEndian, v); e != nil {
			return nil, e
		}
	}
	mode, e := br.ReadByte()
	if e != nil {
		return nil, e
	}
	if _, e = blixModeName(mode); e != nil {
		return nil, e
	}
	block, e := br.ReadByte()
	if e != nil || block == 0 {
		return nil, fmt.Errorf("invalid block size")
	}
	_, e = br.ReadByte()
	if e != nil {
		return nil, e
	}
	if w == 0 || h == 0 || uint64(w)*uint64(h) > 1<<28 || n == 0 {
		return nil, fmt.Errorf("invalid animation dimensions/count")
	}
	a := &clixAnimation{Width: int(w), Height: int(h), LoopCount: int(loop)}
	var prev []RGBA
	for fi := 0; fi < int(n); fi++ {
		delay, e := binary.ReadUvarint(br)
		if e != nil || delay == 0 {
			return nil, fmt.Errorf("frame %d invalid delay", fi)
		}
		kind, e := br.ReadByte()
		if e != nil {
			return nil, e
		}
		var pix []RGBA
		switch kind {
		case blixAnimSame:
			if prev == nil {
				return nil, fmt.Errorf("same frame without predecessor")
			}
			pix = append([]RGBA(nil), prev...)
		case blixAnimKey:
			ln, e := binary.ReadUvarint(br)
			if e != nil || ln > 1<<34 {
				return nil, fmt.Errorf("bad key length")
			}
			payload := make([]byte, int(ln))
			if _, e = io.ReadFull(br, payload); e != nil {
				return nil, e
			}
			img, _, e := archivecodec.DecodeBinaryImage(payload)
			if e != nil {
				return nil, e
			}
			if img.Bounds().Dx() != int(w) || img.Bounds().Dy() != int(h) {
				return nil, fmt.Errorf("key dimensions mismatch")
			}
			pix = imageToPixels(imageToNRGBA(img))
		case blixAnimDelta:
			if prev == nil {
				return nil, fmt.Errorf("delta without predecessor")
			}
			ln, e := binary.ReadUvarint(br)
			if e != nil || ln > 1<<34 {
				return nil, fmt.Errorf("bad delta length")
			}
			payload := make([]byte, int(ln))
			if _, e = io.ReadFull(br, payload); e != nil {
				return nil, e
			}
			pr := bytes.NewReader(payload)
			pix = make([]RGBA, int(w)*int(h))
			for by := 0; by < int(h); by += int(block) {
				bh := minInt(int(block), int(h)-by)
				for bx := 0; bx < int(w); bx += int(block) {
					bw := minInt(int(block), int(w)-bx)
					op, e := pr.ReadByte()
					if e != nil {
						return nil, e
					}
					dx, dy := 0, 0
					if op == blixBlockMotion {
						x, _ := pr.ReadByte()
						y, _ := pr.ReadByte()
						dx, dy = int(int8(x)), int(int8(y))
					}
					switch op {
					case blixBlockSame, blixBlockMotion:
						if bx+dx < 0 || by+dy < 0 || bx+dx+bw > int(w) || by+dy+bh > int(h) {
							return nil, fmt.Errorf("motion source out of bounds")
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
								if _, e = io.ReadFull(pr, q[:]); e != nil {
									return nil, e
								}
								pix[(by+y)*int(w)+bx+x] = RGBA{q[0], q[1], q[2], q[3]}
							}
						}
					case blixBlockPatch:
						mask := make([]byte, (bw*bh+7)/8)
						if _, e = io.ReadFull(pr, mask); e != nil {
							return nil, e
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
								if _, e = io.ReadFull(pr, q[:]); e != nil {
									return nil, e
								}
								pix[i] = RGBA{q[0], q[1], q[2], q[3]}
							}
						}
					default:
						return nil, fmt.Errorf("invalid block opcode %d", op)
					}
				}
			}
			if pr.Len() != 0 {
				return nil, fmt.Errorf("trailing delta data")
			}
		default:
			return nil, fmt.Errorf("invalid frame kind %d", kind)
		}
		im := pixelsNRGBA(pix, int(w), int(h))
		a.Frames = append(a.Frames, im)
		a.Delay = append(a.Delay, int(delay))
		prev = pix
	}
	if _, e := br.ReadByte(); e != io.EOF {
		return nil, fmt.Errorf("trailing BLIX animation data")
	}
	return a, nil
}

const blixAnimHeader = "BLIX 3.0\nANIM=1\n"

func isAnimatedBLIXRaw(raw []byte) bool {
	return bytes.HasPrefix(raw, []byte(blixAnimHeader)) || bytes.HasPrefix(raw, []byte("BLIX 3.0\nANIM1\n"))
}
func decodeAnimatedBLIXFile(path, out string) error {
	d, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	raw, e := decodeCLIXContainer(d)
	if e != nil {
		return e
	}
	a, e := decodeAnimatedBLIX(raw)
	if e != nil {
		return e
	}
	g := &gif.GIF{LoopCount: a.LoopCount}
	for i, src := range a.Frames {
		pal := exactFramePalette(src)
		if pal == nil {
			pal = palette.Plan9
		}
		p := image.NewPaletted(src.Rect, pal)
		for y := 0; y < a.Height; y++ {
			for x := 0; x < a.Width; x++ {
				p.Set(x, y, src.At(x, y))
			}
		}
		g.Image = append(g.Image, p)
		g.Delay = append(g.Delay, a.Delay[i])
		g.Disposal = append(g.Disposal, gif.DisposalNone)
	}
	f, e := os.Create(out)
	if e != nil {
		return e
	}
	defer f.Close()
	return gif.EncodeAll(f, g)
}
