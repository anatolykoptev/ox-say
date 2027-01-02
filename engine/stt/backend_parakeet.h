// The ox-stt backend of ox-stt.cpp: Parakeet (the server and the CLI) and Whisper (CLI only) on whisper.cpp.
// Included once by ox-stt.cpp after the shared types; not a standalone header.
#pragma once

#include "parakeet.h"
#include "whisper.h"

#include "vad_whisper.h"  // the session VAD, shared with backend_tinyasr.h

namespace {

using model_t = parakeet_context;

void no_log(ggml_log_level, const char *, void *) {}

void quiet_logs() {
    parakeet_log_set(no_log, nullptr);
    whisper_log_set(no_log, nullptr);
}

void free_model(model_t * ctx) { parakeet_free(ctx); }

// Loads the model and checks --chunk-s against its audio context once; the returned context is
// reused for every decode (CLI: one run; --serve: one per request).
model_t * load_model(const args & a, std::string & err) {
    parakeet_context_params cp = parakeet_context_default_params();
    cp.use_gpu = a.gpu;
    parakeet_context * ctx = parakeet_init_from_file_with_params(a.model.c_str(), cp);
    if (!ctx) {
        err = "failed to load parakeet model " + a.model;
        return nullptr;
    }
    // Longer chunks than the model's audio context take parakeet's dynamic-encoder path, whose segment
    // times are in encoder frames (80 ms), not mel frames; stay on the fixed-context path.
    // A chunk of n samples has n/160 + 1 mel frames: at most n_audio_ctx - 1 hops, i.e. 49.99 s,
    // and decode_parakeet adds an edge pad on both sides of every chunk (edge_pad.h): 47.99 s.
    const double max_s = (parakeet_n_audio_ctx(ctx) - 1) / 100.0 - 2.0 * edge_pad::kPadSamples / SR;
    if (a.chunk_s > max_s) {
        parakeet_free(ctx);
        char msg[96];
        snprintf(msg, sizeof(msg), "--chunk-s must be at most %.2f s for this model", max_s);
        err = msg;
        return nullptr;
    }
    return ctx;
}

// Hooks of one chunk's decode: the boost run is reset when the encoder starts, advanced on every emitted
// token and asked for the bias at every step that would emit one.
bool boost_encoder_begin(parakeet_context *, parakeet_state *, void * ud) {
    static_cast<oxstt::boost::run *>(ud)->reset();
    return true;
}
void boost_new_token(parakeet_context *, parakeet_state *, const parakeet_token_data * d, void * ud) {
    static_cast<oxstt::boost::run *>(ud)->on_token(d->id);
}
void boost_token_bias(parakeet_context *, parakeet_state *, const float * logits, float * bias, int n_vocab,
                      void * ud) {
    static_cast<oxstt::boost::run *>(ud)->fill(logits, bias, n_vocab);
}

// graph: optional boost graph (null = today's decode, byte for byte), applied with weight alpha.
bool decode_audio(model_t * ctx, const args & a, const std::vector<float> & x, result & r,
                     std::string & err, const std::shared_ptr<const oxstt::boost::graph> & graph = nullptr,
                     float alpha = 0.0f, bool /*one_shot: ox-gigaam's speech check*/ = false) {
    const std::vector<size_t> b = chunk_bounds(x, (size_t) (a.chunk_s * SR));
    std::vector<float> padded;
    for (size_t c = 0; c + 1 < b.size(); ++c) {
        const double off = (double) b[c] / SR;
        const size_t n   = b[c + 1] - b[c];
        // Edge context (#123, edge_pad.h): decode noise | chunk | noise and map the tokens back.
        // A chunk with no frame above the silence floor is decoded as it is, so silence stays empty.
        edge_pad::layout lay;
        const bool    is_padded = edge_pad::pad(x.data() + b[c], n, padded, lay);
        const float * in        = is_padded ? padded.data() : x.data() + b[c];
        const int     n_in      = (int) (is_padded ? padded.size() : n);
        parakeet_full_params fp = parakeet_full_default_params(PARAKEET_SAMPLING_GREEDY);
        fp.n_threads  = a.threads;
        fp.no_context = true;
        std::unique_ptr<oxstt::boost::run> brun;  // one run per chunk: parakeet_full restarts the decoder
        if (graph) {
            brun = std::make_unique<oxstt::boost::run>(graph, alpha);
            fp.encoder_begin_callback           = boost_encoder_begin;
            fp.encoder_begin_callback_user_data = brun.get();
            fp.new_token_callback               = boost_new_token;
            fp.new_token_callback_user_data     = brun.get();
            fp.token_bias_callback              = boost_token_bias;
            fp.token_bias_callback_user_data    = brun.get();
        }
        if (parakeet_full(ctx, fp, in, n_in) != 0) {
            err = "parakeet failed on chunk " + std::to_string(c) + " at " + std::to_string(off) + " s";
            return false;
        }
        const double end = (double) b[c + 1] / SR;
        size_t n_tok = 0;
        r.has_tokens = r.has_tokens || brun != nullptr;
        int n_dropped = 0;  // tokens the decoder made out of a pad alone
        for (int i = 0; i < parakeet_full_n_segments(ctx); ++i) {
            std::vector<edge_pad::token> toks;
            for (int j = 0; j < parakeet_full_n_tokens(ctx, i); ++j) {
                const parakeet_token_data d = parakeet_full_get_token_data(ctx, i, j);
                toks.push_back({ parakeet_full_get_token_text(ctx, i, j), d.t0, d.t1, d.p, d.is_word_start });
                if (brun) {
                    // d.p is the raw probability (the hook keeps the logits unbiased); the run recorded,
                    // in emission order, which tokens the bias changed
                    const size_t k = n_tok++;
                    const bool agrees = k < brun->ids().size() && brun->ids()[k] == d.id;
                    if (!agrees) {
                        fprintf(stderr, "ox-stt: boost record out of step with the decode at token %zu\n", k);
                    }
                    r.tokens.push_back({ d.id, toks.back().piece, d.p, agrees && brun->changed()[k] });
                }
            }
            const edge_pad::segment_result sr = edge_pad::map_segment(
                toks, parakeet_full_get_segment_text(ctx, i), parakeet_full_get_segment_t0(ctx, i),
                parakeet_full_get_segment_t1(ctx, i), is_padded ? &lay : nullptr, off, end, r.words);
            n_dropped += sr.n_dropped;
            if (sr.keep) {
                r.segments.push_back({ sr.s, sr.e, sr.text });
            }
        }
        if (n_dropped > 0) {
            fprintf(stderr, "ox-stt: chunk at %.2f s: dropped %d token(s) decoded from the edge pad\n", off, n_dropped);
        }
    }
    return true;
}

// Builds a plan from parsed wire terms. Fail-open: no terms, alpha 0 or a list nothing of which the
// vocabulary can spell give an empty plan; diagnostics carry counts and line numbers, never term text.
boost_plan make_plan(model_t * ctx, const std::vector<oxstt::boost::term> & terms, float alpha) {
    boost_plan p;
    if (!(alpha > 0.0f) || terms.empty()) return p;
    oxstt::boost::vocab_view v;
    v.n_vocab = parakeet_n_vocab(ctx);
    v.piece   = [ctx](int i) { return parakeet_token_to_str(ctx, i); };
    std::vector<std::string> skipped;
    const auto t_build = std::chrono::steady_clock::now();
    p.graph = oxstt::boost::graph::build(terms, v, oxstt::boost::params{}, &skipped);
    p.sp    = std::make_shared<const oxstt::boost::speller>(terms);
    fputs(oxstt::boost::skip_report(skipped).c_str(), stderr);
    // counts and time only, never the terms; one line per list actually built (an unchanged list is cached)
    fprintf(stderr, "ox-stt: boost: graph of %zu term(s) built in %.1f ms\n", terms.size(),
            std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t_build).count());
    p.alpha = alpha;
    return p;
}

void apply_plan(result & r, const boost_plan & p);

bool run_parakeet(const args & a, const std::vector<float> & x, result & r, std::string & err,
                  const std::vector<oxstt::boost::term> & terms = {}) {
    model_t * ctx = load_model(a, err);
    if (!ctx) {
        return false;
    }
    const boost_plan plan = make_plan(ctx, terms, a.boost_alpha);
    const auto t_dec = std::chrono::steady_clock::now();
    const bool ok = decode_audio(ctx, a, x, r, err, plan.graph, plan.alpha);
    if (ok) apply_plan(r, plan);
    if (a.verbose) {
        fprintf(stderr, "ox-stt: decode_ms=%.1f\n",
                std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t_dec).count());
    }
    free_model(ctx);
    return ok;
}

bool run_whisper(const args & a, const std::vector<float> & x, result & r, std::string & err) {
    whisper_context_params cp = whisper_context_default_params();
    cp.use_gpu    = a.gpu;
    cp.flash_attn = true;
    whisper_context * ctx = whisper_init_from_file_with_params(a.model.c_str(), cp);
    if (!ctx) {
        err = "failed to load whisper model " + a.model;
        return false;
    }
    whisper_full_params fp = whisper_full_default_params(WHISPER_SAMPLING_BEAM_SEARCH);
    fp.n_threads        = a.threads;
    fp.beam_search.beam_size = 5;
    fp.greedy.best_of   = 5;
    fp.language         = a.lang.empty() ? "auto" : a.lang.c_str();
    fp.detect_language  = false;
    fp.initial_prompt   = a.prompt.empty() ? nullptr : a.prompt.c_str();
    fp.token_timestamps = true;
    fp.max_len          = 1;  // one segment per word
    fp.split_on_word    = true;
    fp.print_progress   = false;
    fp.print_realtime   = false;
    fp.print_timestamps = false;
    if (whisper_full(ctx, fp, x.data(), (int) x.size()) != 0) {
        whisper_free(ctx);
        err = "whisper failed";
        return false;
    }
    r.language = whisper_lang_str(whisper_full_lang_id(ctx));
    for (int i = 0; i < whisper_full_n_segments(ctx); ++i) {
        const double s = whisper_full_get_segment_t0(ctx, i) / 100.0;
        const double e = whisper_full_get_segment_t1(ctx, i) / 100.0;
        std::string t = whisper_full_get_segment_text(ctx, i);
        const size_t first = t.find_first_not_of(' ');
        t = first == std::string::npos ? "" : t.substr(first);
        if (t.empty()) {
            continue;
        }
        double p = 0;
        int n = 0;
        for (int j = 0; j < whisper_full_n_tokens(ctx, i); ++j) {
            if (whisper_full_get_token_id(ctx, i, j) < whisper_token_eot(ctx)) {
                p += whisper_full_get_token_p(ctx, i, j);
                ++n;
            }
        }
        r.words.push_back({ t, s, e, n ? p / n : 0.0 });
        r.segments.push_back({ s, e, t });
    }
    whisper_free(ctx);
    return true;
}

bool run_cli(const args & a, const std::vector<float> & x, result & r, std::string & err,
             const std::vector<oxstt::boost::term> & terms) {
    return a.engine == "whisper" ? run_whisper(a, x, r, err) : run_parakeet(a, x, r, err, terms);
}

}  // namespace
