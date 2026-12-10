package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestViewerDecodesAnimatedCLIXFixtures(t *testing.T) {
	raw := "CLIX 3.0\nANIM=1\nRES=2x2\nFRAMES=2\nLOOP=0\n\nF=10,K\nP=FF0000FF,00FF00FF\ni00*2 i01*2\n\nF=10,D\nP=0000FFFF\n^3 i00\n"
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	compressed := enc.EncodeAll([]byte(raw), nil)
	enc.Close()
	tmpPath := filepath.Join(t.TempDir(), "synthetic.clix")
	if err := os.WriteFile(tmpPath, compressed, 0o644); err != nil {
		t.Fatal(err)
	}
	frames, fps, animated, _, err := decodeAnimatedClixFile(tmpPath)
	if err != nil {
		t.Fatalf("synthetic.clix: %v", err)
	}
	if !animated || len(frames) != 2 || fps <= 0 {
		t.Fatalf("synthetic.clix: animated=%v frames=%d fps=%g", animated, len(frames), fps)
	}

	for _, name := range []string{"7DFBB949-DB82-4D5A-A400-BE6AEDAC1F7A.clix", "me-at-work-i-oversee.clix"} {
		p := filepath.Join("..", "test", name)
		if _, statErr := os.Stat(p); os.IsNotExist(statErr) {
			continue
		}
		frames, fps, animated, _, err := decodeAnimatedClixFile(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !animated || len(frames) == 0 || fps <= 0 {
			t.Fatalf("%s: animated=%v frames=%d fps=%g", name, animated, len(frames), fps)
		}
	}
}
