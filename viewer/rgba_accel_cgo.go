package main

/*
int vlix_rgba_rows(const double *, const double *, const double *, const double *,
                  unsigned char *, int, int, int, int, int, int, int);
*/
import "C"
import (
	"image"
	"unsafe"
)

func planesToRGBARowsNative(p ycbcrPlanes, img *image.RGBA, start, end int) bool {
	sx, sy := 1, 1
	if p.mode == "420" || p.mode == "422" {
		sx = 2
	}
	if p.mode == "420" {
		sy = 2
	}
	if p.w <= 0 || end <= start || len(p.y) < end*p.w || p.cw < (p.w+sx-1)/sx {
		return false
	}
	nc := ((end-1)/sy)*p.cw + (p.w+sx-1)/sx
	if len(p.cb) < nc || len(p.cr) < nc || (len(p.a) != 0 && len(p.a) < end*p.w) {
		return false
	}
	var alpha *C.double
	if len(p.a) != 0 {
		alpha = (*C.double)(unsafe.Pointer(&p.a[0]))
	}
	return C.vlix_rgba_rows((*C.double)(unsafe.Pointer(&p.y[0])), (*C.double)(unsafe.Pointer(&p.cb[0])), (*C.double)(unsafe.Pointer(&p.cr[0])), alpha,
		(*C.uchar)(unsafe.Pointer(&img.Pix[0])), C.int(p.w), C.int(p.cw), C.int(img.Stride), C.int(sx), C.int(sy), C.int(start), C.int(end)) != 0
}
