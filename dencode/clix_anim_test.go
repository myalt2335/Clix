package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestAnimatedCLIXDiscordGIFs(t *testing.T) {
	for _, name := range []string{"7DFBB949-DB82-4D5A-A400-BE6AEDAC1F7A.gif", "me-at-work-i-oversee.gif"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "test", name)
			source, err := decodeGIFCanvas(path)
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), name+".clix")
			st, _, _ := buildEncodeSettings("lossless", false, 0, 0, 12, -1, -1, false, 3, map[string]bool{}, true)
			if err := encodeAnimatedGIFCLIX(path, out, st); err != nil {
				t.Fatal(err)
			}
			packed, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := decodeCLIXContainer(packed)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(raw, []byte("CLIX 3.0\nANIM=1\n")) {
				t.Fatalf("not textual CLIX 3.0: %.32q", raw)
			}
			got, err := decodeAnimatedCLIX(raw)
			if err != nil {
				t.Fatal(err)
			}
			if got.LoopCount != source.LoopCount || len(got.Frames) != len(source.Frames) {
				t.Fatalf("metadata mismatch: got loop=%d frames=%d, want loop=%d frames=%d", got.LoopCount, len(got.Frames), source.LoopCount, len(source.Frames))
			}
			for i := range source.Frames {
				if got.Delay[i] != source.Delay[i] {
					t.Fatalf("frame %d delay=%d, want %d", i, got.Delay[i], source.Delay[i])
				}
				if !bytes.Equal(got.Frames[i].Pix, source.Frames[i].Pix) {
					t.Fatalf("frame %d RGBA mismatch", i)
				}
			}
		})
	}
}

func TestAnimatedCLIXGIFOutputPreservesDisplayedFrames(t *testing.T) {
	for _, base := range []string{"7DFBB949-DB82-4D5A-A400-BE6AEDAC1F7A", "me-at-work-i-oversee"} {
		clixPath := filepath.Join("..", "test", base+".clix")
		if _, err := os.Stat(clixPath); os.IsNotExist(err) {
			gifPath := filepath.Join("..", "test", base+".gif")
			clixPath = filepath.Join(t.TempDir(), base+".clix")
			st, _, _ := buildEncodeSettings("lossless", false, 0, 0, 12, -1, -1, false, 3, map[string]bool{}, true)
			if err := encodeAnimatedGIFCLIX(gifPath, clixPath, st); err != nil {
				t.Fatal(err)
			}
		}
		data, err := os.ReadFile(clixPath)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := decodeCLIXContainer(data)
		if err != nil {
			t.Fatal(err)
		}
		want, err := decodeAnimatedCLIX(raw)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "out.gif")
		if err := decodeAnimatedCLIXFile(clixPath, out); err != nil {
			t.Fatal(err)
		}
		got, err := decodeGIFCanvas(out)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Frames) != len(want.Frames) {
			t.Fatalf("%s: output frames=%d, want %d", base, len(got.Frames), len(want.Frames))
		}
		for i := range want.Frames {
			if got.Delay[i] != want.Delay[i] || !bytes.Equal(got.Frames[i].Pix, want.Frames[i].Pix) {
				t.Fatalf("%s: output frame %d changed", base, i)
			}
		}
	}
}
