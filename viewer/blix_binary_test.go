package main

import (
	"bytes"
	"image"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"clix/archivecodec"
	"github.com/klauspost/compress/zstd"
)

func TestViewerBinaryBLIX(t *testing.T) {
	im := image.NewNRGBA(image.Rect(0, 0, 39, 35))
	rand.New(rand.NewSource(4)).Read(im.Pix)
	for _, opt := range []archivecodec.ImageOptions{{Green: true, Predictor: -1}, {Kind: 1, Tile: 32}, {Kind: 2}} {
		raw, err := archivecodec.EncodeBinaryImage(im, "unsafe", opt)
		if err != nil {
			t.Fatal(err)
		}
		z, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		compressed := z.EncodeAll(raw, nil)
		z.Close()
		packed, err := archivecodec.ZPAQCompress(raw, "4", "image.blix.raw")
		if err != nil {
			t.Fatal(err)
		}
		for _, data := range [][]byte{raw, compressed, packed} {
			path := filepath.Join(t.TempDir(), "image.blix")
			if err := os.WriteFile(path, data, 0644); err != nil {
				t.Fatal(err)
			}
			got, err := decodeBlixToImage(path)
			if err != nil {
				t.Fatal(err)
			}
			nrgba, ok := got.(*image.NRGBA)
			if !ok || !bytes.Equal(nrgba.Pix, im.Pix) {
				t.Fatal("binary viewer image or metadata differs")
			}
		}
	}
}
