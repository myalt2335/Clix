package main

import "testing"

func TestRetainNewestVLIX2Refs(t *testing.T) {
	refs := map[int]ycbcrPlanes{
		0:  {},
		3:  {},
		6:  {},
		9:  {},
		12: {},
	}
	retainNewestVLIX2Refs(refs, 2)
	if len(refs) != 2 {
		t.Fatalf("retained %d references, want 2", len(refs))
	}
	if _, ok := refs[9]; !ok {
		t.Fatal("reference 9 was evicted")
	}
	if _, ok := refs[12]; !ok {
		t.Fatal("reference 12 was evicted")
	}
}
