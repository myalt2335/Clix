package main

import (
	"bytes"
	"clix/archivecodec"
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

func testPutUvarint(b *bytes.Buffer, v uint64) {
	var x [10]byte
	n := binary.PutUvarint(x[:], v)
	b.Write(x[:n])
}
func TestDecodeAnimatedBLIX(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{1, 2, 3, 255})
	img.SetNRGBA(1, 0, color.NRGBA{4, 5, 6, 255})
	key, e := archivecodec.EncodeBinaryImage(img, "lossless", archivecodec.ImageOptions{})
	if e != nil {
		t.Fatal(e)
	}
	var raw bytes.Buffer
	raw.WriteString("BLIX 3.0\nANIM1\n")
	binary.Write(&raw, binary.LittleEndian, uint32(2))
	binary.Write(&raw, binary.LittleEndian, uint32(1))
	binary.Write(&raw, binary.LittleEndian, uint32(2))
	binary.Write(&raw, binary.LittleEndian, int32(0))
	raw.Write([]byte{0, 16, 4})
	testPutUvarint(&raw, 3)
	raw.WriteByte(blixAnimKey)
	testPutUvarint(&raw, uint64(len(key)))
	raw.Write(key)
	delta := []byte{blixBlockPatch, 0x01, 7, 8, 9, 255}
	testPutUvarint(&raw, 5)
	raw.WriteByte(blixAnimDelta)
	testPutUvarint(&raw, uint64(len(delta)))
	raw.Write(delta)
	frames, delays, loop, e := decodeAnimatedBLIXRaw(raw.Bytes())
	if e != nil {
		t.Fatal(e)
	}
	if len(frames) != 2 || delays[0] != 3 || delays[1] != 5 || loop != 0 {
		t.Fatal("metadata mismatch")
	}
	if got := color.RGBAModel.Convert(frames[1].At(0, 0)).(color.RGBA); got != (color.RGBA{7, 8, 9, 255}) {
		t.Fatalf("delta pixel=%v", got)
	}
}
