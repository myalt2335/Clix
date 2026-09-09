package main

import (
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

func TestTokenizeRecentColorAfterPureColor(t *testing.T) {
	tokens, err := tokenizeLineStrict("W c0*3", nil)
	if err != nil {
		t.Fatalf("tokenizeLineStrict: %v", err)
	}
	want := []string{"W", "c0*3"}
	if len(tokens) != len(want) {
		t.Fatalf("tokens = %q, want %q", tokens, want)
	}
	for i := range want {
		if tokens[i] != want[i] {
			t.Fatalf("token %d = %q, want %q", i, tokens[i], want[i])
		}
	}
	expanded := expandTokens(tokens)
	wantExpanded := []string{"W", "c0", "c0", "c0"}
	if len(expanded) != len(wantExpanded) {
		t.Fatalf("expanded tokens = %q, want %q", expanded, wantExpanded)
	}
	for i := range wantExpanded {
		if expanded[i] != wantExpanded[i] {
			t.Fatalf("expanded token %d = %q, want %q", i, expanded[i], wantExpanded[i])
		}
	}
}

func TestDecodeRecentColorAfterPaletteReference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "palette-cache.clix.raw")
	raw := "CLIX 2.14\nRES=4x1\nMODE=lossless\nPAL=FF0000FF,0000FFFF\n\nk0 k1 c1 c1\n"
	if err := os.WriteFile(path, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	img, _, _, err := decodeClixToImage(path)
	if err != nil {
		t.Fatalf("decodeClixToImage: %v", err)
	}
	want := []color.RGBA{
		{R: 255, A: 255}, {B: 255, A: 255},
		{R: 255, A: 255}, {B: 255, A: 255},
	}
	for x, px := range want {
		if actual := color.RGBAModel.Convert(img.At(x, 0)).(color.RGBA); actual != px {
			t.Fatalf("pixel %d = %#v, want %#v", x, actual, px)
		}
	}
}

func TestTokenizeCompactReferenceBeforeRecentColor(t *testing.T) {
	tokens, err := tokenizeLineStrict("D3D6D9 DFRG c0", nil)
	if err != nil {
		t.Fatalf("tokenizeLineStrict: %v", err)
	}
	want := []string{"D3D6D9", "DFRG", "c0"}
	if len(tokens) != len(want) {
		t.Fatalf("tokens = %q, want %q", tokens, want)
	}
	for i := range want {
		if tokens[i] != want[i] {
			t.Fatalf("token %d = %q, want %q", i, tokens[i], want[i])
		}
	}
}

func TestDecodeLosslessRecentColorFixture(t *testing.T) {
	// from this checkout. Exercise recent colors after pure and compact tokens.
	path := filepath.Join(t.TempDir(), "recent.clix.raw")
	raw := "CLIX 2.14\nRES=7x1\nMODE=lossless\n\nW c0*3 D3D6D9 DFRGFF c0\n"
	if err := os.WriteFile(path, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := decodeClixToImage(path); err != nil {
		t.Fatalf("decodeClixToImage(%q): %v", path, err)
	}
}

func TestDecodeNoTransparencyPreviousPixelToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nt-previous-pixel.clix.raw")
	raw := "CLIX 2.14\nRES=4x2\nMODE=lossy\nNT\n\nK*4 V2; S S\n"
	if err := os.WriteFile(path, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	img, _, _, err := decodeClixToImage(path)
	if err != nil {
		t.Fatalf("decodeClixToImage: %v", err)
	}
	for y := 0; y < 2; y++ {
		for x := 0; x < 4; x++ {
			if actual := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA); actual != (color.RGBA{A: 255}) {
				t.Fatalf("pixel (%d,%d) = %#v, want opaque black", x, y, actual)
			}
		}
	}
}
