package main

/*
int vlix_scatter_dct(const void *, int, double *, int, int, int, int, int, int, int, int);
*/
import "C"
import "unsafe"

func scatterDCTNativeRaw(blocks unsafe.Pointer, f32 bool, out []float64, w, h, firstBlock, start, end int, center, clamp, add bool) bool {
	flag := func(v bool) C.int {
		if v {
			return 1
		}
		return 0
	}
	return C.vlix_scatter_dct(blocks, flag(f32), (*C.double)(unsafe.Pointer(&out[0])), C.int(w), C.int(h), C.int(firstBlock), C.int(start), C.int(end), flag(center), flag(clamp), flag(add)) != 0
}
