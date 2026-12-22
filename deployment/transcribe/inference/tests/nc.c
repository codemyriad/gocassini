// SPDX-License-Identifier: GPL-3.0-or-later
// Exercise the installed CPU bundle with no link-time dependency on ggml
// or transcribe. Keep this list in sync with gocassini's cohere_cgo.go.
#include "transcribe.h"
#include <dlfcn.h>
#include <stdio.h>

int main(int argc, char **argv) {
    if (argc != 2) return 1;
    void *lib = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!lib) {
        fprintf(stderr, "%s\n", dlerror());
        return 1;
    }
    const char *names[] = {
        "transcribe_version", "transcribe_status_string", "transcribe_model_load_params_init",
        "transcribe_model_load_file", "transcribe_model_free", "transcribe_session_params_init",
        "transcribe_session_init", "transcribe_session_free", "transcribe_run_params_init",
        "transcribe_run", "transcribe_full_text", "transcribe_n_words", "transcribe_word_init",
        "transcribe_get_word", "transcribe_detected_language",
    };
    for (size_t i = 0; i < sizeof(names) / sizeof(*names); ++i) {
        if (!dlsym(lib, names[i])) {
            fprintf(stderr, "Missing NC symbol %s\n", names[i]);
            return 1;
        }
    }
    size_t (*size)(transcribe_abi_struct) = dlsym(lib, "transcribe_abi_struct_size");
    transcribe_status (*init)(void) = dlsym(lib, "transcribe_init_backends_default");
    if (!size || size(TRANSCRIBE_ABI_MODEL_LOAD_PARAMS) != sizeof(struct transcribe_model_load_params) ||
        size(TRANSCRIBE_ABI_SESSION_PARAMS) != sizeof(struct transcribe_session_params) ||
        size(TRANSCRIBE_ABI_RUN_PARAMS) != sizeof(struct transcribe_run_params) ||
        size(TRANSCRIBE_ABI_WORD) != sizeof(struct transcribe_word)) {
        fprintf(stderr, "Incompatible transcribe ABI\n");
        return 1;
    }
    if (!init || init() != TRANSCRIBE_OK) {
        fprintf(stderr, "Cannot initialize NC CPU bundle\n");
        return 1;
    }
    return dlclose(lib) != 0;
}
