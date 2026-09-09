#include "vlx_accel.h"

#include <windows.h>
#include <stdarg.h>
#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>
#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
#include <immintrin.h>
#define VLX_SIMD 1
#define VLX_AVX2 __attribute__((target("avx2")))
#else
#define VLX_SIMD 0
#define VLX_AVX2
#endif

static int has_avx2(void) {
#if VLX_SIMD
	__builtin_cpu_init(); return __builtin_cpu_supports("avx2");
#else
	return 0;
#endif
}
#if VLX_SIMD
VLX_AVX2 static double dot8_avx2(const double *a,const double *b){__m256d x=_mm256_mul_pd(_mm256_loadu_pd(a),_mm256_loadu_pd(b));__m256d y=_mm256_mul_pd(_mm256_loadu_pd(a+4),_mm256_loadu_pd(b+4));__m256d s=_mm256_add_pd(x,y);__m128d q=_mm_add_pd(_mm256_castpd256_pd128(s),_mm256_extractf128_pd(s,1));q=_mm_hadd_pd(q,q);return _mm_cvtsd_f64(q);}
#endif
static double dot8(const double*a,const double*b){
#if VLX_SIMD
	if(has_avx2())return dot8_avx2(a,b);
#endif
	double s=0;for(int i=0;i<8;i++)s+=a[i]*b[i];return s;
}
int vlix_idct_backend_id(void) {
#if VLX_SIMD
	return has_avx2()?2:1;
#else
	return 0;
#endif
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

#if VLX_SIMD

VLX_AVX2 static void idct_many_avx2(const double *coeff, int blocks,
                                  const double *C, const double *S, double *out) {
	double weights[64];
	for (int x = 0; x < 8; x++)
		for (int u = 0; u < 8; u++) weights[x * 8 + u] = S[u] * C[u * 8 + x];
	for (int b = 0; b < blocks; b++, coeff += 64, out += 64) {
		int nonzero = 0;
		for (int i = 0; i < 64; i++) nonzero |= coeff[i] != 0.0;
		if (!nonzero) {
			for (int i = 0; i < 64; i++) out[i] = 0.0;
			continue;
		}
		double tmp[64];
		for (int v = 0; v < 8; v++)
			for (int x = 0; x < 8; x++)
				tmp[v * 8 + x] = dot8_avx2(coeff + v * 8, weights + x * 8);
		for (int y = 0; y < 8; y++) {
			__m256d lo = _mm256_setzero_pd(), hi = _mm256_setzero_pd();
			for (int v = 0; v < 8; v++) {
				__m256d scale = _mm256_set1_pd(S[v]);
				__m256d cosine = _mm256_set1_pd(C[v * 8 + y]);
				lo = _mm256_add_pd(lo, _mm256_mul_pd(_mm256_mul_pd(scale, _mm256_loadu_pd(tmp + v * 8)), cosine));
				hi = _mm256_add_pd(hi, _mm256_mul_pd(_mm256_mul_pd(scale, _mm256_loadu_pd(tmp + v * 8 + 4)), cosine));
			}
			_mm256_storeu_pd(out + y * 8, _mm256_mul_pd(lo, _mm256_set1_pd(0.25)));
			_mm256_storeu_pd(out + y * 8 + 4, _mm256_mul_pd(hi, _mm256_set1_pd(0.25)));
		}
	}
}
#endif

void vlix_idct8x8_many(const double *coeff, int blocks, const double *C, const double *S, double *out) {
#if VLX_SIMD
	if (has_avx2()) {
		idct_many_avx2(coeff, blocks, C, S, out);
		return;
	}
#endif
	for (int b = 0; b < blocks; b++) vlix_idct8x8(coeff + b * 64, C, S, out + b * 64);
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
static CUfunction g_dct, g_idct;
static CUdeviceptr g_dT;
static CUdeviceptr g_transform_in, g_transform_out;
static size_t g_transform_capacity;
static char g_err[1024];
static int g_timing;
static double g_upload_ms, g_kernel_ms, g_download_ms;
static unsigned g_timing_calls;
static double cuda_clock_ms(void) {
	LARGE_INTEGER count, freq;
	QueryPerformanceCounter(&count); QueryPerformanceFrequency(&freq);
	return (double)count.QuadPart * 1000.0 / (double)freq.QuadPart;
}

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
	g_timing = getenv("CLIX_CUDA_TIMINGS") != NULL;
	if (!resolve_driver()) return vlx_errf("could not load nvcuda.dll driver entry points");

	if ((r = p_cuInit(0)) != CU_SUCCESS) return cu_errf("cuInit", r);
	if ((r = p_cuDeviceGet(&dev, 0)) != CU_SUCCESS) return cu_errf("cuDeviceGet", r);
	if ((r = p_cuDevicePrimaryCtxRetain(&g_ctx, dev)) != CU_SUCCESS) return cu_errf("cuDevicePrimaryCtxRetain", r);
	if ((r = p_cuCtxSetCurrent(g_ctx)) != CU_SUCCESS) return cu_errf("cuCtxSetCurrent", r);

	r = p_cuModuleLoadDataEx(&g_mod, VLX_PTX, 0, NULL, NULL);
	if (r != CU_SUCCESS) return cu_errf("cuModuleLoadDataEx", r);
	if ((r = p_cuModuleGetFunction(&g_dct, g_mod, "dct_many")) != CU_SUCCESS) return cu_errf("cuModuleGetFunction(dct_many)", r);
	if ((r = p_cuModuleGetFunction(&g_idct, g_mod, "idct_many")) != CU_SUCCESS) return cu_errf("cuModuleGetFunction(idct_many)", r);

	if ((r = p_cuMemAlloc(&g_dT, 64 * sizeof(float))) != CU_SUCCESS) return cu_errf("cuMemAlloc(table)", r);
	if ((r = p_cuMemcpyHtoD(g_dT, table64, 64 * sizeof(float))) != CU_SUCCESS) return cu_errf("cuMemcpyHtoD(table)", r);

	g_ready = 1;
	return NULL;
}

static const char *run_transform(CUfunction fn, const float *in, int n, float *out) {
	CUresult r;
	void *args[4];
	size_t bytes;
	double stamp = 0;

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
	if (g_timing) stamp = cuda_clock_ms();
	if ((r = p_cuMemcpyHtoD(g_transform_in, in, bytes)) != CU_SUCCESS) return cu_errf("cuMemcpyHtoD(transform)", r);
	if (g_timing) { double now = cuda_clock_ms(); g_upload_ms += now-stamp; stamp=now; }
	args[0] = &g_transform_in;
	args[1] = &n;
	args[2] = &g_dT;
	args[3] = &g_transform_out;
	if ((r = p_cuLaunchKernel(fn, (unsigned)n, 1, 1, 64, 1, 1, 0, NULL, args, NULL)) != CU_SUCCESS) return cu_errf("transform launch", r);
	if (g_timing && (r = p_cuCtxSynchronize()) != CU_SUCCESS) return cu_errf("transform synchronize", r);
	if (g_timing) { double now = cuda_clock_ms(); g_kernel_ms += now-stamp; stamp=now; }
	r = p_cuMemcpyDtoH(out, g_transform_out, bytes);
	if (g_timing) {
		g_download_ms += cuda_clock_ms()-stamp;
		if (++g_timing_calls % 1000 == 0)
			fprintf(stderr, "[CUDA timings] calls=%u upload=%.1fms launch/wait=%.1fms download=%.1fms\n", g_timing_calls, g_upload_ms, g_kernel_ms, g_download_ms);
	}
	return (r != CU_SUCCESS) ? cu_errf("transform launch", r) : NULL;
}

const char *vlx_cuda_dct_many_f32(const float *in, int n, float *out) {
	return run_transform(g_dct, in, n, out);
}

const char *vlx_cuda_idct_many_f32(const float *in, int n, float *out) {
	return run_transform(g_idct, in, n, out);
}

#include "cuda_transform_host.h"


#endif
