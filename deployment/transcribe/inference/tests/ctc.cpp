// Test the real Cohere aligner on a small timing head without a model file.
#include "compact-ctc.h"

#ifdef NDEBUG
#undef NDEBUG
#endif
#include <cassert>
#include <vector>

using namespace transcribe::cohere_v2;

int main() {
    // The highest score in every frame is an unreachable label (1).
    // Both admissible labels repeat. Label 0 must remain distinct from
    // blank when the compact head moves blank from the last row to zero.
    constexpr int width = 3, frames = 10, classes = 5, blank = 4;
    const float weights[classes * width] = {
        1, 0, 0, 1, 1, 1, -1, 1, 0, 0, 1, 0, 0, 0, 1
    };
    const float bias[classes] = { 0.125f, 4, -1, 0.25f, -0.5f };
    const float states[frames * width] = {
        0, 0, 5, 0, 7, 0, 0, 6, 0, 0, 0, 4, 0, 9, 0,
        8, 0, 0, 0, 0, 8, 5, 0, 0, 0, 0, 4, 0, 0, 5
    };
    std::vector<CtcWord> words{ { "first", { 3, 3 } }, { ",", {} }, { "next", { 0, 0 } } };
    const auto original = words;
    float dense[frames * classes];
    for (int t = 0; t < frames; ++t) {
        for (int c = 0; c < classes; ++c) {
            float & value = dense[t * classes + c];
            value = bias[c];
            for (int k = 0; k < width; ++k) {
                value += weights[c * width + k] * states[t * width + k];
            }
        }
    }

    std::vector<float> compact;
    int count = 0;
    assert(compact_ctc_logits(words, states, frames, width, weights, bias, blank, compact, count));
    assert(count == 3 && compact.size() == frames * 3);
    assert(words[0].labels == std::vector<int32_t>({ 1, 1 }));
    assert(words[1].labels.empty());
    assert(words[2].labels == std::vector<int32_t>({ 2, 2 }));
    for (int t = 0; t < frames; ++t) {
        assert(compact[t * count] == dense[t * classes + blank]);
        assert(compact[t * count + 1] == dense[t * classes + 3]);
        assert(compact[t * count + 2] == dense[t * classes]);
    }

    const AlignParams params;
    std::vector<float> boundary(2 * frames * params.subsampling_factor, 0);
    for (int valid : { frames, frames - 1, 5 }) {
        const int length = valid * params.subsampling_factor;
        auto a = align_row(original, false, dense, frames, classes, blank, boundary.data(), length, params);
        auto b = align_row(words, false, compact.data(), frames, count, 0, boundary.data(), length, params);
        assert(a.error == b.error);
        assert(a.anchors == b.anchors);
        assert(a.words.size() == b.words.size());
        if (valid < 6) {
            assert(!a.error.empty() && a.words.empty());
            continue;
        }
        assert(a.error.empty() && a.words.size() == 2);
        for (size_t i = 0; i < a.words.size(); ++i) {
            assert(a.words[i].text == b.words[i].text);
            assert(a.words[i].start_frame == b.words[i].start_frame);
            assert(a.words[i].end_frame == b.words[i].end_frame);
        }
    }

    // No transcript and punctuation-only output both leave just the blank.
    // Reuse the populated output vector to catch stale columns or a stale count.
    for (const auto & empty : { std::vector<CtcWord>{}, std::vector<CtcWord>{ { "!", {} } } }) {
        words = empty;
        assert(compact_ctc_logits(words, states, frames, width, weights, bias, blank, compact, count));
        assert(words.size() == empty.size());
        assert(count == 1 && compact.size() == frames);
        for (int t = 0; t < frames; ++t) {
            assert(compact[t] == dense[t * classes + blank]);
        }
    }
    for (int label : { -1, blank, classes }) {
        words = { { "invalid", { label } } };
        assert(!compact_ctc_logits(words, states, frames, width, weights, bias, blank, compact, count));
    }
}
