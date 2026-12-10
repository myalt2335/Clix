package main

import "C"
import "unsafe"

func nativeSADI16(a []int16, ai, as int, b []int16, bi, bs, w, h int) int {
	return int(C.vlix_sad_i16((*C.short)(unsafe.Pointer(&a[ai])), C.int(as), (*C.short)(unsafe.Pointer(&b[bi])), C.int(bs), C.int(w), C.int(h)))
}

func nativeSADBiI16(c []int16, ci, cs int, a []int16, ai, as int, b []int16, bi, bs, w, h int) int {
	return int(C.vlix_sad_bi_i16((*C.short)(unsafe.Pointer(&c[ci])), C.int(cs), (*C.short)(unsafe.Pointer(&a[ai])), C.int(as), (*C.short)(unsafe.Pointer(&b[bi])), C.int(bs), C.int(w), C.int(h)))
}

func nativeCopyBlock(dst []float64, di, ds int, src []float64, si, ss, w, h int) {
	C.vlix_copy_block_f64((*C.double)(unsafe.Pointer(&dst[di])), C.int(ds), (*C.double)(unsafe.Pointer(&src[si])), C.int(ss), C.int(w), C.int(h))
}

func nativeCopyBlockBi(dst []float64, di, ds int, a []float64, ai, as int, b []float64, bi, bs, w, h int) {
	C.vlix_copy_block_bi_f64((*C.double)(unsafe.Pointer(&dst[di])), C.int(ds), (*C.double)(unsafe.Pointer(&a[ai])), C.int(as), (*C.double)(unsafe.Pointer(&b[bi])), C.int(bs), C.int(w), C.int(h))
}

func nativeQuantDequant(coeff []float64, blocks int, q *[64]int) {
	if blocks > 0 {
		cq := quantTableToC(q)
		C.vlix_quant_dequant_many((*C.double)(unsafe.Pointer(&coeff[0])), C.int(blocks), &cq[0])
	}
}

func nativeQuant(coeff []float64, blocks int, q *[64]int) []int32 {
	out := make([]int32, blocks*64)
	if blocks > 0 {
		cq := quantTableToC(q)
		C.vlix_quant_many((*C.double)(unsafe.Pointer(&coeff[0])), C.int(blocks), &cq[0], (*C.int)(unsafe.Pointer(&out[0])))
	}
	return out
}

func quantTableToC(q *[64]int) [64]C.int {
	var out [64]C.int
	for i, value := range q {
		out[i] = C.int(value)
	}
	return out
}

func nativeALIXAnalyze(x []int32) (int, uint8, []int32, int) {
	res := make([]int32, len(x))
	if len(x) == 0 {
		return 0, 0, res, 0
	}
	var order, k, cost C.int
	C.vlix_alix_analyze((*C.int)(unsafe.Pointer(&x[0])), C.int(len(x)), (*C.int)(unsafe.Pointer(&res[0])), &order, &k, &cost)
	return int(order), uint8(k), res, int(cost)
}

func nativeBuildYCbCr(imgPix []byte, stride, w, h, sx, sy int, y, cb, cr, a []float64) {
	C.vlix_rgba_to_ycbcr((*C.uchar)(unsafe.Pointer(&imgPix[0])), C.int(stride), C.int(w), C.int(h), C.int(sx), C.int(sy), (*C.double)(unsafe.Pointer(&y[0])), (*C.double)(unsafe.Pointer(&cb[0])), (*C.double)(unsafe.Pointer(&cr[0])), (*C.double)(unsafe.Pointer(&a[0])))
}
