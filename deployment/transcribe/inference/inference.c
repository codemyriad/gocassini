#include "inference.h"
#include <limits.h>
#include <stdbool.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#ifdef ZI_GPU
#include <pthread.h>
#endif
#include <transcribe.h>

struct zi_session {
    struct transcribe_model *model;
    struct transcribe_session *decoder;
#ifdef ZI_OPENCL_ENCODER
    zi_session *encoder;
    bool retired;
#endif
    atomic_bool cancelled;
    bool has_result;
    int words;
    int threads, fallback;
    char *path;
    const char *backend, *device;
};

_Static_assert(ZI_OK == (int)TRANSCRIBE_OK && ZI_INVALID_ARGUMENT == (int)TRANSCRIBE_ERR_INVALID_ARG &&
               ZI_OUT_OF_MEMORY == (int)TRANSCRIBE_ERR_OOM &&
               ZI_ABORTED == (int)TRANSCRIBE_ERR_ABORTED &&
               ZI_OUTPUT_TRUNCATED == (int)TRANSCRIBE_ERR_OUTPUT_TRUNCATED &&
               ZI_OUTPUT_REPETITION == (int)TRANSCRIBE_ERR_OUTPUT_REPETITION,
               "Unexpected transcribe.cpp status codes");

int zi_abi_version(void) {
    return ZI_ABI_VERSION;
}

const char *zi_backend_version(void) {
    return transcribe_version();
}

const char *zi_backend_commit(void) {
    return transcribe_version_commit();
}

// The backend initializes these caller-owned structs. Check the loaded
// library before giving it a pointer to a possibly smaller allocation.
static bool matching_abi(void) {
    return transcribe_abi_struct_size(TRANSCRIBE_ABI_DEVICE_INFO) == sizeof(struct transcribe_device_info) &&
           transcribe_abi_struct_size(TRANSCRIBE_ABI_BACKEND_INIT_PARAMS) ==
               sizeof(struct transcribe_backend_init_params) &&
           transcribe_abi_struct_size(TRANSCRIBE_ABI_MODEL_LOAD_PARAMS) ==
               sizeof(struct transcribe_model_load_params) &&
           transcribe_abi_struct_size(TRANSCRIBE_ABI_SESSION_PARAMS) ==
               sizeof(struct transcribe_session_params) &&
           transcribe_abi_struct_size(TRANSCRIBE_ABI_RUN_PARAMS) ==
               sizeof(struct transcribe_run_params) &&
           transcribe_abi_struct_size(TRANSCRIBE_ABI_WORD) == sizeof(struct transcribe_word);
}

static bool cancelled(void *data) {
    zi_session *s = data;
    return atomic_load_explicit(&s->cancelled, memory_order_relaxed);
}

void zi_cancel(zi_session *s) {
    if (s) atomic_store_explicit(&s->cancelled, true, memory_order_relaxed);
}

void zi_clear_cancel(zi_session *s) {
    if (s) atomic_store_explicit(&s->cancelled, false, memory_order_relaxed);
}

static void unload(zi_session *s) {
    if (s->decoder) transcribe_session_free(s->decoder);
    if (s->model) transcribe_model_free(s->model);
    s->decoder = NULL;
    s->model = NULL;
    s->backend = s->device = NULL;
}

void zi_close(zi_session *s) {
    if (!s) return;
    unload(s);
#ifdef ZI_OPENCL_ENCODER
    zi_close(s->encoder);
#endif
    free(s->path);
    free(s);
}

const char *zi_message(int status) {
    return transcribe_status_string(status);
}

const char *zi_backend(const zi_session *s) { return s ? s->backend : NULL; }
const char *zi_device(const zi_session *s) { return s ? s->device : NULL; }
int zi_fallback_status(const zi_session *s) { return s ? s->fallback : 0; }

static int discover(uint32_t mask) {
#ifdef ZI_GPU
    static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
    static bool initialized;
    pthread_mutex_lock(&lock);
    if (initialized) {
        pthread_mutex_unlock(&lock);
        return 0;
    }
#endif
    struct transcribe_backend_init_params init;
    transcribe_backend_init_params_init(&init);
    init.allowed_backends = TRANSCRIBE_BACKEND_MASK_CPU | mask;
    int status = transcribe_init_backends_ex(&init);
#ifdef ZI_GPU
    if (!status) initialized = true;
    pthread_mutex_unlock(&lock);
#endif
    return status;
}

static int load_model(zi_session *s, const char *path, transcribe_backend_request request) {
    struct transcribe_model_load_params load;
    transcribe_model_load_params_init(&load);
    load.backend = request;
    load.no_mmap = false;
    int status = transcribe_model_load_file(path, &load, &s->model);
    if (!status) {
        struct transcribe_session_params options;
        transcribe_session_params_init(&options);
        options.n_threads = s->threads;
        status = transcribe_session_init(s->model, &options, &s->decoder);
    }
    if (status) {
        unload(s);
        return status;
    }
    struct transcribe_device_info info;
    transcribe_device_info_init(&info);
    status = transcribe_device_get_info(transcribe_model_device(s->model), &info);
    if (status || !info.kind || !info.description) {
        unload(s);
        return TRANSCRIBE_ERR_BACKEND;
    }
    s->backend = info.kind;
    s->device = info.description;
    transcribe_set_abort_callback(s->decoder, cancelled, s);
    return 0;
}

static bool recoverable(int status) {
    return status == TRANSCRIBE_ERR_BACKEND || status == TRANSCRIBE_ERR_OOM ||
           status == TRANSCRIBE_ERR_NOT_IMPLEMENTED;
}

#ifdef ZI_OPENCL_ENCODER
extern int zi_pair_opencl(struct transcribe_session *cpu, struct transcribe_session *gpu);

// This process must be isolated from the app. A driver or compiler failure may
// terminate it. Let the caller handle any failure using its independent CPU path.
static int open_paired(zi_session *s, const char *path) {
    int status = load_model(s, path, TRANSCRIBE_BACKEND_CPU);
    if (status) return status;
    zi_session *gpu = calloc(1, sizeof(*gpu));
    if (!gpu) return ZI_OUT_OF_MEMORY;
    s->encoder = gpu;
    atomic_init(&gpu->cancelled, false);
    gpu->threads = s->threads;
    status = load_model(gpu, path, TRANSCRIBE_BACKEND_AUTO);
    if (status) return status;
    // A second CPU model is not a successful acceleration probe.
    if (strcmp(gpu->backend, "gpu") ||
        (strcmp(gpu->device, "QUALCOMM Adreno(TM) 830") && strcmp(gpu->device, "QUALCOMM Adreno(TM) 840")))
        return TRANSCRIBE_ERR_BACKEND;
    status = zi_pair_opencl(s->decoder, gpu->decoder);
    if (status) return status;
    transcribe_set_abort_callback(gpu->decoder, cancelled, s);
    s->backend = gpu->backend;
    s->device = gpu->device;
    return ZI_OK;
}
#endif

int zi_open_backend(const char *path, int threads, const char *backend, zi_session **out) {
    if (!out) return ZI_INVALID_ARGUMENT;
    *out = NULL;
    if (!path || !*path || !backend || threads < 1 || threads > ZI_MAX_THREADS)
        return ZI_INVALID_ARGUMENT;
    if (!matching_abi()) return TRANSCRIBE_ERR_BAD_STRUCT_SIZE;
    uint32_t mask = 0;
    transcribe_backend_request request = TRANSCRIBE_BACKEND_CPU;
    if (!strcmp(backend, "vulkan")) {
#ifdef ZI_VULKAN
        mask = TRANSCRIBE_BACKEND_MASK_VULKAN;
        request = TRANSCRIBE_BACKEND_VULKAN;
#endif
    } else if (!strcmp(backend, "cuda")) {
#ifdef ZI_CUDA
        mask = TRANSCRIBE_BACKEND_MASK_CUDA;
        request = TRANSCRIBE_BACKEND_CUDA;
#endif
    } else if (!strcmp(backend, "rocm")) {
#ifdef ZI_HIP
        mask = TRANSCRIBE_BACKEND_MASK_ROCM;
        request = TRANSCRIBE_BACKEND_ROCM;
#endif
#ifdef ZI_OPENCL_ENCODER
    } else if (!strcmp(backend, "opencl-encoder")) {
        mask = TRANSCRIBE_BACKEND_MASK_OTHER;
#endif
    } else if (strcmp(backend, "cpu")) return ZI_INVALID_ARGUMENT;

    int status = discover(mask);
    if (status) return status;
    zi_session *s = calloc(1, sizeof(*s));
    if (!s) return ZI_OUT_OF_MEMORY;
    atomic_init(&s->cancelled, false);
    s->threads = threads;
#ifdef ZI_OPENCL_ENCODER
    if (mask == TRANSCRIBE_BACKEND_MASK_OTHER) {
        status = open_paired(s, path);
        if (status) zi_close(s);
        else *out = s;
        return status;
    }
#endif
    if (!mask && strcmp(backend, "cpu")) s->fallback = TRANSCRIBE_ERR_NOT_IMPLEMENTED;
    status = load_model(s, path, request);
    if (mask && recoverable(status)) {
        s->fallback = status;
        status = load_model(s, path, TRANSCRIBE_BACKEND_CPU);
    } else if (mask && !status) {
        s->path = malloc(strlen(path) + 1);
        if (s->path) strcpy(s->path, path);
        else status = ZI_OUT_OF_MEMORY;
    }
    if (status) {
        zi_close(s);
        return status;
    }
    *out = s;
    return ZI_OK;
}

int zi_open_cohere(const char *path, int threads, zi_session **out) {
    return zi_open_backend(path, threads, "cpu", out);
}

int zi_run(zi_session *s, const float *pcm, int samples, const char *language, int verbatim) {
    return zi_run_ex(s, pcm, samples, language, verbatim, 1);
}

int zi_run_ex(zi_session *s, const float *pcm, int samples, const char *language,
              int verbatim, int word_timestamps) {
    if (!s) return TRANSCRIBE_ERR_INVALID_ARG;
    s->has_result = false;
    s->words = 0;
    if (!pcm || samples <= 0) return TRANSCRIBE_ERR_INVALID_ARG;
    if (cancelled(s)) return TRANSCRIBE_ERR_ABORTED;
#ifdef ZI_OPENCL_ENCODER
    if (s->retired) return TRANSCRIBE_ERR_BACKEND;
#endif
    struct transcribe_run_params run;
    transcribe_run_params_init(&run);
    run.language = language && *language ? language : NULL;
    run.timestamps = word_timestamps ? TRANSCRIBE_TIMESTAMPS_WORD : TRANSCRIBE_TIMESTAMPS_NONE;
    run.transcript_style = verbatim ? TRANSCRIBE_TRANSCRIPT_STYLE_VERBATIM
                                    : TRANSCRIBE_TRANSCRIPT_STYLE_CLEAN;
    // A previous CPU reload may have failed. Never reuse a failed GPU.
    if (!s->decoder) {
        int status = load_model(s, s->path, TRANSCRIBE_BACKEND_CPU);
        if (status) return status;
    }
    if (cancelled(s)) return ZI_ABORTED;
    int status = transcribe_run(s->decoder, pcm, samples, &run);
#ifdef ZI_OPENCL_ENCODER
    // Do not publish partial words or retry the same device after a failure.
    if (s->encoder && status != ZI_OK) {
        if (status != ZI_ABORTED) s->retired = true;
        return cancelled(s) ? ZI_ABORTED : status;
    }
#endif
    if (s->path && !s->fallback && recoverable(status)) {
        s->fallback = status;
        unload(s);
        if (cancelled(s)) return ZI_ABORTED;
        status = load_model(s, s->path, TRANSCRIBE_BACKEND_CPU);
        if (cancelled(s)) return ZI_ABORTED;
        if (!status) status = transcribe_run(s->decoder, pcm, samples, &run);
    }
    if (cancelled(s)) return ZI_ABORTED;
    if (status == ZI_OK || status == ZI_OUTPUT_TRUNCATED || status == ZI_OUTPUT_REPETITION) {
        const int count = word_timestamps ? transcribe_n_words(s->decoder) : 0;
        // JNI returns a pair of timestamps for each word in one signed-size array.
        if (count < 0 || count > INT_MAX / 2) {
#ifdef ZI_OPENCL_ENCODER
            if (s->encoder) s->retired = true;
#endif
            return TRANSCRIBE_ERR_BACKEND;
        }
        s->words = count;
        s->has_result = true;
    }
    return status;
}

const char *zi_full_text(const zi_session *s) {
    return s && s->has_result ? transcribe_full_text(s->decoder) : NULL;
}

const char *zi_detected_language(const zi_session *s) {
    return s && s->has_result ? transcribe_detected_language(s->decoder) : NULL;
}

int zi_word_count(const zi_session *s) {
    return s ? s->words : 0;
}

int zi_get_word(const zi_session *s, int index, zi_word *out) {
    if (!out) return TRANSCRIBE_ERR_INVALID_ARG;
    *out = (zi_word){0};
    if (index < 0 || index >= zi_word_count(s)) return TRANSCRIBE_ERR_INVALID_ARG;
    struct transcribe_word word;
    transcribe_word_init(&word);
    int status = transcribe_get_word(s->decoder, index, &word);
    if (!status) *out = (zi_word){word.text, word.t0_ms, word.t1_ms};
    return status;
}
