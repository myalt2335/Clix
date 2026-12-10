package main

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapPixelRowsDoesNotCarryColorAcrossScanlines(t *testing.T) {
	pixels := []RGBA{
		{R: 100, G: 100, B: 100, A: 255}, {R: 101, G: 101, B: 101, A: 255},
		{R: 102, G: 102, B: 102, A: 255}, {R: 103, G: 103, B: 103, A: 255},
		{R: 104, G: 104, B: 104, A: 255}, {R: 105, G: 105, B: 105, A: 255},
	}

	snapPixelRows(pixels, 2, 2)

	want := []uint8{100, 100, 102, 102, 104, 104}
	for i, v := range want {
		if pixels[i].R != v || pixels[i].G != v || pixels[i].B != v {
			t.Fatalf("pixel %d = %#v, want RGB %d", i, pixels[i], v)
		}
	}
}

func TestCLIXSafeGradientDoesNotBandAcrossScanlines(t *testing.T) {
	const width, height = 8, 6
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		v := uint8(100 + 2*y)
		for x := 0; x < width; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: v, G: v, B: v, A: 255})
		}
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "gradient.png")
	encoded := filepath.Join(dir, "gradient.clix")
	decoded := filepath.Join(dir, "gradient-decoded.png")
	writeTestPNG(t, src, img)
	st, _, _ := buildEncodeSettings("safe", false, 0, 0, 12, -1, -1, false, 5, map[string]bool{}, false)
	if st.deltaSnapThreshold != 2 {
		t.Fatalf("safe delta snap threshold = %d, want 2", st.deltaSnapThreshold)
	}
	st.enableBackground = false
	if err := encodeCLIX(src, encoded, st, ""); err != nil {
		t.Fatalf("encode CLIX: %v", err)
	}
	if err := decodeCLIX(encoded, decoded); err != nil {
		t.Fatalf("decode CLIX: %v", err)
	}
	got := loadNRGBA(t, decoded)
	for y := 0; y < height; y++ {
		want := uint8(100 + 2*y)
		if px := got.NRGBAAt(0, y); px.R != want || px.G != want || px.B != want {
			t.Fatalf("row %d starts with %#v, want RGB %d", y, px, want)
		}
	}
}

func TestCLIXSafeSolidRegionDoesNotInheritEdgeColor(t *testing.T) {
	const width, height = 32, 4
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		img.SetNRGBA(0, y, color.NRGBA{R: 62, G: 62, B: 68, A: 255})
		for x := 1; x < width; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 64, G: 64, B: 70, A: 255})
		}
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "edge-solid.png")
	encoded := filepath.Join(dir, "edge-solid.clix")
	decoded := filepath.Join(dir, "edge-solid-decoded.png")
	writeTestPNG(t, src, img)
	st, _, _ := buildEncodeSettings("safe", false, 0, 0, 12, -1, -1, false, 5, map[string]bool{}, false)
	st.enableBackground = false
	if err := encodeCLIX(src, encoded, st, ""); err != nil {
		t.Fatalf("encode CLIX: %v", err)
	}
	container, err := os.ReadFile(encoded)
	if err != nil {
		t.Fatalf("read CLIX: %v", err)
	}
	raw, err := decodeCLIXContainer(container)
	if err != nil {
		t.Fatalf("unpack CLIX: %v", err)
	}
	if !bytes.Contains(raw, []byte("V")) {
		t.Fatalf("safe-mode solid rows did not use previous-row copying:\n%s", raw)
	}
	if err := decodeCLIX(encoded, decoded); err != nil {
		t.Fatalf("decode CLIX: %v", err)
	}
	assertPixEqual(t, img, loadNRGBA(t, decoded))
}

func TestCLIXExactColorRunUsesLiteralRLEWithDeltaStream(t *testing.T) {
	const width = 512
	img := image.NewNRGBA(image.Rect(0, 0, width, 1))
	for x := 0; x < 329; x++ {
		img.SetNRGBA(x, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	}
	for x := 329; x < width; x++ {
		v := uint8(64 + (x-329)%128)
		img.SetNRGBA(x, 0, color.NRGBA{R: v, G: v + 1, B: v + 2, A: 255})
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "literal-run.png")
	encoded := filepath.Join(dir, "literal-run.clix")
	decoded := filepath.Join(dir, "literal-run-decoded.png")
	writeTestPNG(t, src, img)
	st := losslessSettings(t)
	st.enableBackground = false
	if err := encodeCLIX(src, encoded, st, ""); err != nil {
		t.Fatalf("encode CLIX: %v", err)
	}
	container, err := os.ReadFile(encoded)
	if err != nil {
		t.Fatalf("read CLIX: %v", err)
	}
	raw, err := decodeCLIXContainer(container)
	if err != nil {
		t.Fatalf("unpack CLIX: %v", err)
	}
	if !bytes.Contains(raw, []byte("W*329")) {
		t.Fatalf("white run was not encoded as literal RLE:\n%s", raw)
	}
	if bytes.Contains(raw, []byte("W d888 d888")) {
		t.Fatalf("white run regressed to zero deltas:\n%s", raw)
	}
	if err := decodeCLIX(encoded, decoded); err != nil {
		t.Fatalf("decode CLIX: %v", err)
	}
	assertPixEqual(t, img, loadNRGBA(t, decoded))
}
