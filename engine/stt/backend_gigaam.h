// The ox-gigaam backend of ox-stt.cpp: GigaAM-v4 on transcribe.cpp. Included once by ox-stt.cpp after the shared
// types; not a standalone header. The port has no term boosting and reports no token probability: terms are
// accepted and ignored, and every word's "p" is 0 (no confidence, not low confidence).
#pragma once

#include "transcribe.h"
#include "transcribe/vad.h"

#include "words.h"

namespace {

struct vad_t;
void    vad_close(vad_t * v);
vad_t * vad_open(const std::string & path, int threads);

struct model_t {
    transcribe_model *   model = nullptr;
    transcribe_session * session = nullptr;
    vad_t *              gate = nullptr;  // one-shot speech check (words.h); null: every clip is speech
};

void no_log(transcribe_log_level, const char *, void *) {}

void quiet_logs() { transcribe_log_set(no_log, nullptr); }

void free_model(model_t * m) {
    if (!m) return;
    vad_close(m->gate);
    transcribe_session_free(m->session);
    transcribe_model_free(m->model);
    delete m;
}

model_t * load_model(const args & a, std::string & err) {
    transcribe_model_load_params lp;
    transcribe_model_load_params_init(&lp);
    if (!a.gpu) {
        lp.backend = TRANSCRIBE_BACKEND_CPU;
    }
    auto * m = new model_t;
    transcribe_status st = transcribe_model_load_file(a.model.c_str(), &lp, &m->model);
    if (st != TRANSCRIBE_OK) {
        err = "failed to load gigaam model " + a.model + ": " + transcribe_status_string(st);
        free_model(m);
        return nullptr;
    }
    transcribe_session_params sp;
    transcribe_session_params_init(&sp);
    sp.n_threads = a.threads;
    st = transcribe_session_init(m->model, &sp, &m->session);
    if (st != TRANSCRIBE_OK) {
        err = std::string("failed to start a gigaam session: ") + transcribe_status_string(st);
        free_model(m);
        return nullptr;
    }
    if (!a.vad.empty()) {
        m->gate = vad_open(a.vad, a.threads);
        if (!m->gate) {
            fprintf(stderr, "ox-stt: failed to load VAD model %s; no speech check\n", a.vad.c_str());
        }
    }
    return m;
}

// Silero VAD through transcribe.cpp: it loads the same ggml-silero .bin whisper.cpp does. On the CPU.
struct vad_t {
    transcribe_model *       model = nullptr;
    transcribe_vad_session * session = nullptr;
    int                      n_probs = 0;
};

void vad_close(vad_t * v) {
    if (!v) return;
    transcribe_vad_session_free(v->session);
    transcribe_model_free(v->model);
    delete v;
}

vad_t * vad_open(const std::string & path, int threads) {
    transcribe_model_load_params lp;
    transcribe_model_load_params_init(&lp);
    lp.backend = TRANSCRIBE_BACKEND_CPU;
    auto * v = new vad_t;
    transcribe_vad_session_params sp;
    transcribe_vad_session_params_init(&sp);
    sp.n_threads = threads;
    if (transcribe_model_load_file(path.c_str(), &lp, &v->model) != TRANSCRIBE_OK ||
        transcribe_vad_session_init(v->model, &sp, &v->session) != TRANSCRIBE_OK) {
        vad_close(v);
        return nullptr;
    }
    return v;
}

void vad_reset(vad_t * v) { transcribe_vad_stream_reset(v->session); }

bool vad_feed(vad_t * v, const float * pcm, int n) {
    v->n_probs = 0;
    if (transcribe_vad_stream_feed(v->session, pcm, n) != TRANSCRIBE_OK) {
        return false;
    }
    transcribe_vad_result res;
    transcribe_vad_result_init(&res);
    if (transcribe_vad_get_result(v->session, &res) != TRANSCRIBE_OK) {
        return false;
    }
    v->n_probs = res.n_probs;
    return true;
}

int vad_n_probs(vad_t * v) { return v->n_probs; }
const float * vad_probs(vad_t * v) { return transcribe_vad_probs(v->session); }

// Does one window of the clip reach HEARS_P? VAD_LEAD of silence goes first and the last window is filled up with it.
oxstt::words::vad_says ask_vad(vad_t * v, const float * pcm, size_t n) {
    using oxstt::words::vad_says;
    if (!v) return vad_says::unknown;
    std::vector<float> in(oxstt::words::VAD_LEAD, 0.0f);
    in.insert(in.end(), pcm, pcm + n);
    in.resize((in.size() + oxstt::SEG_WIN - 1) / oxstt::SEG_WIN * oxstt::SEG_WIN, 0.0f);
    vad_reset(v);
    if (!vad_feed(v, in.data(), (int) in.size())) return vad_says::unknown;
    const float * p = vad_probs(v);
    for (int i = 0; i < vad_n_probs(v); ++i) {
        if (p[i] >= oxstt::words::HEARS_P) return vad_says::speech;
    }
    return vad_says::silence;
}

// Decodes chunk by chunk (chunk_bounds; a chunk is far longer than the encoder window, which the library handles).
// Any status but OK is a
// failure, a truncated or repeating transcript included: the daemon's backup answers, never a partial text.
bool decode_audio(model_t * m, const args & a, const std::vector<float> & x, result & r, std::string & err,
                  const std::shared_ptr<const oxstt::boost::graph> & = nullptr, float = 0.0f,
                  bool one_shot = false) {
    const std::vector<size_t> b = chunk_bounds(x, (size_t) (a.chunk_s * SR));
    for (size_t c = 0; c + 1 < b.size(); ++c) {
        const double off = (double) b[c] / SR;
        const size_t n   = b[c + 1] - b[c];
        transcribe_run_params rp;
        transcribe_run_params_init(&rp);
        rp.timestamps = TRANSCRIBE_TIMESTAMPS_TOKEN;
        transcribe_status st = TRANSCRIBE_OK;
        auto run = [&](const float * pcm, size_t len) {
            st = transcribe_run(m->session, pcm, (int) len, &rp);
            return st == TRANSCRIBE_OK ? transcribe_full_text(m->session) : nullptr;
        };
        // noise alone stays empty text on a one-shot clip (words.h); a session's VAD has already cut it away
        if (one_shot) {
            auto vad = [&](const float * pcm, size_t len) { return ask_vad(m->gate, pcm, len); };
            const oxstt::words::heard h = oxstt::words::listen(x.data() + b[c], n, vad, run);
            if (h == oxstt::words::heard::nothing) {
                fprintf(stderr, "ox-stt: no speech in %.2f s of audio\n", (double) n / SR);
                continue;
            }
        }
        if (n < oxstt::words::MIN_SAMPLES) {
            continue;  // the model refuses it
        }
        if (!run(x.data() + b[c], n)) {
            err = "gigaam failed on chunk " + std::to_string(c) + " at " + std::to_string(off) + " s: " +
                  transcribe_status_string(st);
            return false;
        }
        std::vector<oxstt::words::token> toks;
        for (int i = 0; i < transcribe_n_tokens(m->session); ++i) {
            transcribe_token t;
            transcribe_token_init(&t);
            if (transcribe_get_token(m->session, i, &t) != TRANSCRIBE_OK || !t.text) {
                err = "gigaam returned an unreadable token";
                return false;
            }
            toks.push_back({ t.text, t.t0_ms / 1000.0, t.t1_ms / 1000.0, t.p });
        }
        std::vector<oxstt::words::word>    words;
        std::vector<oxstt::words::segment> segments;
        oxstt::words::from_tokens(toks, off, (double) b[c + 1] / SR, words, segments);
        // text with no words would print as silence
        const char * full = transcribe_full_text(m->session);
        if (words.empty() && full && std::string(full).find_first_not_of(" \t\n") != std::string::npos) {
            err = "gigaam returned text without timed tokens";
            return false;
        }
        for (const auto & w : words) r.words.push_back({ w.w, w.s, w.e, w.p });
        for (const auto & s : segments) r.segments.push_back({ s.s, s.e, s.text });
    }
    return true;
}

boost_plan make_plan(model_t *, const std::vector<oxstt::boost::term> &, float) { return {}; }

bool run_cli(const args & a, const std::vector<float> & x, result & r, std::string & err,
             const std::vector<oxstt::boost::term> &) {
    model_t * m = load_model(a, err);
    if (!m) {
        return false;
    }
    const auto t_dec = std::chrono::steady_clock::now();
    const bool ok = decode_audio(m, a, x, r, err, nullptr, 0.0f, true);
    if (a.verbose) {
        fprintf(stderr, "ox-stt: decode_ms=%.1f\n",
                std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t_dec).count());
    }
    free_model(m);
    return ok;
}
}  // namespace
