#include <stddef.h>
#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
#include <immintrin.h>
__attribute__((target("avx2")))
static void scatter_avx2(const void *blocks, int f32, double *out, int w, int h,
        int first_block, int start, int end, int center, int clamp, int add) {
    int bw=(w+7)/8;
    for (int block=start;block<end;block++) {
        int absolute=first_block+block, by=absolute/bw, bx=absolute%bw;
        int hh=h-by*8, ww=w-bx*8;
        if (hh>8) hh=8;
        if (ww>8) ww=8;
        for (int y=0;y<hh;y++) {
            size_t base=(size_t)block*64+y*8;
            double *dst=out+(size_t)(by*8+y)*w+bx*8;
            int x=0;
            for (;x+4<=ww;x+=4) {
                __m256d v=f32 ? _mm256_cvtps_pd(_mm_loadu_ps((const float *)blocks+base+x))
                               : _mm256_loadu_pd((const double *)blocks+base+x);
                if (add) v=_mm256_add_pd(_mm256_loadu_pd(dst+x),v);
                else if (center) v=_mm256_add_pd(v,_mm256_set1_pd(128.0));
                if (clamp || add) {
                    v=_mm256_min_pd(_mm256_set1_pd(255.0),_mm256_max_pd(_mm256_setzero_pd(),v));
                    v=_mm256_cvtepi32_pd(_mm256_cvttpd_epi32(_mm256_add_pd(v,_mm256_set1_pd(0.5))));
                }
                _mm256_storeu_pd(dst+x,v);
            }
            for (;x<ww;x++) {
                double v=f32 ? (double)((const float *)blocks)[base+x] : ((const double *)blocks)[base+x];
                if (add) v=dst[x]+v;
                else if (center) v+=128.0;
                if (clamp || add) {
                    if (v<0) v=0; else if (v>255) v=255;
                    v=(double)(int)(v+0.5);
                }
                dst[x]=v;
            }
        }
    }
}
#endif

int vlix_scatter_dct(const void *blocks, int f32, double *out, int w, int h,
        int first_block, int start, int end, int center, int clamp, int add) {
#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
    __builtin_cpu_init();
    if (__builtin_cpu_supports("avx2")) {
        scatter_avx2(blocks,f32,out,w,h,first_block,start,end,center,clamp,add);
        return 1;
    }
#endif
    return 0;
}
