package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func writeTestPNG(t *testing.T, path string, img *image.NRGBA) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create png: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
}

func loadNRGBA(t *testing.T, path string) *image.NRGBA {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open png: %v", err)
	}
	defer f.Close()
	im, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode png: %v", err)
	}
	return imageToNRGBA(im)
}

func assertPixEqual(t *testing.T, a, b *image.NRGBA) {
	t.Helper()
	if a.Bounds() != b.Bounds() {
		t.Fatalf("bounds differ: %v vs %v", a.Bounds(), b.Bounds())
	}
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			t.Fatalf("pixel byte %d differs: %d vs %d", i, a.Pix[i], b.Pix[i])
		}
	}
}

func alphaTestImage() *image.NRGBA {
	const W, H = 20, 12
	img := image.NewNRGBA(image.Rect(0, 0, W, H))
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 200, G: 100, B: 50, A: uint8((x*13 + y*7) % 256)})
		}
	}
	return img
}

func opaqueTestImage() *image.NRGBA {
	const W, H = 24, 16
	img := image.NewNRGBA(image.Rect(0, 0, W, H))
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 7), G: uint8(y * 9), B: uint8(x + y), A: 255})
		}
	}
	return img
}

func losslessSettings(t *testing.T) encodeSettings {
	t.Helper()
	st, _, _ := buildEncodeSettings("lossless", false, 0, 0, 12.0, -1, -1, false, 22, map[string]bool{}, false)
	return st
}

func TestCLIXLosslessRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]*image.NRGBA{
		"alpha":  alphaTestImage(),
		"opaque": opaqueTestImage(),
	}
	for name, img := range cases {
		t.Run(name, func(t *testing.T) {
			src := filepath.Join(dir, name+".png")
			writeTestPNG(t, src, img)
			clixPath := filepath.Join(dir, name+".clix")
			if err := encodeCLIX(src, clixPath, losslessSettings(t), ""); err != nil {
				t.Fatalf("encodeCLIX: %v", err)
			}
			outPath := filepath.Join(dir, name+"_out.png")
			if err := decodeCLIX(clixPath, outPath); err != nil {
				t.Fatalf("decodeCLIX: %v", err)
			}
			assertPixEqual(t, img, loadNRGBA(t, outPath))
		})
	}
}

func TestCLIXPreviousRowCopyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 32, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 32; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 7), G: uint8(x * 3), B: uint8(x * 5), A: 255})
		}
	}
	src := filepath.Join(dir, "rows.png")
	writeTestPNG(t, src, img)
	out := filepath.Join(dir, "rows.clix")
	st := losslessSettings(t)
	st.enableSequenceRLE = false
	if err := encodeCLIX(src, out, st, ""); err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(encoded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("empty CLIX stream")
	}
	if end, ok := scanCLIXRowCopy("V352;", 0); !ok || end != 5 {
		t.Fatalf("previous-row token scanner returned end=%d, ok=%v", end, ok)
	}
	decoded := filepath.Join(dir, "decoded.png")
	if err := decodeCLIX(out, decoded); err != nil {
		t.Fatal(err)
	}
	assertPixEqual(t, img, loadNRGBA(t, decoded))
}

func TestCLIXOmitsOpaqueAlpha(t *testing.T) {
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 0x12, G: 0x34, B: 0x56, A: 0xFF})
	img.SetNRGBA(1, 0, color.NRGBA{R: 0x12, G: 0x34, B: 0x56, A: 0x80})
	src := filepath.Join(dir, "alpha-width.png")
	writeTestPNG(t, src, img)
	out := filepath.Join(dir, "alpha-width.clix")
	if err := encodeCLIX(src, out, losslessSettings(t), ""); err != nil {
		t.Fatalf("encodeCLIX: %v", err)
	}
	encoded, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(encoded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("123456")) {
		t.Fatalf("expected opaque RGB without an alpha channel, got:\n%s", raw)
	}
	if !bytes.Contains(raw, []byte("12345680")) {
		t.Fatalf("expected transparent RGBA to retain its alpha channel, got:\n%s", raw)
	}
}

func TestCLIXNoTransparencyCompactStream(t *testing.T) {
	dir := t.TempDir()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 0xAB, G: 0xAB, B: 0xAB, A: 0xFF})
	img.SetNRGBA(1, 0, color.NRGBA{R: 0x12, G: 0x34, B: 0x34, A: 0x80})
	img.SetNRGBA(2, 0, color.NRGBA{R: 0xFF, G: 0x80, B: 0x40, A: 0x00})
	img.SetNRGBA(3, 0, color.NRGBA{B: 0xFF, A: 0xFF})
	src := filepath.Join(dir, "nt.png")
	writeTestPNG(t, src, img)
	st := losslessSettings(t)
	st.noTransparency = true
	st.enableBackground = false
	st.enableTokenRLE = false
	st.enableSequenceRLE = false
	out := filepath.Join(dir, "nt.clix")
	if err := encodeCLIX(src, out, st, ""); err != nil {
		t.Fatalf("encodeCLIX: %v", err)
	}
	encoded, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(encoded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("CLIX 2.14\n")) || !bytes.Contains(raw, []byte("\nNT\n")) {
		t.Fatalf("missing CLIX 2.14 NT headers:\n%s", raw)
	}
	if !bytes.Contains(raw, []byte("ABRR091AGKU\n")) {
		t.Fatalf("expected delimiter-free compact RGB stream, got:\n%s", raw)
	}
	decodedPath := filepath.Join(dir, "nt-decoded.png")
	if err := decodeCLIX(out, decodedPath); err != nil {
		t.Fatalf("decodeCLIX: %v", err)
	}
	want := image.NewNRGBA(image.Rect(0, 0, 4, 1))
	want.SetNRGBA(0, 0, color.NRGBA{R: 0xAB, G: 0xAB, B: 0xAB, A: 0xFF})
	want.SetNRGBA(1, 0, color.NRGBA{R: 0x09, G: 0x1A, B: 0x1A, A: 0xFF})
	want.SetNRGBA(2, 0, color.NRGBA{A: 0xFF})
	want.SetNRGBA(3, 0, color.NRGBA{B: 0xFF, A: 0xFF})
	assertPixEqual(t, want, loadNRGBA(t, decodedPath))
}

func manyColorImage() *image.NRGBA {
	const W, H = 32, 24
	img := image.NewNRGBA(image.Rect(0, 0, W, H))
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			c := (y*W + x) / 5
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(c * 7), G: uint8(c * 13), B: uint8(c*29 + 3), A: 255})
		}
	}
	return img
}

func TestCLIXManyMacrosRoundTrip(t *testing.T) {
	dir := t.TempDir()
	img := manyColorImage()
	src := filepath.Join(dir, "many.png")
	writeTestPNG(t, src, img)
	clixPath := filepath.Join(dir, "many.clix")
	if err := encodeCLIX(src, clixPath, losslessSettings(t), ""); err != nil {
		t.Fatalf("encodeCLIX: %v", err)
	}
	outPath := filepath.Join(dir, "many_out.png")
	if err := decodeCLIX(clixPath, outPath); err != nil {
		t.Fatalf("decodeCLIX: %v", err)
	}
	assertPixEqual(t, img, loadNRGBA(t, outPath))
}

func TestBLIXLosslessRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]*image.NRGBA{
		"alpha":  alphaTestImage(),
		"opaque": opaqueTestImage(),
	}
	for name, img := range cases {
		t.Run(name, func(t *testing.T) {
			src := filepath.Join(dir, name+".png")
			writeTestPNG(t, src, img)
			blixPath := filepath.Join(dir, name+".blix")
			if err := encodeBLIX(src, blixPath, losslessSettings(t), ""); err != nil {
				t.Fatalf("encodeBLIX: %v", err)
			}
			outPath := filepath.Join(dir, name+"_out.png")
			if err := decodeBLIX(blixPath, outPath); err != nil {
				t.Fatalf("decodeBLIX: %v", err)
			}
			assertPixEqual(t, img, loadNRGBA(t, outPath))
		})
	}
}
