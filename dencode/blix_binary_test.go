package main

import (
	"image"
	"os"
	"path/filepath"
	"testing"
)

func TestDoubleUnsafeDefaults(t *testing.T) {
	st, preset, _ := buildEncodeSettings("double-unsafe", false, 0, 0, 12, -1, -1, false, 22, map[string]bool{}, false)
	if preset != "double-unsafe" || st.roundStep != 16 || st.deltaSnapThreshold != 12 || st.paletteSize != 16 || st.blockSize != 4 || st.blockVarThreshold != 20000 {
		t.Fatalf("unexpected double-unsafe settings: preset=%q settings=%+v", preset, st)
	}
}

func TestUnsafeDefaultsUseQualityPaletteQuantization(t *testing.T) {
	st, preset, _ := buildEncodeSettings("unsafe", false, 0, 0, 12, -1, -1, false, 22, map[string]bool{}, false)
	if preset != "unsafe" || st.roundStep != 3 || st.deltaSnapThreshold != 3 || st.paletteSize != 64 || st.blockSize != 2 || st.blockVarThreshold != 12 {
		t.Fatalf("unexpected unsafe settings: preset=%q settings=%+v", preset, st)
	}
}

func TestBLIXBinarySnappingAndCompositing(t *testing.T) {
	for _, composite := range []bool{false, true} {
		dir := t.TempDir()
		im := image.NewNRGBA(image.Rect(0, 0, 31, 7))
		for i := 0; i < len(im.Pix)/4; i++ {
			im.Pix[i*4] = byte(i % 31)
			im.Pix[i*4+1] = byte(i%31 + 3)
			im.Pix[i*4+2] = byte(i%31 + 8)
			im.Pix[i*4+3] = byte(i%31 + 200)
		}
		src := filepath.Join(dir, "source.png")
		writeTestPNG(t, src, im)
		st, _, _ := buildEncodeSettings("safe", false, 0, 0, 12, -1, -1, false, 3, map[string]bool{}, false)
		st.enableBackground = false
		st.noTransparency = composite
		legacy := filepath.Join(dir, "legacy.clix")
		if err := encodeCLIXLegacy(src, legacy, st, ""); err != nil {
			t.Fatal(err)
		}
		ref := filepath.Join(dir, "ref.png")
		if err := decodeCLIX(legacy, ref); err != nil {
			t.Fatal(err)
		}
		for _, codec := range []string{"residual", "palette", "dictionary"} {
			st.blixCodec = codec
			out := filepath.Join(dir, codec+".blix")
			if err := encodeBLIX(src, out, st, ""); err != nil {
				t.Fatal(err)
			}
			png := out + ".png"
			if err := decodeBLIX(out, png); err != nil {
				t.Fatal(err)
			}
			assertPixEqual(t, loadNRGBA(t, ref), loadNRGBA(t, png))
		}
	}
}

func TestBLIXBinaryPresets(t *testing.T) {
	for _, preset := range []string{"lossless", "safe", "unsafe", "double-unsafe", "experimental"} {
		for _, codec := range []string{"residual", "palette", "dictionary", "auto"} {
			t.Run(preset+"/"+codec, func(t *testing.T) {
				dir := t.TempDir()
				src := filepath.Join(dir, "source.png")
				writeTestPNG(t, src, alphaTestImage())
				st, _, _ := buildEncodeSettings(preset, false, 0, 0, 12, -1, -1, false, 3, map[string]bool{}, false)
				st.enableBackground = false
				legacy := filepath.Join(dir, "legacy.clix")
				if err := encodeCLIXLegacy(src, legacy, st, ""); err != nil {
					t.Fatal(err)
				}
				ref := filepath.Join(dir, "ref.png")
				if err := decodeCLIX(legacy, ref); err != nil {
					t.Fatal(err)
				}
				st.blixCodec = codec
				out := filepath.Join(dir, "binary.blix")
				if err := encodeBLIX(src, out, st, ""); err != nil {
					t.Fatal(err)
				}
				decoded := filepath.Join(dir, "decoded.png")
				if err := decodeBLIX(out, decoded); err != nil {
					t.Fatal(err)
				}
				assertPixEqual(t, loadNRGBA(t, ref), loadNRGBA(t, decoded))
				if codec == "auto" {
					baseline := filepath.Join(dir, "old.blix")
					if err := encodeBLIXLegacy(src, baseline, st, ""); err != nil {
						t.Fatal(err)
					}
					a, _ := os.Stat(baseline)
					b, _ := os.Stat(out)
					if b.Size() > a.Size() {
						t.Fatal("auto exceeded legacy size")
					}
				}
			})
		}
	}
}

func TestBLIXBinaryZPAQ(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.png")
	writeTestPNG(t, src, alphaTestImage())
	st := losslessSettings(t)
	st.zpaqMethod = "4"
	for _, codec := range []string{"residual", "auto", "legacy"} {
		st.blixCodec = codec
		out := filepath.Join(dir, codec+".blix")
		if err := encodeBLIX(src, out, st, ""); err != nil {
			t.Fatal(err)
		}
		decoded := filepath.Join(dir, codec+".png")
		if err := decodeBLIX(out, decoded); err != nil {
			t.Fatal(err)
		}
		assertPixEqual(t, alphaTestImage(), loadNRGBA(t, decoded))
	}
}
