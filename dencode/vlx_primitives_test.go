package main

import (
	"image/color"
	"io"
	"testing"
)

func TestVLXYCbCrLookupMatchesStandardLibrary(t *testing.T) {
	for y := 0; y < 256; y++ {
		for cb := 0; cb < 256; cb += 7 {
			for cr := 0; cr < 256; cr += 11 {
				wantR, wantG, wantB := color.YCbCrToRGB(uint8(y), uint8(cb), uint8(cr))
				gotR, gotG, gotB := vlxYCbCrToRGB(uint8(y), uint8(cb), uint8(cr))
				if gotR != wantR || gotG != wantG || gotB != wantB {
					t.Fatalf("YCbCr(%d,%d,%d): got (%d,%d,%d), want (%d,%d,%d)", y, cb, cr, gotR, gotG, gotB, wantR, wantG, wantB)
				}
			}
		}
	}
}

func TestFastRiceRoundTrip(t *testing.T) {
	values := []int{0, 1, -1, 2, -2, 7, -7, 31, -31, 255, -255, 4096, -4096}
	for k := uint8(0); k <= 6; k++ {
		var w bitWriter
		for _, v := range values {
			writeRiceSigned(&w, v, k)
		}
		r := newBitReader(w.Bytes())
		for i, want := range values {
			got, err := readRiceSigned(r, k)
			if err != nil {
				t.Fatalf("k=%d value %d: %v", k, i, err)
			}
			if got != want {
				t.Fatalf("k=%d value %d: got %d, want %d", k, i, got, want)
			}
		}
	}
}

func BenchmarkVLXYCbCrLookup(b *testing.B) {
	for i := 0; i < b.N; i++ {
		_, _, _ = vlxYCbCrToRGB(uint8(i), uint8(i*7), uint8(i*13))
	}
}

func BenchmarkStandardYCbCr(b *testing.B) {
	for i := 0; i < b.N; i++ {
		_, _, _ = color.YCbCrToRGB(uint8(i), uint8(i*7), uint8(i*13))
	}
}

func readRiceSignedBitwise(r *bitReader, k uint8) (int, error) {
	var q uint32
	for {
		bit, err := r.ReadBit()
		if err != nil {
			return 0, err
		}
		if bit != 0 {
			break
		}
		q++
	}
	rem, err := r.ReadBits(k)
	if err != nil && err != io.EOF {
		return 0, err
	}
	u := q<<k | uint32(rem)
	return int(int32(u>>1) ^ -int32(u&1)), nil
}

func riceBenchmarkData() []byte {
	var w bitWriter
	for i := 0; i < 1024; i++ {
		writeRiceSigned(&w, (i%257)-128, 2)
	}
	return w.Bytes()
}

func BenchmarkRiceFast(b *testing.B) {
	data := riceBenchmarkData()
	b.SetBytes(1024)
	for i := 0; i < b.N; i++ {
		r := newBitReader(data)
		for j := 0; j < 1024; j++ {
			_, _ = readRiceSigned(r, 2)
		}
	}
}

func BenchmarkRiceBitwise(b *testing.B) {
	data := riceBenchmarkData()
	b.SetBytes(1024)
	for i := 0; i < b.N; i++ {
		r := newBitReader(data)
		for j := 0; j < 1024; j++ {
			_, _ = readRiceSignedBitwise(r, 2)
		}
	}
}
