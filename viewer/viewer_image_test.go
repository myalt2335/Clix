package main

import (
	"image"
	"testing"
)

func TestViewerImageNeedsUnmanagedTexture(t *testing.T) {
	tests := []struct {
		name   string
		bounds image.Rectangle
		want   bool
	}{
		{name: "ordinary", bounds: image.Rect(0, 0, 1920, 1080), want: false},
		{name: "largest managed", bounds: image.Rect(0, 0, 4094, 4094), want: false},
		{name: "wide", bounds: image.Rect(0, 0, 4095, 100), want: true},
		{name: "tall high resolution", bounds: image.Rect(0, 0, 11504, 16384), want: true},
		{name: "non-zero origin", bounds: image.Rect(-20, 30, 4075, 130), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := viewerImageNeedsUnmanagedTexture(tt.bounds); got != tt.want {
				t.Fatalf("viewerImageNeedsUnmanagedTexture(%v) = %v, want %v", tt.bounds, got, tt.want)
			}
		})
	}
}
