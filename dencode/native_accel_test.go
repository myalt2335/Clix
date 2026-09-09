package main

import "testing"

func TestNativeQuantUsesEveryQuantTableEntry(t *testing.T) {
	var q [64]int
	coeff := make([]float64, 64)
	for i := range q {
		q[i] = i + 1
		want := 2
		if i%2 != 0 {
			want = -2
		}
		coeff[i] = float64(want)*float64(q[i]) + float64(want)/10
	}

	got := nativeQuant(coeff, 1, &q)
	for i, value := range got {
		want := int32(2)
		if i%2 != 0 {
			want = -2
		}
		if value != want {
			t.Fatalf("coefficient %d: got %d, want %d (quantizer %d)", i, value, want, q[i])
		}
	}
}
