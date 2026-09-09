/*
 * CUDA-tagged C backend for dencode. See vlx_accel.h.
 *
 * The GPU kernels are pre-compiled to PTX (embedded in vlx_ptx.h) and loaded at
 * runtime via the CUDA driver API, which is resolved dynamically from nvcuda.dll
 * (installed by the GPU driver). There is therefore NO build-time or runtime
 * dependency on the CUDA toolkit: building needs only the C compiler, and a
 * shipped binary needs only the NVIDIA driver (the driver JIT-compiles the PTX
 * for whatever GPU is present). When no driver is found the backend reports an
 * error and the Go side falls back to the CPU path.
 *
 * To regenerate vlx_ptx.h after changing the kernels, recompile the kernel
 * source (vlx_kernels.cu) to PTX for arch compute_75 and re-embed it.
 */
#include "vlx_accel.h"

#include <windows.h>
#include <stdarg.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>
#include <math.h>

#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
#include <immintrin.h>
#define VLX_X86_SIMD 1
#define VLX_TARGET_AVX2 __attribute__((target("avx2")))
#else
#define VLX_X86_SIMD 0
#define VLX_TARGET_AVX2
#endif

static int vlx_has_avx2(void) {
#if VLX_X86_SIMD
	__builtin_cpu_init();
	return __builtin_cpu_supports("avx2");
#else
	return 0;
#endif
}

int vlix_idct_backend_id(void) {
#if VLX_X86_SIMD
	return vlx_has_avx2() ? 2 : 1;
#else
	return 0;
#endif
}

#if VLX_X86_SIMD
VLX_TARGET_AVX2 static double dot8_avx2(const double *a, const double *b) {
	__m256d p0 = _mm256_mul_pd(_mm256_loadu_pd(a), _mm256_loadu_pd(b));
	__m256d p1 = _mm256_mul_pd(_mm256_loadu_pd(a + 4), _mm256_loadu_pd(b + 4));
	__m256d s = _mm256_add_pd(p0, p1);
	__m128d q = _mm_add_pd(_mm256_castpd256_pd128(s), _mm256_extractf128_pd(s, 1));
	q = _mm_hadd_pd(q, q);
	return _mm_cvtsd_f64(q);
}
#endif

static double dot8(const double *a, const double *b) {
#if VLX_X86_SIMD
	if (vlx_has_avx2()) return dot8_avx2(a, b);
#endif
	double s = 0.0;
	for (int i = 0; i < 8; i++) s += a[i] * b[i];
	return s;
}

void vlix_dct8x8(const double *block, const double *C, const double *S, double *out) {
	double tmp[64];
	for (int y = 0; y < 8; y++) {
		int row = y * 8;
		for (int u = 0; u < 8; u++) {
			const double *cr = &C[u * 8];
			tmp[row + u] = dot8(block + row, cr);
		}
	}
	for (int v = 0; v < 8; v++) {
		double sv = S[v];
		const double *cr = &C[v * 8];
		for (int u = 0; u < 8; u++) {
			double sum = 0.0;
			for (int y = 0; y < 8; y++) sum += tmp[y * 8 + u] * cr[y];
			out[v * 8 + u] = 0.25 * S[u] * sv * sum;
		}
	}
}

void vlix_dct8x8_many(const double *block, int blocks, const double *C, const double *S, double *out) {
	for (int b = 0; b < blocks; b++) vlix_dct8x8(block + b * 64, C, S, out + b * 64);
}

void vlix_idct8x8(const double *coeff, const double *C, const double *S, double *out) {
	double tmp[64];
	for (int v = 0; v < 8; v++)
		for (int x = 0; x < 8; x++) {
			double weight[8];
			for (int u = 0; u < 8; u++) weight[u] = S[u] * C[u * 8 + x];
			tmp[v * 8 + x] = dot8(coeff + v * 8, weight);
		}
	for (int y = 0; y < 8; y++)
		for (int x = 0; x < 8; x++) {
			double sum = 0.0;
			for (int v = 0; v < 8; v++) sum += S[v] * tmp[v * 8 + x] * C[v * 8 + y];
			out[y * 8 + x] = 0.25 * sum;
		}
}

void vlix_idct8x8_many(const double *coeff, int blocks, const double *C, const double *S, double *out) {
	for (int b = 0; b < blocks; b++) vlix_idct8x8(coeff + b * 64, C, S, out + b * 64);
}

#if VLX_X86_SIMD
VLX_TARGET_AVX2 static int sad_i16_avx2(const int16_t *a, int as, const int16_t *b, int bs, int w, int h) {
	int total = 0;
	for (int y = 0; y < h; y++, a += as, b += bs) {
		int x = 0; __m256i acc = _mm256_setzero_si256();
		for (; x + 16 <= w; x += 16) {
			__m256i va = _mm256_loadu_si256((const __m256i *)(a + x));
			__m256i vb = _mm256_loadu_si256((const __m256i *)(b + x));
			__m256i d = _mm256_abs_epi16(_mm256_sub_epi16(va, vb));
			acc = _mm256_add_epi32(acc, _mm256_madd_epi16(d, _mm256_set1_epi16(1)));
		}
		int32_t lanes[8]; _mm256_storeu_si256((__m256i *)lanes, acc);
		for (int i = 0; i < 8; i++) total += lanes[i];
		for (; x < w; x++) { int d = (int)a[x] - (int)b[x]; total += d < 0 ? -d : d; }
	}
	return total;
}
#endif

int vlix_sad_i16(const short *aa, int as, const short *bb, int bs, int w, int h) {
	const int16_t *a=(const int16_t*)aa, *b=(const int16_t*)bb;
#if VLX_X86_SIMD
	if (vlx_has_avx2()) return sad_i16_avx2(a, as, b, bs, w, h);
#endif
	int total=0; for(int y=0;y<h;y++,a+=as,b+=bs) for(int x=0;x<w;x++){int d=(int)a[x]-(int)b[x];total+=d<0?-d:d;} return total;
}

int vlix_sad_bi_i16(const short *cc,int cs,const short *aa,int as,const short *bb,int bs,int w,int h) {
	const int16_t *c=(const int16_t*)cc,*a=(const int16_t*)aa,*b=(const int16_t*)bb; int total=0;
	for(int y=0;y<h;y++,c+=cs,a+=as,b+=bs) for(int x=0;x<w;x++){int p=((int)a[x]+(int)b[x])/2;int d=(int)c[x]-p;total+=d<0?-d:d;} return total;
}

void vlix_copy_block_f64(double *d,int ds,const double *s,int ss,int w,int h){for(int y=0;y<h;y++,d+=ds,s+=ss)memcpy(d,s,(size_t)w*sizeof(double));}
void vlix_copy_block_bi_f64(double *d,int ds,const double *a,int as,const double *b,int bs,int w,int h){for(int y=0;y<h;y++,d+=ds,a+=as,b+=bs)for(int x=0;x<w;x++)d[x]=(a[x]+b[x])*0.5;}

void vlix_quant_dequant_many(double *c,int blocks,const int *q){int n=blocks*64;for(int i=0;i<n;i++){double z=c[i]/(double)q[i&63];c[i]=round(z)*(double)q[i&63];}}
void vlix_quant_many(const double *c,int blocks,const int *q,int *out){int n=blocks*64;for(int i=0;i<n;i++)out[i]=(int)round(c[i]/(double)q[i&63]);}

static uint32_t alix_zz(int32_t v){return ((uint32_t)v<<1) ^ (uint32_t)(v>>31);}
void vlix_alix_analyze(const int *samples,int n,int *residual,int *out_order,int *out_k,int *out_cost){
	int best_order=0,best_k=0,best_cost=-1;
	for(int order=0;order<=3;order++){
		uint64_t sum=0; for(int i=0;i<n;i++){int32_t x=samples[i],p=0;if(order==1&&i>=1)p=samples[i-1];else if(order==2){int32_t a=i>=1?samples[i-1]:0,b=i>=2?samples[i-2]:0;p=(int32_t)((uint32_t)a*2u-(uint32_t)b);}else if(order==3){int32_t a=i>=1?samples[i-1]:0,b=i>=2?samples[i-2]:0,c=i>=3?samples[i-3]:0;p=(int32_t)((uint32_t)a*3u-(uint32_t)b*3u+(uint32_t)c);}sum+=alix_zz((int32_t)((uint32_t)x-(uint32_t)p));}
		uint64_t mean=n?sum/(uint64_t)n:0;int k0=0;while(k0<30&&((uint64_t)1<<(k0+1))<=mean+1)k0++;int lo=k0? k0-1:0,hi=k0<30?k0+1:30;
		for(int k=lo;k<=hi;k++){int cost=0;for(int i=0;i<n;i++){int32_t x=samples[i],p=0;if(order==1&&i>=1)p=samples[i-1];else if(order==2){int32_t a=i>=1?samples[i-1]:0,b=i>=2?samples[i-2]:0;p=(int32_t)((uint32_t)a*2u-(uint32_t)b);}else if(order==3){int32_t a=i>=1?samples[i-1]:0,b=i>=2?samples[i-2]:0,c=i>=3?samples[i-3]:0;p=(int32_t)((uint32_t)a*3u-(uint32_t)b*3u+(uint32_t)c);}cost+=(int)(alix_zz((int32_t)((uint32_t)x-(uint32_t)p))>>k)+1+k;}if(best_cost<0||cost<best_cost){best_cost=cost;best_order=order;best_k=k;}}
	}
	for(int i=0;i<n;i++){int32_t x=samples[i],p=0;if(best_order==1&&i>=1)p=samples[i-1];else if(best_order==2){int32_t a=i>=1?samples[i-1]:0,b=i>=2?samples[i-2]:0;p=(int32_t)((uint32_t)a*2u-(uint32_t)b);}else if(best_order==3){int32_t a=i>=1?samples[i-1]:0,b=i>=2?samples[i-2]:0,c=i>=3?samples[i-3]:0;p=(int32_t)((uint32_t)a*3u-(uint32_t)b*3u+(uint32_t)c);}residual[i]=(int32_t)((uint32_t)x-(uint32_t)p);}
	*out_order=best_order;*out_k=best_k;*out_cost=best_cost;
}

static unsigned char clamp8(int v){return (unsigned)v>255u?(v<0?0:255):(unsigned char)v;}
void vlix_rgba_to_ycbcr(const unsigned char *p,int stride,int w,int h,int sx,int sy,double *yo,double *cbo,double *cro,double *ao){
	int cw=(w+sx-1)/sx,ch=(h+sy-1)/sy;double *cb=cbo,*cr=cro;int *cnt=(int*)calloc((size_t)cw*ch,sizeof(int));memset(cb,0,(size_t)cw*ch*sizeof(double));memset(cr,0,(size_t)cw*ch*sizeof(double));
	for(int yy=0;yy<h;yy++){const unsigned char *row=p+(size_t)yy*stride;for(int x=0;x<w;x++){int r=row[x*4],g=row[x*4+1],b=row[x*4+2];int y=(19595*r+38470*g+7471*b+(1<<15))>>16;int cbv=(-11056*r-21712*g+32768*b+(257<<15))>>16;int crv=(32768*r-27440*g-5328*b+(257<<15))>>16;int i=yy*w+x,ci=(yy/sy)*cw+x/sx;yo[i]=(double)clamp8(y);ao[i]=(double)row[x*4+3];cb[ci]+=(double)clamp8(cbv);cr[ci]+=(double)clamp8(crv);cnt[ci]++;}}
	for(int i=0;i<cw*ch;i++){cb[i]/=cnt[i];cr[i]/=cnt[i];}free(cnt);
}

#ifndef VLX_ACCEL_NO_GPU

#include "vlx_ptx.h" /* static const char *VLX_PTX */

typedef int CUresult;
typedef int CUdevice;
typedef unsigned long long CUdeviceptr;
typedef struct CUctx_st *CUcontext;
typedef struct CUmod_st *CUmodule;
typedef struct CUfunc_st *CUfunction;

#define CU_SUCCESS 0

typedef CUresult(*pfn_cuInit)(unsigned int);
typedef CUresult(*pfn_cuDeviceGet)(CUdevice *, int);
typedef CUresult(*pfn_cuDevicePrimaryCtxRetain)(CUcontext *, CUdevice);
typedef CUresult(*pfn_cuCtxSetCurrent)(CUcontext);
typedef CUresult(*pfn_cuModuleLoadDataEx)(CUmodule *, const void *, unsigned int, int *, void **);
typedef CUresult(*pfn_cuModuleGetFunction)(CUfunction *, CUmodule, const char *);
typedef CUresult(*pfn_cuMemAlloc)(CUdeviceptr *, size_t);
typedef CUresult(*pfn_cuMemFree)(CUdeviceptr);
typedef CUresult(*pfn_cuMemcpyHtoD)(CUdeviceptr, const void *, size_t);
typedef CUresult(*pfn_cuMemcpyDtoH)(void *, CUdeviceptr, size_t);
typedef CUresult(*pfn_cuLaunchKernel)(CUfunction, unsigned int, unsigned int, unsigned int,
	unsigned int, unsigned int, unsigned int, unsigned int, void *, void **, void **);
typedef CUresult(*pfn_cuCtxSynchronize)(void);
typedef CUresult(*pfn_cuGetErrorName)(CUresult, const char **);

static pfn_cuInit p_cuInit;
static pfn_cuDeviceGet p_cuDeviceGet;
static pfn_cuDevicePrimaryCtxRetain p_cuDevicePrimaryCtxRetain;
static pfn_cuCtxSetCurrent p_cuCtxSetCurrent;
static pfn_cuModuleLoadDataEx p_cuModuleLoadDataEx;
static pfn_cuModuleGetFunction p_cuModuleGetFunction;
static pfn_cuMemAlloc p_cuMemAlloc;
static pfn_cuMemFree p_cuMemFree;
static pfn_cuMemcpyHtoD p_cuMemcpyHtoD;
static pfn_cuMemcpyDtoH p_cuMemcpyDtoH;
static pfn_cuLaunchKernel p_cuLaunchKernel;
static pfn_cuCtxSynchronize p_cuCtxSynchronize;
static pfn_cuGetErrorName p_cuGetErrorName;

static int g_ready = 0;
static CUcontext g_ctx;
static CUmodule g_mod;
static CUfunction g_dct, g_idct, g_motion;
static CUdeviceptr g_dT;
static CUdeviceptr g_transform_in, g_transform_out;
static size_t g_transform_capacity;
static CUdeviceptr g_motion_cur, g_motion_prev, g_motion_next, g_motion_out;
static size_t g_motion_frame_capacity, g_motion_out_capacity;
static char g_err[1024];

static const char *vlx_errf(const char *fmt, ...) {
	va_list ap;
	va_start(ap, fmt);
	vsnprintf(g_err, sizeof(g_err), fmt, ap);
	va_end(ap);
	return g_err;
}

static const char *cu_errf(const char *where, CUresult r) {
	const char *name = NULL;
	if (p_cuGetErrorName) p_cuGetErrorName(r, &name);
	return vlx_errf("%s failed: %s (%d)", where, name ? name : "?", r);
}

static int resolve_driver(void) {
	HMODULE drv = LoadLibraryA("nvcuda.dll");
	if (!drv) return 0;
	p_cuInit = (pfn_cuInit)GetProcAddress(drv, "cuInit");
	p_cuDeviceGet = (pfn_cuDeviceGet)GetProcAddress(drv, "cuDeviceGet");
	p_cuDevicePrimaryCtxRetain = (pfn_cuDevicePrimaryCtxRetain)GetProcAddress(drv, "cuDevicePrimaryCtxRetain");
	p_cuCtxSetCurrent = (pfn_cuCtxSetCurrent)GetProcAddress(drv, "cuCtxSetCurrent");
	p_cuModuleLoadDataEx = (pfn_cuModuleLoadDataEx)GetProcAddress(drv, "cuModuleLoadDataEx");
	p_cuModuleGetFunction = (pfn_cuModuleGetFunction)GetProcAddress(drv, "cuModuleGetFunction");
	p_cuMemAlloc = (pfn_cuMemAlloc)GetProcAddress(drv, "cuMemAlloc_v2");
	p_cuMemFree = (pfn_cuMemFree)GetProcAddress(drv, "cuMemFree_v2");
	p_cuMemcpyHtoD = (pfn_cuMemcpyHtoD)GetProcAddress(drv, "cuMemcpyHtoD_v2");
	p_cuMemcpyDtoH = (pfn_cuMemcpyDtoH)GetProcAddress(drv, "cuMemcpyDtoH_v2");
	p_cuLaunchKernel = (pfn_cuLaunchKernel)GetProcAddress(drv, "cuLaunchKernel");
	p_cuCtxSynchronize = (pfn_cuCtxSynchronize)GetProcAddress(drv, "cuCtxSynchronize");
	p_cuGetErrorName = (pfn_cuGetErrorName)GetProcAddress(drv, "cuGetErrorName");
	return p_cuInit && p_cuDeviceGet && p_cuDevicePrimaryCtxRetain && p_cuCtxSetCurrent &&
		p_cuModuleLoadDataEx && p_cuModuleGetFunction && p_cuMemAlloc && p_cuMemFree &&
		p_cuMemcpyHtoD && p_cuMemcpyDtoH && p_cuLaunchKernel && p_cuCtxSynchronize;
}

const char *vlx_cuda_init_f32(const float *table64) {
	CUresult r;
	CUdevice dev;

	if (g_ready) return NULL;
	if (!resolve_driver()) return vlx_errf("could not load nvcuda.dll driver entry points");

	if ((r = p_cuInit(0)) != CU_SUCCESS) return cu_errf("cuInit", r);
	if ((r = p_cuDeviceGet(&dev, 0)) != CU_SUCCESS) return cu_errf("cuDeviceGet", r);
	if ((r = p_cuDevicePrimaryCtxRetain(&g_ctx, dev)) != CU_SUCCESS) return cu_errf("cuDevicePrimaryCtxRetain", r);
	if ((r = p_cuCtxSetCurrent(g_ctx)) != CU_SUCCESS) return cu_errf("cuCtxSetCurrent", r);

	r = p_cuModuleLoadDataEx(&g_mod, VLX_PTX, 0, NULL, NULL);
	if (r != CU_SUCCESS) return cu_errf("cuModuleLoadDataEx", r);
	if ((r = p_cuModuleGetFunction(&g_dct, g_mod, "dct_many")) != CU_SUCCESS) return cu_errf("cuModuleGetFunction(dct_many)", r);
	if ((r = p_cuModuleGetFunction(&g_idct, g_mod, "idct_many")) != CU_SUCCESS) return cu_errf("cuModuleGetFunction(idct_many)", r);
	if ((r = p_cuModuleGetFunction(&g_motion, g_mod, "motion_search")) != CU_SUCCESS) return cu_errf("cuModuleGetFunction(motion_search)", r);

	if ((r = p_cuMemAlloc(&g_dT, 64 * sizeof(float))) != CU_SUCCESS) return cu_errf("cuMemAlloc(table)", r);
	if ((r = p_cuMemcpyHtoD(g_dT, table64, 64 * sizeof(float))) != CU_SUCCESS) return cu_errf("cuMemcpyHtoD(table)", r);

	g_ready = 1;
	return NULL;
}

static const char *run_transform(CUfunction fn, const float *in, int n, float *out) {
	CUresult r;
	void *args[4];
	size_t bytes;

	if (!g_ready) return vlx_errf("cuda backend not initialized");
	if (n <= 0) return NULL;
	bytes = (size_t)n * 64 * sizeof(float);
	p_cuCtxSetCurrent(g_ctx);
	if (bytes > g_transform_capacity) {
		CUdeviceptr new_in = 0, new_out = 0;
		if ((r = p_cuMemAlloc(&new_in, bytes)) != CU_SUCCESS) return cu_errf("cuMemAlloc(in)", r);
		if ((r = p_cuMemAlloc(&new_out, bytes)) != CU_SUCCESS) {
			p_cuMemFree(new_in);
			return cu_errf("cuMemAlloc(out)", r);
		}
		if (g_transform_in) p_cuMemFree(g_transform_in);
		if (g_transform_out) p_cuMemFree(g_transform_out);
		g_transform_in = new_in;
		g_transform_out = new_out;
		g_transform_capacity = bytes;
	}
	if ((r = p_cuMemcpyHtoD(g_transform_in, in, bytes)) != CU_SUCCESS) return cu_errf("cuMemcpyHtoD(transform)", r);
	args[0] = &g_transform_in;
	args[1] = &n;
	args[2] = &g_dT;
	args[3] = &g_transform_out;
	if ((r = p_cuLaunchKernel(fn, (unsigned)n, 1, 1, 64, 1, 1, 0, NULL, args, NULL)) != CU_SUCCESS) return cu_errf("transform launch", r);
	
	r = p_cuMemcpyDtoH(out, g_transform_out, bytes);
	return (r != CU_SUCCESS) ? cu_errf("transform launch", r) : NULL;
}

const char *vlx_cuda_dct_many_f32(const float *in, int n, float *out) {
	return run_transform(g_dct, in, n, out);
}

const char *vlx_cuda_idct_many_f32(const float *in, int n, float *out) {
	return run_transform(g_idct, in, n, out);
}

#include "cuda_transform_host.h"


const char *vlx_cuda_motion_search_f32(const float *cur, const float *prev, const float *next,
	int width, int height, int blockDim, int searchRadius, int motionThreshold,
	int planType, int total, vlx_motion_mv *out) {
	CUresult r = CU_SUCCESS;
	CUdeviceptr d_cur = 0, d_prev = 0, d_next = 0, d_out = 0;
	size_t frame, outBytes;
	void *args[11];

	if (!g_ready) return vlx_errf("cuda backend not initialized");
	if (total <= 0) return NULL;
	frame = (size_t)width * (size_t)height * sizeof(float);
	outBytes = (size_t)total * 5 * sizeof(int);
	p_cuCtxSetCurrent(g_ctx);

	if (frame > g_motion_frame_capacity) {
		CUdeviceptr new_cur = 0, new_prev = 0, new_next = 0;
		if ((r = p_cuMemAlloc(&new_cur, frame)) != CU_SUCCESS) return cu_errf("cuMemAlloc(cur)", r);
		if ((r = p_cuMemAlloc(&new_prev, frame)) != CU_SUCCESS) { p_cuMemFree(new_cur); return cu_errf("cuMemAlloc(prev)", r); }
		if ((r = p_cuMemAlloc(&new_next, frame)) != CU_SUCCESS) { p_cuMemFree(new_cur); p_cuMemFree(new_prev); return cu_errf("cuMemAlloc(next)", r); }
		if (g_motion_cur) p_cuMemFree(g_motion_cur);
		if (g_motion_prev) p_cuMemFree(g_motion_prev);
		if (g_motion_next) p_cuMemFree(g_motion_next);
		g_motion_cur = new_cur; g_motion_prev = new_prev; g_motion_next = new_next;
		g_motion_frame_capacity = frame;
	}
	if (outBytes > g_motion_out_capacity) {
		CUdeviceptr new_out = 0;
		if ((r = p_cuMemAlloc(&new_out, outBytes)) != CU_SUCCESS) return cu_errf("cuMemAlloc(motion out)", r);
		if (g_motion_out) p_cuMemFree(g_motion_out);
		g_motion_out = new_out;
		g_motion_out_capacity = outBytes;
	}
	d_cur = g_motion_cur;
	d_out = g_motion_out;
	if ((r = p_cuMemcpyHtoD(d_cur, cur, frame)) != CU_SUCCESS) return cu_errf("cuMemcpyHtoD(cur)", r);
	if (prev) {
		d_prev = g_motion_prev;
		if ((r = p_cuMemcpyHtoD(d_prev, prev, frame)) != CU_SUCCESS) return cu_errf("cuMemcpyHtoD(prev)", r);
	}
	if (next) {
		d_next = g_motion_next;
		if ((r = p_cuMemcpyHtoD(d_next, next, frame)) != CU_SUCCESS) return cu_errf("cuMemcpyHtoD(next)", r);
	}

	args[0] = &d_cur;
	args[1] = &d_prev;
	args[2] = &d_next;
	args[3] = &width;
	args[4] = &height;
	args[5] = &blockDim;
	args[6] = &searchRadius;
	args[7] = &motionThreshold;
	args[8] = &planType;
	args[9] = &total;
	args[10] = &d_out;
	{
		unsigned threads = 256;
		unsigned grid = (unsigned)((total + (int)threads - 1) / (int)threads);
		if ((r = p_cuLaunchKernel(g_motion, grid, 1, 1, threads, 1, 1, 0, NULL, args, NULL)) != CU_SUCCESS) return cu_errf("motion launch", r);
	}
	if ((r = p_cuCtxSynchronize()) != CU_SUCCESS) return cu_errf("motion synchronize", r);
	r = p_cuMemcpyDtoH(out, d_out, outBytes);
	return (r != CU_SUCCESS) ? cu_errf("motion launch", r) : NULL;
}

#endif
