typedef CUresult (*vlx_host_alloc_fn)(void **, size_t, unsigned int);
typedef CUresult (*vlx_host_free_fn)(void *);
static vlx_host_alloc_fn vlx_host_alloc;
static vlx_host_free_fn vlx_host_free;
static float *vlx_host_in, *vlx_host_out;
static size_t vlx_host_capacity;

#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
__attribute__((target("avx2"))) static void vlx_pack_f32(float *dst, const double *src, size_t n) {
	for (size_t i=0; i<n; i+=4)
		_mm_storeu_ps(dst+i, _mm256_cvtpd_ps(_mm256_loadu_pd(src+i)));
}
__attribute__((target("avx2"))) static void vlx_unpack_f64(double *dst, const float *src, size_t n) {
	for (size_t i=0; i<n; i+=4)
		_mm256_storeu_pd(dst+i, _mm256_cvtps_pd(_mm_loadu_ps(src+i)));
}
#endif

static const char *run_transform_to_host(CUfunction fn, const double *in, int n, const float **result) {
	if (!g_ready) return vlx_errf("cuda backend not initialized");
	if (n <= 0) return NULL;
	CUresult r = p_cuCtxSetCurrent(g_ctx);
	if (r != CU_SUCCESS) return cu_errf("cuCtxSetCurrent", r);
	size_t elems=(size_t)n*64, bytes=elems*sizeof(float);
	if (bytes > vlx_host_capacity) {
		if (!vlx_host_alloc) {
			HMODULE driver = GetModuleHandleA("nvcuda.dll");
			vlx_host_alloc = (vlx_host_alloc_fn)GetProcAddress(driver,"cuMemHostAlloc");
			vlx_host_free = (vlx_host_free_fn)GetProcAddress(driver,"cuMemFreeHost");
		}
		if (!vlx_host_alloc || !vlx_host_free) return vlx_errf("CUDA pinned-memory entry points unavailable");
		float *new_in=NULL, *new_out=NULL;
		if ((r=vlx_host_alloc((void **)&new_in,bytes,0)) != CU_SUCCESS) return cu_errf("cuMemHostAlloc(in)",r);
		if ((r=vlx_host_alloc((void **)&new_out,bytes,0)) != CU_SUCCESS) {
			vlx_host_free(new_in); return cu_errf("cuMemHostAlloc(out)",r);
		}
		if (vlx_host_in) vlx_host_free(vlx_host_in);
		if (vlx_host_out) vlx_host_free(vlx_host_out);
		vlx_host_in=new_in; vlx_host_out=new_out; vlx_host_capacity=bytes;
	}
	int simd=0;
#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
	__builtin_cpu_init(); simd=__builtin_cpu_supports("avx2");
	if (simd) vlx_pack_f32(vlx_host_in,in,elems);
#endif
	if (!simd) for (size_t i=0;i<elems;i++) vlx_host_in[i]=(float)in[i];
	const char *err=run_transform(fn,vlx_host_in,n,vlx_host_out);
	if (err) return err;
	*result=vlx_host_out;
	return NULL;
}

const char *vlx_cuda_idct_host_view(const double *in, int n, const float **result) {
	return run_transform_to_host(g_idct,in,n,result);
}

static const char *run_transform_f64(CUfunction fn, const double *in, int n, double *out) {
	if (n <= 0) return NULL;
	const float *result=NULL;
	const char *err=run_transform_to_host(fn,in,n,&result);
	if (err) return err;
	size_t elems=(size_t)n*64;
	int simd=0;
#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
	__builtin_cpu_init(); simd=__builtin_cpu_supports("avx2");
	if (simd) vlx_unpack_f64(out,result,elems);
#endif
	if (!simd) for (size_t i=0;i<elems;i++) out[i]=(double)result[i];
	return NULL;
}

const char *vlx_cuda_dct_many_f64(const double *in, int n, double *out) {
	return run_transform_f64(g_dct,in,n,out);
}
const char *vlx_cuda_idct_many_f64(const double *in, int n, double *out) {
	return run_transform_f64(g_idct,in,n,out);
}
