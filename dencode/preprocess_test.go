package main

import (
	"fmt"
	"image"
	"image/color"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

func sequenceRLERef(tokens []string, maxSeqLen int) []string {
	if maxSeqLen <= 0 {
		maxSeqLen = 64
	}
	out := []string{}
	i := 0
	n := len(tokens)
	for i < n {
		bestLen, bestCount, bestSavings := 1, 1, 0
		var bestSeq []string
		limit := maxSeqLen
		if rem := n - i; rem < limit {
			limit = rem
		}
		for L := 1; L <= limit; L++ {
			seq := tokens[i : i+L]
			count := 1
			j := i + L
			for j+L <= n && equalSlice(tokens[j:j+L], seq) {
				count++
				j += L
			}
			if count > 1 {
				innerLen := 0
				for _, tok := range seq {
					innerLen += len(tok)
				}
				innerLen += L - 1
				rawLen := 0
				for _, tok := range seq {
					rawLen += len(tok)
				}
				savings := rawLen*count - (innerLen + len(fmt.Sprint(count)) + 3)
				if savings > bestSavings || (savings == bestSavings && savings > 0 && L*count > bestLen*bestCount) {
					bestLen, bestCount, bestSavings, bestSeq = L, count, savings, seq
				}
			}
		}
		if bestSavings > 0 {
			out = append(out, fmt.Sprintf("(%s)*%d", strings.Join(bestSeq, " "), bestCount))
			i += bestLen * bestCount
		} else {
			out = append(out, tokens[i])
			i++
		}
	}
	return out
}

func randTokens(rng *rand.Rand, n, alphabet int) []string {
	t := make([]string, n)
	for i := range t {
		t[i] = fmt.Sprintf("t%d", rng.Intn(alphabet))
	}
	return t
}

func TestSequenceRLEMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	seqLens := []int{4, 16, 64}
	for trial := 0; trial < 400; trial++ {
		n := rng.Intn(120)
		alphabet := 1 + rng.Intn(6)
		tokens := randTokens(rng, n, alphabet)
		msl := seqLens[rng.Intn(len(seqLens))]
		want := sequenceRLERef(tokens, msl)
		got := sequenceRLE(tokens, msl)
		if len(got) != len(want) {
			t.Fatalf("trial %d (n=%d alpha=%d msl=%d): len %d != %d\nwant %v\ngot  %v", trial, n, alphabet, msl, len(got), len(want), want, got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("trial %d: token %d differs: %q != %q", trial, i, got[i], want[i])
			}
		}
	}
}

func TestSequenceRLEStructured(t *testing.T) {
	tokens := strings.Fields("a b a b a b a b")
	got := sequenceRLE(tokens, 64)
	want := []string{"(a b)*4"}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSequenceRLERejectsByteLoss(t *testing.T) {
	tokens := []string{"a", "b", "a", "b"}
	got := sequenceRLE(tokens, 64)
	if !equalSlice(got, tokens) {
		t.Fatalf("byte-wasteful sequence encoded as %v", got)
	}
}

func TestSequenceRLENTSeparatesRepeatCountFromDigitLiteral(t *testing.T) {
	tokens := []string{"5A4032*2", "5E4434", "5A4032*2", "5E4434"}
	got := sequenceRLE(tokens, 64, true)
	want := []string{"(5A4032*2 5E4434)*2"}
	if !equalSlice(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCLIXMacrosRequireNetSavings(t *testing.T) {
	short := []string{"12345678", "12345678"}
	mapping, ordered := buildCLIXMacroMapping(short)
	if len(mapping) != 0 || len(ordered) != 0 {
		t.Fatalf("unprofitable macro was selected: %v", ordered)
	}

	profitable := []string{"12345678", "12345678", "12345678", "12345678"}
	mapping, ordered = buildCLIXMacroMapping(profitable)
	if len(mapping) != 1 || len(ordered) != 1 {
		t.Fatalf("profitable macro was not selected: %v", ordered)
	}
}

func TestCLIXBaseCandidatesFrequencyAndTieOrder(t *testing.T) {
	a := RGBA{R: 1, A: 255}
	b := RGBA{R: 2, A: 255}
	c := RGBA{R: 3, A: 255}
	got := clixBaseCandidates([]RGBA{c, b, a, b, a, c, c}, 2)
	want := []RGBA{c, a}
	if len(got) != len(want) {
		t.Fatalf("got %d candidates, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("candidate %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCLIXShortColorTokensRoundTripAndConcatenate(t *testing.T) {
	tests := []struct {
		pixel RGBA
		want  string
	}{
		{RGBA{0x80, 0x80, 0x80, 0xFF}, "g80"},
		{RGBA{0x80, 0x80, 0x80, 0x40}, "j8040"},
		{RGBA{0xAA, 0xBB, 0xCC, 0xFF}, "qABC"},
		{RGBA{0xAA, 0xBB, 0xCC, 0xDD}, "vABCD"},
	}
	var joined string
	for _, tc := range tests {
		tok := rgbaToCLIXToken(tc.pixel)
		if tok != tc.want {
			t.Fatalf("token for %+v = %q, want %q", tc.pixel, tok, tc.want)
		}
		got, err := tokenToRGBA(tok, nil, nil)
		if err != nil || got != tc.pixel {
			t.Fatalf("decode %q = %+v, %v; want %+v", tok, got, err, tc.pixel)
		}
		joined += tok
	}
	tokens, err := tokenizeLine(joined)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != len(tests) {
		t.Fatalf("concatenated shorthand produced %d tokens, want %d: %#v", len(tokens), len(tests), tokens)
	}
}

func TestCLIXDeltaAndRecentColorPrimitives(t *testing.T) {
	from := RGBA{100, 110, 120, 200}
	to := RGBA{107, 102, 121, 200}
	if token, ok := clixDeltaToken(from, to); !ok || token != "dF09" {
		t.Fatalf("delta token = %q, %v; want dF09, true", token, ok)
	}
	cache := []RGBA{}
	a := RGBA{1, 2, 3, 255}
	b := RGBA{4, 5, 6, 255}
	cache = clixCacheTouch(cache, a)
	cache = clixCacheTouch(cache, b)
	if got := clixCacheIndex(cache, a); got != 1 {
		t.Fatalf("recent-color index = %d, want 1", got)
	}
	cache = clixCacheTouch(cache, a)
	if got := clixCacheIndex(cache, a); got != 0 {
		t.Fatalf("move-to-front index = %d, want 0", got)
	}
}

func TestCLIXSpatialAndLargeDeltaPrimitives(t *testing.T) {
	pred := RGBA{100, 110, 120, 200}
	if token, ok := clixPredictorDeltaToken(pred, RGBA{107, 102, 121, 200}, 'd', 'l'); !ok || token != "dF09" {
		t.Fatalf("small predictor delta = %q, %v; want dF09, true", token, ok)
	}
	token, ok := clixPredictorDeltaToken(pred, RGBA{120, 90, 151, 200}, 'd', 'l')
	if !ok || token != "l0M_" {
		t.Fatalf("large predictor delta = %q, %v; want l0M_, true", token, ok)
	}
	delta, err := clixDecodeDeltaComponents(token)
	if err != nil || delta != [3]int{20, -20, 31} {
		t.Fatalf("decode %q = %v, %v; want [20 -20 31]", token, delta, err)
	}
	if _, ok := clixPredictorDeltaToken(pred, RGBA{133, 110, 120, 200}, 'd', 'l'); ok {
		t.Fatal("out-of-range predictor delta was accepted")
	}
	if got := clixPredictPaeth(RGBA{20, 80, 100, 255}, RGBA{30, 70, 110, 255}, RGBA{10, 90, 90, 255}); got != (RGBA{30, 70, 110, 255}) {
		t.Fatalf("Paeth predictor = %+v, want {30 70 110 255}", got)
	}
}

func TestCLIXStablePaletteSelection(t *testing.T) {
	a := RGBA{1, 2, 3, 4}
	b := RGBA{5, 6, 7, 8}
	pixels := append(make([]RGBA, 20), make([]RGBA, 10)...)
	for i := 0; i < 20; i++ {
		pixels[i] = a
	}
	for i := 20; i < 30; i++ {
		pixels[i] = b
	}
	palette, indices := clixBuildPalette(pixels, rgbaToCLIXLegacyToken)
	if len(palette) != 2 || palette[0] != a || palette[1] != b || indices[a] != 0 || indices[b] != 1 {
		t.Fatalf("unexpected stable palette: %+v, %+v", palette, indices)
	}
}

func TestCLIXContextSafeRLE(t *testing.T) {
	in := []string{"d999", "S", "S", "c0", "c0", "c0", "c1", "c1", "S", "S", "S", "c0", "u888"}
	want := []string{"d999", "S*2", "c0*3", "c1", "c1", "S*3", "c0", "u888"}
	got := rleCLIXContextSafe(in)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("context-safe RLE = %#v, want %#v", got, want)
	}
	expanded, err := expandTokens(got)
	if err != nil {
		t.Fatalf("expand context-safe RLE: %v", err)
	}
	if !reflect.DeepEqual(expanded, in) {
		t.Fatalf("expanded context-safe RLE = %#v, want %#v", expanded, in)
	}
}

func blockSmoothRef(src *image.NRGBA, block int, varThreshold float64) *image.NRGBA {
	b := src.Bounds()
	out := image.NewNRGBA(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			out.SetNRGBA(x, y, src.NRGBAAt(x, y))
		}
	}
	for y0 := b.Min.Y; y0 < b.Max.Y; y0 += block {
		for x0 := b.Min.X; x0 < b.Max.X; x0 += block {
			x1 := min(x0+block, b.Max.X)
			y1 := min(y0+block, b.Max.Y)
			var rs, gs, bs, count, r2, g2, b2 float64
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					c := out.NRGBAAt(x, y)
					r, g, bl := float64(c.R), float64(c.G), float64(c.B)
					rs += r
					gs += g
					bs += bl
					r2 += r * r
					g2 += g * g
					b2 += bl * bl
					count++
				}
			}
			if count == 0 {
				continue
			}
			mr, mg, mb := rs/count, gs/count, bs/count
			avgVar := ((r2/count - mr*mr) + (g2/count - mg*mg) + (b2/count - mb*mb)) / 3.0
			if avgVar <= varThreshold {
				R, G, B := uint8(mr+0.5), uint8(mg+0.5), uint8(mb+0.5)
				for y := y0; y < y1; y++ {
					for x := x0; x < x1; x++ {
						a := out.NRGBAAt(x, y).A
						out.SetNRGBA(x, y, color.NRGBA{R, G, B, a})
					}
				}
			}
		}
	}
	return out
}

func TestBlockSmoothMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	const W, H = 37, 29
	img := image.NewNRGBA(image.Rect(0, 0, W, H))
	for by := 0; by < H; by += 8 {
		for bx := 0; bx < W; bx += 8 {
			flat := rng.Intn(2) == 0
			fr, fg, fb := uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256))
			for y := by; y < by+8 && y < H; y++ {
				for x := bx; x < bx+8 && x < W; x++ {
					a := uint8((x*5 + y*3) % 256)
					if flat {
						img.SetNRGBA(x, y, color.NRGBA{fr, fg, fb, a})
					} else {
						img.SetNRGBA(x, y, color.NRGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), a})
					}
				}
			}
		}
	}
	const block = 8
	const thr = 50.0
	want := blockSmoothRef(img, block, thr)
	got := blockSmooth(img, block, thr).(*image.NRGBA)
	if got.Bounds() != want.Bounds() {
		t.Fatalf("bounds %v != %v", got.Bounds(), want.Bounds())
	}
	for i := range want.Pix {
		if got.Pix[i] != want.Pix[i] {
			t.Fatalf("pixel byte %d differs: %d != %d", i, got.Pix[i], want.Pix[i])
		}
	}
}

func TestUnsafePalettePreservesStraightColorAndAlpha(t *testing.T) {
	img := image.NewNRGBA(image.Rect(3, 4, 7, 5))
	pixels := []color.NRGBA{
		{R: 255, G: 245, B: 240, A: 96},
		{R: 120, G: 60, B: 140, A: 255},
		{R: 10, G: 240, B: 20, A: 0},
		{R: 30, G: 20, B: 25, A: 200},
	}
	for x, px := range pixels {
		img.SetNRGBA(img.Bounds().Min.X+x, img.Bounds().Min.Y, px)
	}

	got := paletteQuantizeNRGBA(img, 4, false)
	for x, want := range pixels {
		px := got.NRGBAAt(got.Bounds().Min.X+x, got.Bounds().Min.Y)
		if px.A != want.A {
			t.Fatalf("pixel %d alpha = %d, want %d", x, px.A, want.A)
		}
	}
	light := got.NRGBAAt(got.Bounds().Min.X, got.Bounds().Min.Y)
	if light.R < 230 || light.G < 220 || light.B < 215 {
		t.Fatalf("translucent light pixel was premultiplied during quantization: %+v", light)
	}
}

func TestUnsafePalettePreservesSmallDistinctHue(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 256, 256))
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			v := uint8(70 + (x+y)%150)
			img.SetNRGBA(x, y, color.NRGBA{v, v, v, 255})
		}
	}
	for y := 100; y < 108; y++ {
		for x := 100; x < 108; x++ {
			img.SetNRGBA(x, y, color.NRGBA{180, 100, 195, 255})
		}
	}
	got := paletteQuantizeNRGBA(img, 64, false).NRGBAAt(103, 103)
	if got.B <= got.R || got.B <= got.G {
		t.Fatalf("small purple detail crossed into an unrelated hue: %+v", got)
	}
}

func TestUnsafePaletteDoesNotPosterizeSmoothGradient(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 256, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 256; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(x), uint8(x), 255})
		}
	}
	got := paletteQuantizeNRGBA(img, 64, false)
	colors := make(map[color.NRGBA]struct{})
	for x := 1; x < 255; x++ {
		colors[got.NRGBAAt(x, 16)] = struct{}{}
	}
	if len(colors) <= 64 {
		t.Fatalf("smooth gradient was reduced to palette bands: only %d colors", len(colors))
	}
}
