#ifndef ZIRMETO_INFERENCE_H
#define ZIRMETO_INFERENCE_H
#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif

#define ZI_ABI_VERSION 1
#define ZI_MAX_THREADS 512

// Other backend errors are passed through to zi_message.
enum {
    ZI_OK = 0,
    ZI_INVALID_ARGUMENT = 1,
    ZI_OUT_OF_MEMORY = 7,
    ZI_ABORTED = 13,
    ZI_OUTPUT_TRUNCATED = 18,
    ZI_OUTPUT_REPETITION = 19,
};

int zi_abi_version(void);
const char *zi_backend_version(void);
const char *zi_backend_commit(void);
const char *zi_message(int status);

typedef struct zi_session zi_session;
typedef struct {
    const char *text;
    int64_t start_ms, end_ms;
} zi_word;

// A CPU session owns one memory-mapped Cohere model and one reusable decoder.
// Serialize calls per session except zi_cancel. Join callers before zi_close.
// On failure a non-null out is set to NULL.
int zi_open_cohere(const char *gguf, int threads, zi_session **out);
// Experimental. Request "cpu", "vulkan", "cuda" or "rocm". First open
// fixes process discovery to CPU plus the requested compiled module. The
// legacy entry point always requests CPU. Keep the verified model file
// available and unchanged through close for a possible CPU reload.
//
// The separate Android OpenCL build also accepts "opencl-encoder" for
// verified Nano files. Each paired session owns a second model on the GPU.
// Run it only in a disposable process. The host must retry failures and
// partial outputs on its own CPU runtime. No in-process fallback.
int zi_open_backend(const char *gguf, int threads, const char *backend, zi_session **out);
// Inspect after each run. Borrowed until next run or close. Fallback is
// the original backend error code (0 if no fallback was necessary).
const char *zi_backend(const zi_session *session);
const char *zi_device(const zi_session *session);
int zi_fallback_status(const zi_session *session);
void zi_close(zi_session *session);

// Supply mono 16 kHz float PCM. NULL or empty language enables automatic detection.
// zi_run requests word timestamps. Use zi_run_ex to opt out when only text is needed.
int zi_run(zi_session *session, const float *pcm, int samples, const char *language, int verbatim);
int zi_run_ex(zi_session *session, const float *pcm, int samples, const char *language,
              int verbatim, int word_timestamps);
// Cancellation stays set until cleared between runs.
void zi_cancel(zi_session *session);
void zi_clear_cancel(zi_session *session);

// ZI_OK publishes a complete result. ZI_OUTPUT_TRUNCATED and ZI_OUTPUT_REPETITION
// publish partial results on ordinary backends. The experimental OpenCL
// pair exposes complete results only. All other statuses hide the previous result, including
// on cancellation. Text is borrowed UTF-8 until the next run or close. Language may
// be NULL or empty when the backend cannot identify it.
const char *zi_full_text(const zi_session *session);
const char *zi_detected_language(const zi_session *session);
int zi_word_count(const zi_session *session);
int zi_get_word(const zi_session *session, int index, zi_word *out);

#ifdef __cplusplus
}
#endif
#endif
