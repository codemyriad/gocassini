// SPDX-License-Identifier: GPL-3.0-or-later
#pragma once

// Included by ggml-cpu.c after vec.h. Nano's CTC projection and word
// boundary head have output row counts which tinyBLAS cannot tile. Reuse
// each weight vector for three frames, preserving ggml_vec_dot_f32's
// accumulator lanes, FMA order and final horizontal reduction.
static bool zi_mul_f32_rows(const struct ggml_compute_params * params, struct ggml_tensor * dst) {
    const struct ggml_tensor * a = dst->src[0];
    const struct ggml_tensor * b = dst->src[1];
    const int64_t k = a->ne[0], m = a->ne[1], n = b->ne[1];
    if ((k != 768 && k != 1280) || m < 256 || m % 4 == 0 || n < 3 ||
        b->type != GGML_TYPE_F32 || dst->type != GGML_TYPE_F32 ||
        !ggml_is_matrix(a) || !ggml_is_matrix(b) || !ggml_is_contiguous(a) ||
        !ggml_is_contiguous(b) || !ggml_is_contiguous(dst)) {
        return false;
    }

    const float * x = (const float *) a->data;
    const float * y = (const float *) b->data;
    float * z = (float *) dst->data;

    // Four vector accumulators per result. AVX2 has 16 registers,
    // AVX-512 and AArch64 have 32.
#if defined(__AVX512F__) || defined(__aarch64__)
    enum { rows = 2 };
#else
    enum { rows = 1 };
#endif
    const int64_t block = 16;
    for (int64_t start = params->ith * block; start < m; start += params->nth * block) {
        const int64_t end = MIN(start + block, m);
        int64_t frame = 0;
        for (; frame + 3 <= n; frame += 3) {
            int64_t row = start;
            for (; row + rows <= end; row += rows) {
                GGML_F32_VEC sums[rows][3][GGML_F32_ARR] = {0};
                for (int64_t l = 0; l < k; l += GGML_F32_STEP) {
                    for (int p = 0; p < GGML_F32_ARR; ++p) {
                        const int64_t off = l + p * GGML_F32_EPR;
                        for (int r = 0; r < rows; ++r) {
                            const GGML_F32_VEC w = GGML_F32_VEC_LOAD(x + (row + r) * k + off);
                            for (int f = 0; f < 3; ++f) {
                                const GGML_F32_VEC v = GGML_F32_VEC_LOAD(y + (frame + f) * k + off);
                                sums[r][f][p] = GGML_F32_VEC_FMA(sums[r][f][p], w, v);
                            }
                        }
                    }
                }
                for (int r = 0; r < rows; ++r) {
                    for (int f = 0; f < 3; ++f) {
                        GGML_F32_VEC * lanes = sums[r][f];
                        GGML_F32_VEC_REDUCE(z[(frame + f) * m + row + r], lanes);
                    }
                }
            }
            if (row < end) {
                for (int f = 0; f < 3; ++f) {
                    ggml_vec_dot_f32((int) k, z + (frame + f) * m + row, 0, x + row * k, 0, y + (frame + f) * k, 0, 1);
                }
            }
        }
        for (; frame < n; ++frame) {
            for (int64_t row = start; row < end; ++row) {
                ggml_vec_dot_f32((int) k, z + frame * m + row, 0, x + row * k, 0, y + frame * k, 0, 1);
            }
        }
    }
    return true;
}
