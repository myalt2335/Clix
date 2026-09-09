package main

import (
	"path/filepath"
	"testing"
)

func TestViewerDecodesAnimatedCLIXFixtures(t *testing.T) {
	for _, name := range []string{"7DFBB949-DB82-4D5A-A400-BE6AEDAC1F7A.clix", "me-at-work-i-oversee.clix"} {
		frames, fps, animated, _, err := decodeAnimatedClixFile(filepath.Join("..", "test", name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !animated || len(frames) == 0 || fps <= 0 {
			t.Fatalf("%s: animated=%v frames=%d fps=%g", name, animated, len(frames), fps)
		}
	}
}
