// SPDX-License-Identifier: GPL-3.0-or-later
#pragma once

#include "ggml-quants.h"
#include <float.h>
#include <math.h>
#include <string.h>
#if defined(__AVX2__)
#include <immintrin.h>
#endif

// The scale depends on the sign of the first largest magnitude. Compare
// positive and negative IEEE-754 encodings separately to give the compiler
// two vectorizable unsigned reductions. Leave ties to the original routine.
static void zi_quantize_q8_K(const float * GGML_RESTRICT x, void * GGML_RESTRICT dst, int64_t k) {
    block_q8_K * y = (block_q8_K *) dst;
    GGML_ASSERT(k % QK_K == 0);
    for (; k > 0; k -= QK_K, x += QK_K, ++y) {
        uint32_t negative = 0, positive = 0;
        for (int j = 0; j < QK_K; ++j) {
            uint32_t bits;
            memcpy(&bits, x + j, sizeof(bits));
            negative = MAX(negative, bits);
            bits ^= 0x80000000u;
            positive = MAX(positive, bits);
        }
        // The larger of the two has its sign bit set. Undo the positive
        // reduction's sign flip before converting the winning bits back.
        const uint32_t bits = negative > positive ? negative : positive ^ 0x80000000u;
        float peak;
        memcpy(&peak, &bits, sizeof(peak));
        if (negative == positive || !isfinite(peak) || fabsf(peak) < FLT_MIN * 128) {
            quantize_row_q8_K_ref(x, y, QK_K);
            continue;
        }
        const float scale = -127.0f / peak;
#if defined(__AVX2__)
        // Round to the nearest integer like the unfused ggml-base conversion.
        const __m256 factor = _mm256_set1_ps(scale);
        for (int j = 0; j < QK_K; j += 128) {
            __m256i sums[4];
            for (int g = 0; g < 4; ++g) {
                const int offset = j + g * 32;
                __m256i values[4];
                for (int t = 0; t < 4; ++t) {
                    const __m256 v = _mm256_loadu_ps(x + offset + t * 8);
                    values[t] = _mm256_cvtps_epi32(_mm256_mul_ps(v, factor));
                }
                const __m256i a = _mm256_packs_epi32(values[0], values[1]);
                const __m256i b = _mm256_packs_epi32(values[2], values[3]);
                const __m256i bytes = _mm256_packs_epi16(a, b);
                const __m256i order = _mm256_setr_epi32(0, 4, 1, 5, 2, 6, 3, 7);
                _mm256_storeu_si256((__m256i *)(y->qs + offset), _mm256_permutevar8x32_epi32(bytes, order));

                // Before the permutation each half contains eight codes
                // from each 16-code group. Bias to unsigned for VPSADBW.
                const __m256i biased = _mm256_xor_si256(bytes, _mm256_set1_epi8(-128));
                sums[g] = _mm256_sad_epu8(biased, _mm256_setzero_si256());
            }
            // Each eight-byte sum fits in a short with zero upper bits.
            // Two packs discard the zero lanes of the 64-bit SAD results.
            const __m256i ab = _mm256_packs_epi32(sums[0], sums[1]);
            const __m256i cd = _mm256_packs_epi32(sums[2], sums[3]);
            const __m256i both = _mm256_packs_epi32(ab, cd);
            const __m128i total = _mm_add_epi16(_mm256_castsi256_si128(both), _mm256_extracti128_si256(both, 1));
            _mm_storeu_si128((__m128i *)(y->bsums + j / 16), _mm_sub_epi16(total, _mm_set1_epi16(16 * 128)));
        }
#else
        // Keep the original nearest_int operation on Arm, including the
        // compiler's choice of whether to fuse its multiply and add.
        for (int j = 0; j < QK_K; ++j) {
            const float scaled = scale * x[j];
            const float rounded = scaled + 12582912.0f;
            int32_t value;
            memcpy(&value, &rounded, sizeof(value));
            value = (value & 0x007fffff) - 0x00400000;
            y->qs[j] = MIN(127, value);
        }
        for (int j = 0; j < QK_K / 16; ++j) {
            int sum = 0;
            for (int t = 0; t < 16; ++t) sum += y->qs[16 * j + t];
            y->bsums[j] = sum;
        }
#endif
        y->d = 1.0f / scale;
    }
}
