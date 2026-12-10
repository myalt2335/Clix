package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestAnimatedBLIXDiscordGIFs(t *testing.T) {
	for _, name := range []string{"7DFBB949-DB82-4D5A-A400-BE6AEDAC1F7A.gif", "me-at-work-i-oversee.gif"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "test", name)
			source, e := decodeGIFCanvas(path)
			if e != nil {
				t.Fatal(e)
			}
			st, _, _ := buildEncodeSettings("lossless", false, 0, 0, 12, -1, -1, false, 3, map[string]bool{}, true)
			st.blixCodec = "auto"
			out := filepath.Join(t.TempDir(), "out.blix")
			if e = encodeAnimatedGIFBLIX(path, out, st, "", 4); e != nil {
				t.Fatal(e)
			}
			packed, e := os.ReadFile(out)
			if e != nil {
				t.Fatal(e)
			}
			raw, e := decodeCLIXContainer(packed)
			if e != nil {
				t.Fatal(e)
			}
			allSame := true
			for i := 1; i < len(source.Frames); i++ {
				if !bytes.Equal(source.Frames[0].Pix, source.Frames[i].Pix) {
					allSame = false
				}
			}
			if allSame {
				if isAnimatedBLIXRaw(raw) {
					t.Fatal("static GIF should use ordinary BLIX")
				}
				return
			}
			if !isAnimatedBLIXRaw(raw) {
				t.Fatal("animated GIF did not use BLIX 3.0")
			}
			got, e := decodeAnimatedBLIX(raw)
			if e != nil {
				t.Fatal(e)
			}
			if got.LoopCount != source.LoopCount || len(got.Frames) != len(source.Frames) {
				t.Fatal("animation metadata mismatch")
			}
			for i := range source.Frames {
				if got.Delay[i] != source.Delay[i] || !bytes.Equal(got.Frames[i].Pix, source.Frames[i].Pix) {
					t.Fatalf("frame %d mismatch", i)
				}
			}
		})
	}
}
