package transcribe

/*
#cgo linux LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>

enum {
    CASSINI_TRANSCRIBE_OK = 0,
    CASSINI_TRANSCRIBE_ERR_OUTPUT_TRUNCATED = 18,
    CASSINI_TRANSCRIBE_ERR_OUTPUT_REPETITION = 19,

    CASSINI_TRANSCRIBE_ABI_MODEL_LOAD_PARAMS = 0,
    CASSINI_TRANSCRIBE_ABI_SESSION_PARAMS = 1,
    CASSINI_TRANSCRIBE_ABI_RUN_PARAMS = 2,
    CASSINI_TRANSCRIBE_ABI_WORD = 7,

    CASSINI_TRANSCRIBE_BACKEND_CPU = 1,
    CASSINI_TRANSCRIBE_BACKEND_CUDA = 5,
    CASSINI_TRANSCRIBE_TIMESTAMPS_WORD = 3,
    CASSINI_TRANSCRIBE_STYLE_VERBATIM = 1,
    CASSINI_TRANSCRIBE_STYLE_CLEAN = 2,
};

typedef struct {
    uint64_t struct_size;
    int      backend;
    const void *device;
    bool     no_mmap;
    bool     metadata_only;
} cassini_transcribe_model_load_params;

typedef struct {
    uint64_t struct_size;
    int      n_threads;
    int      kv_type;
    int32_t  n_ctx;
} cassini_transcribe_session_params;

typedef struct {
    uint64_t    struct_size;
    int         task;
    int         timestamps;
    int         pnc;
    int         itn;
    int         diarize;
    const char *language;
    const char *target_language;
    bool        keep_special_tags;
    const void *family;
    int32_t     spec_k_drafts;
    const void *vocabulary;
    int32_t     n_vocabulary;
    const char *prompt;
    const char *prefix;
    int         transcript_style;
} cassini_transcribe_run_params;

typedef struct {
    uint64_t    struct_size;
    int64_t     t0_ms;
    int64_t     t1_ms;
    int         seg_index;
    int         first_token;
    int         n_tokens;
    const char *text;
} cassini_transcribe_word;

typedef const char* (*fn_transcribe_version)(void);
typedef const char* (*fn_transcribe_status_string)(int);
typedef size_t      (*fn_transcribe_abi_struct_size)(int);
typedef int         (*fn_transcribe_init_backends_default)(void);
typedef void        (*fn_transcribe_model_load_params_init)(cassini_transcribe_model_load_params*);
typedef int         (*fn_transcribe_model_load_file)(const char*, const cassini_transcribe_model_load_params*, void**);
typedef void        (*fn_transcribe_model_free)(void*);
typedef void        (*fn_transcribe_session_params_init)(cassini_transcribe_session_params*);
typedef int         (*fn_transcribe_session_init)(void*, const cassini_transcribe_session_params*, void**);
typedef void        (*fn_transcribe_session_free)(void*);
typedef void        (*fn_transcribe_run_params_init)(cassini_transcribe_run_params*);
typedef int         (*fn_transcribe_run)(void*, const float*, int, const cassini_transcribe_run_params*);
typedef const char* (*fn_transcribe_full_text)(void*);
typedef const char* (*fn_transcribe_detected_language)(void*);
typedef int         (*fn_transcribe_n_words)(void*);
typedef void        (*fn_transcribe_word_init)(cassini_transcribe_word*);
typedef int         (*fn_transcribe_get_word)(void*, int, cassini_transcribe_word*);

typedef struct {
    void *handle;
    fn_transcribe_version                version;
    fn_transcribe_status_string          status_string;
    fn_transcribe_abi_struct_size        abi_struct_size;
    fn_transcribe_init_backends_default  init_backends_default;
    fn_transcribe_model_load_params_init model_load_params_init;
    fn_transcribe_model_load_file        model_load_file;
    fn_transcribe_model_free             model_free;
    fn_transcribe_session_params_init    session_params_init;
    fn_transcribe_session_init           session_init;
    fn_transcribe_session_free           session_free;
    fn_transcribe_run_params_init        run_params_init;
    fn_transcribe_run                    run;
    fn_transcribe_full_text              full_text;
    fn_transcribe_detected_language      detected_language;
    fn_transcribe_n_words                n_words;
    fn_transcribe_word_init              word_init;
    fn_transcribe_get_word               get_word;
    // Per-session observation at the native call boundary. This loader is
    // private to the bridge, never passed to the library as an ABI struct.
    int last_run_style;
} cassini_transcribe_api;

static const char* cassini_transcribe_open(const char *path, cassini_transcribe_api *api) {
    // RTLD_LOCAL avoids ggml symbol clashes with ONNX Runtime / sherpa-onnx.
    void *h = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    if (!h) {
        const char *err = dlerror();
        return err ? err : "dlopen failed";
    }
    api->handle = h;
    #define LOAD_REQ(field, sym) do { \
        api->field = dlsym(h, sym); \
        if (!api->field) { dlclose(h); api->handle = NULL; return "missing symbol: " sym; } \
    } while (0)
    LOAD_REQ(version, "transcribe_version");
    LOAD_REQ(status_string, "transcribe_status_string");
    LOAD_REQ(model_load_params_init, "transcribe_model_load_params_init");
    LOAD_REQ(model_load_file, "transcribe_model_load_file");
    LOAD_REQ(model_free, "transcribe_model_free");
    LOAD_REQ(session_params_init, "transcribe_session_params_init");
    LOAD_REQ(session_init, "transcribe_session_init");
    LOAD_REQ(session_free, "transcribe_session_free");
    LOAD_REQ(run_params_init, "transcribe_run_params_init");
    LOAD_REQ(run, "transcribe_run");
    LOAD_REQ(full_text, "transcribe_full_text");
    LOAD_REQ(n_words, "transcribe_n_words");
    LOAD_REQ(word_init, "transcribe_word_init");
    LOAD_REQ(get_word, "transcribe_get_word");
    #undef LOAD_REQ
    api->abi_struct_size = (fn_transcribe_abi_struct_size)dlsym(h, "transcribe_abi_struct_size");
    api->init_backends_default = (fn_transcribe_init_backends_default)dlsym(h, "transcribe_init_backends_default");
    api->detected_language = (fn_transcribe_detected_language)dlsym(h, "transcribe_detected_language");

    if (api->abi_struct_size) {
        size_t s;
        s = api->abi_struct_size(CASSINI_TRANSCRIBE_ABI_MODEL_LOAD_PARAMS);
        if (s > 0 && s != sizeof(cassini_transcribe_model_load_params)) { dlclose(h); api->handle = NULL; return "ABI mismatch: model_load_params"; }
        s = api->abi_struct_size(CASSINI_TRANSCRIBE_ABI_SESSION_PARAMS);
        if (s > 0 && s != sizeof(cassini_transcribe_session_params)) { dlclose(h); api->handle = NULL; return "ABI mismatch: session_params"; }
        s = api->abi_struct_size(CASSINI_TRANSCRIBE_ABI_RUN_PARAMS);
        if (s > 0 && s != sizeof(cassini_transcribe_run_params)) { dlclose(h); api->handle = NULL; return "ABI mismatch: run_params"; }
        s = api->abi_struct_size(CASSINI_TRANSCRIBE_ABI_WORD);
        if (s > 0 && s != sizeof(cassini_transcribe_word)) { dlclose(h); api->handle = NULL; return "ABI mismatch: word"; }
    }
    if (api->init_backends_default) {
        int bst = api->init_backends_default();
        if (bst != CASSINI_TRANSCRIBE_OK) {
            const char *msg = api->status_string(bst);
            dlclose(h);
            api->handle = NULL;
            return msg ? msg : "transcribe_init_backends_default failed";
        }
    }
    return NULL;
}

static void cassini_transcribe_close(cassini_transcribe_api *api) {
    if (api && api->handle) {
        dlclose(api->handle);
        api->handle = NULL;
    }
}

static const char* cassini_transcribe_version_str(cassini_transcribe_api *api) {
    return api->version();
}

static const char* cassini_transcribe_status_str(cassini_transcribe_api *api, int st) {
    return api->status_string(st);
}

static int cassini_transcribe_load_model(cassini_transcribe_api *api, const char *gguf_path, int backend, void **out_model) {
    cassini_transcribe_model_load_params params;
    api->model_load_params_init(&params);
    params.backend = backend;
    return api->model_load_file(gguf_path, &params, out_model);
}

static void cassini_transcribe_free_model(cassini_transcribe_api *api, void *model) {
    if (model) api->model_free(model);
}

static int cassini_transcribe_init_session(cassini_transcribe_api *api, void *model, int n_threads, void **out_session) {
    cassini_transcribe_session_params params;
    api->session_params_init(&params);
    params.n_threads = n_threads;
    return api->session_init(model, &params, out_session);
}

static void cassini_transcribe_free_session(cassini_transcribe_api *api, void *session) {
    if (session) api->session_free(session);
}

static cassini_transcribe_run_params cassini_run_params(cassini_transcribe_api *api, bool verbatim) {
    cassini_transcribe_run_params params = {0};
    if (api) api->run_params_init(&params);
    params.timestamps = CASSINI_TRANSCRIBE_TIMESTAMPS_WORD;
    params.language = NULL;
    params.transcript_style = verbatim ? CASSINI_TRANSCRIBE_STYLE_VERBATIM : CASSINI_TRANSCRIBE_STYLE_CLEAN;
    return params;
}

static int cassini_transcribe_run(cassini_transcribe_api *api, void *session, const float *samples, int n_samples, bool verbatim) {
    cassini_transcribe_run_params params = cassini_run_params(api, verbatim);
    api->last_run_style = params.transcript_style;
    return api->run(session, samples, n_samples, &params);
}

static const char* cassini_transcribe_get_full_text(cassini_transcribe_api *api, void *session) {
    return api->full_text(session);
}

static const char* cassini_transcribe_get_detected_language(cassini_transcribe_api *api, void *session) {
    if (!api->detected_language) return NULL;
    return api->detected_language(session);
}

static int cassini_transcribe_get_n_words(cassini_transcribe_api *api, void *session) {
    return api->n_words(session);
}

static int cassini_transcribe_read_word(cassini_transcribe_api *api, void *session, int index, int64_t *t0, int64_t *t1, const char **text) {
    cassini_transcribe_word row;
    api->word_init(&row);
    int st = api->get_word(session, index, &row);
    if (st != CASSINI_TRANSCRIBE_OK) return st;
    *t0 = row.t0_ms;
    *t1 = row.t1_ms;
    *text = row.text;
    return CASSINI_TRANSCRIBE_OK;
}
*/
import "C"

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"
)

const (
	// TranscribeCppVersion is the pinned transcribe.cpp release.
	TranscribeCppVersion = "0.6.0"
	// TranscribeCppCommit is the pinned transcribe.cpp git commit.
	TranscribeCppCommit = "fcdf11ce393741db1bf7a84c9d3b6d74c6684866"
)

// CohereEngine is the raw ASR decode seam (implemented by TranscribeCppEngine
// in production and by fakes in unit tests).
type CohereEngine interface {
	TranscribeRaw(samples []float32, style string) (RawCohereResult, error)
	ModelIdentity() string
	RuntimeIdentity() string
	Close()
}

// ResolveTranscribeLibraryPath locates libtranscribe.so without loading it.
func ResolveTranscribeLibraryPath(device string) string {
	if p := strings.TrimSpace(os.Getenv("CASSINI_TRANSCRIBE_LIB")); p != "" {
		return p
	}
	if dir := strings.TrimSpace(os.Getenv("CASSINI_TRANSCRIBE_BUNDLE")); dir != "" {
		return filepath.Join(dir, "libtranscribe.so")
	}
	if dir := strings.TrimSpace(os.Getenv("CASSINI_LIB_DIR")); dir != "" {
		candidate := filepath.Join(dir, "cohere", device, "libtranscribe.so")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		candidate = filepath.Join(dir, "libtranscribe.so")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "libtranscribe.so")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "libtranscribe.so"
}

// TranscribeCppEngine drives Cohere Transcribe 2 Nano Q4_K_M via libtranscribe.so.
type TranscribeCppEngine struct {
	mu              sync.Mutex
	api             C.cassini_transcribe_api
	model           unsafe.Pointer
	session         unsafe.Pointer
	modelIdentity   string
	runtimeIdentity string
	version         string
	closed          bool
}

// NewTranscribeCppEngine verifies the pinned Cohere Nano Q4_K_M SHA-256 hash,
// loads libtranscribe.so with RTLD_LOCAL, checks ABI struct sizes, and creates
// a session on the requested device.
func NewTranscribeCppEngine(ggufPath, libPath, device string, numThreads int) (*TranscribeCppEngine, error) {
	var backend C.int
	switch device {
	case "", "cpu":
		device = "cpu"
		backend = C.CASSINI_TRANSCRIBE_BACKEND_CPU
	case "cuda":
		backend = C.CASSINI_TRANSCRIBE_BACKEND_CUDA
	default:
		return nil, fmt.Errorf("unsupported Cohere device %q", device)
	}
	if os.Getenv("ORT_DISABLE_TELEMETRY") == "" {
		_ = os.Setenv("ORT_DISABLE_TELEMETRY", "1")
	}
	digest, err := fileSHA256(ggufPath)
	if err != nil {
		return nil, fmt.Errorf("hash Cohere weights %s: %w", ggufPath, err)
	}
	if digest != CohereNanoWeightSHA256 {
		return nil, fmt.Errorf("Cohere weight hash mismatch for %s: got %s, want %s", ggufPath, digest, CohereNanoWeightSHA256)
	}
	if libPath == "" {
		libPath = ResolveTranscribeLibraryPath(device)
	}
	if numThreads < 1 {
		numThreads = 3
	}

	eng := &TranscribeCppEngine{
		modelIdentity: string(ModelCohereNanoQ4KM) + "@" + digest,
	}
	if libDigest, err := fileSHA256(libPath); err == nil {
		eng.runtimeIdentity = libDigest
	} else {
		eng.runtimeIdentity = fmt.Sprintf("transcribe.cpp-%s-%s", TranscribeCppVersion, TranscribeCppCommit[:12])
	}

	if device == "cuda" {
		eng.runtimeIdentity += "/cuda"
	}

	cLibPath := C.CString(libPath)
	defer C.free(unsafe.Pointer(cLibPath))
	if cErr := C.cassini_transcribe_open(cLibPath, &eng.api); cErr != nil {
		return nil, fmt.Errorf("load %s: %s", libPath, C.GoString(cErr))
	}

	if v := C.cassini_transcribe_version_str(&eng.api); v != nil {
		eng.version = C.GoString(v)
	}

	cModelPath := C.CString(ggufPath)
	defer C.free(unsafe.Pointer(cModelPath))
	if st := C.cassini_transcribe_load_model(&eng.api, cModelPath, backend, &eng.model); st != C.CASSINI_TRANSCRIBE_OK || eng.model == nil {
		msg := C.GoString(C.cassini_transcribe_status_str(&eng.api, st))
		C.cassini_transcribe_close(&eng.api)
		return nil, fmt.Errorf("load Cohere model %s on %s: %s", ggufPath, device, msg)
	}

	if st := C.cassini_transcribe_init_session(&eng.api, eng.model, C.int(numThreads), &eng.session); st != C.CASSINI_TRANSCRIBE_OK || eng.session == nil {
		msg := C.GoString(C.cassini_transcribe_status_str(&eng.api, st))
		C.cassini_transcribe_free_model(&eng.api, eng.model)
		eng.model = nil
		C.cassini_transcribe_close(&eng.api)
		return nil, fmt.Errorf("init Cohere session: %s", msg)
	}
	return eng, nil
}

// ModelIdentity returns "<id>@<sha256>".
func (e *TranscribeCppEngine) ModelIdentity() string {
	return e.modelIdentity
}

// RuntimeIdentity returns the loaded libtranscribe.so SHA-256 identity.
func (e *TranscribeCppEngine) RuntimeIdentity() string {
	return e.runtimeIdentity
}

// Version returns the native transcribe_version() string.
func (e *TranscribeCppEngine) Version() string {
	return e.version
}

// nativeRunParams exposes the style-dependent ABI fields for offline tests.
// The live call initializes the full parameter block on the C stack.
func nativeRunParams(style string) C.cassini_transcribe_run_params {
	return C.cassini_run_params(nil, C.bool(style == "verbatim"))
}

// TranscribeRaw decodes once with word timestamps and a NULL language hint.
func (e *TranscribeCppEngine) TranscribeRaw(samples []float32, style string) (RawCohereResult, error) {
	if len(samples) == 0 {
		return RawCohereResult{}, fmt.Errorf("expected non-empty finite mono float32 audio")
	}
	for _, v := range samples {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return RawCohereResult{}, fmt.Errorf("expected finite mono float32 audio")
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.session == nil {
		return RawCohereResult{}, fmt.Errorf("Cohere Transcribe session is closed")
	}

	st := C.cassini_transcribe_run(&e.api, e.session, (*C.float)(unsafe.Pointer(&samples[0])), C.int(len(samples)), C.bool(style == "verbatim"))
	if st != C.CASSINI_TRANSCRIBE_OK &&
		st != C.CASSINI_TRANSCRIBE_ERR_OUTPUT_TRUNCATED &&
		st != C.CASSINI_TRANSCRIBE_ERR_OUTPUT_REPETITION {
		msg := C.GoString(C.cassini_transcribe_status_str(&e.api, st))
		return RawCohereResult{}, fmt.Errorf("Cohere Transcribe failed: %s", msg)
	}

	var fullText string
	if raw := C.cassini_transcribe_get_full_text(&e.api, e.session); raw != nil {
		fullText = strings.TrimSpace(C.GoString(raw))
	}
	lang := "und"
	if rawLang := C.cassini_transcribe_get_detected_language(&e.api, e.session); rawLang != nil {
		if s := strings.TrimSpace(C.GoString(rawLang)); s != "" {
			lang = s
		}
	}

	nWords := int(C.cassini_transcribe_get_n_words(&e.api, e.session))
	if nWords < 0 || nWords > 1_000_000 {
		return RawCohereResult{}, fmt.Errorf("Cohere Transcribe returned invalid word count: %d", nWords)
	}

	words := make([]RawCohereWord, 0, nWords)
	for i := 0; i < nWords; i++ {
		var t0, t1 C.int64_t
		var cText *C.char
		wst := C.cassini_transcribe_read_word(&e.api, e.session, C.int(i), &t0, &t1, &cText)
		if wst != C.CASSINI_TRANSCRIBE_OK {
			msg := C.GoString(C.cassini_transcribe_status_str(&e.api, wst))
			return RawCohereResult{}, fmt.Errorf("Cohere Transcribe failed reading word %d: %s", i, msg)
		}
		if cText == nil {
			continue
		}
		tokenText := strings.TrimSpace(C.GoString(cText))
		if tokenText == "" {
			continue
		}
		startMS := int64(t0)
		if startMS < 0 {
			startMS = 0
		}
		endMS := int64(t1)
		if endMS < startMS {
			endMS = startMS
		}
		words = append(words, RawCohereWord{
			StartMS: startMS,
			EndMS:   endMS,
			Text:    tokenText,
		})
	}

	return RawCohereResult{
		Text:     fullText,
		Language: lang,
		Words:    words,
	}, nil
}

// Close frees the native session, model, and shared library handle.
func (e *TranscribeCppEngine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	if e.session != nil {
		C.cassini_transcribe_free_session(&e.api, e.session)
		e.session = nil
	}
	if e.model != nil {
		C.cassini_transcribe_free_model(&e.api, e.model)
		e.model = nil
	}
	C.cassini_transcribe_close(&e.api)
}
