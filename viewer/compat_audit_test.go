package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func samePixels(a, b image.Image) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			if a.At(x, y) != b.At(x, y) {
				ar, ag, ab, aa := a.At(x, y).RGBA()
				br, bg, bb, ba := b.At(x, y).RGBA()
				if ar != br || ag != bg || ab != bb || aa != ba {
					return false
				}
			}
		}
	}
	return true
}

func TestVersionCorpus(t *testing.T) {
	dir := os.Getenv("CLIX_COMPAT_CORPUS")
	if dir == "" {
		t.Skip("CLIX_COMPAT_CORPUS is not set")
	}
	files, err := filepath.Glob(filepath.Join(dir, "v*.*lix"))
	if err != nil {
		t.Fatal(err)
	}
	for _, encoded := range files {
		name := strings.TrimSuffix(filepath.Base(encoded), filepath.Ext(encoded))
		t.Run(name, func(t *testing.T) {
			f, err := os.Open(filepath.Join(dir, name+".png"))
			if err != nil {
				t.Fatal(err)
			}
			want, err := png.Decode(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			var got image.Image
			if strings.EqualFold(filepath.Ext(encoded), ".blix") {
				got, err = decodeBlixToImage(encoded)
			} else {
				got, _, _, err = decodeClixToImage(encoded)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !samePixels(got, want) {
				t.Fatal("decoded pixels differ from encoder input")
			}
		})
	}
}

func TestDecodeCLIX17NamedLiterals(t *testing.T) {
	raw := []byte("CLIX 1.7\nWIDTH=3\nHEIGHT=2\nORDER=STREAM_GLOBAL\nENCODING=RLE+SEQ\nMODE=safe\n\nR134G144B170A255 S*1 (R1G2B3A4 R5G6B7A8)*2\n")
	var packed bytes.Buffer
	enc, err := zstd.NewWriter(&packed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = enc.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err = enc.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legacy.clix")
	if err = os.WriteFile(path, packed.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	got, _, meta, err := decodeClixToImage(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.version != "1.7" {
		t.Fatalf("version: got %q want %q", meta.version, "1.7")
	}
	want := []color.RGBA{{134, 144, 170, 255}, {134, 144, 170, 255}, {1, 2, 3, 4}, {5, 6, 7, 8}, {1, 2, 3, 4}, {5, 6, 7, 8}}
	for i, px := range want {
		x, y := i%3, i/3
		if actual := color.RGBAModel.Convert(got.At(x, y)).(color.RGBA); actual != px {
			t.Fatalf("pixel %d: got %#v want %#v", i, actual, px)
		}
	}
}

func TestDecodeCLIX22UndelimitedTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "2.2.clix")
	raw := []byte("CLIX 2.2\nWIDTH=3\nHEIGHT=1\n\nB1020304S*1122334FF\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, _, meta, err := decodeClixToImage(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta.version != "2.2" {
		t.Fatalf("version: got %q want %q", meta.version, "2.2")
	}
	want := []color.RGBA{{177, 2, 3, 4}, {177, 2, 3, 4}, {18, 35, 52, 255}}
	for i, px := range want {
		if actual := color.RGBAModel.Convert(got.At(i, 0)).(color.RGBA); actual != px {
			t.Fatalf("pixel %d: got %#v want %#v", i, actual, px)
		}
	}
}
