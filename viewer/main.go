package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"clix/archivecodec"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/audio"
	"github.com/hajimehoshi/ebiten/v2/ebitenutil"
	"github.com/hajimehoshi/ebiten/v2/inpututil"
	"github.com/hajimehoshi/ebiten/v2/vector"
	"github.com/klauspost/compress/zstd"
)

const (
	alixBlockFrames = 1024
	alixOpSilence   = 0x00
	alixOpPCM       = 0x01
	alixOpD8        = 0x02
	alixOpD16       = 0x03
)

const (
	waveformPoints    = 1024
	waveformLineWidth = 2
)

const maxManagedViewerImageDimension = 4094

func viewerImageNeedsUnmanagedTexture(bounds image.Rectangle) bool {
	return bounds.Dx() > maxManagedViewerImageDimension || bounds.Dy() > maxManagedViewerImageDimension
}

func newViewerImage(width, height int) *ebiten.Image {
	return ebiten.NewImageWithOptions(image.Rect(0, 0, width, height), &ebiten.NewImageOptions{
		Unmanaged: viewerImageNeedsUnmanagedTexture(image.Rect(0, 0, width, height)),
	})
}

func newViewerImageFromImage(src image.Image) *ebiten.Image {
	return ebiten.NewImageFromImageWithOptions(src, &ebiten.NewImageFromImageOptions{
		Unmanaged: viewerImageNeedsUnmanagedTexture(src.Bounds()),
	})
}

const (
	streamCacheBackMinFrames = 8
	streamCacheBackMaxFrames = 120
	streamMaxAheadMinFrames  = 12
	streamMaxAheadMaxFrames  = 1800
	streamMaxAheadSeconds    = 1.0
	streamPrebufferSeconds   = 0.30
	streamPausedAheadMaxCap  = 240
)

const (
	viewerVersion      = "2.21"
	viewerVantaVersion = "2.A038.01.261119.K9ENUS@78ccb"
	clixVersion        = "3.0"
	blixVersion        = "3.0"
	trixVersion        = "1.0"
	vlixVersion        = "2.5"
	alixVersion        = "1.4"
)

var PureColorTokens = map[color.RGBA]string{
	{0, 0, 0, 255}:       "K",
	{255, 255, 255, 255}: "W",
	{255, 0, 0, 255}:     "R",
	{0, 255, 0, 255}:     "G",
	{0, 0, 255, 255}:     "B",
	{255, 255, 0, 255}:   "Y",
	{255, 165, 0, 255}:   "O",
	{128, 0, 128, 255}:   "P",
}
var PureLookup = func() map[string]color.RGBA {
	m := make(map[string]color.RGBA)
	for k, v := range PureColorTokens {
		m[v] = k
	}
	return m
}()
var NTPureLookup = func() map[string]color.RGBA {
	m := make(map[string]color.RGBA, len(PureLookup))
	for tok, px := range PureLookup {
		if tok != "B" {
			m[tok] = px
		}
	}
	m["U"] = color.RGBA{0, 0, 255, 255}
	return m
}()

var vlxYCbCrLookup = func() [4][256]int32 {
	var t [4][256]int32
	for i := 0; i < 256; i++ {
		c := int32(i - 128)
		t[0][i] = 91881 * c
		t[1][i] = -46802 * c
		t[2][i] = -22554 * c
		t[3][i] = 116130 * c
	}
	return t
}()

func vlxYCbCrToRGB(y, cb, cr uint8) (uint8, uint8, uint8) {
	yy := int32(y) * 0x10101
	r := yy + vlxYCbCrLookup[0][cr]
	g := yy + vlxYCbCrLookup[1][cr] + vlxYCbCrLookup[2][cb]
	b := yy + vlxYCbCrLookup[3][cb]
	if uint32(r)&0xff000000 == 0 {
		r >>= 16
	} else {
		r = ^(r >> 31)
	}
	if uint32(g)&0xff000000 == 0 {
		g >>= 16
	} else {
		g = ^(g >> 31)
	}
	if uint32(b)&0xff000000 == 0 {
		b >>= 16
	} else {
		b = ^(b >> 31)
	}
	return uint8(r), uint8(g), uint8(b)
}

func vlxAlphaAt(alpha []float64, idx int) uint8 {
	if idx < len(alpha) {
		return uint8(alpha[idx])
	}
	return 255
}

var dctCos = func() [8][8]float64 {
	var c [8][8]float64
	for u := 0; u < 8; u++ {
		for x := 0; x < 8; x++ {
			c[u][x] = math.Cos((float64(2*x+1) * float64(u) * math.Pi) / 16.0)
		}
	}
	return c
}()

var dctScale = func() [8]float64 {
	var s [8]float64
	for i := 0; i < 8; i++ {
		s[i] = 1.0
	}
	s[0] = 1.0 / math.Sqrt2
	return s
}()

var zigZagOrder = [64]int{
	0, 1, 8, 16, 9, 2, 3, 10,
	17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34,
	27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36,
	29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46,
	53, 60, 61, 54, 47, 55, 62, 63,
}

var jpegLumaQuant = [64]int{
	16, 11, 10, 16, 24, 40, 51, 61,
	12, 12, 14, 19, 26, 58, 60, 55,
	14, 13, 16, 24, 40, 57, 69, 56,
	14, 17, 22, 29, 51, 87, 80, 62,
	18, 22, 37, 56, 68, 109, 103, 77,
	24, 35, 55, 64, 81, 104, 113, 92,
	49, 64, 78, 87, 103, 121, 120, 101,
	72, 92, 95, 98, 112, 100, 103, 99,
}

var jpegChromaQuant = [64]int{
	17, 18, 24, 47, 99, 99, 99, 99,
	18, 21, 26, 66, 99, 99, 99, 99,
	24, 26, 56, 99, 99, 99, 99, 99,
	47, 66, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
}

func scaleQuantTable(base [64]int, quality int) [64]int {
	if quality < 1 {
		quality = 1
	}
	if quality > 100 {
		quality = 100
	}
	var scale int
	if quality < 50 {
		scale = 5000 / quality
	} else {
		scale = 200 - 2*quality
	}
	var out [64]int
	for i := 0; i < 64; i++ {
		v := (base[i]*scale + 50) / 100
		if v < 1 {
			v = 1
		}
		if v > 255 {
			v = 255
		}
		out[i] = v
	}
	return out
}

func dct8x8(block [64]float64) [64]float64 {
	var out [64]float64
	for v := 0; v < 8; v++ {
		for u := 0; u < 8; u++ {
			sum := 0.0
			for y := 0; y < 8; y++ {
				for x := 0; x < 8; x++ {
					sum += block[y*8+x] * dctCos[u][x] * dctCos[v][y]
				}
			}
			out[v*8+u] = 0.25 * dctScale[u] * dctScale[v] * sum
		}
	}
	return out
}

func idct8x8(coeff [64]float64) [64]float64 {
	var out [64]float64
	var tmp [64]float64
	for v := 0; v < 8; v++ {
		for x := 0; x < 8; x++ {
			sum := 0.0
			for u := 0; u < 8; u++ {
				sum += dctScale[u] * coeff[v*8+u] * dctCos[u][x]
			}
			tmp[v*8+x] = sum
		}
	}
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			sum := 0.0
			for v := 0; v < 8; v++ {
				sum += dctScale[v] * tmp[v*8+x] * dctCos[v][y]
			}
			out[y*8+x] = 0.25 * sum
		}
	}
	return out
}

func readSVarint(r *bufio.Reader) (int32, error) {
	u, err := binary.ReadUvarint(r)
	if err != nil {
		return 0, err
	}
	v := int32(u>>1) ^ -int32(u&1)
	return v, nil
}

type bitReader struct {
	data  []byte
	idx   int
	nbits uint8
	cur   byte
}

func newBitReader(data []byte) *bitReader {
	return &bitReader{data: data}
}

func (r *bitReader) ReadBit() (uint8, error) {
	if r.nbits == 0 {
		if r.idx >= len(r.data) {
			return 0, io.EOF
		}
		r.cur = r.data[r.idx]
		r.idx++
		r.nbits = 8
	}
	r.nbits--
	bit := (r.cur >> r.nbits) & 1
	return bit, nil
}

func (r *bitReader) ReadBits(n uint8) (uint64, error) {
	var v uint64
	for n > 0 {
		if r.nbits == 0 {
			if r.idx >= len(r.data) {
				return 0, io.EOF
			}
			r.cur = r.data[r.idx]
			r.idx++
			r.nbits = 8
		}
		take := n
		if take > r.nbits {
			take = r.nbits
		}
		shift := r.nbits - take
		mask := uint16(1)<<take - 1
		v = v<<take | uint64((uint16(r.cur)>>shift)&mask)
		r.nbits -= take
		n -= take
	}
	return v, nil
}

func (r *bitReader) ReadUnaryZeros() (uint32, error) {
	var zeros uint32
	if r.nbits > 0 {
		mask := uint16(1)<<r.nbits - 1
		remaining := r.cur & byte(mask)
		if remaining != 0 {
			z := bits.LeadingZeros8(remaining) - (8 - int(r.nbits))
			r.nbits -= uint8(z + 1)
			return uint32(z), nil
		}
		zeros += uint32(r.nbits)
		r.nbits = 0
	}
	for r.idx < len(r.data) {
		b := r.data[r.idx]
		r.idx++
		if b == 0 {
			zeros += 8
			continue
		}
		z := bits.LeadingZeros8(b)
		zeros += uint32(z)
		r.cur = b
		r.nbits = uint8(7 - z)
		return zeros, nil
	}
	return 0, io.EOF
}

func readRiceSigned(r *bitReader, k uint8) (int, error) {
	q, err := r.ReadUnaryZeros()
	if err != nil {
		return 0, err
	}
	var rem uint64
	if k > 0 {
		v, err := r.ReadBits(k)
		if err != nil {
			return 0, err
		}
		rem = v
	}
	u := (q << k) | uint32(rem)
	s := int32(u>>1) ^ -int32(u&1)
	return int(s), nil
}

func readRiceUnsigned(r *bitReader, k uint8) (uint32, error) {
	q, err := r.ReadUnaryZeros()
	if err != nil {
		return 0, err
	}
	var rem uint64
	if k > 0 {
		v, err := r.ReadBits(k)
		if err != nil {
			return 0, err
		}
		rem = v
	}
	return (q << k) | uint32(rem), nil
}

type ycbcrPlanes struct {
	y      []float64
	cb     []float64
	cr     []float64
	a      []float64
	w, h   int
	cw, ch int
	mode   string
}

func planesToRGBA(p ycbcrPlanes) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, p.w, p.h))
	if p.w == 0 || p.h == 0 {
		return img
	}
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > p.h {
		workers = p.h
	}
	if workers == 1 {
		workers = 0
	}
	processRows := func(y0, y1 int) {
		if planesToRGBARowsNative(p, img, y0, y1) {
			return
		}
		switch p.mode {
		case "422":
			for yy := y0; yy < y1; yy++ {
				rowOff := yy * img.Stride
				for xx := 0; xx < p.w; xx++ {
					ci := yy*p.cw + (xx / 2)
					yv := uint8(p.y[yy*p.w+xx])
					cb := uint8(p.cb[ci])
					cr := uint8(p.cr[ci])
					av := vlxAlphaAt(p.a, yy*p.w+xx)
					r, g, b := vlxYCbCrToRGB(yv, cb, cr)
					off := rowOff + xx*4
					img.Pix[off+0] = r
					img.Pix[off+1] = g
					img.Pix[off+2] = b
					img.Pix[off+3] = av
				}
			}
		case "420":
			for yy := y0; yy < y1; yy++ {
				rowOff := yy * img.Stride
				cy := yy / 2
				for xx := 0; xx < p.w; xx++ {
					ci := cy*p.cw + (xx / 2)
					yv := uint8(p.y[yy*p.w+xx])
					cb := uint8(p.cb[ci])
					cr := uint8(p.cr[ci])
					av := vlxAlphaAt(p.a, yy*p.w+xx)
					r, g, b := vlxYCbCrToRGB(yv, cb, cr)
					off := rowOff + xx*4
					img.Pix[off+0] = r
					img.Pix[off+1] = g
					img.Pix[off+2] = b
					img.Pix[off+3] = av
				}
			}
		default:
			for yy := y0; yy < y1; yy++ {
				rowOff := yy * img.Stride
				for xx := 0; xx < p.w; xx++ {
					ci := yy*p.cw + xx
					yv := uint8(p.y[yy*p.w+xx])
					cb := uint8(p.cb[ci])
					cr := uint8(p.cr[ci])
					av := vlxAlphaAt(p.a, yy*p.w+xx)
					r, g, b := vlxYCbCrToRGB(yv, cb, cr)
					off := rowOff + xx*4
					img.Pix[off+0] = r
					img.Pix[off+1] = g
					img.Pix[off+2] = b
					img.Pix[off+3] = av
				}
			}
		}
	}
	if workers == 0 {
		processRows(0, p.h)
		return img
	}
	rowsPer := (p.h + workers - 1) / workers
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		y0 := i * rowsPer
		if y0 >= p.h {
			break
		}
		y1 := y0 + rowsPer
		if y1 > p.h {
			y1 = p.h
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			processRows(a, b)
		}(y0, y1)
	}
	wg.Wait()
	return img
}

func decodePlaneDCT(r *bufio.Reader, pw, ph int, qtable [64]int, center bool, clamp bool) ([]float64, error) {
	bw := (pw + 7) / 8
	bh := (ph + 7) / 8
	blocks := bw * bh
	out := make([]float64, pw*ph)
	coeffAll := make([]float64, blocks*64)
	blockAll := make([]float64, blocks*64)
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 64
			for i := 0; i < 64; i++ {
				v, err := readSVarint(r)
				if err != nil {
					return nil, err
				}
				idx := zigZagOrder[i]
				coeffAll[off+idx] = float64(v) * float64(qtable[idx])
			}
		}
	}
	idctDecodeMany(coeffAll, blockAll)
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 64
			for y := 0; y < 8; y++ {
				sy := by*8 + y
				if sy >= ph {
					continue
				}
				for x := 0; x < 8; x++ {
					sx := bx*8 + x
					if sx >= pw {
						continue
					}
					v := blockAll[off+y*8+x]
					if center {
						v += 128.0
					}
					if clamp {
						if v < 0 {
							v = 0
						} else if v > 255 {
							v = 255
						}
						v = float64(int(v + 0.5))
					}
					out[sy*pw+sx] = v
				}
			}
		}
	}
	return out, nil
}

type dctDecodeScratch struct {
	coeff, block []float64
	dc           []int
}

func decodePlaneDCTRiceEx(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8, predDC, zeroRun, blockSkip, acMag bool) ([]float64, error) {
	var scratch dctDecodeScratch
	return decodePlaneDCTRiceScratch(r, pw, ph, qtable, center, clamp, k, predDC, zeroRun, blockSkip, acMag, &scratch)
}

func decodePlaneDCTRiceScratch(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8, predDC, zeroRun, blockSkip, acMag bool, scratch *dctDecodeScratch) ([]float64, error) {
	return decodePlaneDCTRiceInto(r, pw, ph, qtable, center, clamp, k, predDC, zeroRun, blockSkip, acMag, scratch, nil)
}

func decodePlaneDCTRiceInto(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8, predDC, zeroRun, blockSkip, acMag bool, scratch *dctDecodeScratch, prediction []float64) ([]float64, error) {
	bw := (pw + 7) / 8
	bh := (ph + 7) / 8
	blocks := bw * bh
	out := prediction
	if out == nil {
		out = make([]float64, pw*ph)
	}
	n := blocks * 64
	if cap(scratch.coeff) < n {
		scratch.coeff = make([]float64, n)
	} else {
		scratch.coeff = scratch.coeff[:n]
		clear(scratch.coeff)
	}
	coeffAll := scratch.coeff
	var dcVals []int
	if predDC {
		if cap(scratch.dc) < blocks {
			scratch.dc = make([]int, blocks)
		}
		dcVals = scratch.dc[:blocks]
	}
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			base := (by*bw + bx) * 64
			if blockSkip {
				bit, err := r.ReadBit()
				if err != nil {
					return nil, err
				}
				if bit == 1 {
					if predDC {
						dcVals[by*bw+bx] = 0
					}
					continue
				}
			}
			if predDC {
				pred := 0
				if bx > 0 && by > 0 {
					left := dcVals[by*bw+bx-1]
					up := dcVals[(by-1)*bw+bx]
					pred = (left + up) / 2
				} else if bx > 0 {
					pred = dcVals[by*bw+bx-1]
				} else if by > 0 {
					pred = dcVals[(by-1)*bw+bx]
				}
				diff, err := readRiceSigned(r, k)
				if err != nil {
					return nil, err
				}
				dc := pred + diff
				dcVals[by*bw+bx] = dc
				coeffAll[base] = float64(dc) * float64(qtable[0])
			} else {
				v, err := readRiceSigned(r, k)
				if err != nil {
					return nil, err
				}
				coeffAll[base] = float64(v) * float64(qtable[0])
			}
			if zeroRun {
				pos := 1
				for pos < 64 {
					remaining := 64 - pos
					runU, err := readRiceUnsigned(r, k)
					if err != nil {
						return nil, err
					}
					run := int(runU)
					if run > remaining {
						return nil, fmt.Errorf("zero-run overflow: %d > %d", run, remaining)
					}
					pos += run
					if run == remaining {
						break
					}
					var v int
					if acMag {
						sign, err := r.ReadBit()
						if err != nil {
							return nil, err
						}
						magU, err := readRiceUnsigned(r, k)
						if err != nil {
							return nil, err
						}
						v = int(magU)
						if sign == 1 {
							v = -v
						}
					} else {
						val, err := readRiceSigned(r, k)
						if err != nil {
							return nil, err
						}
						v = val
					}
					idx := zigZagOrder[pos]
					coeffAll[base+idx] = float64(v) * float64(qtable[idx])
					pos++
				}
			} else {
				for i := 1; i < 64; i++ {
					v, err := readRiceSigned(r, k)
					if err != nil {
						return nil, err
					}
					idx := zigZagOrder[i]
					coeffAll[base+idx] = float64(v) * float64(qtable[idx])
				}
			}
		}
	}
	if backend, ok := activeComputeBackend.(interface {
		IDCT8x8DecodeTo([]float64, func(int, []float32, []float64))
	}); ok {
		backend.IDCT8x8DecodeTo(coeffAll, func(first int, gpu []float32, cpu []float64) {
			if gpu != nil {
				scatterDCTBlockRange(gpu, out, pw, ph, first, center, clamp, prediction != nil)
			} else {
				scatterDCTBlockRange(cpu, out, pw, ph, first, center, clamp, prediction != nil)
			}
		})
		return out, nil
	}
	if cap(scratch.block) < n {
		scratch.block = make([]float64, n)
	}
	blockAll := scratch.block[:n]
	idctDecodeMany(coeffAll, blockAll)
	scatterDCTBlocks(blockAll, out, pw, ph, center, clamp, prediction != nil)
	return out, nil
}

func decodePlaneDCTRice(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8) ([]float64, error) {
	return decodePlaneDCTRiceEx(r, pw, ph, qtable, center, clamp, k, false, false, false, false)
}

func decodePlaneDCTRicePred(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8) ([]float64, error) {
	return decodePlaneDCTRiceEx(r, pw, ph, qtable, center, clamp, k, true, false, false, false)
}

func addPlane(base, delta []float64) []float64 {
	out := base
	n := len(base)
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > n/16384 {
		workers = n / 16384
	}
	if workers < 1 {
		workers = 1
	}
	if workers == 1 {
		for i := range base {
			v := base[i] + delta[i]
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			out[i] = float64(int(v + 0.5))
		}
		return out
	}
	chunk := (n + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		start := w * chunk
		if start >= n {
			break
		}
		end := start + chunk
		if end > n {
			end = n
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			for i := a; i < b; i++ {
				v := base[i] + delta[i]
				if v < 0 {
					v = 0
				} else if v > 255 {
					v = 255
				}
				out[i] = float64(int(v + 0.5))
			}
		}(start, end)
	}
	wg.Wait()
	return out
}

func filledPlane(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func clampToByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func retainNewestVLIX2Refs(refs map[int]ycbcrPlanes, maxRefs int) {
	for len(refs) > maxRefs {
		oldest := int(^uint(0) >> 1)
		for idx := range refs {
			if idx < oldest {
				oldest = idx
			}
		}
		delete(refs, oldest)
	}
}

func fillPredBlock(pred, ref []float64, frameW, frameH int, bx, by, bw, bh, dx, dy int) {
	if ref == nil {
		return
	}
	sx := bx + dx
	sy := by + dy
	if sx < 0 || sy < 0 || sx+bw > frameW || sy+bh > frameH {
		return
	}
	for y := 0; y < bh; y++ {
		dst, src := (by+y)*frameW+bx, (sy+y)*frameW+sx
		copy(pred[dst:dst+bw], ref[src:src+bw])
	}
}

func fillPredBlockBi(pred, refA, refB []float64, frameW, frameH int, bx, by, bw, bh, dxA, dyA, dxB, dyB int) {
	if refA == nil || refB == nil {
		return
	}
	sxA := bx + dxA
	syA := by + dyA
	sxB := bx + dxB
	syB := by + dyB
	if sxA < 0 || syA < 0 || sxB < 0 || syB < 0 || sxA+bw > frameW || syA+bh > frameH || sxB+bw > frameW || syB+bh > frameH {
		return
	}
	for y := 0; y < bh; y++ {
		for x := 0; x < bw; x++ {
			a := refA[(syA+y)*frameW+(sxA+x)]
			b := refB[(syB+y)*frameW+(sxB+x)]
			pred[(by+y)*frameW+(bx+x)] = (a + b) / 2
		}
	}
}

func floorDivPositiveDenom(a, b int) int {
	q := a / b
	r := a % b
	if r != 0 && a < 0 {
		q--
	}
	return q
}

func fillPredBlockChroma(pred, ref []float64, cw, ch, subX, subY int, bx, by, bw, bh, dx, dy int) {
	if ref == nil {
		return
	}
	cbx := bx / subX
	cby := by / subY
	cbw := (bw + subX - 1) / subX
	cbh := (bh + subY - 1) / subY
	cdx := floorDivPositiveDenom(dx, subX)
	cdy := floorDivPositiveDenom(dy, subY)
	fx := dx - cdx*subX
	fy := dy - cdy*subY
	sx := cbx + cdx
	sy := cby + cdy
	extraX := 0
	extraY := 0
	if fx != 0 {
		extraX = 1
	}
	if fy != 0 {
		extraY = 1
	}
	if sx < 0 || sy < 0 || sx+cbw+extraX > cw || sy+cbh+extraY > ch {
		return
	}
	if fx == 0 && fy == 0 {
		for y := 0; y < cbh; y++ {
			dst, src := (cby+y)*cw+cbx, (sy+y)*cw+sx
			copy(pred[dst:dst+cbw], ref[src:src+cbw])
		}
		return
	}
	wx := float64(fx) / float64(subX)
	wy := float64(fy) / float64(subY)
	for y := 0; y < cbh; y++ {
		for x := 0; x < cbw; x++ {
			i00 := (sy+y)*cw + (sx + x)
			p00 := ref[i00]
			p10 := p00
			p01 := p00
			p11 := p00
			if fx != 0 {
				p10 = ref[i00+1]
				p11 = p10
			}
			if fy != 0 {
				i01 := (sy+y+1)*cw + (sx + x)
				p01 = ref[i01]
				p11 = p01
				if fx != 0 {
					p11 = ref[i01+1]
				}
			}
			v0 := p00 + (p10-p00)*wx
			v1 := p01 + (p11-p01)*wx
			pred[(cby+y)*cw+(cbx+x)] = v0 + (v1-v0)*wy
		}
	}
}

func fillPredBlockChromaBi(pred, refA, refB []float64, cw, ch, subX, subY int, bx, by, bw, bh, dxA, dyA, dxB, dyB int) {
	if refA == nil || refB == nil {
		return
	}
	cbx := bx / subX
	cby := by / subY
	cbw := (bw + subX - 1) / subX
	cbh := (bh + subY - 1) / subY
	cdxA := floorDivPositiveDenom(dxA, subX)
	cdyA := floorDivPositiveDenom(dyA, subY)
	cdxB := floorDivPositiveDenom(dxB, subX)
	cdyB := floorDivPositiveDenom(dyB, subY)
	fxA := dxA - cdxA*subX
	fyA := dyA - cdyA*subY
	fxB := dxB - cdxB*subX
	fyB := dyB - cdyB*subY
	sxA := cbx + cdxA
	syA := cby + cdyA
	sxB := cbx + cdxB
	syB := cby + cdyB
	extraXA, extraYA := 0, 0
	extraXB, extraYB := 0, 0
	if fxA != 0 {
		extraXA = 1
	}
	if fyA != 0 {
		extraYA = 1
	}
	if fxB != 0 {
		extraXB = 1
	}
	if fyB != 0 {
		extraYB = 1
	}
	if sxA < 0 || syA < 0 || sxB < 0 || syB < 0 || sxA+cbw+extraXA > cw || syA+cbh+extraYA > ch || sxB+cbw+extraXB > cw || syB+cbh+extraYB > ch {
		return
	}
	wxA := float64(fxA) / float64(subX)
	wyA := float64(fyA) / float64(subY)
	wxB := float64(fxB) / float64(subX)
	wyB := float64(fyB) / float64(subY)

	sample := func(ref []float64, sx, sy, x, y int, fx, fy int, wx, wy float64) float64 {
		i00 := (sy+y)*cw + (sx + x)
		p00 := ref[i00]
		p10 := p00
		p01 := p00
		p11 := p00
		if fx != 0 {
			p10 = ref[i00+1]
			p11 = p10
		}
		if fy != 0 {
			i01 := (sy+y+1)*cw + (sx + x)
			p01 = ref[i01]
			p11 = p01
			if fx != 0 {
				p11 = ref[i01+1]
			}
		}
		v0 := p00 + (p10-p00)*wx
		v1 := p01 + (p11-p01)*wx
		return v0 + (v1-v0)*wy
	}

	for y := 0; y < cbh; y++ {
		for x := 0; x < cbw; x++ {
			a := sample(refA, sxA, syA, x, y, fxA, fyA, wxA, wyA)
			b := sample(refB, sxB, syB, x, y, fxB, fyB, wxB, wyB)
			pred[(cby+y)*cw+(cbx+x)] = (a + b) / 2
		}
	}
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'A' && b <= 'F') || (b >= 'a' && b <= 'f')
}

func isAllHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isHexDigit(s[i]) {
			return false
		}
	}
	return true
}

func hexNibble(b byte) (uint8, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	default:
		return 0, false
	}
}

func parseHexBytePair(s string, pos int) (uint8, bool) {
	if pos+2 > len(s) {
		return 0, false
	}
	hi, ok := hexNibble(s[pos])
	if !ok {
		return 0, false
	}
	lo, ok := hexNibble(s[pos+1])
	if !ok {
		return 0, false
	}
	return hi<<4 | lo, true
}

func channelRefValue(ref byte, vals *[4]uint8, channel int) (uint8, bool) {
	switch ref {
	case 'R':
		if channel > 0 {
			return vals[0], true
		}
	case 'G':
		if channel > 1 {
			return vals[1], true
		}
	case 'Z':
		if channel > 2 {
			return vals[2], true
		}
	}
	return 0, false
}

func scanCompactRGBALiteral(s string, pos int) (end int, hasRef bool, ok bool) {
	return scanCompactLiteral(s, pos, 4, true)
}

func scanCompactRGBLiteral(s string, pos int) (end int, hasRef bool, ok bool) {
	return scanCompactLiteral(s, pos, 3, false)
}

func scanCLIXShortToken(s string, pos int) (int, bool) {
	if pos >= len(s) {
		return pos, false
	}
	if s[pos] == 'V' {
		return scanCLIXRowCopy(s, pos)
	}
	length := 0
	switch s[pos] {
	case 'g':
		length = 3
	case 'j', 'v':
		length = 5
	case 'q':
		length = 4
	case 'd', 'u', 'p', 'm':
		length = 4
	case 'l', 't', 'w', 'n':
		length = 4
	case 'c', 'k':
		length = 2
	default:
		return pos, false
	}
	if pos+length > len(s) {
		return pos, false
	}
	if strings.ContainsRune("ltwn", rune(s[pos])) {
		for _, ch := range []byte(s[pos+1 : pos+length]) {
			if clixDelta64Value(ch) < 0 {
				return pos, false
			}
		}
	} else if !isAllHex(s[pos+1 : pos+length]) {
		return pos, false
	}
	return pos + length, true
}

func tokenizeLegacyCLIXLine(s string) ([]string, error) {
	var tokens []string
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] != '(' {
			j := i
			for j < len(s) && s[j] != ' ' && s[j] != '\t' {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		depth, j := 0, i
		for j < len(s) {
			switch s[j] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					j++
					goto groupDone
				}
			}
			j++
		}
		return nil, fmt.Errorf("unbalanced parentheses starting at column %d", i+1)
	groupDone:
		if j < len(s) && s[j] == '*' {
			j++
			start := j
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if start == j {
				return nil, fmt.Errorf("expected repeat count at column %d", start+1)
			}
		}
		tokens = append(tokens, s[i:j])
		i = j
	}
	return tokens, nil
}

func expandLegacyCLIXTokens(tokens []string) ([]string, error) {
	var out []string
	for _, token := range tokens {
		if token == "" {
			continue
		}
		if token[0] != '(' {
			out = append(out, expandSimpleOrRepeatToken(token)...)
			continue
		}
		close := strings.LastIndexByte(token, ')')
		if close < 1 {
			return nil, fmt.Errorf("malformed legacy group %q", token)
		}
		count := 1
		if tail := token[close+1:]; tail != "" {
			if !strings.HasPrefix(tail, "*") {
				return nil, fmt.Errorf("malformed legacy group suffix %q", tail)
			}
			var err error
			count, err = strconv.Atoi(tail[1:])
			if err != nil || count <= 0 {
				return nil, fmt.Errorf("invalid legacy group repeat %q", tail)
			}
		}
		inner, err := tokenizeLegacyCLIXLine(token[1:close])
		if err != nil {
			return nil, err
		}
		expanded, err := expandLegacyCLIXTokens(inner)
		if err != nil {
			return nil, err
		}
		for i := 0; i < count; i++ {
			out = append(out, expanded...)
		}
	}
	return out, nil
}

func tokenizeCLIX22Line(s string) ([]string, error) {
	var tokens []string
	readRepeat := func(j int) int {
		if j < len(s) && s[j] == '*' {
			j++
			start := j
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if j < len(s) && isHexDigit(s[j]) {
				hexEnd := j
				for hexEnd < len(s) && isHexDigit(s[hexEnd]) {
					hexEnd++
				}
				for split := start + 1; split < j; split++ {
					if (hexEnd-split)%8 == 0 {
						return split
					}
				}
			}
		}
		return j
	}
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '(' {
			depth, j := 0, i
			for j < len(s) {
				if s[j] == '(' {
					depth++
				} else if s[j] == ')' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			if depth != 0 {
				return nil, fmt.Errorf("unbalanced parentheses starting at column %d", i+1)
			}
			j = readRepeat(j)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if strings.HasPrefix(s[i:], "BG") {
			j := readRepeat(i + 2)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		preferHexB := false
		if s[i] == 'B' && i+8 <= len(s) {
			preferHexB = isAllHex(s[i : i+8])
		}
		if strings.ContainsRune("SKWRGBYOP", rune(s[i])) && !preferHexB {
			j := readRepeat(i + 1)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if s[i] == '#' {
			j := i + 1
			for j < len(s) && s[j] != ' ' && s[j] != '\t' {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if isHexDigit(s[i]) {
			j := i
			for j < len(s) && isHexDigit(s[j]) {
				j++
			}
			if (j-i)%8 != 0 {
				return nil, fmt.Errorf("legacy hexadecimal run at column %d has length %d, not a multiple of 8", i+1, j-i)
			}
			if j-i == 8 && j < len(s) && s[j] == '*' {
				j = readRepeat(j)
				tokens = append(tokens, s[i:j])
			} else {
				for k := i; k < j; k += 8 {
					tokens = append(tokens, s[k:k+8])
				}
			}
			i = j
			continue
		}
		return nil, fmt.Errorf("unexpected legacy token byte %q at column %d", s[i], i+1)
	}
	return tokens, nil
}

func expandCLIX22Tokens(tokens []string) ([]string, error) {
	var out []string
	for _, token := range tokens {
		if token == "" {
			continue
		}
		if token[0] != '(' {
			out = append(out, expandSimpleOrRepeatToken(token)...)
			continue
		}
		close := strings.LastIndexByte(token, ')')
		if close < 1 {
			return nil, fmt.Errorf("malformed CLIX 2.2 group %q", token)
		}
		count := 1
		if tail := token[close+1:]; tail != "" {
			var err error
			count, err = strconv.Atoi(strings.TrimPrefix(tail, "*"))
			if err != nil || count <= 0 {
				return nil, fmt.Errorf("invalid CLIX 2.2 group repeat %q", tail)
			}
		}
		inner, err := tokenizeCLIX22Line(token[1:close])
		if err != nil {
			return nil, err
		}
		expanded, err := expandCLIX22Tokens(inner)
		if err != nil {
			return nil, err
		}
		for i := 0; i < count; i++ {
			out = append(out, expanded...)
		}
	}
	return out, nil
}

func scanCLIXRowCopy(s string, pos int) (int, bool) {
	if pos >= len(s) || s[pos] != 'V' {
		return pos, false
	}
	j := pos + 1
	start := j
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j == start || j >= len(s) || s[j] != ';' {
		return pos, false
	}
	return j + 1, true
}

func scanCompactLiteral(s string, pos, channels int, allowDelimitedRGB bool) (end int, hasRef bool, ok bool) {
	var vals [4]uint8
	v, ok := parseHexBytePair(s, pos)
	if !ok {
		return pos, false, false
	}
	vals[0] = v
	pos += 2
	for channel := 1; channel < channels; channel++ {
		if allowDelimitedRGB && channel == 3 && (pos >= len(s) || s[pos] == ' ' || s[pos] == '\t' || s[pos] == '*' || s[pos] == ')') {
			return pos, hasRef, true
		}
		if pos >= len(s) {
			return pos, hasRef, false
		}
		if v, ok := channelRefValue(s[pos], &vals, channel); ok {
			vals[channel] = v
			hasRef = true
			pos++
			continue
		}
		v, ok := parseHexBytePair(s, pos)
		if !ok {
			return pos, hasRef, false
		}
		vals[channel] = v
		pos += 2
	}
	return pos, hasRef, true
}

func tokenizeLine(s string, rgbOnly ...bool) []string {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	var tokens []string
	i, n := 0, len(s)
	readRepeat := func(j int) (int, bool) {
		if j < n && s[j] == '*' {
			j++
			start := j
			for j < n && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if start == j {
				return j, false
			}
			return j, true
		}
		return j, false
	}
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if s[i] == '(' {
			depth, j := 0, i
			for j < n {
				if s[j] == '(' {
					depth++
				} else if s[j] == ')' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if strings.HasPrefix(s[i:], "BG") {
			j := i + 2
			j, _ = readRepeat(j)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if j, ok := scanCLIXShortToken(s, i); ok {
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if s[i] == 'S' || (!nt && strings.ContainsRune("KWRGBYOP", rune(s[i]))) || (nt && strings.ContainsRune("KWRGUYOP", rune(s[i]))) {
			if !(isHexDigit(s[i]) && i+1 < n && isHexDigit(s[i+1])) {
				j := i + 1
				j, _ = readRepeat(j)
				tokens = append(tokens, s[i:j])
				i = j
				continue
			}
		}
		if s[i] == '#' {
			j := i + 1
			for j < n && !(s[j] == ' ' || s[j] == '\t') {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if isHexDigit(s[i]) {
			start := i
			parsed := false
			for i < n && isHexDigit(s[i]) {
				var j int
				var ok bool
				if nt {
					j, _, ok = scanCompactRGBLiteral(s, i)
				} else {
					j, _, ok = scanCompactRGBALiteral(s, i)
				}
				if !ok {
					break
				}
				k, repeated := readRepeat(j)
				tok := s[i:j]
				if repeated {
					tok = s[i:k]
				}
				tokens = append(tokens, tok)
				i = k
				parsed = true
				if repeated {
					break
				}
			}
			if parsed {
				continue
			}
			j := start
			for j < n && isHexDigit(s[j]) {
				j++
			}
			tokens = append(tokens, s[start:j])
			i = j
			continue
		}
		j := i
		for j < n && !(s[j] == ' ' || s[j] == '\t') {
			j++
		}
		tokens = append(tokens, s[i:j])
		i = j
	}
	return tokens
}

func tokenizeLineWithMacros(s string, macroNames map[string]struct{}, rgbOnly ...bool) []string {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	if len(macroNames) == 0 {
		return tokenizeLine(s, nt)
	}
	var tokens []string
	i, n := 0, len(s)
	readRepeat := func(j int) (int, bool) {
		if j < n && s[j] == '*' {
			j++
			start := j
			for j < n && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if start == j {
				return j, false
			}
			return j, true
		}
		return j, false
	}
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if s[i] == '(' {
			depth, j := 0, i
			for j < n {
				if s[j] == '(' {
					depth++
				} else if s[j] == ')' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if strings.HasPrefix(s[i:], "BG") {
			j := i + 2
			j, _ = readRepeat(j)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if j, ok := scanCLIXShortToken(s, i); ok {
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if s[i] == 'S' || (!nt && strings.ContainsRune("KWRGBYOP", rune(s[i]))) || (nt && strings.ContainsRune("KWRGUYOP", rune(s[i]))) {
			if !(isHexDigit(s[i]) && i+1 < n && isHexDigit(s[i+1])) {
				j := i + 1
				j, _ = readRepeat(j)
				tokens = append(tokens, s[i:j])
				i = j
				continue
			}
		}
		if s[i] == '#' {
			j := i + 1
			for j < n && !(s[j] == ' ' || s[j] == '\t') {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if isHexDigit(s[i]) {
			start := i
			parsed := false
			for i < n && isHexDigit(s[i]) {
				var j int
				var ok bool
				if nt {
					j, _, ok = scanCompactRGBLiteral(s, i)
				} else {
					j, _, ok = scanCompactRGBALiteral(s, i)
				}
				if !ok {
					break
				}
				k, repeated := readRepeat(j)
				tok := s[i:j]
				if repeated {
					tok = s[i:k]
				}
				tokens = append(tokens, tok)
				i = k
				parsed = true
				if repeated {
					break
				}
			}
			if parsed {
				continue
			}
			j := start
			for j < n && isHexDigit(s[j]) {
				j++
			}
			tokens = append(tokens, s[start:j])
			i = j
			continue
		}
		if s[i] == 'M' {
			matched := ""
			if i+3 <= n {
				cand := s[i : i+3]
				if _, ok := macroNames[cand]; ok {
					matched = cand
					i += 3
				}
			}
			if matched == "" && i+2 <= n {
				cand := s[i : i+2]
				if _, ok := macroNames[cand]; ok {
					matched = cand
					i += 2
				}
			}
			if matched != "" {
				j := i
				j, _ = readRepeat(j)
				tokens = append(tokens, matched+s[i:j])
				i = j
				continue
			}
		}
		j := i
		for j < n && !(s[j] == ' ' || s[j] == '\t') {
			j++
		}
		tokens = append(tokens, s[i:j])
		i = j
	}
	return tokens
}

func tokenizeLineStrict(s string, macroNames map[string]struct{}, rgbOnly ...bool) ([]string, error) {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	var tokens []string
	i, n := 0, len(s)
	readRepeat := func(j int) (int, bool) {
		if j < n && s[j] == '*' {
			j++
			start := j
			for j < n && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			if start == j {
				return j, false
			}
			return j, true
		}
		return j, false
	}
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if s[i] == '(' {
			depth, j := 0, i
			for j < n {
				if s[j] == '(' {
					depth++
				} else if s[j] == ')' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if strings.HasPrefix(s[i:], "BG") {
			j := i + 2
			j, _ = readRepeat(j)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if j, ok := scanCLIXShortToken(s, i); ok {
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if (s[i] == 'S' || (!nt && strings.ContainsRune("KWRGBYOP", rune(s[i]))) || (nt && strings.ContainsRune("KWRGUYOP", rune(s[i])))) && !(isHexDigit(s[i]) && i+1 < n && isHexDigit(s[i+1])) {
			j := i + 1
			j, _ = readRepeat(j)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if s[i] == '#' {
			j := i + 1
			for j < n && !(s[j] == ' ' || s[j] == '\t') {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if isHexDigit(s[i]) {
			start := i
			parsed := false
			for i < n && isHexDigit(s[i]) {
				var j int
				var ok bool
				if nt {
					j, _, ok = scanCompactRGBLiteral(s, i)
				} else {
					j, _, ok = scanCompactRGBALiteral(s, i)
				}
				if !ok {
					break
				}
				k, repeated := readRepeat(j)
				tok := s[i:j]
				if repeated {
					tok = s[i:k]
				}
				tokens = append(tokens, tok)
				i = k
				parsed = true
				if repeated {
					break
				}
			}
			if parsed {
				continue
			}
			j := start
			for j < n && isHexDigit(s[j]) {
				j++
			}
			left := start - 16
			if left < 0 {
				left = 0
			}
			right := j + 16
			if right > n {
				right = n
			}
			snippet := s[left:right]
			caret := strings.Repeat(" ", start-left) + "^"
			return nil, fmt.Errorf("bad compact RGBA token at col %d: %q\n%s\n%s", start+1, s[start:j], snippet, caret)
		}
		if s[i] == 'M' && len(macroNames) > 0 {
			matched := ""
			if i+3 <= n {
				cand := s[i : i+3]
				if _, ok := macroNames[cand]; ok {
					matched = cand
					i += 3
				}
			}
			if matched == "" && i+2 <= n {
				cand := s[i : i+2]
				if _, ok := macroNames[cand]; ok {
					matched = cand
					i += 2
				}
			}
			if matched == "" {
				left := i - 16
				if left < 0 {
					left = 0
				}
				right := i + 16
				if right > n {
					right = n
				}
				snippet := s[left:right]
				caret := strings.Repeat(" ", i-left) + "^"
				return nil, fmt.Errorf("unknown macro at col %d\n%s\n%s", i+1, snippet, caret)
			}
			j := i
			j, _ = readRepeat(j)
			tokens = append(tokens, matched+s[i:j])
			i = j
			continue
		}
		j := i
		for j < n && !(s[j] == ' ' || s[j] == '\t') {
			j++
		}
		tokens = append(tokens, s[i:j])
		i = j
	}
	return tokens, nil
}

func tokenToRGBAe(tok string, bg *color.RGBA, prev *color.RGBA) (color.RGBA, error) {
	switch tok {
	case "S":
		if prev == nil {
			return color.RGBA{}, fmt.Errorf("'S' token before previous pixel")
		}
		return *prev, nil
	case "BG":
		if bg == nil {
			return color.RGBA{}, fmt.Errorf("'BG' token without BG header")
		}
		return *bg, nil
	}
	if px, ok := PureLookup[tok]; ok {
		return px, nil
	}
	if px, matched, err := parseCLIXShortToken(tok); matched {
		return px, err
	}
	if strings.HasPrefix(tok, "#") {
		return parseCompactHexStrict(tok)
	}
	if (len(tok) == 6 || len(tok) == 8) && isAllHex(tok) {
		return parseCompactHexStrict(tok)
	}
	if len(tok) >= 5 && isHexDigit(tok[0]) && strings.ContainsAny(tok, "RGZ") {
		return parseCompactHexStrict(tok)
	}
	parts := map[byte]int{}
	i := 0
	for i < len(tok) {
		ch := tok[i]
		if strings.ContainsRune("RGBA", rune(ch)) {
			i++
			start := i
			for i < len(tok) && tok[i] >= '0' && tok[i] <= '9' {
				i++
			}
			if start == i {
				return color.RGBA{}, fmt.Errorf("missing number after '%c' in token %q", ch, tok)
			}
			num, _ := strconv.Atoi(tok[start:i])
			parts[ch] = num
		} else {
			return color.RGBA{}, fmt.Errorf("unexpected char %q in token %q", tok[i], tok)
		}
	}
	r, g, b, a := parts['R'], parts['G'], parts['B'], 255
	if v, ok := parts['A']; ok {
		a = v
	}
	return color.RGBA{uint8(r), uint8(g), uint8(b), uint8(a)}, nil
}

func expandGroupToken(token string, rgbOnly ...bool) []string {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	count := 1
	var inner string
	if strings.Contains(token, ")*") {
		pos := strings.LastIndex(token, ")*")
		inner = token[1:pos]
		cnt, _ := strconv.Atoi(token[pos+2:])
		count = cnt
	} else {
		r := strings.LastIndex(token, ")")
		inner = token[1:r]
		if tail := token[r+1:]; strings.HasPrefix(tail, "*") {
			cnt, _ := strconv.Atoi(tail[1:])
			count = cnt
		}
	}
	innerTokens := tokenizeLine(inner, nt)
	expanded := expandTokens(innerTokens, nt)
	out := make([]string, 0, len(expanded)*count)
	for i := 0; i < count; i++ {
		out = append(out, expanded...)
	}
	return out
}
func expandSimpleOrRepeatToken(token string) []string {
	if strings.Contains(token, "*") && !strings.HasPrefix(token, "(") {
		i := strings.LastIndexByte(token, '*')
		if i >= 0 && i+1 < len(token) {
			base := token[:i]
			cnt := token[i+1:]
			n, err := strconv.Atoi(cnt)
			if err == nil && n > 0 {
				out := make([]string, n)
				for k := 0; k < n; k++ {
					out[k] = base
				}
				return out
			}
		}
	}
	return []string{token}
}
func expandTokens(tokens []string, rgbOnly ...bool) []string {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	out := []string{}
	for _, t := range tokens {
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "(") {
			out = append(out, expandGroupToken(t, nt)...)
		} else {
			out = append(out, expandSimpleOrRepeatToken(t)...)
		}
	}
	return out
}

func parseCompactHexStrict(tok string) (color.RGBA, error) {
	h := strings.TrimPrefix(tok, "#")
	if strings.ContainsAny(h, "RGZ") {
		var vals [4]uint8
		v, ok := parseHexBytePair(h, 0)
		if !ok {
			return color.RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
		}
		vals[0] = v
		pos := 2
		for channel := 1; channel < 4; channel++ {
			if pos >= len(h) {
				return color.RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
			}
			if v, ok := channelRefValue(h[pos], &vals, channel); ok {
				vals[channel] = v
				pos++
				continue
			}
			v, ok := parseHexBytePair(h, pos)
			if !ok {
				return color.RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
			}
			vals[channel] = v
			pos += 2
		}
		if pos != len(h) {
			return color.RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
		}
		return color.RGBA{vals[0], vals[1], vals[2], vals[3]}, nil
	}
	if len(h) == 6 {
		h += "FF"
	}
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 4 {
		return color.RGBA{}, fmt.Errorf("invalid hex: %q", tok)
	}
	return color.RGBA{b[0], b[1], b[2], b[3]}, nil
}

func parseCompactRGBStrict(tok string) (color.RGBA, error) {
	h := strings.TrimPrefix(tok, "#")
	var vals [4]uint8
	vals[3] = 255
	v, ok := parseHexBytePair(h, 0)
	if !ok {
		return color.RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
	}
	vals[0] = v
	pos := 2
	for channel := 1; channel < 3; channel++ {
		if pos >= len(h) {
			return color.RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
		}
		if v, ok := channelRefValue(h[pos], &vals, channel); ok {
			vals[channel] = v
			pos++
			continue
		}
		v, ok := parseHexBytePair(h, pos)
		if !ok {
			return color.RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
		}
		vals[channel] = v
		pos += 2
	}
	if pos != len(h) {
		return color.RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
	}
	return color.RGBA{vals[0], vals[1], vals[2], 255}, nil
}

func parseCLIXShortToken(tok string) (color.RGBA, bool, error) {
	if len(tok) == 0 {
		return color.RGBA{}, false, nil
	}
	expand := func(n byte) uint8 { return n<<4 | n }
	switch tok[0] {
	case 'g':
		if len(tok) != 3 {
			return color.RGBA{}, true, fmt.Errorf("bad grayscale shorthand: %q", tok)
		}
		value, ok := parseHexBytePair(tok, 1)
		if !ok {
			return color.RGBA{}, true, fmt.Errorf("bad grayscale shorthand: %q", tok)
		}
		return color.RGBA{value, value, value, 255}, true, nil
	case 'j':
		if len(tok) != 5 {
			return color.RGBA{}, true, fmt.Errorf("bad grayscale-alpha shorthand: %q", tok)
		}
		value, ok := parseHexBytePair(tok, 1)
		alpha, alphaOK := parseHexBytePair(tok, 3)
		if !ok || !alphaOK {
			return color.RGBA{}, true, fmt.Errorf("bad grayscale-alpha shorthand: %q", tok)
		}
		return color.RGBA{value, value, value, alpha}, true, nil
	case 'q', 'v':
		want := 4
		if tok[0] == 'v' {
			want = 5
		}
		if len(tok) != want || !isAllHex(tok[1:]) {
			return color.RGBA{}, true, fmt.Errorf("bad doubled-nibble shorthand: %q", tok)
		}
		r, _ := hexNibble(tok[1])
		g, _ := hexNibble(tok[2])
		b, _ := hexNibble(tok[3])
		a := uint8(255)
		if tok[0] == 'v' {
			n, _ := hexNibble(tok[4])
			a = expand(n)
		}
		return color.RGBA{expand(r), expand(g), expand(b), a}, true, nil
	default:
		return color.RGBA{}, false, nil
	}
}

func clixCacheTouch(cache []color.RGBA, px color.RGBA) []color.RGBA {
	found := -1
	for i, cached := range cache {
		if cached == px {
			found = i
			break
		}
	}
	if found == 0 {
		return cache
	}
	if found > 0 {
		copy(cache[1:found+1], cache[:found])
		cache[0] = px
		return cache
	}
	if len(cache) < 16 {
		cache = append(cache, color.RGBA{})
	}
	copy(cache[1:], cache[:len(cache)-1])
	cache[0] = px
	return cache
}

const clixDelta64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

func clixDelta64Value(ch byte) int { return strings.IndexByte(clixDelta64Alphabet, ch) }

func clixIsDeltaToken(token string) bool {
	return len(token) == 4 && strings.ContainsRune("dupmltwn", rune(token[0]))
}

func clixDecodeDeltaComponents(token string) ([3]int, error) {
	var delta [3]int
	if !clixIsDeltaToken(token) {
		return delta, fmt.Errorf("invalid delta token %q", token)
	}
	if strings.ContainsRune("dupm", rune(token[0])) {
		for i := range delta {
			n, ok := hexNibble(token[i+1])
			if !ok {
				return delta, fmt.Errorf("invalid delta token %q", token)
			}
			delta[i] = int(n) - 8
		}
		return delta, nil
	}
	for i := range delta {
		value := clixDelta64Value(token[i+1])
		if value < 0 {
			return delta, fmt.Errorf("invalid large delta token %q", token)
		}
		delta[i] = value - 32
	}
	return delta, nil
}

func clixPredictAverage(left, above color.RGBA) color.RGBA {
	return color.RGBA{R: uint8((int(left.R) + int(above.R)) / 2), G: uint8((int(left.G) + int(above.G)) / 2), B: uint8((int(left.B) + int(above.B)) / 2), A: left.A}
}

func clixPaethByte(left, above, upperLeft uint8) uint8 {
	abs := func(value int) int {
		if value < 0 {
			return -value
		}
		return value
	}
	p := int(left) + int(above) - int(upperLeft)
	pa, pb, pc := abs(p-int(left)), abs(p-int(above)), abs(p-int(upperLeft))
	if pa <= pb && pa <= pc {
		return left
	}
	if pb <= pc {
		return above
	}
	return upperLeft
}

func clixPredictPaeth(left, above, upperLeft color.RGBA) color.RGBA {
	return color.RGBA{R: clixPaethByte(left.R, above.R, upperLeft.R), G: clixPaethByte(left.G, above.G, upperLeft.G), B: clixPaethByte(left.B, above.B, upperLeft.B), A: left.A}
}

func parseCompactHex(tok string) color.RGBA {
	px, err := parseCompactHexStrict(tok)
	if err != nil {
		panic(err)
	}
	return px
}
func tokenToRGBA(tok string, bg *color.RGBA, prev *color.RGBA) color.RGBA {
	switch tok {
	case "S":
		if prev == nil {
			panic("S before prev")
		}
		return *prev
	case "BG":
		if bg == nil {
			panic("BG w/out BG")
		}
		return *bg
	}
	if px, ok := PureLookup[tok]; ok {
		return px
	}
	if px, matched, err := parseCLIXShortToken(tok); matched {
		if err != nil {
			panic(err)
		}
		return px
	}
	if (len(tok) == 6 || len(tok) == 8) && isAllHex(tok) {
		return parseCompactHex(tok)
	}
	if len(tok) >= 5 && isHexDigit(tok[0]) && strings.ContainsAny(tok, "RGZ") {
		return parseCompactHex(tok)
	}
	if strings.HasPrefix(tok, "#") {
		return parseCompactHex(tok)
	}
	parts := map[byte]int{}
	i := 0
	for i < len(tok) {
		ch := tok[i]
		if strings.ContainsRune("RGBA", rune(ch)) {
			i++
			start := i
			for i < len(tok) && tok[i] >= '0' && tok[i] <= '9' {
				i++
			}
			num, _ := strconv.Atoi(tok[start:i])
			parts[ch] = num
		} else {
			panic(fmt.Sprintf("unexpected char %q in token %q", tok[i], tok))
		}
	}
	r, g, b, a := parts['R'], parts['G'], parts['B'], 255
	if v, ok := parts['A']; ok {
		a = v
	}
	return color.RGBA{uint8(r), uint8(g), uint8(b), uint8(a)}
}

type clixDecodeMeta struct {
	version      string
	mode         string
	modeRaw      string
	modeFallback bool
}

func normalizeClixMode(raw string) (string, bool) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "lossless", "safe", "unsafe", "double-unsafe", "experimental":
		return mode, false
	default:
		return "safe", true
	}
}

func decodeClixToImage(path string) (image.Image, []uint32, clixDecodeMeta, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, clixDecodeMeta{}, err
	}
	var raw []byte
	trimmed := bytes.TrimSpace(data)
	if bytes.HasPrefix(trimmed, []byte("CLIX")) {
		raw = data
	} else if archivecodec.IsZPAQ(data) {
		raw, err = archivecodec.ZPAQDecompress(data)
	} else {
		dec, decErr := zstd.NewReader(nil)
		if decErr != nil {
			return nil, nil, clixDecodeMeta{}, decErr
		}
		raw, err = dec.DecodeAll(data, nil)
		dec.Close()
	}
	if err != nil {
		return nil, nil, clixDecodeMeta{}, err
	}
	txt := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(txt, "\n")
	var width, height int
	var bg *color.RGBA
	noTransparency := false
	var palette []color.RGBA
	var dataLines []string
	macros := make(map[string]color.RGBA)
	legacyNamedTokens := false
	legacyFixedHexTokens := false
	meta := clixDecodeMeta{mode: "safe", modeRaw: "safe", modeFallback: false}
	for _, raw := range lines {
		ln := strings.TrimSpace(raw)
		if ln == "" {
			continue
		}
		if strings.HasPrefix(ln, "CLIX") {
			fields := strings.Fields(ln)
			if len(fields) >= 2 {
				meta.version = fields[1]
				legacyNamedTokens = strings.HasPrefix(meta.version, "1.")
				legacyFixedHexTokens = meta.version == "2.2"
			}
			continue
		}
		if strings.HasPrefix(ln, "RES=") {
			val := strings.TrimPrefix(ln, "RES=")
			parts := strings.SplitN(val, "x", 2)
			if len(parts) == 2 {
				fmt.Sscanf(parts[0], "%d", &width)
				fmt.Sscanf(parts[1], "%d", &height)
			}
			continue
		}
		if strings.HasPrefix(ln, "WIDTH=") {
			fmt.Sscanf(ln, "WIDTH=%d", &width)
			continue
		}
		if strings.HasPrefix(ln, "HEIGHT=") {
			fmt.Sscanf(ln, "HEIGHT=%d", &height)
			continue
		}
		if strings.HasPrefix(ln, "BG=") {
			tok := strings.TrimPrefix(ln, "BG=")
			var tmp color.RGBA
			if noTransparency {
				if short, matched, shortErr := parseCLIXShortToken(tok); matched {
					tmp = short
					if shortErr != nil {
						return nil, nil, clixDecodeMeta{}, shortErr
					}
				} else if pure, ok := NTPureLookup[tok]; ok {
					tmp = pure
				} else {
					var e error
					tmp, e = parseCompactRGBStrict(tok)
					if e != nil {
						return nil, nil, clixDecodeMeta{}, e
					}
				}
			} else {
				tmp = tokenToRGBA(tok, nil, nil)
			}
			bg = &tmp
			continue
		}
		if strings.HasPrefix(ln, "PAL=") {
			for _, encoded := range strings.Split(strings.TrimPrefix(ln, "PAL="), ",") {
				px, err := parseCompactHexStrict(strings.TrimSpace(encoded))
				if err != nil || len(palette) >= 16 {
					return nil, nil, clixDecodeMeta{}, fmt.Errorf("invalid CLIX palette entry %q", encoded)
				}
				palette = append(palette, px)
			}
			continue
		}
		if ln == "NT" {
			noTransparency = true
			continue
		}
		if strings.HasPrefix(ln, "MODE=") {
			rawMode := strings.TrimPrefix(ln, "MODE=")
			mode, fallback := normalizeClixMode(rawMode)
			meta.modeRaw = strings.TrimSpace(rawMode)
			meta.mode = mode
			meta.modeFallback = fallback
			continue
		}
		if strings.Contains(ln, "M_S") && strings.Contains(ln, "M_E") {
			start := strings.Index(ln, "M_S")
			end := strings.LastIndex(ln, "M_E")
			if start >= 0 && end > start+3 {
				body := ln[start+3 : end]
				for len(body) >= 10 {
					name := body[:2]
					hex := body[2:10]
					if len(hex) != 8 || !isAllHex(hex) {
						break
					}
					px := parseCompactHex(hex)
					macros[name] = px
					body = body[10:]
				}
			}
			continue
		}
		if strings.Contains(ln, "=") {
			key := strings.SplitN(ln, "=", 2)[0]
			switch key {
			case "ORDER", "ENCODING", "MODE", "ROUND_STEP", "DELTA_SNAP_THRESHOLD", "PALETTE_SIZE", "PALETTE_DITHER", "BLOCK_SIZE", "BLOCK_VAR_THRESHOLD", "ZSTD_LEVEL", "HEX_ALPHA":
				continue
			}
		}
		dataLines = append(dataLines, ln)
	}
	if width <= 0 || height <= 0 {
		return nil, nil, clixDecodeMeta{}, fmt.Errorf("missing RES or WIDTH/HEIGHT in CLIX header")
	}
	macroNames := make(map[string]struct{}, len(macros))
	for name := range macros {
		macroNames[name] = struct{}{}
	}
	var tokens []string
	for idx, ln := range dataLines {
		if strings.TrimSpace(ln) != "" {
			var ts []string
			var terr error
			if legacyNamedTokens {
				ts, terr = tokenizeLegacyCLIXLine(ln)
			} else if legacyFixedHexTokens {
				ts, terr = tokenizeCLIX22Line(ln)
			} else {
				ts, terr = tokenizeLineStrict(ln, macroNames, noTransparency)
			}
			if terr != nil {
				return nil, nil, clixDecodeMeta{}, fmt.Errorf("tokenization error on data line %d: %v", idx+1, terr)
			}
			tokens = append(tokens, ts...)
		}
	}
	var expanded []string
	if legacyNamedTokens {
		expanded, err = expandLegacyCLIXTokens(tokens)
		if err != nil {
			return nil, nil, clixDecodeMeta{}, fmt.Errorf("legacy token expansion: %v", err)
		}
	} else if legacyFixedHexTokens {
		expanded, err = expandCLIX22Tokens(tokens)
		if err != nil {
			return nil, nil, clixDecodeMeta{}, fmt.Errorf("CLIX 2.2 token expansion: %v", err)
		}
	} else {
		expanded = expandTokens(tokens, noTransparency)
	}
	total := width * height
	pixels := make([]color.RGBA, total)
	filled := make([]bool, total)
	shapeIDs := make([]uint32, total)
	nextShapeID := uint32(1)
	var prev *color.RGBA
	var recent []color.RGBA
	cursor := 0
	ellipseContains := func(localX, localY, w, h int) bool {
		if w <= 0 || h <= 0 {
			return false
		}
		dx := int64(2*localX + 1 - w)
		dy := int64(2*localY + 1 - h)
		ww := int64(w)
		hh := int64(h)
		lhs := dx*dx*hh*hh + dy*dy*ww*ww
		rhs := ww * ww * hh * hh
		return lhs <= rhs
	}
	triangleContains := func(localX, localY, w, h, orient int) bool {
		if w <= 0 || h <= 0 {
			return false
		}
		fx := float64(2*localX+1) / float64(2*w)
		fy := float64(2*localY+1) / float64(2*h)
		const eps = 1e-12
		switch orient {
		case 0:
			return fy <= 1.0-fx+eps
		case 1:
			return fy <= fx+eps
		case 2:
			return fy+eps >= fx
		case 3:
			return fy+eps >= 1.0-fx
		case 4:
			return math.Abs(fx-0.5) <= fy*0.5+eps
		case 5:
			return math.Abs(fy-0.5) <= fx*0.5+eps
		case 6:
			return math.Abs(fx-0.5) <= (1.0-fy)*0.5+eps
		case 7:
			return math.Abs(fy-0.5) <= (1.0-fx)*0.5+eps
		default:
			return false
		}
	}
	roundedRectContains := func(localX, localY, w, h, radius int) bool {
		if w <= 0 || h <= 0 || localX < 0 || localY < 0 || localX >= w || localY >= h {
			return false
		}
		if radius < 0 {
			radius = 0
		}
		limit := w
		if h < limit {
			limit = h
		}
		limit /= 2
		if radius > limit {
			radius = limit
		}
		if radius == 0 || (localX >= radius && localX < w-radius) || (localY >= radius && localY < h-radius) {
			return true
		}
		cx := 2*radius - 1
		if localX >= w-radius {
			cx = 2*(w-radius) - 1
		}
		cy := 2*radius - 1
		if localY >= h-radius {
			cy = 2*(h-radius) - 1
		}
		dx, dy := 2*localX-cx, 2*localY-cy
		return dx*dx+dy*dy <= 4*radius*radius
	}
	lineContains := func(x, y, x0, y0, x1, y1, thickness int) bool {
		px, py, ax, ay := float64(x), float64(y), float64(x0), float64(y0)
		dx, dy := float64(x1-x0), float64(y1-y0)
		den := dx*dx + dy*dy
		t := 0.0
		if den > 0 {
			t = ((px-ax)*dx + (py-ay)*dy) / den
		}
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
		ex, ey, r := px-(ax+t*dx), py-(ay+t*dy), float64(thickness)/2
		return thickness > 0 && ex*ex+ey*ey <= r*r+1e-12
	}
	resolvePixel := func(base string) (color.RGBA, error) {
		if base == "S" {
			if prev == nil {
				return color.RGBA{}, fmt.Errorf("'S' token before previous pixel")
			}
			return *prev, nil
		}
		if len(base) == 2 && base[0] == 'c' {
			idx, ok := hexNibble(base[1])
			if !ok || int(idx) >= len(recent) {
				return color.RGBA{}, fmt.Errorf("invalid recent-color reference %q", base)
			}
			px := recent[idx]
			recent = clixCacheTouch(recent, px)
			return px, nil
		}
		if len(base) == 2 && base[0] == 'k' {
			idx, ok := hexNibble(base[1])
			if !ok || int(idx) >= len(palette) {
				return color.RGBA{}, fmt.Errorf("invalid palette reference %q", base)
			}
			px := palette[idx]
			recent = clixCacheTouch(recent, px)
			return px, nil
		}
		if clixIsDeltaToken(base) {
			var predictor color.RGBA
			switch base[0] {
			case 'd', 'l':
				if prev == nil {
					return color.RGBA{}, fmt.Errorf("left delta token before previous pixel")
				}
				predictor = *prev
			case 'u', 't':
				if cursor < width {
					return color.RGBA{}, fmt.Errorf("above delta token in first row")
				}
				predictor = pixels[cursor-width]
			case 'p', 'w', 'm', 'n':
				if cursor < width || cursor%width == 0 {
					return color.RGBA{}, fmt.Errorf("two-dimensional delta token without neighbors")
				}
				left, above := pixels[cursor-1], pixels[cursor-width]
				if base[0] == 'p' || base[0] == 'w' {
					predictor = clixPredictPaeth(left, above, pixels[cursor-width-1])
				} else {
					predictor = clixPredictAverage(left, above)
				}
			}
			delta, err := clixDecodeDeltaComponents(base)
			if err != nil {
				return color.RGBA{}, err
			}
			values := [3]int{int(predictor.R) + delta[0], int(predictor.G) + delta[1], int(predictor.B) + delta[2]}
			px := color.RGBA{R: uint8(values[0]), G: uint8(values[1]), B: uint8(values[2]), A: predictor.A}
			recent = clixCacheTouch(recent, px)
			return px, nil
		}
		if m, ok := macros[base]; ok {
			recent = clixCacheTouch(recent, m)
			return m, nil
		}
		if noTransparency && base != "BG" {
			if short, matched, err := parseCLIXShortToken(base); matched {
				if err == nil {
					recent = clixCacheTouch(recent, short)
				}
				return short, err
			}
			if px, ok := NTPureLookup[base]; ok {
				recent = clixCacheTouch(recent, px)
				return px, nil
			}
			px, err := parseCompactRGBStrict(base)
			if err == nil {
				recent = clixCacheTouch(recent, px)
			}
			return px, err
		}
		px, err := tokenToRGBAe(base, bg, prev)
		if err == nil && base != "BG" && base != "S" {
			recent = clixCacheTouch(recent, px)
		}
		return px, err
	}
	type clixShapeSpec struct {
		kind byte
		x    int
		y    int
		w    int
		h    int
		o    int
		x2   int
		y2   int
		lx1  int
		ly1  int
		fill string
	}
	parseShape := func(tok string) (clixShapeSpec, bool, error) {
		if !strings.HasPrefix(tok, "@") {
			return clixShapeSpec{}, false, nil
		}
		body := tok[1:]
		eq := strings.IndexByte(body, '=')
		if eq <= 0 || eq+1 >= len(body) {
			return clixShapeSpec{}, true, fmt.Errorf("expected @x,y,w,h=TOKEN or @C,x,y,w,h=TOKEN or @T,x,y,w,h,o=TOKEN")
		}
		spec := clixShapeSpec{kind: 'R', fill: body[eq+1:]}
		shapeHead := body[:eq]
		if strings.HasPrefix(shapeHead, "C,") {
			spec.kind = 'C'
			shapeHead = shapeHead[2:]
		} else if strings.HasPrefix(shapeHead, "T,") {
			spec.kind = 'T'
			shapeHead = shapeHead[2:]
		} else if strings.HasPrefix(shapeHead, "R,") {
			spec.kind = 'Q'
			shapeHead = shapeHead[2:]
		} else if strings.HasPrefix(shapeHead, "L,") {
			spec.kind = 'L'
			shapeHead = shapeHead[2:]
		}
		parts := strings.Split(shapeHead, ",")
		wantParts := 4
		if spec.kind == 'T' || spec.kind == 'Q' || spec.kind == 'L' {
			wantParts = 5
		}
		if len(parts) != wantParts {
			switch spec.kind {
			case 'R':
				return clixShapeSpec{}, true, fmt.Errorf("rectangle must have 4 comma-separated numbers")
			case 'C':
				return clixShapeSpec{}, true, fmt.Errorf("circle/ellipse must have 4 comma-separated numbers")
			default:
				return clixShapeSpec{}, true, fmt.Errorf("triangle must have 5 comma-separated numbers (x,y,w,h,orient)")
			}
		}
		nums := make([]int, len(parts))
		for i, p := range parts {
			v, e := strconv.Atoi(strings.TrimSpace(p))
			if e != nil {
				return clixShapeSpec{}, true, fmt.Errorf("invalid shape number %q", p)
			}
			nums[i] = v
		}
		spec.x, spec.y, spec.w, spec.h = nums[0], nums[1], nums[2], nums[3]
		if spec.kind == 'L' {
			spec.lx1, spec.ly1, spec.x2, spec.y2, spec.o = nums[0], nums[1], nums[2], nums[3], nums[4]
			r := (spec.o + 1) / 2
			min := func(a, b int) int {
				if a < b {
					return a
				}
				return b
			}
			max := func(a, b int) int {
				if a > b {
					return a
				}
				return b
			}
			clamp := func(v, lo, hi int) int {
				if v < lo {
					return lo
				}
				if v > hi {
					return hi
				}
				return v
			}
			spec.x, spec.y = clamp(min(spec.lx1, spec.x2)-r, 0, width-1), clamp(min(spec.ly1, spec.y2)-r, 0, height-1)
			xmax, ymax := clamp(max(spec.lx1, spec.x2)+r, 0, width-1), clamp(max(spec.ly1, spec.y2)+r, 0, height-1)
			spec.w, spec.h = xmax-spec.x+1, ymax-spec.y+1
		}
		if spec.w <= 0 || spec.h <= 0 {
			return clixShapeSpec{}, true, fmt.Errorf("shape width/height must be > 0")
		}
		if spec.kind == 'T' {
			spec.o = nums[4]
			if spec.o < 0 || spec.o > 7 {
				return clixShapeSpec{}, true, fmt.Errorf("triangle orientation must be 0..7")
			}
		}
		if spec.kind == 'Q' {
			spec.o = nums[4]
			limit := spec.w
			if spec.h < limit {
				limit = spec.h
			}
			if spec.o < 0 || spec.o > limit/2 {
				return clixShapeSpec{}, true, fmt.Errorf("rounded rectangle radius is out of range")
			}
		}
		if spec.kind == 'L' && spec.o <= 0 {
			return clixShapeSpec{}, true, fmt.Errorf("line thickness must be > 0")
		}
		return spec, true, nil
	}
	for ti, t := range expanded {
		if strings.HasPrefix(t, "V") && strings.HasSuffix(t, ";") {
			count, err := strconv.Atoi(t[1 : len(t)-1])
			if err != nil || count <= 0 || cursor < width || cursor+count > total {
				return nil, nil, clixDecodeMeta{}, fmt.Errorf("invalid previous-row copy at token %d: %q", ti, t)
			}
			for n := 0; n < count; n++ {
				pixels[cursor] = pixels[cursor-width]
				filled[cursor] = true
				shapeIDs[cursor] = 0
				cursor++
			}
			tmp := pixels[cursor-1]
			prev = &tmp
			continue
		}
		spec, isShape, serr := parseShape(t)
		if serr != nil {
			return nil, nil, clixDecodeMeta{}, fmt.Errorf("bad shape token at index %d: %q (%v)", ti, t, serr)
		}
		if isShape {
			if spec.x < 0 || spec.y < 0 || spec.x+spec.w > width || spec.y+spec.h > height {
				return nil, nil, clixDecodeMeta{}, fmt.Errorf("shape out of bounds at index %d: %q for image %dx%d", ti, t, width, height)
			}
			px, e := resolvePixel(spec.fill)
			if e != nil {
				return nil, nil, clixDecodeMeta{}, fmt.Errorf("bad shape fill token at index %d: %q: %v", ti, spec.fill, e)
			}
			shapeID := nextShapeID
			nextShapeID++
			for y := 0; y < spec.h; y++ {
				rowOff := (spec.y + y) * width
				for x := 0; x < spec.w; x++ {
					write := false
					switch spec.kind {
					case 'R':
						write = true
					case 'C':
						write = ellipseContains(x, y, spec.w, spec.h)
					case 'T':
						write = triangleContains(x, y, spec.w, spec.h, spec.o)
					case 'Q':
						write = roundedRectContains(x, y, spec.w, spec.h, spec.o)
					case 'L':
						write = lineContains(spec.x+x, spec.y+y, spec.lx1, spec.ly1, spec.x2, spec.y2, spec.o)
					}
					if write {
						idx := rowOff + (spec.x + x)
						pixels[idx] = px
						filled[idx] = true
						shapeIDs[idx] = shapeID
					}
				}
			}
			tmp := px
			prev = &tmp
			continue
		}
		if cursor >= total {
			return nil, nil, clixDecodeMeta{}, fmt.Errorf("pixel mismatch: got more than %d pixels", total)
		}
		px, e := resolvePixel(t)
		if e != nil {
			start := ti - 5
			if start < 0 {
				start = 0
			}
			end := ti + 5
			if end > len(expanded) {
				end = len(expanded)
			}
			context := strings.Join(expanded[start:end], " ")
			return nil, nil, clixDecodeMeta{}, fmt.Errorf("bad token at index %d: %q: %v\ncontext: %s", ti, t, e, context)
		}
		pixels[cursor] = px
		filled[cursor] = true
		shapeIDs[cursor] = 0
		cursor++
		tmp := px
		prev = &tmp
	}
	for idx, ok := range filled {
		if !ok {
			x := idx % width
			y := idx / width
			return nil, nil, clixDecodeMeta{}, fmt.Errorf("decoded pixel map incomplete: missing pixel at (%d,%d)", x, y)
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		rowOff := y * width
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, pixels[rowOff+x])
		}
	}
	return img, shapeIDs, meta, nil
}

func rgbForShapeID(shapeID uint32, used map[uint32]struct{}) color.NRGBA {
	for attempt := uint32(0); attempt < 2048; attempt++ {
		seed := shapeID*0x9e3779b1 + (attempt+1)*0x85ebca6b
		seed ^= seed >> 16
		seed *= 0x7feb352d
		seed ^= seed >> 15
		seed *= 0x846ca68b
		seed ^= seed >> 16
		h := float64(seed%36000) / 100.0
		s := 0.78 + float64((seed>>9)%190)/1000.0
		v := 0.88 + float64((seed>>18)%110)/1000.0
		c := v * s
		x := c * (1.0 - math.Abs(math.Mod(h/60.0, 2.0)-1.0))
		m := v - c
		var rf, gf, bf float64
		switch {
		case h < 60:
			rf, gf, bf = c, x, 0
		case h < 120:
			rf, gf, bf = x, c, 0
		case h < 180:
			rf, gf, bf = 0, c, x
		case h < 240:
			rf, gf, bf = 0, x, c
		case h < 300:
			rf, gf, bf = x, 0, c
		default:
			rf, gf, bf = c, 0, x
		}
		r := uint8(math.Round((rf + m) * 255))
		g := uint8(math.Round((gf + m) * 255))
		b := uint8(math.Round((bf + m) * 255))
		hex := (uint32(r) << 16) | (uint32(g) << 8) | uint32(b)
		if _, exists := used[hex]; exists {
			continue
		}
		used[hex] = struct{}{}
		return color.NRGBA{R: r, G: g, B: b, A: 255}
	}
	return color.NRGBA{R: 255, G: 0, B: 255, A: 255}
}

func buildShapeDebugOverlay(shapeIDs []uint32, width, height int) *ebiten.Image {
	if width <= 0 || height <= 0 || len(shapeIDs) != width*height {
		return nil
	}
	buf := image.NewNRGBA(image.Rect(0, 0, width, height))
	shapeColors := make(map[uint32]color.NRGBA)
	used := make(map[uint32]struct{})
	hasAny := false
	for y := 0; y < height; y++ {
		rowOff := y * width
		for x := 0; x < width; x++ {
			shapeID := shapeIDs[rowOff+x]
			if shapeID == 0 {
				continue
			}
			clr, ok := shapeColors[shapeID]
			if !ok {
				clr = rgbForShapeID(shapeID, used)
				shapeColors[shapeID] = clr
			}
			buf.SetNRGBA(x, y, clr)
			hasAny = true
		}
	}
	if !hasAny {
		return nil
	}
	return newViewerImageFromImage(buf)
}

func buildTrixDebugOverlay(methods []byte, width, height, blockDim int) (*ebiten.Image, [2]int) {
	var counts [2]int
	if width <= 0 || height <= 0 || blockDim <= 0 || len(methods) == 0 {
		return nil, counts
	}
	blocksX := (width + blockDim - 1) / blockDim
	blocksY := (height + blockDim - 1) / blockDim
	if len(methods) != blocksX*blocksY {
		return nil, counts
	}
	buf := image.NewNRGBA(image.Rect(0, 0, width, height))
	i := 0
	for by := 0; by < height; by += blockDim {
		bh := blockDim
		if by+bh > height {
			bh = height - by
		}
		for bx := 0; bx < width; bx += blockDim {
			bw := blockDim
			if bx+bw > width {
				bw = width - bx
			}
			method := methods[i]
			i++
			clr := color.NRGBA{R: 255, G: 170, B: 0, A: 150}
			if method == trixMethodDCT {
				clr = color.NRGBA{R: 0, G: 190, B: 255, A: 150}
				counts[1]++
			} else {
				counts[0]++
			}
			for y := 0; y < bh; y++ {
				for x := 0; x < bw; x++ {
					buf.SetNRGBA(bx+x, by+y, clr)
				}
			}
		}
	}
	return newViewerImageFromImage(buf), counts
}

const (
	blxOpRepeat = 0x80
	blxOpSeq    = 0x81
	vlxOpBlock  = 0x82
	vlxOpMotion = 0x83
	blxOpPure0  = 0xF0
	blxOpBG     = 0xFA
	blxOpS      = 0xFB
	blxOpRGBA   = 0xFC
	vlxOpT      = 0xFD
	blxOpMacro  = 0xFE
)

const (
	trixDefaultBlockDim = 8
	trixMethodBLX       = 0
	trixMethodDCT       = 1
	trixMacroMaxEntries = 64
)

const (
	vlxFrameKey   = 0x01
	vlxFrameDelta = 0x02
	vlxFrameB     = 0x03
	vlxFrameBRef  = 0x04
	vlxFlagBG     = 0x01
)

const (
	vlxDefaultBlockDim = 8
)

const (
	vlxDctRiceK    = 3
	vlxDctResRiceK = 2
	vlxMvRiceK     = 2
)

var blxPureList = []color.RGBA{
	{0, 0, 0, 255}, {255, 255, 255, 255}, {255, 0, 0, 255}, {0, 255, 0, 255},
	{0, 0, 255, 255}, {255, 255, 0, 255}, {255, 165, 0, 255}, {128, 0, 128, 255},
}

type simpleSym struct {
	kind byte
	px   color.RGBA
}

type vlixHeader struct {
	width          int
	height         int
	fps            float64
	framesExpected int
	audioBytes     int
	motion         bool
	blockDim       int
	codec          string
	chromaMode     string
	dctQuality     int
	dctResQuality  int
	dctRiceK       int
	dctResRiceK    int
	mvRiceK        int
	dctPred        bool
	dctZeroRun     bool
	dctBlockSkip   bool
	dctAcMag       bool
	dctPlaneMask   bool
	alphaEnabled   bool
	color          string
}

type vlixStream struct {
	hdr vlixHeader
	f   *os.File
	zr  *zstd.Decoder
	br  *bufio.Reader
}

type streamFrame struct {
	idx int
	img image.Image
}

type streamAudio struct {
	pcm        []byte
	sampleRate int
}

const (
	sKindLit  = 1
	sKindBG   = 2
	sKindS    = 3
	sKindPure = 4
	sKindT    = 5
)

func parseBlixMacroHex(tok string) (color.RGBA, error) {
	if len(tok) != 8 || !isAllHex(tok) {
		return color.RGBA{}, fmt.Errorf("invalid macro hex: %q", tok)
	}
	b, err := hex.DecodeString(tok)
	if err != nil || len(b) != 4 {
		return color.RGBA{}, fmt.Errorf("invalid macro hex: %q", tok)
	}
	return color.RGBA{b[0], b[1], b[2], b[3]}, nil
}

func readSimpleSymFromOp(op byte, br *bufio.Reader, macros []color.RGBA) (simpleSym, error) {
	switch {
	case op >= blxOpPure0 && op <= blxOpPure0+7:
		return simpleSym{kind: sKindPure, px: blxPureList[int(op-blxOpPure0)]}, nil
	case op == blxOpBG:
		return simpleSym{kind: sKindBG}, nil
	case op == blxOpS:
		return simpleSym{kind: sKindS}, nil
	case op == blxOpRGBA:
		b := make([]byte, 4)
		if _, err := io.ReadFull(br, b); err != nil {
			return simpleSym{}, err
		}
		return simpleSym{kind: sKindLit, px: color.RGBA{b[0], b[1], b[2], b[3]}}, nil
	case op == blxOpMacro:
		idx, err := binary.ReadUvarint(br)
		if err != nil {
			return simpleSym{}, err
		}
		if idx >= uint64(len(macros)) {
			return simpleSym{}, fmt.Errorf("macro index %d out of range", idx)
		}
		return simpleSym{kind: sKindLit, px: macros[idx]}, nil
	default:
		return simpleSym{}, fmt.Errorf("unknown opcode 0x%X", op)
	}
}
func readSimpleSym(br *bufio.Reader, macros []color.RGBA) (simpleSym, error) {
	op, err := br.ReadByte()
	if err != nil {
		return simpleSym{}, err
	}
	return readSimpleSymFromOp(op, br, macros)
}
func emitSimpleSym(sym simpleSym, bg *color.RGBA, prev **color.RGBA, out *[]color.RGBA) error {
	switch sym.kind {
	case sKindPure, sKindLit:
		*out = append(*out, sym.px)
		tmp := sym.px
		*prev = &tmp
		return nil
	case sKindBG:
		if bg == nil {
			return fmt.Errorf("BG but no BG in header")
		}
		*out = append(*out, *bg)
		tmp := *bg
		*prev = &tmp
		return nil
	case sKindS:
		if *prev == nil {
			return fmt.Errorf("S before previous")
		}
		*out = append(*out, **prev)
		tmp := **prev
		*prev = &tmp
		return nil
	default:
		return fmt.Errorf("bad simple kind")
	}
}

func clixCheckRepeat(cnt uint64, remaining int) error {
	if remaining < 0 {
		remaining = 0
	}
	if cnt > uint64(remaining) {
		return fmt.Errorf("repeat count %d exceeds remaining %d pixels", cnt, remaining)
	}
	return nil
}

func clixCheckSeq(stepCount, reps uint64, remaining int) error {
	if remaining < 0 {
		remaining = 0
	}
	r := uint64(remaining)
	if stepCount > r || reps > r || stepCount*reps > r {
		return fmt.Errorf("sequence %d steps x %d reps exceeds remaining %d pixels", stepCount, reps, remaining)
	}
	return nil
}

func vlxCheckByteLen(n, maxBytes uint64) error {
	if n > maxBytes {
		return fmt.Errorf("declared frame data length %d exceeds maximum %d", n, maxBytes)
	}
	return nil
}

func decodeBlixToImage(path string) (image.Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if bytes.HasPrefix(data, []byte("BLIX")) {
		raw = data
	} else if archivecodec.IsZPAQ(data) {
		raw, err = archivecodec.ZPAQDecompress(data)
	} else {
		z, e := zstd.NewReader(nil)
		if e != nil {
			return nil, e
		}
		raw, err = z.DecodeAll(data, nil)
		z.Close()
	}
	if err != nil {
		return nil, err
	}
	if archivecodec.IsBinaryImage(raw) {
		img, _, err := archivecodec.DecodeBinaryImage(raw)
		return img, err
	}
	br := bufio.NewReader(bytes.NewReader(raw))
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}

	hdr, err := readLine()
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(hdr, "BLIX") {
		return nil, fmt.Errorf("not a BLIX stream: %q", hdr)
	}
	version := "1.0"
	if flds := strings.Fields(hdr); len(flds) > 1 {
		version = flds[1]
	}

	wline, err := readLine()
	if err != nil {
		return nil, err
	}
	hline, err := readLine()
	if err != nil {
		return nil, err
	}

	var width, height int
	if strings.HasPrefix(wline, "WIDTH=") {
		width, _ = strconv.Atoi(strings.SplitN(wline, "=", 2)[1])
	}
	if strings.HasPrefix(hline, "HEIGHT=") {
		height, _ = strconv.Atoi(strings.SplitN(hline, "=", 2)[1])
	}
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid BLIX header (WIDTH/HEIGHT)")
	}

	var bg *color.RGBA
	var macros []color.RGBA
	for {
		line, e := readLine()
		if e != nil {
			return nil, e
		}
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "BG=") {
			hex := strings.TrimPrefix(line, "BG=")
			px := parseCompactHex(hex)
			bg = &px
		}
		if strings.HasPrefix(line, "MACROS=") {
			body := strings.TrimSpace(strings.TrimPrefix(line, "MACROS="))
			if body == "" {
				continue
			}
			parts := strings.Split(body, ",")
			macros = make([]color.RGBA, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				px, err := parseBlixMacroHex(p)
				if err != nil {
					return nil, err
				}
				macros = append(macros, px)
			}
		}
	}

	if strings.HasPrefix(version, "2.") {
		pixels := make([]color.RGBA, 0, width*height)
		var prev *color.RGBA
		for len(pixels) < width*height {
			op, e := br.ReadByte()
			if e != nil {
				return nil, e
			}
			switch op {
			case blxOpRepeat:
				sub, e2 := readSimpleSym(br, macros)
				if e2 != nil {
					return nil, e2
				}
				cnt, e3 := binary.ReadUvarint(br)
				if e3 != nil {
					return nil, e3
				}
				if err := clixCheckRepeat(cnt, width*height-len(pixels)); err != nil {
					return nil, err
				}
				for i := uint64(0); i < cnt; i++ {
					if e := emitSimpleSym(sub, bg, &prev, &pixels); e != nil {
						return nil, e
					}
				}
			case blxOpSeq:
				L, e2 := binary.ReadUvarint(br)
				if e2 != nil {
					return nil, e2
				}
				N, e3 := binary.ReadUvarint(br)
				if e3 != nil {
					return nil, e3
				}
				if err := clixCheckSeq(L, N, width*height-len(pixels)); err != nil {
					return nil, err
				}
				steps := make([]simpleSym, L)
				for i := uint64(0); i < L; i++ {
					sym, e4 := readSimpleSym(br, macros)
					if e4 != nil {
						return nil, e4
					}
					steps[i] = sym
				}
				for r := uint64(0); r < N; r++ {
					for i := 0; i < len(steps); i++ {
						if e := emitSimpleSym(steps[i], bg, &prev, &pixels); e != nil {
							return nil, e
						}
					}
				}
			default:
				sym, e2 := readSimpleSymFromOp(op, br, macros)
				if e2 != nil {
					return nil, e2
				}
				if e := emitSimpleSym(sym, bg, &prev, &pixels); e != nil {
					return nil, e
				}
			}
		}
		if len(pixels) != width*height {
			return nil, fmt.Errorf("decoded %d pixels, expected %d", len(pixels), width*height)
		}
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		for i, px := range pixels {
			x := i % width
			y := i / width
			img.SetRGBA(x, y, px)
		}
		return img, nil
	}

	total := width * height * 4
	buf := make([]byte, total)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	copy(img.Pix, buf)
	return img, nil
}

func decodeTrixBLXBlock(payload []byte, count int) ([]color.RGBA, error) {
	br := bufio.NewReader(bytes.NewReader(payload))
	macroCount, err := binary.ReadUvarint(br)
	if err != nil {
		return nil, err
	}
	if macroCount > trixMacroMaxEntries {
		return nil, fmt.Errorf("TRIX BLX macro count %d exceeds max %d", macroCount, trixMacroMaxEntries)
	}
	macros := make([]color.RGBA, int(macroCount))
	for i := range macros {
		var b [4]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return nil, err
		}
		macros[i] = color.RGBA{b[0], b[1], b[2], b[3]}
	}
	pixels := make([]color.RGBA, 0, count)
	var prev *color.RGBA
	for len(pixels) < count {
		op, err := br.ReadByte()
		if err != nil {
			return nil, err
		}
		switch op {
		case blxOpRepeat:
			sub, err := readSimpleSym(br, macros)
			if err != nil {
				return nil, err
			}
			cnt, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			if err := clixCheckRepeat(cnt, count-len(pixels)); err != nil {
				return nil, err
			}
			for i := uint64(0); i < cnt; i++ {
				if err := emitSimpleSym(sub, nil, &prev, &pixels); err != nil {
					return nil, err
				}
			}
		case blxOpSeq:
			l, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			n, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			if err := clixCheckSeq(l, n, count-len(pixels)); err != nil {
				return nil, err
			}
			steps := make([]simpleSym, l)
			for i := uint64(0); i < l; i++ {
				sym, err := readSimpleSym(br, macros)
				if err != nil {
					return nil, err
				}
				steps[i] = sym
			}
			for r := uint64(0); r < n; r++ {
				for i := range steps {
					if err := emitSimpleSym(steps[i], nil, &prev, &pixels); err != nil {
						return nil, err
					}
				}
			}
		default:
			sym, err := readSimpleSymFromOp(op, br, macros)
			if err != nil {
				return nil, err
			}
			if err := emitSimpleSym(sym, nil, &prev, &pixels); err != nil {
				return nil, err
			}
		}
	}
	if len(pixels) > count {
		return nil, fmt.Errorf("TRIX BLX block overrun: got %d pixels, expected %d", len(pixels), count)
	}
	return pixels, nil
}

func trixDecodeSingle8x8Plane(r *bitReader, qtable *[64]int, k uint8, out *[64]uint8) error {
	bit, err := r.ReadBit()
	if err != nil {
		return err
	}
	if bit == 1 {
		for i := range out {
			out[i] = 128
		}
		return nil
	}
	var coeff [64]float64
	dc, err := readRiceSigned(r, k)
	if err != nil {
		return err
	}
	coeff[0] = float64(dc) * float64(qtable[0])
	pos := 1
	for pos < 64 {
		remaining := 64 - pos
		runU, err := readRiceUnsigned(r, k)
		if err != nil {
			return err
		}
		run := int(runU)
		if run > remaining {
			return fmt.Errorf("zero-run overflow: %d > %d", run, remaining)
		}
		pos += run
		if run == remaining {
			break
		}
		sign, err := r.ReadBit()
		if err != nil {
			return err
		}
		magU, err := readRiceUnsigned(r, k)
		if err != nil {
			return err
		}
		v := int(magU)
		if sign == 1 {
			v = -v
		}
		idx := zigZagOrder[pos]
		coeff[idx] = float64(v) * float64(qtable[idx])
		pos++
	}
	block := idct8x8(coeff)
	for i := 0; i < 64; i++ {
		out[i] = clampToByte(block[i] + 128.0)
	}
	return nil
}

func decodeTrixDCTBlock(payload []byte, w, h int, qY, qC [64]int) ([]color.RGBA, error) {
	if len(payload) == 0 {
		return nil, fmt.Errorf("empty TRIX DCT block")
	}
	mask := payload[0]
	if mask&0x7 != 0x7 {
		return nil, fmt.Errorf("TRIX DCT block missing YCbCr planes: mask=0x%X", mask)
	}
	r := newBitReader(payload[1:])
	if w == 8 && h == 8 {
		var yBytes, cbBytes, crBytes, aBytes [64]uint8
		if err := trixDecodeSingle8x8Plane(r, &qY, vlxDctRiceK, &yBytes); err != nil {
			return nil, err
		}
		if err := trixDecodeSingle8x8Plane(r, &qC, vlxDctRiceK, &cbBytes); err != nil {
			return nil, err
		}
		if err := trixDecodeSingle8x8Plane(r, &qC, vlxDctRiceK, &crBytes); err != nil {
			return nil, err
		}
		hasAlpha := mask&0x8 != 0
		if hasAlpha {
			if err := trixDecodeSingle8x8Plane(r, &qY, vlxDctRiceK, &aBytes); err != nil {
				return nil, err
			}
		}
		pixels := make([]color.RGBA, 64)
		if hasAlpha {
			for i := 0; i < 64; i++ {
				rr, gg, bb := vlxYCbCrToRGB(yBytes[i], cbBytes[i], crBytes[i])
				pixels[i] = color.RGBA{rr, gg, bb, aBytes[i]}
			}
		} else {
			for i := 0; i < 64; i++ {
				rr, gg, bb := vlxYCbCrToRGB(yBytes[i], cbBytes[i], crBytes[i])
				pixels[i] = color.RGBA{rr, gg, bb, 255}
			}
		}
		return pixels, nil
	}
	yPlane, err := decodePlaneDCTRiceEx(r, w, h, qY, true, true, vlxDctRiceK, true, true, true, true)
	if err != nil {
		return nil, err
	}
	cbPlane, err := decodePlaneDCTRiceEx(r, w, h, qC, true, true, vlxDctRiceK, true, true, true, true)
	if err != nil {
		return nil, err
	}
	crPlane, err := decodePlaneDCTRiceEx(r, w, h, qC, true, true, vlxDctRiceK, true, true, true, true)
	if err != nil {
		return nil, err
	}
	aPlane := filledPlane(w*h, 255)
	if mask&0x8 != 0 {
		aPlane, err = decodePlaneDCTRiceEx(r, w, h, qY, true, true, vlxDctRiceK, true, true, true, true)
		if err != nil {
			return nil, err
		}
	}
	pixels := make([]color.RGBA, w*h)
	for i := range pixels {
		yy := clampToByte(yPlane[i])
		cb := clampToByte(cbPlane[i])
		cr := clampToByte(crPlane[i])
		rr, gg, bb := vlxYCbCrToRGB(yy, cb, cr)
		pixels[i] = color.RGBA{rr, gg, bb, clampToByte(aPlane[i])}
	}
	return pixels, nil
}

func decodeTrixToImage(path string) (image.Image, []byte, int, error) {
	if raw, err := os.ReadFile(path); err != nil {
		return nil, nil, 0, err
	} else if archivecodec.IsTRIX1(raw) {
		img, methods, err := archivecodec.DecodeTRIXBlocks(raw)
		if err != nil {
			return nil, nil, 0, err
		}
		return img, methods, archivecodec.TRIXBlockSize, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return nil, nil, 0, err
	}
	defer zr.Close()
	br := bufio.NewReader(zr)
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	hdr, err := readLine()
	if err != nil {
		return nil, nil, 0, err
	}
	if !strings.HasPrefix(hdr, "TRIX") {
		return nil, nil, 0, fmt.Errorf("not a TRIX stream: %q", hdr)
	}
	planar := false
	if f := strings.Fields(hdr); len(f) >= 2 && f[1] != "0.1" {
		planar = true
	}
	width, height := 0, 0
	blockDim := trixDefaultBlockDim
	dctQuality := 75
	for {
		line, err := readLine()
		if err != nil {
			return nil, nil, 0, err
		}
		if line == "" {
			break
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		switch key {
		case "WIDTH":
			width, _ = strconv.Atoi(val)
		case "HEIGHT":
			height, _ = strconv.Atoi(val)
		case "BLOCK":
			if v, err := strconv.Atoi(val); err == nil && v > 0 {
				blockDim = v
			}
		case "DCT_QUALITY":
			if v, err := strconv.Atoi(val); err == nil {
				if v < 1 {
					v = 1
				} else if v > 100 {
					v = 100
				}
				dctQuality = v
			}
		}
	}
	if width <= 0 || height <= 0 {
		return nil, nil, 0, fmt.Errorf("invalid TRIX header (WIDTH/HEIGHT)")
	}
	out := image.NewRGBA(image.Rect(0, 0, width, height))
	blocksX := (width + blockDim - 1) / blockDim
	blocksY := (height + blockDim - 1) / blockDim
	numBlocks := blocksX * blocksY
	maxBlockBytes := uint64(blockDim)*uint64(blockDim)*8 + 4096
	methods := make([]byte, 0, numBlocks)
	qY := scaleQuantTable(jpegLumaQuant, dctQuality)
	qC := scaleQuantTable(jpegChromaQuant, dctQuality)
	var planeMethods []byte
	var planeLens []uint64
	if planar {
		planeMethods = make([]byte, numBlocks)
		if _, err := io.ReadFull(br, planeMethods); err != nil {
			return nil, nil, 0, err
		}
		planeLens = make([]uint64, numBlocks)
		for i := range planeLens {
			n, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, nil, 0, err
			}
			if n > maxBlockBytes {
				return nil, nil, 0, fmt.Errorf("TRIX payload length %d exceeds max %d", n, maxBlockBytes)
			}
			planeLens[i] = n
		}
	}
	if planar {
		planePayloads := make([][]byte, numBlocks)
		for i := 0; i < numBlocks; i++ {
			payload := make([]byte, planeLens[i])
			if _, err := io.ReadFull(br, payload); err != nil {
				return nil, nil, 0, err
			}
			planePayloads[i] = payload
		}
		workers := runtime.GOMAXPROCS(0)
		if workers < 1 {
			workers = 1
		}
		if workers > numBlocks {
			workers = numBlocks
		}
		var nextIdx uint32
		var wg sync.WaitGroup
		var mu sync.Mutex
		var firstErr error
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					idx := int(atomic.AddUint32(&nextIdx, 1) - 1)
					if idx >= numBlocks {
						return
					}
					bx := (idx % blocksX) * blockDim
					by := (idx / blocksX) * blockDim
					bw := blockDim
					if bx+bw > width {
						bw = width - bx
					}
					bh := blockDim
					if by+bh > height {
						bh = height - by
					}
					method := planeMethods[idx]
					payload := planePayloads[idx]
					var pixels []color.RGBA
					var err error
					switch method {
					case trixMethodBLX:
						pixels, err = decodeTrixBLXBlock(payload, bw*bh)
					case trixMethodDCT:
						pixels, err = decodeTrixDCTBlock(payload, bw, bh, qY, qC)
					default:
						err = fmt.Errorf("unknown TRIX block method 0x%X", method)
					}
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					pIdx := 0
					for y := 0; y < bh; y++ {
						rowOff := out.PixOffset(bx, by+y)
						for x := 0; x < bw; x++ {
							px := pixels[pIdx]
							off := rowOff + x*4
							out.Pix[off+0] = px.R
							out.Pix[off+1] = px.G
							out.Pix[off+2] = px.B
							out.Pix[off+3] = px.A
							pIdx++
						}
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return nil, nil, 0, firstErr
		}
		return out, planeMethods, blockDim, nil
	}
	blockIdx := 0
	for by := 0; by < height; by += blockDim {
		bh := blockDim
		if by+bh > height {
			bh = height - by
		}
		for bx := 0; bx < width; bx += blockDim {
			bw := blockDim
			if bx+bw > width {
				bw = width - bx
			}
			m, err := br.ReadByte()
			if err != nil {
				return nil, nil, 0, err
			}
			n, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, nil, 0, err
			}
			if n > maxBlockBytes {
				return nil, nil, 0, fmt.Errorf("TRIX payload length %d exceeds max %d", n, maxBlockBytes)
			}
			method, payloadLen := m, n
			blockIdx++
			payload := make([]byte, payloadLen)
			if _, err := io.ReadFull(br, payload); err != nil {
				return nil, nil, 0, err
			}
			var pixels []color.RGBA
			switch method {
			case trixMethodBLX:
				pixels, err = decodeTrixBLXBlock(payload, bw*bh)
			case trixMethodDCT:
				pixels, err = decodeTrixDCTBlock(payload, bw, bh, qY, qC)
			default:
				err = fmt.Errorf("unknown TRIX block method 0x%X", method)
			}
			if err != nil {
				return nil, nil, 0, err
			}
			methods = append(methods, method)
			i := 0
			for y := 0; y < bh; y++ {
				for x := 0; x < bw; x++ {
					out.SetRGBA(bx+x, by+y, pixels[i])
					i++
				}
			}
		}
	}
	return out, methods, blockDim, nil
}

func toStereoPCM(samples []int16, channels int) []byte {
	if channels <= 0 {
		return nil
	}
	frames := len(samples) / channels
	out := make([]byte, frames*4)
	for i := 0; i < frames; i++ {
		var l, r int16
		switch {
		case channels == 1:
			l = samples[i]
			r = l
		default:
			l = samples[i*channels]
			r = samples[i*channels+1]
		}
		off := i * 4
		binary.LittleEndian.PutUint16(out[off:], uint16(l))
		binary.LittleEndian.PutUint16(out[off+2:], uint16(r))
	}
	return out
}

func decodeALIXBinary(data []byte) ([]byte, int, int, error) {
	br := bufio.NewReader(bytes.NewReader(data))
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	h1, err := readLine()
	if err != nil {
		return nil, 0, 0, err
	}
	if !strings.HasPrefix(h1, "ALIX") && !strings.HasPrefix(h1, "VLA") {
		return nil, 0, 0, fmt.Errorf("not an ALIX stream: %q", h1)
	}
	var sampleRate, channels, samples int
	blockFrames := alixBlockFrames
	sampleBits := 16
	varBlock := false
	adaptSpec := ""
	adaptSeg := 0
	codec := ""
	for {
		line, e := readLine()
		if e != nil {
			return nil, 0, 0, e
		}
		if line == "" {
			break
		}
		if !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		switch key {
		case "SR":
			sampleRate, _ = strconv.Atoi(val)
		case "CH":
			channels, _ = strconv.Atoi(val)
		case "SAMPLES":
			samples, _ = strconv.Atoi(val)
		case "CODEC":
			codec = strings.ToUpper(val)
		case "BLOCK":
			if v, err := strconv.Atoi(val); err == nil && v > 0 {
				blockFrames = v
			}
		case "BITS":
			if v, err := strconv.Atoi(val); err == nil {
				sampleBits = v
			}
		case "VARBLOCK":
			varBlock = val == "1"
		case "ADAPT":
			adaptSpec = val
		case "ADAPT_SEG":
			if v, err := strconv.Atoi(val); err == nil && v >= 0 {
				adaptSeg = v
			}
		}
	}
	if sampleRate <= 0 || channels <= 0 || samples <= 0 {
		return nil, 0, 0, fmt.Errorf("invalid ALIX header")
	}
	payload, err := io.ReadAll(br)
	if err != nil {
		return nil, 0, 0, err
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return nil, 0, 0, err
	}
	raw, err := dec.DecodeAll(payload, nil)
	dec.Close()
	if err != nil {
		return nil, 0, 0, err
	}
	total := samples * channels
	prev := make([]int16, channels)
	outSamples := make([]int16, 0, total)
	r := bytes.NewReader(raw)
	switch {
	case codec == "" || codec == "DPCM16":
		for i := 0; i < samples; i++ {
			for ch := 0; ch < channels; ch++ {
				u, err := binary.ReadUvarint(r)
				if err != nil {
					return nil, 0, 0, err
				}
				delta := int32(u>>1) ^ -int32(u&1)
				sample := int32(prev[ch]) + delta
				if sample > 32767 {
					sample = 32767
				} else if sample < -32768 {
					sample = -32768
				}
				prev[ch] = int16(sample)
				outSamples = append(outSamples, prev[ch])
			}
		}
	case codec == "ALIX" || codec == "CLXA":
		framesLeft := samples
		for framesLeft > 0 {
			n := blockFrames
			if n > framesLeft {
				n = framesLeft
			}
			op, err := r.ReadByte()
			if err != nil {
				return nil, 0, 0, err
			}
			switch op {
			case alixOpSilence:
				for i := 0; i < n; i++ {
					for ch := 0; ch < channels; ch++ {
						outSamples = append(outSamples, 0)
					}
				}
				for ch := range prev {
					prev[ch] = 0
				}
			case alixOpPCM:
				for i := 0; i < n; i++ {
					for ch := 0; ch < channels; ch++ {
						var b [2]byte
						if _, err := io.ReadFull(r, b[:]); err != nil {
							return nil, 0, 0, err
						}
						sample := int16(binary.LittleEndian.Uint16(b[:]))
						prev[ch] = sample
						outSamples = append(outSamples, sample)
					}
				}
			case alixOpD8:
				for i := 0; i < n; i++ {
					for ch := 0; ch < channels; ch++ {
						b, err := r.ReadByte()
						if err != nil {
							return nil, 0, 0, err
						}
						delta := int16(int8(b))
						sample := int32(prev[ch]) + int32(delta)
						prev[ch] = int16(sample)
						outSamples = append(outSamples, prev[ch])
					}
				}
			case alixOpD16:
				for i := 0; i < n; i++ {
					for ch := 0; ch < channels; ch++ {
						var b [2]byte
						if _, err := io.ReadFull(r, b[:]); err != nil {
							return nil, 0, 0, err
						}
						delta := int16(binary.LittleEndian.Uint16(b[:]))
						sample := int32(prev[ch]) + int32(delta)
						prev[ch] = int16(sample)
						outSamples = append(outSamples, prev[ch])
					}
				}
			default:
				return nil, 0, 0, fmt.Errorf("unknown ALIX op 0x%X", op)
			}
			framesLeft -= n
		}
	case codec == "ALIX3":
		var decoded []int32
		if adaptSpec != "" {
			stages, perr := archivecodec.ParseALIX3Stages(adaptSpec)
			if perr != nil {
				return nil, 0, 0, perr
			}
			decoded, err = archivecodec.DecodeALIX3Adaptive(raw, channels, samples, sampleBits, stages, adaptSeg)
		} else {
			decoded, err = archivecodec.DecodeALIX3(raw, channels, samples, sampleBits, blockFrames, varBlock)
		}
		if err != nil {
			return nil, 0, 0, err
		}
		for _, v := range decoded {
			if sampleBits > 16 {
				v >>= sampleBits - 16
			} else if sampleBits < 16 {
				v <<= 16 - sampleBits
			}
			outSamples = append(outSamples, int16(v))
		}
	case codec == "ALIX2":
		br2 := newBitReader(raw)
		clampS16 := func(v int32) int16 {
			if v > 32767 {
				return 32767
			}
			if v < -32768 {
				return -32768
			}
			return int16(v)
		}
		seriesBuf := make([][]int32, channels)
		for c := range seriesBuf {
			seriesBuf[c] = make([]int32, min(blockFrames, samples))
		}
		decodeSeries := func(x []int32) ([]int32, error) {
			ob, err := br2.ReadBits(2)
			if err != nil {
				return nil, err
			}
			kb, err := br2.ReadBits(5)
			if err != nil {
				return nil, err
			}
			order := int(ob)
			k := uint8(kb)
			n := len(x)
			for i := 0; i < n; i++ {
				rv, err := readRiceSigned(br2, k)
				if err != nil {
					return nil, err
				}
				var pred int32
				switch order {
				case 1:
					if i >= 1 {
						pred = x[i-1]
					}
				case 2:
					var a, b int32
					if i >= 1 {
						a = x[i-1]
					}
					if i >= 2 {
						b = x[i-2]
					}
					pred = 2*a - b
				case 3:
					var a, b, c int32
					if i >= 1 {
						a = x[i-1]
					}
					if i >= 2 {
						b = x[i-2]
					}
					if i >= 3 {
						c = x[i-3]
					}
					pred = 3*a - 3*b + c
				}
				x[i] = int32(rv) + pred
			}
			return x, nil
		}
		framesLeft := samples
		for framesLeft > 0 {
			n := blockFrames
			if n > framesLeft {
				n = framesLeft
			}
			silence, err := br2.ReadBit()
			if err != nil {
				return nil, 0, 0, err
			}
			if silence == 1 {
				for i := 0; i < n*channels; i++ {
					outSamples = append(outSamples, 0)
				}
				framesLeft -= n
				continue
			}
			if channels == 2 {
				decorr, err := br2.ReadBit()
				if err != nil {
					return nil, 0, 0, err
				}
				a, err := decodeSeries(seriesBuf[0][:n])
				if err != nil {
					return nil, 0, 0, err
				}
				b, err := decodeSeries(seriesBuf[1][:n])
				if err != nil {
					return nil, 0, 0, err
				}
				if decorr == 1 {
					for i := 0; i < n; i++ {
						mid := a[i]
						side := b[i]
						l := mid + ((side + (side & 1)) >> 1)
						r := l - side
						outSamples = append(outSamples, clampS16(l), clampS16(r))
					}
				} else {
					for i := 0; i < n; i++ {
						outSamples = append(outSamples, clampS16(a[i]), clampS16(b[i]))
					}
				}
			} else {
				for c := 0; c < channels; c++ {
					_, err := decodeSeries(seriesBuf[c][:n])
					if err != nil {
						return nil, 0, 0, err
					}
				}
				for i := 0; i < n; i++ {
					for c := 0; c < channels; c++ {
						outSamples = append(outSamples, clampS16(seriesBuf[c][i]))
					}
				}
			}
			framesLeft -= n
		}
	case codec == "PCM16" || codec == "PCM" || codec == "RAW":
		expected := total * 2
		if len(raw) < expected {
			return nil, 0, 0, fmt.Errorf("invalid PCM payload: got %d bytes, expected %d", len(raw), expected)
		}
		if len(raw) > expected {
			raw = raw[:expected]
		}
		outSamples = make([]int16, 0, total)
		for i := 0; i < expected; i += 2 {
			outSamples = append(outSamples, int16(binary.LittleEndian.Uint16(raw[i:i+2])))
		}
	default:
		return nil, 0, 0, fmt.Errorf("unsupported ALIX codec: %s", codec)
	}
	pcm := toStereoPCM(outSamples, channels)
	return pcm, sampleRate, 2, nil
}

func decodeALIXContainer(data []byte) ([]byte, error) {
	br := bufio.NewReader(bytes.NewReader(data))
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	h1, err := readLine()
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(h1, "ALIX") && !strings.HasPrefix(h1, "CLXA") && !strings.HasPrefix(h1, "VLA") {
		return nil, fmt.Errorf("not an ALIX stream: %q", h1)
	}
	encoding := ""
	for {
		line, e := readLine()
		if e != nil {
			return nil, e
		}
		if line == "" {
			break
		}
		if !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		if strings.EqualFold(key, "ENCODING") {
			encoding = val
		}
	}
	payload, err := io.ReadAll(br)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(encoding, "BASE64") {
		return data, nil
	}
	clean := make([]byte, 0, len(payload))
	for _, b := range payload {
		if b == '\n' || b == '\r' || b == ' ' || b == '\t' {
			continue
		}
		clean = append(clean, b)
	}
	out := make([]byte, base64.StdEncoding.DecodedLen(len(clean)))
	n, err := base64.StdEncoding.Decode(out, clean)
	if err != nil {
		return nil, err
	}
	return out[:n], nil
}

func readVlxSimpleSymFromOp(op byte, br *bufio.Reader) (simpleSym, error) {
	switch {
	case op >= blxOpPure0 && op <= blxOpPure0+7:
		return simpleSym{kind: sKindPure, px: blxPureList[int(op-blxOpPure0)]}, nil
	case op == blxOpBG:
		return simpleSym{kind: sKindBG}, nil
	case op == blxOpS:
		return simpleSym{kind: sKindS}, nil
	case op == vlxOpT:
		return simpleSym{kind: sKindT}, nil
	case op == blxOpRGBA:
		b := make([]byte, 4)
		if _, err := io.ReadFull(br, b); err != nil {
			return simpleSym{}, err
		}
		return simpleSym{kind: sKindLit, px: color.RGBA{b[0], b[1], b[2], b[3]}}, nil
	default:
		return simpleSym{}, fmt.Errorf("unknown opcode 0x%X", op)
	}
}

func readVlxSimpleSym(br *bufio.Reader) (simpleSym, error) {
	op, err := br.ReadByte()
	if err != nil {
		return simpleSym{}, err
	}
	return readVlxSimpleSymFromOp(op, br)
}

func emitVlxSym(sym simpleSym, bg *color.RGBA, prev **color.RGBA, prevFrame []color.RGBA, out *[]color.RGBA, allowTemporal bool) error {
	switch sym.kind {
	case sKindPure, sKindLit:
		*out = append(*out, sym.px)
		tmp := sym.px
		*prev = &tmp
		return nil
	case sKindBG:
		if bg == nil {
			return fmt.Errorf("BG but no BG in header")
		}
		*out = append(*out, *bg)
		tmp := *bg
		*prev = &tmp
		return nil
	case sKindS:
		if *prev == nil {
			return fmt.Errorf("S before previous")
		}
		*out = append(*out, **prev)
		tmp := **prev
		*prev = &tmp
		return nil
	case sKindT:
		if !allowTemporal {
			return fmt.Errorf("T token in keyframe")
		}
		if prevFrame == nil {
			return fmt.Errorf("T token but no previous frame")
		}
		idx := len(*out)
		if idx >= len(prevFrame) {
			return fmt.Errorf("T token out of range")
		}
		px := prevFrame[idx]
		*out = append(*out, px)
		tmp := px
		*prev = &tmp
		return nil
	default:
		return fmt.Errorf("bad simple kind")
	}
}

func emitVlxSymBlock(sym simpleSym, bg *color.RGBA, prev **color.RGBA, out *[]color.RGBA) error {
	switch sym.kind {
	case sKindPure, sKindLit:
		*out = append(*out, sym.px)
		tmp := sym.px
		*prev = &tmp
		return nil
	case sKindBG:
		if bg == nil {
			return fmt.Errorf("BG but no BG in header")
		}
		*out = append(*out, *bg)
		tmp := *bg
		*prev = &tmp
		return nil
	case sKindS:
		if *prev == nil {
			return fmt.Errorf("S before previous")
		}
		*out = append(*out, **prev)
		tmp := **prev
		*prev = &tmp
		return nil
	case sKindT:
		return fmt.Errorf("T token in block stream")
	default:
		return fmt.Errorf("bad simple kind")
	}
}

func readVlixHeader(br *bufio.Reader) (vlixHeader, error) {
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	hdrLine, err := readLine()
	if err != nil {
		return vlixHeader{}, err
	}
	if !strings.HasPrefix(hdrLine, "VLIX") {
		return vlixHeader{}, fmt.Errorf("not a VLIX stream: %q", hdrLine)
	}
	hdr := vlixHeader{
		blockDim:      vlxDefaultBlockDim,
		chromaMode:    "444",
		dctQuality:    75,
		dctResQuality: 70,
		dctRiceK:      vlxDctRiceK,
		dctResRiceK:   vlxDctResRiceK,
		mvRiceK:       vlxMvRiceK,
		dctPred:       false,
		dctZeroRun:    false,
		dctBlockSkip:  false,
		dctAcMag:      false,
		dctPlaneMask:  false,
		alphaEnabled:  true,
	}
	for {
		line, e := readLine()
		if e != nil {
			return vlixHeader{}, e
		}
		if line == "" {
			break
		}
		if !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		switch key {
		case "CODEC":
			hdr.codec = strings.ToUpper(val)
		case "CHROMA":
			hdr.chromaMode = strings.ToLower(val)
		case "COLOR":
			hdr.color = strings.ToLower(val)
		case "DCT_QUALITY":
			if v, err := strconv.Atoi(val); err == nil {
				hdr.dctQuality = v
			}
		case "DCT_RES_QUALITY":
			if v, err := strconv.Atoi(val); err == nil {
				hdr.dctResQuality = v
			}
		case "DCT_RICE_K":
			if v, err := strconv.Atoi(val); err == nil {
				hdr.dctRiceK = v
			}
		case "DCT_DC_PRED":
			hdr.dctPred = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_ZERO_RUN":
			hdr.dctZeroRun = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_BLOCK_SKIP":
			hdr.dctBlockSkip = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_AC_MAG":
			hdr.dctAcMag = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_PLANE_MASK":
			hdr.dctPlaneMask = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "ALPHA":
			hdr.alphaEnabled = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_RES_RICE_K":
			if v, err := strconv.Atoi(val); err == nil {
				hdr.dctResRiceK = v
			}
		case "MV_RICE_K":
			if v, err := strconv.Atoi(val); err == nil {
				hdr.mvRiceK = v
			}
		case "WIDTH":
			hdr.width, _ = strconv.Atoi(val)
		case "HEIGHT":
			hdr.height, _ = strconv.Atoi(val)
		case "FPS":
			hdr.fps, _ = strconv.ParseFloat(val, 64)
		case "FRAMES":
			hdr.framesExpected, _ = strconv.Atoi(val)
		case "AUDIO_BYTES":
			hdr.audioBytes, _ = strconv.Atoi(val)
		case "MOTION":
			hdr.motion = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "BLOCK_DIM":
			if v, err := strconv.Atoi(val); err == nil && v > 0 {
				hdr.blockDim = v
			}
		}
	}
	if hdr.codec == "" {
		hdr.codec = "VLIX1"
	}
	return hdr, nil
}

func openVlixStream(path string) (*vlixStream, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	zr, err := zstd.NewReader(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	br := bufio.NewReader(zr)
	hdr, err := readVlixHeader(br)
	if err != nil {
		zr.Close()
		f.Close()
		return nil, err
	}
	return &vlixStream{hdr: hdr, f: f, zr: zr, br: br}, nil
}

func (vs *vlixStream) Close() {
	if vs == nil {
		return
	}
	if vs.zr != nil {
		vs.zr.Close()
	}
	if vs.f != nil {
		vs.f.Close()
	}
}

func decodeVlix(path string) ([]image.Image, float64, []byte, error) {
	vs, err := openVlixStream(path)
	if err != nil {
		return nil, 0, nil, err
	}
	defer vs.Close()
	hdr := vs.hdr
	br := vs.br
	if hdr.width <= 0 || hdr.height <= 0 {
		return nil, 0, nil, fmt.Errorf("invalid VLIX header (WIDTH/HEIGHT)")
	}
	width, height := hdr.width, hdr.height
	if hdr.codec == "VLIX3" {
		return decodeVlixV3(br, hdr)
	}
	if hdr.codec == "VLIX2" {
		if hdr.chromaMode != "444" && hdr.chromaMode != "422" && hdr.chromaMode != "420" {
			return nil, 0, nil, fmt.Errorf("invalid VLIX chroma mode: %s", hdr.chromaMode)
		}
		if hdr.dctQuality < 1 {
			hdr.dctQuality = 1
		} else if hdr.dctQuality > 100 {
			hdr.dctQuality = 100
		}
		if hdr.dctResQuality < 1 {
			hdr.dctResQuality = 1
		} else if hdr.dctResQuality > 100 {
			hdr.dctResQuality = 100
		}
		return decodeVlixV2(br, hdr.width, hdr.height, hdr.framesExpected, hdr.audioBytes, hdr.fps, hdr.chromaMode, hdr.dctQuality, hdr.dctResQuality, hdr.blockDim, hdr.alphaEnabled, hdr.dctPred, hdr.dctZeroRun, hdr.dctBlockSkip, hdr.dctAcMag, hdr.dctPlaneMask, hdr.dctRiceK, hdr.dctResRiceK, hdr.mvRiceK)
	}
	if hdr.codec != "VLIX1" {
		return nil, 0, nil, fmt.Errorf("unsupported VLIX codec: %s", hdr.codec)
	}
	if hdr.fps <= 0 {
		hdr.fps = 30
	}
	var frames []image.Image
	var prevFrame []color.RGBA
	for {
		if hdr.framesExpected > 0 && len(frames) >= hdr.framesExpected {
			break
		}
		frameType, e := br.ReadByte()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, 0, nil, e
		}
		flags, e := br.ReadByte()
		if e != nil {
			return nil, 0, nil, e
		}
		var bg *color.RGBA
		if flags&vlxFlagBG != 0 {
			b := make([]byte, 4)
			if _, err := io.ReadFull(br, b); err != nil {
				return nil, 0, nil, err
			}
			tmp := color.RGBA{b[0], b[1], b[2], b[3]}
			bg = &tmp
		}
		allowTemporal := frameType == vlxFrameDelta
		if allowTemporal && prevFrame == nil {
			return nil, 0, nil, fmt.Errorf("delta frame with no previous frame")
		}
		var pixels []color.RGBA
		if hdr.motion {
			pixels = make([]color.RGBA, width*height)
			blockW := hdr.blockDim
			blockH := hdr.blockDim
			for by := 0; by < height; by += blockH {
				hh := blockH
				if by+hh > height {
					hh = height - by
				}
				for bx := 0; bx < width; bx += blockW {
					ww := blockW
					if bx+ww > width {
						ww = width - bx
					}
					op, e2 := br.ReadByte()
					if e2 != nil {
						return nil, 0, nil, e2
					}
					switch op {
					case vlxOpMotion:
						if !allowTemporal {
							return nil, 0, nil, fmt.Errorf("motion block in keyframe")
						}
						if prevFrame == nil {
							return nil, 0, nil, fmt.Errorf("motion block without previous frame")
						}
						bdx, err := br.ReadByte()
						if err != nil {
							return nil, 0, nil, err
						}
						bdy, err := br.ReadByte()
						if err != nil {
							return nil, 0, nil, err
						}
						dx := int(int8(bdx))
						dy := int(int8(bdy))
						for y := 0; y < hh; y++ {
							for x := 0; x < ww; x++ {
								sx := bx + x + dx
								sy := by + y + dy
								if sx < 0 || sy < 0 || sx >= width || sy >= height {
									return nil, 0, nil, fmt.Errorf("motion vector out of bounds")
								}
								pixels[(by+y)*width+(bx+x)] = prevFrame[sy*width+sx]
							}
						}
					case vlxOpBlock:
						blockPixels := make([]color.RGBA, 0, ww*hh)
						var prev *color.RGBA
						for len(blockPixels) < ww*hh {
							op2, e3 := br.ReadByte()
							if e3 != nil {
								return nil, 0, nil, e3
							}
							switch op2 {
							case blxOpRepeat:
								sub, e4 := readVlxSimpleSym(br)
								if e4 != nil {
									return nil, 0, nil, e4
								}
								cnt, e5 := binary.ReadUvarint(br)
								if e5 != nil {
									return nil, 0, nil, e5
								}
								if err := clixCheckRepeat(cnt, ww*hh-len(blockPixels)); err != nil {
									return nil, 0, nil, err
								}
								for i := uint64(0); i < cnt; i++ {
									if e := emitVlxSymBlock(sub, bg, &prev, &blockPixels); e != nil {
										return nil, 0, nil, e
									}
								}
							case blxOpSeq:
								L, e4 := binary.ReadUvarint(br)
								if e4 != nil {
									return nil, 0, nil, e4
								}
								N, e5 := binary.ReadUvarint(br)
								if e5 != nil {
									return nil, 0, nil, e5
								}
								if err := clixCheckSeq(L, N, ww*hh-len(blockPixels)); err != nil {
									return nil, 0, nil, err
								}
								steps := make([]simpleSym, L)
								for i := uint64(0); i < L; i++ {
									sym, e6 := readVlxSimpleSym(br)
									if e6 != nil {
										return nil, 0, nil, e6
									}
									steps[i] = sym
								}
								for r := uint64(0); r < N; r++ {
									for i := 0; i < len(steps); i++ {
										if e := emitVlxSymBlock(steps[i], bg, &prev, &blockPixels); e != nil {
											return nil, 0, nil, e
										}
									}
								}
							default:
								sym, e4 := readVlxSimpleSymFromOp(op2, br)
								if e4 != nil {
									return nil, 0, nil, e4
								}
								if e := emitVlxSymBlock(sym, bg, &prev, &blockPixels); e != nil {
									return nil, 0, nil, e
								}
							}
						}
						if len(blockPixels) != ww*hh {
							return nil, 0, nil, fmt.Errorf("block pixel mismatch: got %d expected %d", len(blockPixels), ww*hh)
						}
						i := 0
						for y := 0; y < hh; y++ {
							for x := 0; x < ww; x++ {
								pixels[(by+y)*width+(bx+x)] = blockPixels[i]
								i++
							}
						}
					default:
						return nil, 0, nil, fmt.Errorf("unknown block opcode 0x%X", op)
					}
				}
			}
		} else {
			pixels = make([]color.RGBA, 0, width*height)
			var prev *color.RGBA
			for len(pixels) < width*height {
				op, e2 := br.ReadByte()
				if e2 != nil {
					return nil, 0, nil, e2
				}
				switch op {
				case blxOpRepeat:
					sub, e3 := readVlxSimpleSym(br)
					if e3 != nil {
						return nil, 0, nil, e3
					}
					cnt, e4 := binary.ReadUvarint(br)
					if e4 != nil {
						return nil, 0, nil, e4
					}
					if err := clixCheckRepeat(cnt, width*height-len(pixels)); err != nil {
						return nil, 0, nil, err
					}
					for i := uint64(0); i < cnt; i++ {
						if e := emitVlxSym(sub, bg, &prev, prevFrame, &pixels, allowTemporal); e != nil {
							return nil, 0, nil, e
						}
					}
				case blxOpSeq:
					L, e3 := binary.ReadUvarint(br)
					if e3 != nil {
						return nil, 0, nil, e3
					}
					N, e4 := binary.ReadUvarint(br)
					if e4 != nil {
						return nil, 0, nil, e4
					}
					if err := clixCheckSeq(L, N, width*height-len(pixels)); err != nil {
						return nil, 0, nil, err
					}
					steps := make([]simpleSym, L)
					for i := uint64(0); i < L; i++ {
						sym, e5 := readVlxSimpleSym(br)
						if e5 != nil {
							return nil, 0, nil, e5
						}
						steps[i] = sym
					}
					for r := uint64(0); r < N; r++ {
						for i := 0; i < len(steps); i++ {
							if e := emitVlxSym(steps[i], bg, &prev, prevFrame, &pixels, allowTemporal); e != nil {
								return nil, 0, nil, e
							}
						}
					}
				default:
					sym, e3 := readVlxSimpleSymFromOp(op, br)
					if e3 != nil {
						return nil, 0, nil, e3
					}
					if e := emitVlxSym(sym, bg, &prev, prevFrame, &pixels, allowTemporal); e != nil {
						return nil, 0, nil, e
					}
				}
			}
			if len(pixels) != width*height {
				return nil, 0, nil, fmt.Errorf("decoded %d pixels, expected %d", len(pixels), width*height)
			}
		}
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		for i, px := range pixels {
			x := i % width
			y := i / width
			img.SetRGBA(x, y, px)
		}
		frames = append(frames, img)
		prevFrame = pixels
	}
	if hdr.framesExpected > 0 && len(frames) != hdr.framesExpected {
		return nil, 0, nil, fmt.Errorf("decoded %d frames, expected %d", len(frames), hdr.framesExpected)
	}
	if len(frames) == 0 {
		return nil, 0, nil, fmt.Errorf("no frames decoded")
	}
	var audioBlob []byte
	if hdr.audioBytes > 0 {
		audioBlob = make([]byte, hdr.audioBytes)
		if _, err := io.ReadFull(br, audioBlob); err != nil {
			return nil, 0, nil, err
		}
	}
	return frames, hdr.fps, audioBlob, nil
}

func decodeVlixV2(br *bufio.Reader, width, height, framesExpected, audioBytes int, fps float64, chromaMode string, dctQuality, dctResQuality int, blockDim int, alphaEnabled, dctPred, dctZeroRun, dctBlockSkip, dctAcMag, dctPlaneMask bool, dctRiceK, dctResRiceK, mvRiceK int) ([]image.Image, float64, []byte, error) {
	qY := scaleQuantTable(jpegLumaQuant, dctQuality)
	qC := scaleQuantTable(jpegChromaQuant, dctQuality)
	qYRes := scaleQuantTable(jpegLumaQuant, dctResQuality)
	qCRes := scaleQuantTable(jpegChromaQuant, dctResQuality)
	maxFrameBytes := uint64(64)*uint64(width)*uint64(height) + (1 << 16)
	var scratch dctDecodeScratch
	decodePlane := func(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8) ([]float64, error) {
		return decodePlaneDCTRiceScratch(r, pw, ph, qtable, center, clamp, k, dctPred, dctZeroRun, dctBlockSkip, dctAcMag, &scratch)
	}
	decodeResidual := func(r *bitReader, pred []float64, pw, ph int, qtable [64]int, present bool) error {
		if !present {
			for i, v := range pred {
				pred[i] = float64(int(math.Max(0, math.Min(255, v)) + 0.5))
			}
			return nil
		}
		_, err := decodePlaneDCTRiceInto(r, pw, ph, qtable, false, true, uint8(dctResRiceK), dctPred, dctZeroRun, dctBlockSkip, dctAcMag, &scratch, pred)
		return err
	}

	if blockDim <= 0 {
		blockDim = vlxDefaultBlockDim
	}
	subX, subY := 1, 1
	switch chromaMode {
	case "422":
		subX = 2
	case "420":
		subX = 2
		subY = 2
	}

	refPlanes := make(map[int]ycbcrPlanes)
	frameMap := make(map[int]image.Image)
	decodedCount := 0
	maxIdx := -1
	for {
		if framesExpected > 0 && decodedCount >= framesExpected {
			break
		}
		frameType, e := br.ReadByte()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, 0, nil, e
		}
		if frameType != vlxFrameKey && frameType != vlxFrameDelta && frameType != vlxFrameB {
			return nil, 0, nil, fmt.Errorf("unknown frame type 0x%X", frameType)
		}
		idxU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, 0, nil, err
		}
		displayIdx := int(idxU)
		if displayIdx > maxIdx {
			maxIdx = displayIdx
		}

		if frameType == vlxFrameKey {
			coeffLen, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, 0, nil, err
			}
			if err := vlxCheckByteLen(coeffLen, maxFrameBytes); err != nil {
				return nil, 0, nil, err
			}
			coeffBytes := make([]byte, coeffLen)
			if _, err := io.ReadFull(br, coeffBytes); err != nil {
				return nil, 0, nil, err
			}
			coeffReader := newBitReader(coeffBytes)
			mask := uint8(0x1 | 0x2 | 0x4 | 0x8)
			if dctPlaneMask {
				m, err := coeffReader.ReadBits(8)
				if err != nil {
					return nil, 0, nil, err
				}
				mask = uint8(m)
			}
			if mask&0x1 == 0 || mask&0x2 == 0 || mask&0x4 == 0 {
				return nil, 0, nil, fmt.Errorf("missing required planes in keyframe mask: 0x%X", mask)
			}
			yPlane, err := decodePlane(coeffReader, width, height, qY, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, 0, nil, err
			}
			cw, ch := width, height
			switch chromaMode {
			case "422":
				cw = (width + 1) / 2
			case "420":
				cw = (width + 1) / 2
				ch = (height + 1) / 2
			}
			cbPlane, err := decodePlane(coeffReader, cw, ch, qC, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, 0, nil, err
			}
			crPlane, err := decodePlane(coeffReader, cw, ch, qC, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, 0, nil, err
			}
			var aPlane []float64
			if alphaEnabled && (mask&0x8 != 0) {
				ap, err := decodePlane(coeffReader, width, height, qY, true, true, uint8(dctRiceK))
				if err != nil {
					return nil, 0, nil, err
				}
				aPlane = ap
			} else {
				aPlane = nil
			}
			planes := ycbcrPlanes{
				y:    yPlane,
				cb:   cbPlane,
				cr:   crPlane,
				a:    aPlane,
				w:    width,
				h:    height,
				cw:   cw,
				ch:   ch,
				mode: chromaMode,
			}
			img := planesToRGBA(planes)
			frameMap[displayIdx] = img
			refPlanes[displayIdx] = planes
			retainNewestVLIX2Refs(refPlanes, 2)
			decodedCount++
			continue
		}

		refPrevU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, 0, nil, err
		}
		refNextU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, 0, nil, err
		}
		refPrevIdx := int(refPrevU)
		refNextIdx := int(refNextU)
		prevRef, ok := refPlanes[refPrevIdx]
		if !ok {
			return nil, 0, nil, fmt.Errorf("missing reference frame %d", refPrevIdx)
		}
		nextRef := prevRef
		if frameType == vlxFrameB {
			nr, ok := refPlanes[refNextIdx]
			if !ok {
				return nil, 0, nil, fmt.Errorf("missing reference frame %d", refNextIdx)
			}
			nextRef = nr
		}

		mvLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, 0, nil, err
		}
		if err := vlxCheckByteLen(mvLen, maxFrameBytes); err != nil {
			return nil, 0, nil, err
		}
		mvBytes := make([]byte, mvLen)
		if mvLen > 0 {
			if _, err := io.ReadFull(br, mvBytes); err != nil {
				return nil, 0, nil, err
			}
		}
		coeffLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, 0, nil, err
		}
		if err := vlxCheckByteLen(coeffLen, maxFrameBytes); err != nil {
			return nil, 0, nil, err
		}
		coeffBytes := make([]byte, coeffLen)
		if coeffLen > 0 {
			if _, err := io.ReadFull(br, coeffBytes); err != nil {
				return nil, 0, nil, err
			}
		}

		predY := make([]float64, width*height)
		var predA []float64
		if alphaEnabled {
			predA = make([]float64, width*height)
		} else {
			predA = nil
		}
		predCb := make([]float64, prevRef.cw*prevRef.ch)
		predCr := make([]float64, prevRef.cw*prevRef.ch)
		mvReader := newBitReader(mvBytes)
		bwBlocks := (width + blockDim - 1) / blockDim
		bhBlocks := (height + blockDim - 1) / blockDim
		for by := 0; by < bhBlocks; by++ {
			for bx := 0; bx < bwBlocks; bx++ {
				bxPix := bx * blockDim
				byPix := by * blockDim
				bwPix := blockDim
				bhPix := blockDim
				if bxPix+bwPix > width {
					bwPix = width - bxPix
				}
				if byPix+bhPix > height {
					bhPix = height - byPix
				}
				modeBits, err := mvReader.ReadBits(2)
				if err != nil {
					return nil, 0, nil, err
				}
				mode := uint8(modeBits)
				dx1, dy1, dx2, dy2 := 0, 0, 0, 0
				switch mode {
				case 1, 2:
					dx1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, 0, nil, err
					}
					dy1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, 0, nil, err
					}
				case 3:
					dx1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, 0, nil, err
					}
					dy1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, 0, nil, err
					}
					dx2, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, 0, nil, err
					}
					dy2, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, 0, nil, err
					}
				}
				switch mode {
				case 1:
					fillPredBlock(predY, prevRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					if alphaEnabled {
						fillPredBlock(predA, prevRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					}
					fillPredBlockChroma(predCb, prevRef.cb, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					fillPredBlockChroma(predCr, prevRef.cr, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
				case 2:
					fillPredBlock(predY, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					if alphaEnabled {
						fillPredBlock(predA, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					}
					fillPredBlockChroma(predCb, nextRef.cb, nextRef.cw, nextRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					fillPredBlockChroma(predCr, nextRef.cr, nextRef.cw, nextRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
				case 3:
					fillPredBlockBi(predY, prevRef.y, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					if alphaEnabled {
						fillPredBlockBi(predA, prevRef.a, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					}
					fillPredBlockChromaBi(predCb, prevRef.cb, nextRef.cb, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					fillPredBlockChromaBi(predCr, prevRef.cr, nextRef.cr, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
				}
			}
		}

		coeffReader := newBitReader(coeffBytes)
		mask := uint8(0x1 | 0x2 | 0x4 | 0x8)
		if dctPlaneMask {
			m, err := coeffReader.ReadBits(8)
			if err != nil {
				return nil, 0, nil, err
			}
			mask = uint8(m)
		}
		if err := decodeResidual(coeffReader, predY, width, height, qYRes, !dctPlaneMask || mask&0x1 != 0); err != nil {
			return nil, 0, nil, err
		}
		if err := decodeResidual(coeffReader, predCb, prevRef.cw, prevRef.ch, qCRes, !dctPlaneMask || mask&0x2 != 0); err != nil {
			return nil, 0, nil, err
		}
		if err := decodeResidual(coeffReader, predCr, prevRef.cw, prevRef.ch, qCRes, !dctPlaneMask || mask&0x4 != 0); err != nil {
			return nil, 0, nil, err
		}
		if alphaEnabled {
			if err := decodeResidual(coeffReader, predA, width, height, qYRes, !dctPlaneMask || mask&0x8 != 0); err != nil {
				return nil, 0, nil, err
			}
		}
		planes := ycbcrPlanes{
			y:    predY,
			cb:   predCb,
			cr:   predCr,
			a:    predA,
			w:    width,
			h:    height,
			cw:   prevRef.cw,
			ch:   prevRef.ch,
			mode: chromaMode,
		}
		img := planesToRGBA(planes)
		frameMap[displayIdx] = img
		if frameType == vlxFrameDelta {
			refPlanes[displayIdx] = planes
			retainNewestVLIX2Refs(refPlanes, 2)
		}
		decodedCount++
	}

	if decodedCount == 0 {
		return nil, 0, nil, fmt.Errorf("no frames decoded")
	}
	var frames []image.Image
	if framesExpected > 0 {
		if decodedCount != framesExpected {
			return nil, 0, nil, fmt.Errorf("decoded %d frames, expected %d", decodedCount, framesExpected)
		}
		frames = make([]image.Image, framesExpected)
		for i := 0; i < framesExpected; i++ {
			img, ok := frameMap[i]
			if !ok {
				return nil, 0, nil, fmt.Errorf("missing frame %d", i)
			}
			frames[i] = img
		}
	} else {
		if maxIdx < 0 {
			return nil, 0, nil, fmt.Errorf("no frames decoded")
		}
		frames = make([]image.Image, maxIdx+1)
		for i := 0; i <= maxIdx; i++ {
			img, ok := frameMap[i]
			if !ok {
				return nil, 0, nil, fmt.Errorf("missing frame %d", i)
			}
			frames[i] = img
		}
	}
	var audioBlob []byte
	if audioBytes > 0 {
		audioBlob = make([]byte, audioBytes)
		if _, err := io.ReadFull(br, audioBlob); err != nil {
			return nil, 0, nil, err
		}
	}
	if fps <= 0 {
		fps = 30
	}
	return frames, fps, audioBlob, nil
}

func decodeVlixV2Stream(br *bufio.Reader, width, height, framesExpected, audioBytes int, chromaMode string, dctQuality, dctResQuality int, blockDim int, alphaEnabled, dctPred, dctZeroRun, dctBlockSkip, dctAcMag, dctPlaneMask bool, dctRiceK, dctResRiceK, mvRiceK int, onFrame func(int, image.Image) error) ([]byte, error) {
	if onFrame == nil {
		return nil, fmt.Errorf("missing frame callback")
	}
	qY := scaleQuantTable(jpegLumaQuant, dctQuality)
	qC := scaleQuantTable(jpegChromaQuant, dctQuality)
	qYRes := scaleQuantTable(jpegLumaQuant, dctResQuality)
	qCRes := scaleQuantTable(jpegChromaQuant, dctResQuality)
	maxFrameBytes := uint64(64)*uint64(width)*uint64(height) + (1 << 16)
	var scratch dctDecodeScratch
	decodePlane := func(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8) ([]float64, error) {
		return decodePlaneDCTRiceScratch(r, pw, ph, qtable, center, clamp, k, dctPred, dctZeroRun, dctBlockSkip, dctAcMag, &scratch)
	}
	decodeResidual := func(r *bitReader, pred []float64, pw, ph int, qtable [64]int, present bool) error {
		if !present {
			for i, v := range pred {
				pred[i] = float64(int(math.Max(0, math.Min(255, v)) + 0.5))
			}
			return nil
		}
		_, err := decodePlaneDCTRiceInto(r, pw, ph, qtable, false, true, uint8(dctResRiceK), dctPred, dctZeroRun, dctBlockSkip, dctAcMag, &scratch, pred)
		return err
	}

	if blockDim <= 0 {
		blockDim = vlxDefaultBlockDim
	}
	subX, subY := 1, 1
	switch chromaMode {
	case "422":
		subX = 2
	case "420":
		subX = 2
		subY = 2
	}

	refPlanes := make(map[int]ycbcrPlanes)
	framesDecoded := 0
	for {
		if framesExpected > 0 && framesDecoded >= framesExpected {
			break
		}
		frameType, e := br.ReadByte()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if frameType != vlxFrameKey && frameType != vlxFrameDelta && frameType != vlxFrameB {
			return nil, fmt.Errorf("unknown frame type 0x%X", frameType)
		}
		idxU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		displayIdx := int(idxU)

		if frameType == vlxFrameKey {
			coeffLen, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			if err := vlxCheckByteLen(coeffLen, maxFrameBytes); err != nil {
				return nil, err
			}
			coeffBytes := make([]byte, coeffLen)
			if _, err := io.ReadFull(br, coeffBytes); err != nil {
				return nil, err
			}
			coeffReader := newBitReader(coeffBytes)
			mask := uint8(0x1 | 0x2 | 0x4 | 0x8)
			if dctPlaneMask {
				m, err := coeffReader.ReadBits(8)
				if err != nil {
					return nil, err
				}
				mask = uint8(m)
			}
			if mask&0x1 == 0 || mask&0x2 == 0 || mask&0x4 == 0 {
				return nil, fmt.Errorf("missing required planes in keyframe mask: 0x%X", mask)
			}
			yPlane, err := decodePlane(coeffReader, width, height, qY, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, err
			}
			cw, ch := width, height
			switch chromaMode {
			case "422":
				cw = (width + 1) / 2
			case "420":
				cw = (width + 1) / 2
				ch = (height + 1) / 2
			}
			cbPlane, err := decodePlane(coeffReader, cw, ch, qC, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, err
			}
			crPlane, err := decodePlane(coeffReader, cw, ch, qC, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, err
			}
			var aPlane []float64
			if alphaEnabled && (mask&0x8 != 0) {
				ap, err := decodePlane(coeffReader, width, height, qY, true, true, uint8(dctRiceK))
				if err != nil {
					return nil, err
				}
				aPlane = ap
			} else {
				aPlane = nil
			}
			planes := ycbcrPlanes{
				y:    yPlane,
				cb:   cbPlane,
				cr:   crPlane,
				a:    aPlane,
				w:    width,
				h:    height,
				cw:   cw,
				ch:   ch,
				mode: chromaMode,
			}
			img := planesToRGBA(planes)
			if err := onFrame(displayIdx, img); err != nil {
				return nil, err
			}
			refPlanes[displayIdx] = planes
			retainNewestVLIX2Refs(refPlanes, 2)
			framesDecoded++
			continue
		}

		refPrevU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		refNextU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		refPrevIdx := int(refPrevU)
		refNextIdx := int(refNextU)
		prevRef, ok := refPlanes[refPrevIdx]
		if !ok {
			return nil, fmt.Errorf("missing reference frame %d", refPrevIdx)
		}
		nextRef := prevRef
		if frameType == vlxFrameB {
			nr, ok := refPlanes[refNextIdx]
			if !ok {
				return nil, fmt.Errorf("missing reference frame %d", refNextIdx)
			}
			nextRef = nr
		}

		mvLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		if err := vlxCheckByteLen(mvLen, maxFrameBytes); err != nil {
			return nil, err
		}
		mvBytes := make([]byte, mvLen)
		if mvLen > 0 {
			if _, err := io.ReadFull(br, mvBytes); err != nil {
				return nil, err
			}
		}
		coeffLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		if err := vlxCheckByteLen(coeffLen, maxFrameBytes); err != nil {
			return nil, err
		}
		coeffBytes := make([]byte, coeffLen)
		if coeffLen > 0 {
			if _, err := io.ReadFull(br, coeffBytes); err != nil {
				return nil, err
			}
		}

		predY := make([]float64, width*height)
		var predA []float64
		if alphaEnabled {
			predA = make([]float64, width*height)
		} else {
			predA = nil
		}
		predCb := make([]float64, prevRef.cw*prevRef.ch)
		predCr := make([]float64, prevRef.cw*prevRef.ch)
		mvReader := newBitReader(mvBytes)
		bwBlocks := (width + blockDim - 1) / blockDim
		bhBlocks := (height + blockDim - 1) / blockDim
		for by := 0; by < bhBlocks; by++ {
			for bx := 0; bx < bwBlocks; bx++ {
				bxPix := bx * blockDim
				byPix := by * blockDim
				bwPix := blockDim
				bhPix := blockDim
				if bxPix+bwPix > width {
					bwPix = width - bxPix
				}
				if byPix+bhPix > height {
					bhPix = height - byPix
				}
				modeBits, err := mvReader.ReadBits(2)
				if err != nil {
					return nil, err
				}
				mode := uint8(modeBits)
				dx1, dy1, dx2, dy2 := 0, 0, 0, 0
				switch mode {
				case 1, 2:
					dx1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dy1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
				case 3:
					dx1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dy1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dx2, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dy2, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
				}
				switch mode {
				case 1:
					fillPredBlock(predY, prevRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					if alphaEnabled {
						fillPredBlock(predA, prevRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					}
					fillPredBlockChroma(predCb, prevRef.cb, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					fillPredBlockChroma(predCr, prevRef.cr, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
				case 2:
					fillPredBlock(predY, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					if alphaEnabled {
						fillPredBlock(predA, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					}
					fillPredBlockChroma(predCb, nextRef.cb, nextRef.cw, nextRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					fillPredBlockChroma(predCr, nextRef.cr, nextRef.cw, nextRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
				case 3:
					fillPredBlockBi(predY, prevRef.y, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					if alphaEnabled {
						fillPredBlockBi(predA, prevRef.a, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					}
					fillPredBlockChromaBi(predCb, prevRef.cb, nextRef.cb, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					fillPredBlockChromaBi(predCr, prevRef.cr, nextRef.cr, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
				}
			}
		}

		coeffReader := newBitReader(coeffBytes)
		mask := uint8(0x1 | 0x2 | 0x4 | 0x8)
		if dctPlaneMask {
			m, err := coeffReader.ReadBits(8)
			if err != nil {
				return nil, err
			}
			mask = uint8(m)
		}
		if err := decodeResidual(coeffReader, predY, width, height, qYRes, !dctPlaneMask || mask&0x1 != 0); err != nil {
			return nil, err
		}
		if err := decodeResidual(coeffReader, predCb, prevRef.cw, prevRef.ch, qCRes, !dctPlaneMask || mask&0x2 != 0); err != nil {
			return nil, err
		}
		if err := decodeResidual(coeffReader, predCr, prevRef.cw, prevRef.ch, qCRes, !dctPlaneMask || mask&0x4 != 0); err != nil {
			return nil, err
		}
		if alphaEnabled {
			if err := decodeResidual(coeffReader, predA, width, height, qYRes, !dctPlaneMask || mask&0x8 != 0); err != nil {
				return nil, err
			}
		}
		planes := ycbcrPlanes{
			y:    predY,
			cb:   predCb,
			cr:   predCr,
			a:    predA,
			w:    width,
			h:    height,
			cw:   prevRef.cw,
			ch:   prevRef.ch,
			mode: chromaMode,
		}
		img := planesToRGBA(planes)
		if err := onFrame(displayIdx, img); err != nil {
			return nil, err
		}
		if frameType == vlxFrameDelta {
			refPlanes[displayIdx] = planes
			retainNewestVLIX2Refs(refPlanes, 2)
		}
		framesDecoded++
	}
	if framesExpected > 0 && framesDecoded != framesExpected {
		return nil, fmt.Errorf("decoded %d frames, expected %d", framesDecoded, framesExpected)
	}
	if audioBytes > 0 {
		buf := make([]byte, audioBytes)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	return nil, nil
}

func discardReaderBytes(br *bufio.Reader, n uint64) error {
	if n == 0 {
		return nil
	}
	if n > uint64(^uint64(0)>>1) {
		return fmt.Errorf("discard size too large: %d", n)
	}
	if _, err := io.CopyN(io.Discard, br, int64(n)); err != nil {
		return err
	}
	return nil
}

func decodeVlixV2AudioOnly(path string) ([]byte, int, error) {
	vs, err := openVlixStream(path)
	if err != nil {
		return nil, 0, err
	}
	defer vs.Close()
	hdr := vs.hdr
	if hdr.codec != "VLIX2" || hdr.audioBytes <= 0 {
		return nil, 0, nil
	}
	br := vs.br
	framesSeen := 0
	for {
		if hdr.framesExpected > 0 && framesSeen >= hdr.framesExpected {
			break
		}
		frameType, e := br.ReadByte()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, 0, e
		}
		if frameType != vlxFrameKey && frameType != vlxFrameDelta && frameType != vlxFrameB {
			return nil, 0, fmt.Errorf("unknown frame type 0x%X", frameType)
		}
		if _, err := binary.ReadUvarint(br); err != nil {
			return nil, 0, err
		}
		if frameType == vlxFrameKey {
			coeffLen, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, 0, err
			}
			if err := discardReaderBytes(br, coeffLen); err != nil {
				return nil, 0, err
			}
			framesSeen++
			continue
		}
		if _, err := binary.ReadUvarint(br); err != nil {
			return nil, 0, err
		}
		if _, err := binary.ReadUvarint(br); err != nil {
			return nil, 0, err
		}
		mvLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, 0, err
		}
		if err := discardReaderBytes(br, mvLen); err != nil {
			return nil, 0, err
		}
		coeffLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, 0, err
		}
		if err := discardReaderBytes(br, coeffLen); err != nil {
			return nil, 0, err
		}
		framesSeen++
	}
	audioBlob := make([]byte, hdr.audioBytes)
	if _, err := io.ReadFull(br, audioBlob); err != nil {
		return nil, 0, err
	}
	decoded, err := decodeALIXContainer(audioBlob)
	if err != nil {
		return nil, 0, err
	}
	pcm, sampleRate, _, err := decodeALIXBinary(decoded)
	if err != nil {
		return nil, 0, err
	}
	return pcm, sampleRate, nil
}

func startVlixV2StreamWorkers(path string, hdr vlixHeader, decodeAudio bool) (<-chan streamFrame, <-chan streamAudio, <-chan error, error) {
	vs, err := openVlixStream(path)
	if err != nil {
		return nil, nil, nil, err
	}
	if vs.hdr.codec != "VLIX2" {
		vs.Close()
		return nil, nil, nil, fmt.Errorf("expected VLIX2 stream, got %q", vs.hdr.codec)
	}

	frameChan := make(chan streamFrame, 8)
	audioChan := make(chan streamAudio, 1)
	errChan := make(chan error, 1)

	if decodeAudio && hdr.audioBytes > 0 {
		go func(path string) {
			defer close(audioChan)
			pcm, sampleRate, err := decodeVlixV2AudioOnly(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, "[!] VLIX2 audio decode error:", err)
				return
			}
			if len(pcm) > 0 && sampleRate > 0 {
				audioChan <- streamAudio{pcm: pcm, sampleRate: sampleRate}
			}
		}(path)
	} else {
		close(audioChan)
	}

	go func() {
		decodeStart := time.Now()
		defer close(frameChan)
		defer close(errChan)
		defer vs.Close()
		_, err := decodeVlixV2Stream(vs.br, hdr.width, hdr.height, hdr.framesExpected, hdr.audioBytes, hdr.chromaMode, hdr.dctQuality, hdr.dctResQuality, hdr.blockDim, hdr.alphaEnabled, hdr.dctPred, hdr.dctZeroRun, hdr.dctBlockSkip, hdr.dctAcMag, hdr.dctPlaneMask, hdr.dctRiceK, hdr.dctResRiceK, hdr.mvRiceK, func(idx int, img image.Image) error {
			frameChan <- streamFrame{idx: idx, img: img}
			return nil
		})
		if err != nil {
			errChan <- err
			return
		}
		fmt.Printf("[*] VLIX2 decode finished in %s\n", time.Since(decodeStart).Round(time.Millisecond))
	}()

	return frameChan, audioChan, errChan, nil
}

type Game struct {
	frames               []*ebiten.Image
	fps                  float64
	playing              bool
	loopPlayback         bool
	frameIdx             int
	lastTick             time.Time
	accum                float64
	audioCtx             *audio.Context
	audioPlayer          *audio.Player
	audioDuration        time.Duration
	audioPCM             []byte
	audioSampleRate      int
	visualizeAudio       bool
	waveformBuffer       *ebiten.Image
	waveWindowSamps      int
	waveDebug            string
	scale                float64
	offsetX              float64
	offsetY              float64
	dragging             bool
	lastX                int
	lastY                int
	dragButton           ebiten.MouseButton
	showDebug            bool
	shapeOverlay         *ebiten.Image
	trixOverlay          *ebiten.Image
	trixMethodCounts     [2]int
	clixMode             string
	clixModeRaw          string
	clixModeFallback     bool
	clixVersion          string
	imgWidth             int
	imgHeight            int
	winWidth             int
	winHeight            int
	fitted               bool
	streaming            bool
	streamDone           bool
	streamRealtime       bool
	streamPrebuffer      int
	streamCacheBack      int
	streamMaxAhead       int
	streamMaxAheadPaused int
	streamMinFrame       int
	readyFrames          int
	totalFrames          int
	maxFrameIdx          int
	streamCache          map[int]*image.RGBA
	streamDisplay        *ebiten.Image
	streamDisplayIdx     int
	frameCh              <-chan streamFrame
	audioCh              <-chan streamAudio
	errCh                <-chan error
	streamAuto           bool
	streamStarted        bool
	streamSourcePath     string
	streamHeader         vlixHeader
	streamDecodeAudio    bool
	streamStatsStart     time.Time
	streamStatsLast      time.Time
	streamStatsFrames    int
	streamStatsLastCount int
	streamDecodeRate     float64
	streamStarvations    int
	streamStarved        bool
	navLastTick          time.Time
	navHoldLeft          float64
	navHoldRight         float64
	navNextLeft          float64
	navNextRight         float64
}

func (g *Game) pauseAudio() {
	if g.audioPlayer != nil {
		g.audioPlayer.Pause()
	}
}

func (g *Game) playAudio() {
	if g.audioPlayer != nil {
		g.audioPlayer.Play()
	}
}

func (g *Game) syncAudioToFrame() {
	if g.audioPlayer == nil {
		return
	}
	pos := time.Duration(float64(g.frameIdx) / g.fps * float64(time.Second))
	if pos < 0 {
		pos = 0
	}
	if g.audioDuration > 0 && pos > g.audioDuration {
		pos = g.audioDuration
	}
	_ = g.audioPlayer.SetPosition(pos)
}

func (g *Game) syncAudioToFrameLocked(maxDrift time.Duration) {
	if g.audioPlayer == nil {
		return
	}
	pos := time.Duration(float64(g.frameIdx) / g.fps * float64(time.Second))
	if pos < 0 {
		pos = 0
	}
	if g.audioDuration > 0 && pos > g.audioDuration {
		pos = g.audioDuration
	}
	cur := g.audioPlayer.Position()
	if cur < pos {
		if pos-cur > maxDrift {
			_ = g.audioPlayer.SetPosition(pos)
		}
	} else if cur-pos > maxDrift {
		_ = g.audioPlayer.SetPosition(pos)
	}
}

func (g *Game) stepFrame(delta int) {
	playable := g.playableFrames()
	if playable <= 0 {
		return
	}
	idx := g.frameIdx + delta
	if idx < 0 {
		idx = 0
	} else if idx >= playable {
		idx = playable - 1
	}
	if g.streaming && idx < g.streamMinFrame {
		idx = g.streamMinFrame
	}
	if idx != g.frameIdx {
		g.frameIdx = idx
	}
	g.playing = false
	g.pauseAudio()
	g.syncAudioToFrame()
}

func (g *Game) seekAudio(delta time.Duration) {
	if g.audioPlayer == nil {
		return
	}
	pos := g.audioPlayer.Position() + delta
	if pos < 0 {
		pos = 0
	}
	if g.audioDuration > 0 && pos > g.audioDuration {
		pos = g.audioDuration
	}
	_ = g.audioPlayer.SetPosition(pos)
	if g.playing {
		g.playAudio()
	}
}

func (g *Game) loopToBeginning() {
	if g.streaming && g.streamDone && g.streamMinFrame > 0 {
		if g.restartStreamFromBeginning() {
			return
		}
	}
	if g.streaming && g.streamMinFrame > 0 {
		g.frameIdx = g.streamMinFrame
	} else {
		g.frameIdx = 0
	}
	g.accum = 0
	if g.audioPlayer != nil {
		_ = g.audioPlayer.SetPosition(0)
		if !(g.visualizeAudio && g.totalFrameCount() <= 1) {
			g.syncAudioToFrame()
		}
		if g.playing {
			g.playAudio()
		}
	}
	g.lastTick = time.Now()
}

func (g *Game) playableFrames() int {
	if g.streaming {
		return g.readyFrames
	}
	return len(g.frames)
}

func (g *Game) totalFrameCount() int {
	if g.streaming {
		if g.totalFrames > 0 {
			return g.totalFrames
		}
		total := g.readyFrames
		if g.maxFrameIdx+1 > total {
			total = g.maxFrameIdx + 1
		}
		return total
	}
	return len(g.frames)
}

func (g *Game) addStreamFrame(idx int, img image.Image) {
	if idx < 0 || img == nil {
		return
	}
	if g.totalFrames > 0 {
		if idx >= g.totalFrames {
			return
		}
	}
	if idx > g.maxFrameIdx {
		g.maxFrameIdx = idx
	}
	if g.streamCache == nil {
		g.streamCache = make(map[int]*image.RGBA)
	}
	if _, exists := g.streamCache[idx]; exists {
		return
	}
	rgba, ok := img.(*image.RGBA)
	if !ok {
		return
	}
	g.streamCache[idx] = rgba
	g.streamStarved = false
	now := time.Now()
	if g.streamStatsStart.IsZero() {
		g.streamStatsStart = now
		g.streamStatsLast = now
	}
	g.streamStatsFrames++
	if elapsed := now.Sub(g.streamStatsLast); elapsed >= 2*time.Second {
		g.streamDecodeRate = float64(g.streamStatsFrames-g.streamStatsLastCount) / elapsed.Seconds()
		g.streamStatsLast = now
		g.streamStatsLastCount = g.streamStatsFrames
		fmt.Printf("[*] VLIX2 stream: decode/upload=%.1f fps target=%.2f ahead=%d starvations=%d backend=%s\n",
			g.streamDecodeRate, g.fps, g.streamBufferedAhead(), g.streamStarvations, computeBackendName())
	}
	for {
		if _, ok := g.streamCache[g.readyFrames]; ok {
			g.readyFrames++
			continue
		}
		break
	}
	g.evictStreamFrames()
}

func (g *Game) streamBufferedAhead() int {
	ahead := g.readyFrames - g.frameIdx - 1
	if ahead < 0 {
		return 0
	}
	return ahead
}

func (g *Game) streamAheadLimit() int {
	limit := g.streamMaxAhead
	if !g.playing && !g.streamDone && g.streamMaxAheadPaused > limit {
		limit = g.streamMaxAheadPaused
	}
	if g.totalFrames > 0 {
		remaining := g.totalFrames - g.frameIdx - 1
		if remaining < limit {
			limit = remaining
		}
	}
	if limit < 1 {
		limit = 1
	}
	return limit
}

func (g *Game) streamFrameAt(idx int) *ebiten.Image {
	if idx < 0 || g.streamCache == nil {
		return nil
	}
	src := g.streamCache[idx]
	if src == nil {
		return nil
	}
	if g.streamDisplay == nil {
		g.streamDisplay = newViewerImage(g.imgWidth, g.imgHeight)
		g.streamDisplayIdx = -1
	}
	if g.streamDisplayIdx != idx {
		g.streamDisplay.WritePixels(src.Pix)
		g.streamDisplayIdx = idx
	}
	return g.streamDisplay
}

func (g *Game) evictStreamFrames() {
	if !g.streaming || len(g.streamCache) == 0 {
		return
	}
	keepBack := g.streamCacheBack
	if keepBack < 0 {
		keepBack = 0
	}
	minKeep := g.frameIdx - keepBack
	if minKeep < 0 {
		minKeep = 0
	}
	if minKeep <= g.streamMinFrame {
		return
	}
	for idx := range g.streamCache {
		if idx < minKeep {
			delete(g.streamCache, idx)
		}
	}
	g.streamMinFrame = minKeep
}

func (g *Game) resetWaveWindow() {
	window := waveformPoints
	if window < 1 {
		window = 1
	}
	totalFrames := len(g.audioPCM) / 4
	if totalFrames > 0 && window > totalFrames {
		window = totalFrames
	}
	g.waveWindowSamps = window
}

func (g *Game) adjustWaveWindow(factor float64) {
	if factor <= 0 {
		return
	}
	if g.waveWindowSamps <= 0 {
		g.resetWaveWindow()
		return
	}
	next := int(float64(g.waveWindowSamps) * factor)
	if next < 1 {
		next = 1
	}
	totalFrames := len(g.audioPCM) / 4
	if totalFrames > 0 && next > totalFrames {
		next = totalFrames
	}
	g.waveWindowSamps = next
}

func (g *Game) attachAudio(pcm []byte, sampleRate int) {
	if g.audioPlayer != nil || len(pcm) == 0 || sampleRate <= 0 {
		return
	}
	ctx := audio.NewContext(sampleRate)
	player, err := ctx.NewPlayer(bytes.NewReader(pcm))
	if err != nil {
		fmt.Fprintln(os.Stderr, "Audio init error:", err)
		return
	}
	g.audioCtx = ctx
	g.audioPlayer = player
	g.audioDuration = time.Duration(float64(len(pcm)) / float64(sampleRate*4) * float64(time.Second))
	if g.visualizeAudio {
		g.audioPCM = pcm
		g.audioSampleRate = sampleRate
		if g.waveWindowSamps <= 0 {
			g.resetWaveWindow()
		}
		if g.waveformBuffer != nil {
			g.waveformBuffer.Fill(color.Black)
		}
	}
	if g.playing {
		g.syncAudioToFrame()
		g.playAudio()
	}
}

func (g *Game) pumpStream() error {
framePump:
	for g.frameCh != nil {
		if g.streamAheadLimit() > 0 && g.streamBufferedAhead() >= g.streamAheadLimit() {
			break framePump
		}
		select {
		case fr, ok := <-g.frameCh:
			if !ok {
				g.frameCh = nil
				g.streamDone = true
				if g.totalFrames == 0 || g.readyFrames < g.totalFrames {
					g.totalFrames = g.readyFrames
				}
			} else {
				g.addStreamFrame(fr.idx, fr.img)
			}
		default:
			goto audioPump
		}
	}
audioPump:
	if g.audioCh != nil {
		select {
		case a, ok := <-g.audioCh:
			if !ok {
				g.audioCh = nil
			} else {
				g.attachAudio(a.pcm, a.sampleRate)
			}
		default:
		}
	}
	if g.errCh != nil {
		select {
		case err, ok := <-g.errCh:
			if ok && err != nil {
				return err
			}
		default:
		}
	}
	return nil
}

func (g *Game) restartStreamFromBeginning() bool {
	if !g.streaming || g.streamSourcePath == "" {
		return false
	}
	frameCh, audioCh, errCh, err := startVlixStreamWorkers(g.streamSourcePath, g.streamHeader, g.streamDecodeAudio && g.audioPlayer == nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[!] Stream replay restart failed:", err)
		return false
	}
	cacheCap := g.streamPrebuffer + g.streamCacheBack + g.streamMaxAhead + 8
	if cacheCap < 16 {
		cacheCap = 16
	}
	g.frameCh = frameCh
	g.audioCh = audioCh
	g.errCh = errCh
	g.streamCache = make(map[int]*image.RGBA, cacheCap)
	g.streamDisplay = nil
	g.streamDisplayIdx = -1
	g.streamMinFrame = 0
	g.readyFrames = 0
	g.maxFrameIdx = -1
	g.frameIdx = 0
	g.streamDone = false
	g.streamStarted = false
	g.playing = false
	g.accum = 0
	g.lastTick = time.Now()
	if g.audioPlayer != nil {
		_ = g.audioPlayer.SetPosition(0)
		g.pauseAudio()
	}
	return true
}

func (g *Game) Update() error {
	if g.streaming {
		if err := g.pumpStream(); err != nil {
			return err
		}
		if !g.streamDone {
			if g.streamRealtime {
				if !g.streamStarted {
					need := g.streamPrebuffer
					if need < 1 {
						need = 1
					}
					if g.totalFrames > 0 && need > g.totalFrames {
						need = g.totalFrames
					}
					if g.readyFrames >= need {
						g.playing = true
						g.streamStarted = true
						g.lastTick = time.Now()
						g.accum = 0
						if g.audioPlayer != nil {
							g.syncAudioToFrame()
							g.playAudio()
						}
					}
				}
			} else {
				if g.playing {
					g.playing = false
					g.pauseAudio()
				}
			}
		} else if !g.streamStarted {
			g.playing = true
			g.streamStarted = true
			g.lastTick = time.Now()
			g.accum = 0
			if g.audioPlayer != nil {
				g.syncAudioToFrame()
				g.playAudio()
			}
		}
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyD) && !ebiten.IsKeyPressed(ebiten.KeyR) && !ebiten.IsKeyPressed(ebiten.KeyT) {
		g.showDebug = !g.showDebug
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyR) && !ebiten.IsKeyPressed(ebiten.KeyD) {
		if g.visualizeAudio {
			g.resetWaveWindow()
		} else {
			fitToWindow(g)
		}
	}
	hasTimeline := g.totalFrameCount() > 1 || g.audioPlayer != nil
	if hasTimeline {
		if inpututil.IsKeyJustPressed(ebiten.KeyL) {
			g.loopPlayback = !g.loopPlayback
		}
		if inpututil.IsKeyJustPressed(ebiten.KeySpace) {
			if g.playing {
				g.playing = false
				g.pauseAudio()
			} else {
				if g.streaming && !g.streamDone && !g.streamRealtime {
					g.playing = false
					g.pauseAudio()
					g.lastTick = time.Now()
					g.accum = 0
				} else {
					canStart := true
					if g.streaming && g.streamDone {
						playable := g.playableFrames()
						atTail := playable > 0 && g.frameIdx >= playable-1
						if atTail && g.streamMinFrame > 0 {
							if g.restartStreamFromBeginning() {
								canStart = false
							}
						}
					}
					if g.streaming && !g.streamDone && g.streamRealtime && g.readyFrames <= 1 {
						canStart = false
						g.playing = false
						g.pauseAudio()
						g.lastTick = time.Now()
						g.accum = 0
					}
					if canStart {
						playable := g.playableFrames()
						if playable > 0 && g.frameIdx >= playable-1 {
							if g.streaming && g.streamMinFrame > 0 {
								g.frameIdx = g.streamMinFrame
							} else {
								g.frameIdx = 0
							}
						}
						if g.audioPlayer != nil && g.audioDuration > 0 && g.audioPlayer.Position() >= g.audioDuration {
							_ = g.audioPlayer.SetPosition(0)
						}
						if !(g.visualizeAudio && g.totalFrameCount() <= 1) {
							g.syncAudioToFrame()
						}
						g.playing = true
						g.playAudio()
						g.lastTick = time.Now()
						g.accum = 0
						if g.streaming {
							g.streamStarted = true
						}
					}
				}
			}
		}
		if inpututil.IsKeyJustPressed(ebiten.KeyRight) {
			if g.visualizeAudio && g.audioPlayer != nil && g.totalFrameCount() <= 1 {
				g.seekAudio(1 * time.Second)
			} else {
				g.stepFrame(1)
			}
		}
		if inpututil.IsKeyJustPressed(ebiten.KeyLeft) {
			if g.visualizeAudio && g.audioPlayer != nil && g.totalFrameCount() <= 1 {
				g.seekAudio(-1 * time.Second)
			} else {
				g.stepFrame(-1)
			}
		}
		if inpututil.IsKeyJustPressed(ebiten.KeyHome) {
			if g.streaming && g.streamDone && g.streamMinFrame > 0 {
				g.restartStreamFromBeginning()
			} else {
				g.frameIdx = 0
				if g.streaming && g.frameIdx < g.streamMinFrame {
					g.frameIdx = g.streamMinFrame
				}
			}
			g.playing = false
			g.pauseAudio()
			g.syncAudioToFrame()
		}
		if inpututil.IsKeyJustPressed(ebiten.KeyEnd) {
			playable := g.playableFrames()
			if playable > 0 {
				g.frameIdx = playable - 1
			}
			g.playing = false
			g.pauseAudio()
			g.syncAudioToFrame()
		}
		now := time.Now()
		if g.navLastTick.IsZero() {
			g.navLastTick = now
		}
		navDt := now.Sub(g.navLastTick).Seconds()
		g.navLastTick = now
		repeatDelay := 0.25
		repeatRate := 0.05
		if ebiten.IsKeyPressed(ebiten.KeyRight) {
			if g.navHoldRight == 0 {
				g.navHoldRight = navDt
				g.navNextRight = repeatDelay
			} else {
				g.navHoldRight += navDt
			}
			for g.navHoldRight >= g.navNextRight {
				if g.visualizeAudio && g.audioPlayer != nil && g.totalFrameCount() <= 1 {
					g.seekAudio(1 * time.Second)
				} else {
					g.stepFrame(1)
				}
				g.navNextRight += repeatRate
			}
		} else {
			g.navHoldRight = 0
			g.navNextRight = 0
		}
		if ebiten.IsKeyPressed(ebiten.KeyLeft) {
			if g.navHoldLeft == 0 {
				g.navHoldLeft = navDt
				g.navNextLeft = repeatDelay
			} else {
				g.navHoldLeft += navDt
			}
			for g.navHoldLeft >= g.navNextLeft {
				if g.visualizeAudio && g.audioPlayer != nil && g.totalFrameCount() <= 1 {
					g.seekAudio(-1 * time.Second)
				} else {
					g.stepFrame(-1)
				}
				g.navNextLeft += repeatRate
			}
		} else {
			g.navHoldLeft = 0
			g.navNextLeft = 0
		}
	}
	if g.playing {
		if g.audioPlayer != nil {
			if g.totalFrameCount() > 1 {
				pos := g.audioPlayer.Position().Seconds()
				idx := int(pos*g.fps + 1e-6)
				playable := g.playableFrames()
				if playable > 0 {
					if idx >= playable-1 {
						if g.streamDone || playable == g.totalFrameCount() {
							if g.loopPlayback {
								g.loopToBeginning()
							} else {
								g.frameIdx = playable - 1
								g.playing = false
								g.pauseAudio()
								g.accum = 0
							}
						} else {
							g.frameIdx = playable - 1
							if !g.streamStarved {
								g.streamStarvations++
								g.streamStarved = true
							}
						}
					} else if idx >= 0 {
						g.frameIdx = idx
					}
				}
			} else if g.audioDuration > 0 && g.audioPlayer.Position() >= g.audioDuration {
				if g.loopPlayback {
					g.loopToBeginning()
				} else {
					g.playing = false
					g.pauseAudio()
				}
			}
		} else if g.playableFrames() > 1 {
			now := time.Now()
			if g.lastTick.IsZero() {
				g.lastTick = now
			}
			dt := now.Sub(g.lastTick).Seconds()
			g.lastTick = now
			g.accum += dt
			frameDur := 1.0 / g.fps
			for g.accum >= frameDur && g.playing {
				playable := g.playableFrames()
				if playable <= 0 {
					g.accum = 0
					break
				}
				if g.frameIdx >= playable-1 {
					if g.streamDone || playable == g.totalFrameCount() {
						if g.loopPlayback {
							g.loopToBeginning()
						} else {
							g.frameIdx = playable - 1
							g.playing = false
							g.accum = 0
						}
					} else {
						g.frameIdx = playable - 1
						if !g.streamStarved {
							g.streamStarvations++
							g.streamStarved = true
						}
						g.accum = 0
					}
					break
				}
				g.frameIdx++
				g.accum -= frameDur
			}
		}
	} else {
		g.lastTick = time.Now()
	}
	if g.streaming {
		g.evictStreamFrames()
	}
	if g.streaming && g.playing && g.audioPlayer != nil {
		playable := g.playableFrames()
		atDecodedTail := playable <= 0 || g.frameIdx >= playable-1
		if !g.streamDone && atDecodedTail {
			g.pauseAudio()
		} else {
			g.playAudio()
		}
		g.syncAudioToFrameLocked(max(250*time.Millisecond, time.Duration(2/g.fps*float64(time.Second))))
	}
	mx, my := ebiten.CursorPosition()
	_, dy := ebiten.Wheel()
	if dy != 0 {
		if g.visualizeAudio {
			factor := math.Pow(1.1, -dy)
			g.adjustWaveWindow(factor)
		} else {
			f := 1.1
			if dy < 0 {
				f = 1.0 / 1.1
			}
			cx, cy := float64(mx), float64(my)
			zoomAt(g, cx, cy, f)
		}
	}
	if ebiten.IsMouseButtonPressed(ebiten.MouseButtonLeft) {
		x, y := ebiten.CursorPosition()
		if !g.dragging {
			g.dragging = true
			g.lastX, g.lastY = x, y
		} else {
			dx := float64(x - g.lastX)
			dy := float64(y - g.lastY)
			g.offsetX += dx
			g.offsetY += dy
			g.lastX, g.lastY = x, y
		}
	} else {
		g.dragging = false
	}
	return nil
}

func (g *Game) drawWaveform(screen *ebiten.Image) {
	w := screen.Bounds().Dx()
	h := screen.Bounds().Dy()
	if w <= 0 || h <= 0 {
		return
	}
	if g.waveformBuffer == nil || g.waveformBuffer.Bounds().Dx() != w || g.waveformBuffer.Bounds().Dy() != h {
		g.waveformBuffer = ebiten.NewImage(w, h)
		g.waveformBuffer.Fill(color.Black)
	}
	fade := color.RGBA{0, 0, 0, uint8(255 * 0.2)}
	vector.DrawFilledRect(g.waveformBuffer, 0, 0, float32(w), float32(h), fade, false)
	if g.audioSampleRate <= 0 || len(g.audioPCM) < 4 {
		screen.DrawImage(g.waveformBuffer, nil)
		return
	}
	totalFrames := len(g.audioPCM) / 4
	if totalFrames <= 0 {
		screen.DrawImage(g.waveformBuffer, nil)
		return
	}
	curFrame := 0
	if g.audioPlayer != nil {
		curFrame = int(g.audioPlayer.Position().Seconds() * float64(g.audioSampleRate))
	}
	if curFrame < 0 {
		curFrame = 0
	}
	if curFrame > totalFrames {
		curFrame = totalFrames
	}
	points := waveformPoints
	if points > w {
		points = w
	}
	if points <= 0 {
		screen.DrawImage(g.waveformBuffer, nil)
		return
	}
	windowSamples := g.waveWindowSamps
	if windowSamples <= 0 {
		windowSamples = waveformPoints
	}
	if windowSamples < points {
		windowSamples = points
	}
	if totalFrames > 0 && windowSamples > totalFrames {
		windowSamples = totalFrames
	}
	g.waveWindowSamps = windowSamples
	samplesPerPoint := windowSamples / points
	if samplesPerPoint < 1 {
		samplesPerPoint = 1
	}
	start := curFrame - windowSamples/2
	mean := int32(0)
	peakAbs := int32(1)
	rawMin := int16(32767)
	rawMax := int16(-32768)
	if windowSamples > 0 {
		var sum int64
		valid := 0
		for i := 0; i < windowSamples; i++ {
			sampleIdx := start + i
			if sampleIdx < 0 || sampleIdx >= totalFrames {
				continue
			}
			off := sampleIdx * 4
			l := int16(binary.LittleEndian.Uint16(g.audioPCM[off : off+2]))
			r := int16(binary.LittleEndian.Uint16(g.audioPCM[off+2 : off+4]))
			sample := int16((int32(l) + int32(r)) / 2)
			sum += int64(sample)
			valid++
			if sample < rawMin {
				rawMin = sample
			}
			if sample > rawMax {
				rawMax = sample
			}
		}
		if valid > 0 {
			mean = int32(sum / int64(valid))
		} else {
			rawMin = 0
			rawMax = 0
		}
		for i := 0; i < windowSamples; i++ {
			sampleIdx := start + i
			if sampleIdx < 0 || sampleIdx >= totalFrames {
				continue
			}
			off := sampleIdx * 4
			l := int16(binary.LittleEndian.Uint16(g.audioPCM[off : off+2]))
			r := int16(binary.LittleEndian.Uint16(g.audioPCM[off+2 : off+4]))
			sample := int16((int32(l) + int32(r)) / 2)
			diff := int32(sample) - mean
			if diff < 0 {
				diff = -diff
			}
			if diff > peakAbs {
				peakAbs = diff
			}
		}
	}
	var sliceWidth float32
	if points > 1 {
		sliceWidth = float32(w-1) / float32(points-1)
	}
	x := float32(0)
	var prevX, prevY float32
	for i := 0; i < points; i++ {
		base := start + i*samplesPerPoint
		if samplesPerPoint == 1 {
			sampleIdx := base
			var sample int16
			if sampleIdx >= 0 && sampleIdx < totalFrames {
				off := sampleIdx * 4
				l := int16(binary.LittleEndian.Uint16(g.audioPCM[off : off+2]))
				r := int16(binary.LittleEndian.Uint16(g.audioPCM[off+2 : off+4]))
				sample = int16((int32(l) + int32(r)) / 2)
			}
			diff := int32(sample) - mean
			v := float32(diff) / float32(peakAbs)
			if v > 1 {
				v = 1
			} else if v < -1 {
				v = -1
			}
			y := (v + 1) * float32(h) / 2
			if i > 0 {
				vector.StrokeLine(g.waveformBuffer, prevX, prevY, x, y, float32(waveformLineWidth), color.RGBA{255, 0, 0, 255}, true)
			}
			prevX, prevY = x, y
		} else {
			minDiff := int32(math.MaxInt32)
			maxDiff := int32(math.MinInt32)
			haveSample := false
			for j := 0; j < samplesPerPoint; j++ {
				sampleIdx := base + j
				var sample int16
				if sampleIdx < 0 || sampleIdx >= totalFrames {
					continue
				}
				off := sampleIdx * 4
				l := int16(binary.LittleEndian.Uint16(g.audioPCM[off : off+2]))
				r := int16(binary.LittleEndian.Uint16(g.audioPCM[off+2 : off+4]))
				sample = int16((int32(l) + int32(r)) / 2)
				haveSample = true
				diff := int32(sample) - mean
				if diff < minDiff {
					minDiff = diff
				}
				if diff > maxDiff {
					maxDiff = diff
				}
			}
			if !haveSample {
				minDiff = 0
				maxDiff = 0
			}
			vMin := float32(minDiff) / float32(peakAbs)
			vMax := float32(maxDiff) / float32(peakAbs)
			if vMin < -1 {
				vMin = -1
			}
			if vMax > 1 {
				vMax = 1
			}
			yMin := (vMin + 1) * float32(h) / 2
			yMax := (vMax + 1) * float32(h) / 2
			if yMin == yMax {
				if yMin > 0 {
					yMin -= 1
				}
				if yMax < float32(h-1) {
					yMax += 1
				}
			}
			vector.StrokeLine(g.waveformBuffer, x, yMin, x, yMax, float32(waveformLineWidth), color.RGBA{255, 0, 0, 255}, true)
		}
		x += sliceWidth
	}
	g.waveDebug = fmt.Sprintf("Wave: mean=%d peakAbs=%d rawMin=%d rawMax=%d spp=%d pts=%d win=%d",
		mean, peakAbs, rawMin, rawMax, samplesPerPoint, points, windowSamples)
	screen.DrawImage(g.waveformBuffer, nil)
}

func (g *Game) Draw(screen *ebiten.Image) {
	screen.Fill(color.Black)
	if g.visualizeAudio {
		g.drawWaveform(screen)
	} else {
		shapeComboHeld := ebiten.IsKeyPressed(ebiten.KeyD) && ebiten.IsKeyPressed(ebiten.KeyR)
		trixComboHeld := ebiten.IsKeyPressed(ebiten.KeyD) && ebiten.IsKeyPressed(ebiten.KeyT)
		op := &ebiten.DrawImageOptions{}
		op.GeoM.Scale(g.scale, g.scale)
		op.GeoM.Translate(g.offsetX, g.offsetY)
		if g.scale < 1 || math.Abs(g.scale-math.Round(g.scale)) > 1e-6 {
			op.Filter = ebiten.FilterLinear
		}
		if g.streaming {
			if img := g.streamFrameAt(g.frameIdx); img != nil {
				screen.DrawImage(img, op)
			}
		} else if len(g.frames) > 0 && g.frameIdx >= 0 && g.frameIdx < len(g.frames) {
			if g.frames[g.frameIdx] != nil {
				screen.DrawImage(g.frames[g.frameIdx], op)
			}
		}
		if g.shapeOverlay != nil && shapeComboHeld {
			screen.DrawImage(g.shapeOverlay, op)
		}
		if g.trixOverlay != nil && trixComboHeld {
			screen.DrawImage(g.trixOverlay, op)
			ebitenutil.DebugPrint(screen, fmt.Sprintf("D+T: TRIX block map  orange=lossless (%d)  cyan=DCT (%d)", g.trixMethodCounts[0], g.trixMethodCounts[1]))
		}
		if g.shapeOverlay == nil && shapeComboHeld {
			msg := "D+R held: no CLIX shape primitives found in this image"
			if g.clixMode != "" {
				msg = msg + " (MODE=" + strings.ToUpper(g.clixMode) + ")"
			}
			ebitenutil.DebugPrint(screen, msg)
		}
		if g.trixOverlay == nil && trixComboHeld {
			ebitenutil.DebugPrint(screen, "D+T held: no TRIX block-method map for this image")
		}
	}
	if g.showDebug {
		if g.visualizeAudio {
			posSec := 0.0
			if g.audioPlayer != nil {
				posSec = g.audioPlayer.Position().Seconds()
			}
			winSec := 0.0
			if g.audioSampleRate > 0 {
				winSec = float64(g.waveWindowSamps) / float64(g.audioSampleRate)
			}
			msg := fmt.Sprintf("Wave win: %d (%.3fs)  Pos: %.3fs", g.waveWindowSamps, winSec, posSec)
			if g.waveDebug != "" {
				msg = msg + "\n" + g.waveDebug
			}
			ebitenutil.DebugPrint(screen, msg)
		} else {
			msg := fmt.Sprintf("Scale: %.2f  Offset: (%.1f, %.1f)", g.scale, g.offsetX, g.offsetY)
			if g.totalFrameCount() > 1 || g.audioPlayer != nil {
				state := "PAUSE"
				if g.playing {
					state = "PLAY"
				}
				msg = fmt.Sprintf("%s  Frame: %d/%d  FPS: %.2f  %s", msg, g.frameIdx+1, g.totalFrameCount(), g.fps, state)
				if g.streaming {
					msg += fmt.Sprintf("\nDecode/upload: %.1f fps  Ahead: %d  Starvations: %d  Backend: %s", g.streamDecodeRate, g.streamBufferedAhead(), g.streamStarvations, computeBackendName())
				}
				if g.audioPlayer != nil {
					msg = fmt.Sprintf("%s  AUDIO", msg)
				}
			}
			if g.shapeOverlay != nil {
				msg = msg + "\nHold D+R: highlight each shape instance with a unique color"
			}
			if g.trixOverlay != nil {
				msg = msg + fmt.Sprintf("\nHold D+T: TRIX blocks, BLIX-style=%d DCT=%d", g.trixMethodCounts[0], g.trixMethodCounts[1])
			}
			if g.clixMode != "" {
				msg = msg + "\nCLIX mode: " + strings.ToUpper(g.clixMode)
				if g.clixModeFallback && g.clixModeRaw != "" {
					msg = msg + " (unknown header mode \"" + g.clixModeRaw + "\" -> SAFE compatibility)"
				}
			}
			if g.clixVersion != "" {
				msg = msg + "\nCLIX image version: " + g.clixVersion
			}
			ebitenutil.DebugPrint(screen, msg)
		}
	}
	if !g.showDebug && g.streaming && !g.streamDone {
		if g.totalFrames > 0 {
			ebitenutil.DebugPrint(screen, fmt.Sprintf("Video decoding... %d/%d", g.readyFrames, g.totalFrames))
		} else {
			ebitenutil.DebugPrint(screen, fmt.Sprintf("Video decoding... %d/?", g.readyFrames))
		}
	}
}

func (g *Game) Layout(w, h int) (int, int) {
	g.winWidth, g.winHeight = w, h
	if !g.fitted && w > 0 && h > 0 {
		fitToWindow(g)
		g.fitted = true
	}
	return w, h
}

func fittedScale(g *Game) float64 {
	if g.winWidth <= 0 || g.winHeight <= 0 || g.imgWidth <= 0 || g.imgHeight <= 0 {
		return 0.1
	}
	return math.Min(float64(g.winWidth)/float64(g.imgWidth), float64(g.winHeight)/float64(g.imgHeight))
}

func zoomAt(g *Game, cx, cy, factor float64) {
	minScale := math.Min(0.1, fittedScale(g))
	g.scale, g.offsetX, g.offsetY = zoomTransform(g.scale, g.offsetX, g.offsetY, cx, cy, factor, minScale)
}

func fitToWindow(g *Game) {
	g.scale = fittedScale(g)
	g.offsetX = float64(g.winWidth)/2 - float64(g.imgWidth)*g.scale/2
	g.offsetY = float64(g.winHeight)/2 - float64(g.imgHeight)*g.scale/2
}

func printViewerHotkeys() {
	fmt.Println("Viewer hotkeys:")
	fmt.Println("  Space: Play/Pause")
	fmt.Println("  L: Toggle infinite loop at end")
	fmt.Println("  Left/Right: Step frame")
	fmt.Println("  Home/End: Jump to start/end")
	fmt.Println("  R: Reset fit to window")
	fmt.Println("  Hold D+R: Highlight each CLIX shape instance with a unique color")
	fmt.Println("  Hold D+T: Highlight TRIX block method map")
	fmt.Println("  Mouse wheel: Zoom")
	fmt.Println("  Left drag: Pan")
	fmt.Println("  Audio: Mouse wheel zooms waveform, R resets window")
	fmt.Println("")
}

func printViewerVersionInfo() {
	fmt.Printf("CABLE Viewer %s\n", viewerVersion)
	fmt.Printf("Vanta: %s\n", viewerVantaVersion)
	fmt.Printf("Formats: CLIX %s  BLIX %s  TRIX %s  VLIX %s  ALIX %s\n", clixVersion, blixVersion, trixVersion, vlixVersion, alixVersion)
	fmt.Printf("Platform: %s/%s  Go: %s\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
	fmt.Printf("Runtime: CPUs=%d  GOMAXPROCS=%d\n", runtime.NumCPU(), runtime.GOMAXPROCS(0))
	fmt.Printf("Backends: IDCT=%s  Compute=%s\n", idctBackendName(), computeBackendName())
	if note := computeBackendNote(); note != "" {
		fmt.Printf("Compute note: %s\n", note)
	}
	fmt.Printf("Streaming cache defaults: keep-back=%d..%d  max-ahead=%d..%d\n", streamCacheBackMinFrames, streamCacheBackMaxFrames, streamMaxAheadMinFrames, streamMaxAheadMaxFrames)
}

func main() {
	if profilePath := strings.TrimSpace(os.Getenv("CLIX_CPU_PROFILE")); profilePath != "" {
		profileFile, err := os.Create(profilePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[!] CPU profile disabled: %v\n", err)
		} else if err := pprof.StartCPUProfile(profileFile); err != nil {
			_ = profileFile.Close()
			fmt.Fprintf(os.Stderr, "[!] CPU profile disabled: %v\n", err)
		} else {
			defer func() {
				pprof.StopCPUProfile()
				_ = profileFile.Close()
			}()
		}
	}
	usage := "Usage: clix view [--version] [--simd-backend] [--compute=auto|cpu|cuda|vulkan] [--benchmark-decode=N] [--ahead-seconds=N] [--prebuffer-seconds=N] <file.clix|file.clix.raw|file.blix|file.trix|file.vlix|file.alix> [file.alix]"
	rawArgs := os.Args[1:]
	args := make([]string, 0, len(rawArgs))
	showSIMDBackend := false
	showVersion := false
	computeSpec := "auto"
	aheadSeconds := streamMaxAheadSeconds
	prebufferSeconds := streamPrebufferSeconds
	benchmarkFrames := 0
	parseSeconds := func(name, s string) float64 {
		v, e := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if e != nil || v < 0 {
			fmt.Fprintf(os.Stderr, "Error: invalid value for %s (expected seconds >= 0)\n", name)
			fmt.Println(usage)
			os.Exit(2)
		}
		return v
	}
	for i := 0; i < len(rawArgs); i++ {
		a := rawArgs[i]
		if strings.HasPrefix(a, "-") {
			switch a {
			case "--simd-backend":
				showSIMDBackend = true
			case "--version":
				showVersion = true
			case "--benchmark-decode":
				benchmarkFrames = -1
			case "--compute":
				if i+1 >= len(rawArgs) {
					fmt.Fprintln(os.Stderr, "Error: missing value for --compute")
					fmt.Println(usage)
					os.Exit(2)
				}
				i++
				computeSpec = rawArgs[i]
			case "--ahead-seconds":
				if i+1 >= len(rawArgs) {
					fmt.Fprintln(os.Stderr, "Error: missing value for --ahead-seconds")
					fmt.Println(usage)
					os.Exit(2)
				}
				i++
				aheadSeconds = parseSeconds("--ahead-seconds", rawArgs[i])
			case "--prebuffer-seconds":
				if i+1 >= len(rawArgs) {
					fmt.Fprintln(os.Stderr, "Error: missing value for --prebuffer-seconds")
					fmt.Println(usage)
					os.Exit(2)
				}
				i++
				prebufferSeconds = parseSeconds("--prebuffer-seconds", rawArgs[i])
			case "-h", "--help":
				fmt.Println(usage)
				os.Exit(0)
			default:
				if strings.HasPrefix(a, "--compute=") {
					computeSpec = strings.TrimSpace(strings.TrimPrefix(a, "--compute="))
					continue
				}
				if strings.HasPrefix(a, "--benchmark-decode=") {
					v, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(a, "--benchmark-decode=")))
					if err != nil || v < 1 {
						fmt.Fprintln(os.Stderr, "Error: --benchmark-decode expects a positive frame count")
						os.Exit(2)
					}
					benchmarkFrames = v
					continue
				}
				if strings.HasPrefix(a, "--ahead-seconds=") {
					aheadSeconds = parseSeconds("--ahead-seconds", strings.TrimPrefix(a, "--ahead-seconds="))
					continue
				}
				if strings.HasPrefix(a, "--prebuffer-seconds=") {
					prebufferSeconds = parseSeconds("--prebuffer-seconds", strings.TrimPrefix(a, "--prebuffer-seconds="))
					continue
				}
				fmt.Fprintf(os.Stderr, "Error: unknown flag %s\n", a)
				fmt.Println(usage)
				os.Exit(2)
			}
			continue
		}
		args = append(args, a)
	}
	if err := setComputeBackend(computeSpec); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		fmt.Println(usage)
		os.Exit(2)
	}
	if showVersion {
		if len(args) > 0 {
			fmt.Fprintln(os.Stderr, "Error: --version cannot be combined with an input path.")
			fmt.Println(usage)
			os.Exit(2)
		}
		printViewerVersionInfo()
		return
	}
	if note := computeBackendNote(); note != "" {
		fmt.Fprintf(os.Stderr, "[!] Compute backend %q requested; using fallback (%s)\n", computeBackendName(), note)
	}
	if len(args) < 1 || len(args) > 2 {
		fmt.Println(usage)
		os.Exit(1)
	}
	var vlixPath, audioPath, imagePath string
	vlixCodec := ""
	if len(args) == 2 {
		for _, p := range args {
			ext := strings.ToLower(filepath.Ext(p))
			switch ext {
			case ".vlix":
				vlixPath = p
			case ".vla", ".alix", ".clxa":
				audioPath = p
			default:
				fmt.Fprintln(os.Stderr, "Error: when passing two files, expected one .vlix and one .alix")
				os.Exit(2)
			}
		}
		if vlixPath == "" || audioPath == "" {
			fmt.Fprintln(os.Stderr, "Error: when passing two files, expected one .vlix and one audio file")
			os.Exit(2)
		}
	} else {
		ext := strings.ToLower(filepath.Ext(args[0]))
		switch ext {
		case ".vlix":
			vlixPath = args[0]
		case ".vla", ".alix", ".clxa":
			audioPath = args[0]
		case ".blix", ".clix", ".trix":
			imagePath = args[0]
		case ".raw":
			if strings.HasSuffix(strings.ToLower(args[0]), ".clix.raw") {
				imagePath = args[0]
			} else {
				fmt.Fprintln(os.Stderr, "Error: unsupported file type")
				os.Exit(2)
			}
		default:
			fmt.Fprintln(os.Stderr, "Error: unsupported file type")
			os.Exit(2)
		}
	}
	audioOnly := audioPath != "" && vlixPath == "" && imagePath == ""
	var frames []image.Image
	var fps float64
	var audioBlob []byte
	var clixShapeIDs []uint32
	var clixMeta clixDecodeMeta
	var trixMethods []byte
	var trixBlockDim int
	var err error
	var streaming bool
	var clixAnimationLoops bool
	var streamHdr *vlixHeader
	var streamDecodeAudio bool
	var frameCh <-chan streamFrame
	var audioCh <-chan streamAudio
	var errCh <-chan error
	if vlixPath != "" {
		vs, err := openVlixStream(vlixPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		if vs.hdr.codec == "VLIX3" {
			vlixCodec = "VLIX3"
			streaming = true
			hdr := vs.hdr
			vs.Close()
			if _, err := vlx3ConfigFromHeader(hdr); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
			if hdr.fps <= 0 {
				hdr.fps = 30
			}
			streamHdr = &hdr
			streamDecodeAudio = benchmarkFrames == 0 && audioPath == "" && hdr.audioBytes > 0
			frameCh, audioCh, errCh, err = startVlixV3StreamWorkers(vlixPath, hdr, streamDecodeAudio)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
		} else if vs.hdr.codec == "VLIX2" {
			vlixCodec = "VLIX2"
			streaming = true
			hdr := vs.hdr
			if hdr.width <= 0 || hdr.height <= 0 {
				vs.Close()
				fmt.Fprintln(os.Stderr, "Error: invalid VLIX header (WIDTH/HEIGHT)")
				os.Exit(2)
			}
			if hdr.fps <= 0 {
				hdr.fps = 30
			}
			if hdr.chromaMode != "444" && hdr.chromaMode != "422" && hdr.chromaMode != "420" {
				vs.Close()
				fmt.Fprintf(os.Stderr, "Error: invalid VLIX chroma mode: %s\n", hdr.chromaMode)
				os.Exit(2)
			}
			if hdr.dctQuality < 1 {
				hdr.dctQuality = 1
			} else if hdr.dctQuality > 100 {
				hdr.dctQuality = 100
			}
			if hdr.dctResQuality < 1 {
				hdr.dctResQuality = 1
			} else if hdr.dctResQuality > 100 {
				hdr.dctResQuality = 100
			}
			streamHdr = &hdr
			streamDecodeAudio = benchmarkFrames == 0 && audioPath == "" && hdr.audioBytes > 0
			vs.Close()
			frameCh, audioCh, errCh, err = startVlixV2StreamWorkers(vlixPath, hdr, streamDecodeAudio)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
		} else {
			vlixCodec = vs.hdr.codec
			vs.Close()
			decodeStart := time.Now()
			frames, fps, audioBlob, err = decodeVlix(vlixPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
			fmt.Printf("[*] %s decode finished in %s\n", vlixCodec, time.Since(decodeStart).Round(time.Millisecond))
		}
	}
	if benchmarkFrames != 0 {
		if !streaming || frameCh == nil {
			fmt.Fprintln(os.Stderr, "Error: --benchmark-decode requires a VLIX2 input")
			os.Exit(2)
		}
		start := time.Now()
		count := 0
		for fr := range frameCh {
			if fr.img == nil {
				continue
			}
			count++
			if count%100 == 0 {
				elapsed := time.Since(start).Seconds()
				fmt.Printf("[*] Headless decode: frames=%d rate=%.2f fps backend=%s\n", count, float64(count)/elapsed, computeBackendName())
			}
			if benchmarkFrames > 0 && count >= benchmarkFrames {
				break
			}
		}
		elapsed := time.Since(start)
		fmt.Printf("[+] Headless decode complete: frames=%d elapsed=%s average=%.2f fps backend=%s\n", count, elapsed.Round(time.Millisecond), float64(count)/elapsed.Seconds(), computeBackendName())
		return
	}
	if imagePath != "" {
		lowerImagePath := strings.ToLower(imagePath)
		if strings.HasSuffix(lowerImagePath, ".blix") {
			var animated bool
			frames, fps, animated, clixAnimationLoops, err = loadAnimatedBLIX(imagePath)
			if err == nil && !animated {
				var img image.Image
				img, err = decodeBlixToImage(imagePath)
				if err == nil {
					frames = []image.Image{img}
				}
			}
		} else if strings.HasSuffix(lowerImagePath, ".trix") {
			var img image.Image
			img, trixMethods, trixBlockDim, err = decodeTrixToImage(imagePath)
			if err == nil {
				frames = []image.Image{img}
			}
		} else {
			var animated bool
			frames, fps, animated, clixAnimationLoops, err = decodeAnimatedClixFile(imagePath)
			if err == nil && !animated {
				var img image.Image
				img, clixShapeIDs, clixMeta, err = decodeClixToImage(imagePath)
				if err == nil {
					frames = []image.Image{img}
				}
			} else if err == nil {
				clixMeta.version = "3.0"
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
	}
	if audioPath != "" {
		audioBlob, err = os.ReadFile(audioPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		decoded, err := decodeALIXContainer(audioBlob)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		audioBlob = decoded
	}
	var audioPlayer *audio.Player
	var audioDuration time.Duration
	var audioCtx *audio.Context
	var audioPCM []byte
	var audioSampleRate int
	if len(audioBlob) > 0 {
		pcm, sampleRate, _, err := decodeALIXBinary(audioBlob)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		audioPCM = pcm
		audioSampleRate = sampleRate
		audioCtx = audio.NewContext(sampleRate)
		player, err := audioCtx.NewPlayer(bytes.NewReader(pcm))
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		audioPlayer = player
		audioDuration = time.Duration(float64(len(pcm)) / float64(sampleRate*4) * float64(time.Second))
	}
	if len(frames) == 0 {
		if audioPlayer == nil && !streaming {
			fmt.Fprintln(os.Stderr, "Error: no frames decoded")
			os.Exit(2)
		}
		if !streaming {
			frames = []image.Image{image.NewRGBA(image.Rect(0, 0, 1, 1))}
			fps = 1
		}
	}
	if fps <= 0 {
		fps = 30
	}
	waveWindowSamps := 0
	if len(audioPCM) > 0 {
		window := waveformPoints
		if window < 1 {
			window = 1
		}
		totalFrames := len(audioPCM) / 4
		if totalFrames > 0 && window > totalFrames {
			window = totalFrames
		}
		waveWindowSamps = window
	}
	var game *Game
	if streaming && streamHdr != nil {
		totalFrames := streamHdr.framesExpected
		autoplay := totalFrames > 1 || audioPlayer != nil
		streamRealtime := streamHdr.fps > 0
		streamCacheBack := int(math.Round(streamHdr.fps * 0.5))
		if streamCacheBack < streamCacheBackMinFrames {
			streamCacheBack = streamCacheBackMinFrames
		}
		if streamCacheBack > streamCacheBackMaxFrames {
			streamCacheBack = streamCacheBackMaxFrames
		}
		streamMaxAhead := int(math.Round(streamHdr.fps * aheadSeconds))
		if streamMaxAhead < streamMaxAheadMinFrames {
			streamMaxAhead = streamMaxAheadMinFrames
		}
		if streamMaxAhead > streamMaxAheadMaxFrames {
			streamMaxAhead = streamMaxAheadMaxFrames
		}
		if totalFrames > 0 {
			remaining := totalFrames - 1
			if streamMaxAhead > remaining {
				streamMaxAhead = remaining
			}
		}
		if streamMaxAhead < 1 {
			streamMaxAhead = 1
		}
		streamPrebuffer := int(math.Round(streamHdr.fps * prebufferSeconds))
		if streamPrebuffer < 4 {
			streamPrebuffer = 4
		}
		if streamPrebuffer > streamMaxAhead {
			streamPrebuffer = streamMaxAhead
		}
		if totalFrames > 0 && streamPrebuffer > totalFrames {
			streamPrebuffer = totalFrames
		}
		streamMaxAheadPaused := int(math.Round(streamHdr.fps * 2.0))
		if streamMaxAheadPaused < streamMaxAhead*2 {
			streamMaxAheadPaused = streamMaxAhead * 2
		}
		if streamMaxAheadPaused > streamPausedAheadMaxCap {
			streamMaxAheadPaused = streamPausedAheadMaxCap
		}
		if totalFrames > 0 {
			remaining := totalFrames - 1
			if streamMaxAheadPaused > remaining {
				streamMaxAheadPaused = remaining
			}
		}
		if streamMaxAheadPaused < streamMaxAhead {
			streamMaxAheadPaused = streamMaxAhead
		}
		game = &Game{
			fps:                  streamHdr.fps,
			playing:              false,
			audioCtx:             audioCtx,
			audioPlayer:          audioPlayer,
			audioDuration:        audioDuration,
			audioPCM:             audioPCM,
			audioSampleRate:      audioSampleRate,
			visualizeAudio:       audioOnly,
			waveWindowSamps:      waveWindowSamps,
			imgWidth:             streamHdr.width,
			imgHeight:            streamHdr.height,
			streaming:            true,
			streamRealtime:       streamRealtime,
			streamPrebuffer:      streamPrebuffer,
			streamCacheBack:      streamCacheBack,
			streamMaxAhead:       streamMaxAhead,
			streamMaxAheadPaused: streamMaxAheadPaused,
			totalFrames:          totalFrames,
			streamCache:          make(map[int]*image.RGBA, streamPrebuffer+streamCacheBack+streamMaxAhead+8),
			streamDisplayIdx:     -1,
			frameCh:              frameCh,
			audioCh:              audioCh,
			errCh:                errCh,
			streamAuto:           autoplay,
			streamSourcePath:     vlixPath,
			streamHeader:         *streamHdr,
			streamDecodeAudio:    streamDecodeAudio,
		}
	} else {
		b := frames[0].Bounds()
		ebFrames := make([]*ebiten.Image, 0, len(frames))
		for _, f := range frames {
			ebFrames = append(ebFrames, newViewerImageFromImage(f))
		}
		shapeOverlay := (*ebiten.Image)(nil)
		clixMode := ""
		clixModeRaw := ""
		clixModeFallback := false
		clixVersion := ""
		if imagePath != "" && (strings.HasSuffix(strings.ToLower(imagePath), ".clix") || strings.HasSuffix(strings.ToLower(imagePath), ".clix.raw")) {
			shapeOverlay = buildShapeDebugOverlay(clixShapeIDs, b.Dx(), b.Dy())
			clixMode = clixMeta.mode
			clixModeRaw = clixMeta.modeRaw
			clixModeFallback = clixMeta.modeFallback
			clixVersion = clixMeta.version
		}
		trixOverlay, trixCounts := buildTrixDebugOverlay(trixMethods, b.Dx(), b.Dy(), trixBlockDim)
		autoplay := len(ebFrames) > 1 || audioPlayer != nil
		game = &Game{
			frames:           ebFrames,
			fps:              fps,
			playing:          autoplay,
			loopPlayback:     clixAnimationLoops,
			audioCtx:         audioCtx,
			audioPlayer:      audioPlayer,
			audioDuration:    audioDuration,
			audioPCM:         audioPCM,
			audioSampleRate:  audioSampleRate,
			visualizeAudio:   audioOnly,
			waveWindowSamps:  waveWindowSamps,
			imgWidth:         b.Dx(),
			imgHeight:        b.Dy(),
			shapeOverlay:     shapeOverlay,
			trixOverlay:      trixOverlay,
			trixMethodCounts: trixCounts,
			clixMode:         clixMode,
			clixModeRaw:      clixModeRaw,
			clixModeFallback: clixModeFallback,
			clixVersion:      clixVersion,
		}
	}
	if game != nil && game.playing && game.audioPlayer != nil && (!game.streaming || game.streamDone) {
		game.audioPlayer.Play()
	}
	printViewerHotkeys()
	fmt.Printf("[*] CABLE Viewer %s | Vanta %s | Compute %s | IDCT %s\n", viewerVersion, viewerVantaVersion, computeBackendName(), idctBackendName())
	if streaming && streamHdr != nil {
		fmt.Printf("[*] Realtime decode playback: ON (fps=%.3g, prebuffer=%d frames)\n", streamHdr.fps, game.streamPrebuffer)
		fmt.Printf("[*] Streaming frame cache: keep-back=%d, max-ahead(play)=%d, max-ahead(pause)=%d\n", game.streamCacheBack, game.streamMaxAhead, game.streamMaxAheadPaused)
	}
	if showSIMDBackend {
		if vlixPath != "" && vlixCodec == "VLIX2" {
			fmt.Printf("VLIX2 IDCT backend: %s\n", idctBackendName())
			fmt.Printf("Compute backend: %s\n\n", computeBackendName())
		} else if vlixPath != "" {
			fmt.Printf("VLIX codec: %s (SIMD backend reporting applies to VLIX2)\n", vlixCodec)
			fmt.Printf("Compute backend: %s\n\n", computeBackendName())
		} else {
			fmt.Printf("VLIX2 IDCT backend: %s\n", idctBackendName())
			fmt.Printf("Compute backend: %s\n\n", computeBackendName())
		}
	}
	ebiten.SetWindowSize(800, 600)
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	ebiten.SetWindowTitle("CABLE Viewer 2.21")
	if err := ebiten.RunGame(game); err != nil {
		panic(err)
	}
}
