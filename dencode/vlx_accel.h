#ifndef VLX_ACCEL_H
#define VLX_ACCEL_H

#ifdef __cplusplus
extern "C" {
#endif

typedef struct vlx_motion_mv {
	int mode;
	int dx1, dy1;
	int dx2, dy2;
} vlx_motion_mv;

int  vlix_idct_backend_id(void);
void vlix_idct8x8(const double *coeff, const double *dctCos, const double *dctScale, double *out);
void vlix_idct8x8_many(const double *coeff, int blocks, const double *dctCos, const double *dctScale, double *out);
void vlix_dct8x8(const double *block, const double *dctCos, const double *dctScale, double *out);
void vlix_dct8x8_many(const double *block, int blocks, const double *dctCos, const double *dctScale, double *out);
int vlix_sad_i16(const short *a, int astride, const short *b, int bstride, int w, int h);
int vlix_sad_bi_i16(const short *cur, int cstride, const short *a, int astride,
	const short *b, int bstride, int w, int h);
void vlix_copy_block_f64(double *dst, int dstride, const double *src, int sstride, int w, int h);
void vlix_copy_block_bi_f64(double *dst, int dstride, const double *a, int astride,
	const double *b, int bstride, int w, int h);
void vlix_quant_dequant_many(double *coeff, int blocks, const int *qtable);
void vlix_quant_many(const double *coeff, int blocks, const int *qtable, int *out);
void vlix_alix_analyze(const int *samples, int n, int *residual, int *order, int *rice_k, int *cost);
void vlix_rgba_to_ycbcr(const unsigned char *rgba, int stride, int w, int h, int sub_x, int sub_y,
	double *y, double *cb, double *cr, double *alpha);

const char *vlx_cuda_dct_many_f64(const double *in, int n, double *out);
const char *vlx_cuda_idct_many_f64(const double *in, int n, double *out);

const char *vlx_cuda_init_f32(const float *table64);
const char *vlx_cuda_dct_many_f32(const float *in, int n, float *out);
const char *vlx_cuda_idct_many_f32(const float *in, int n, float *out);
const char *vlx_cuda_motion_search_f32(const float *cur, const float *prev, const float *next,
	int width, int height, int blockDim, int searchRadius, int motionThreshold,
	int planType, int total, vlx_motion_mv *out);

#ifdef __cplusplus
}
#endif

#endif
