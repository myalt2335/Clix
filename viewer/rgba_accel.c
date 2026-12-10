#include <stdint.h>

#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
#include <immintrin.h>
#define RGBA_AVX2 __attribute__((target("avx2")))

RGBA_AVX2 static __m128i chroma4(const double *p, int subx) {
    if (subx == 1) return _mm256_cvttpd_epi32(_mm256_loadu_pd(p));
    __m128i pair = _mm_cvttpd_epi32(_mm_loadu_pd(p));
    return _mm_unpacklo_epi32(pair, pair);
}

static unsigned char channel_byte(int v) {
    if (v < 0) return 0;
    if (v >= 0x1000000) return 255;
    return (unsigned char)(v >> 16);
}

RGBA_AVX2 static void rgba_rows(const double *yp, const double *cbp, const double *crp,
        const double *ap, unsigned char *dst, int w, int cw, int stride,
        int subx, int suby, int start, int end) {
    const __m128i byte_mask = _mm_set1_epi32(255), mid = _mm_set1_epi32(128);
    for (int row = start; row < end; row++) {
        const double *y = yp + (size_t)row*w;
        const double *cb = cbp + (size_t)(row/suby)*cw;
        const double *cr = crp + (size_t)(row/suby)*cw;
        const double *a = ap ? ap + (size_t)row*w : 0;
        unsigned char *out = dst + (size_t)row*stride;
        int x = 0;
        for (; x+4 <= w; x += 4) {
            __m128i yy = _mm_mullo_epi32(_mm_and_si128(_mm256_cvttpd_epi32(_mm256_loadu_pd(y+x)), byte_mask), _mm_set1_epi32(0x10101));
            __m128i cbv = _mm_sub_epi32(_mm_and_si128(chroma4(cb+x/subx, subx), byte_mask), mid);
            __m128i crv = _mm_sub_epi32(_mm_and_si128(chroma4(cr+x/subx, subx), byte_mask), mid);
            __m128i r = _mm_add_epi32(yy, _mm_mullo_epi32(crv, _mm_set1_epi32(91881)));
            __m128i g = _mm_add_epi32(_mm_add_epi32(yy, _mm_mullo_epi32(crv, _mm_set1_epi32(-46802))), _mm_mullo_epi32(cbv, _mm_set1_epi32(-22554)));
            __m128i b = _mm_add_epi32(yy, _mm_mullo_epi32(cbv, _mm_set1_epi32(116130)));
            r = _mm_min_epi32(byte_mask, _mm_max_epi32(_mm_setzero_si128(), _mm_srai_epi32(r,16)));
            g = _mm_min_epi32(byte_mask, _mm_max_epi32(_mm_setzero_si128(), _mm_srai_epi32(g,16)));
            b = _mm_min_epi32(byte_mask, _mm_max_epi32(_mm_setzero_si128(), _mm_srai_epi32(b,16)));
            __m128i av = a ? _mm256_cvttpd_epi32(_mm256_loadu_pd(a+x)) : byte_mask;
            __m128i pixels = _mm_or_si128(_mm_or_si128(r, _mm_slli_epi32(g,8)), _mm_or_si128(_mm_slli_epi32(b,16), _mm_slli_epi32(av,24)));
            _mm_storeu_si128((__m128i *)(out+x*4), pixels);
        }
        for (; x < w; x++) {
            int yy = ((int)y[x] & 255)*0x10101;
            int cbv = ((int)cb[x/subx] & 255)-128, crv = ((int)cr[x/subx] & 255)-128;
            out[x*4] = channel_byte(yy+91881*crv);
            out[x*4+1] = channel_byte(yy-46802*crv-22554*cbv);
            out[x*4+2] = channel_byte(yy+116130*cbv);
            out[x*4+3] = a ? (unsigned char)(int)a[x] : 255;
        }
    }
}
#endif

int vlix_rgba_rows(const double *y, const double *cb, const double *cr,
        const double *a, unsigned char *dst, int w, int cw, int stride,
        int subx, int suby, int start, int end) {
#if defined(__GNUC__) && (defined(__x86_64__) || defined(__i386__))
    __builtin_cpu_init();
    if (__builtin_cpu_supports("avx2")) {
        rgba_rows(y,cb,cr,a,dst,w,cw,stride,subx,suby,start,end);
        return 1;
    }
#endif
    return 0;
}
