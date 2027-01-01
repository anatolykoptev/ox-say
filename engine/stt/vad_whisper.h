// The session VAD of the backends that link whisper.cpp: Silero on the CPU even when the recognizer uses the
// GPU. Included by a backend of ox-stt.cpp; not a standalone header.
#pragma once

#include "whisper.h"

#include <string>

namespace {

using vad_t = whisper_vad_context;
vad_t * vad_open(const std::string & path, int threads) {
    whisper_vad_context_params vp = whisper_vad_default_context_params();
    if (threads > 0) {
        vp.n_threads = threads;
    }
    vp.use_gpu = false;
    return whisper_vad_init_from_file_with_params(path.c_str(), vp);
}
void vad_close(vad_t * v) { whisper_vad_free(v); }
void vad_reset(vad_t * v) { whisper_vad_reset_state(v); }
bool vad_feed(vad_t * v, const float * pcm, int n) { return whisper_vad_detect_speech_no_reset(v, pcm, n); }
int vad_n_probs(vad_t * v) { return whisper_vad_n_probs(v); }
const float * vad_probs(vad_t * v) { return whisper_vad_probs(v); }

}  // namespace
