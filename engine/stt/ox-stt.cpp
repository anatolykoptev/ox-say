// ox-stt: speech-to-text with word timings, JSON out. Parakeet TDT (default) or Whisper via whisper.cpp.
//
//   ox-stt -m <model> -f <16 kHz mono WAV> [--engine parakeet|whisper] [-l lang] [--prompt text]
//          [-t threads] [-ng] [--chunk-s 30] [-o out.json] [-v]
//
//   ox-stt -m <parakeet model> -f <WAV> --terms-stdin [--boost-alpha <f>]
//          reads terms (one per line, "term[<TAB>weight]", at least 3 characters, at most 200) from stdin only,
//          never from argv or a file, and boosts them in the greedy decode (engine/stt/boost.h): the decoder
//          re-ranks the non-blank candidates of a step it was going to emit a token for; blank, duration and
//          the reported probabilities are untouched. --boost-alpha scales the boost (default 0 = off, and
//          off prints byte-for-byte what a run without the flags prints). With a boost on, the JSON gains
//          "tokens":[{"id","t","p","boosted"}] and "text_raw" after "words": every emitted token with its RAW (unboosted)
//          probability and whether the boost changed it, so a veto on a low raw p can be computed after
//          the fact. Term lines may carry spoken forms ("GitHub<TAB>Гитхаб<TAB>Гит хаб"; a numeric second
//          field is the weight): the model writes a Latin name in Cyrillic when it is said inside Russian
//          speech, so every spoken form is boosted too and, after the decode, replaced by the written form on
//          whole words only ("text" is mapped, "text_raw" is as decoded). --boost-alpha is 0..100 (the weights
//          of a term line too); a larger or non-finite number is refused, not clamped, because an infinite bias would
//          corrupt every decode step. The server takes the list per request instead, see below.
//
//   ox-stt --serve -m <parakeet model> --port <port> [--vad <silero VAD model>]
//          [-t threads] [-ng] [--chunk-s 30] [-v]
//          loads the model once, warms it up, then serves loopback HTTP (whisper stays CLI-only):
//            GET  /health      -> 200 {"status":"ok"}
//            POST /transcribe  -> body is a 16 kHz mono WAV sent as Content-Type: audio/wav with a
//                                 Content-Length; 200 with the same JSON the CLI prints
//                                 Optional header X-Ox-Terms: base64url (no padding, at most 4 KB) of
//                                 {"alpha":2,"terms":["OxSay\t1\tоксей","Devin"]} (terms_wire.h): the same term
//                                 lines as --terms-stdin, boosted for this request only; a missing, malformed or
//                                 oversize header means an unboosted decode, never an error, and term text is
//                                 never logged. With a boost on the JSON also carries "tokens" and "text_raw".
//          with --vad, streaming dictation sessions:
//            POST /sessions              -> {"id":<32 lowercase hex>}; application/json; an optional JSON body
//                                 (at most 16 KB) carries the same {"alpha","terms"} list, fixed for the session
//                                 and its finish re-decode; a malformed body means no boost, never a refusal;
//                                 429 "at most 4 sessions", 500 "failed to init VAD context",
//                                 500 "no entropy"; when nothing has decoded for 60 s or more it also
//                                 queues a one-second silent decode ahead of the session's
//                                 segments, so a model the OS paged out pages back in during
//                                 speech (stderr: "pre-warm after N s idle took M ms")
//            POST /sessions/<id>/audio   -> raw little-endian float32 mono 16 kHz PCM
//                                 (application/octet-stream, <= 30 s per call); Silero VAD cuts the
//                                 stream at pauses and finished pieces decode in the background;
//                                 200 {"segments":[...],"words":[...],"pending":N} with what decoded
//                                 since the previous response; 429 "decode backlog" when the
//                                 session has more than 8 segments queued or decoding (the audio
//                                 is NOT taken, so the client can retry or fall back);
//                                 500 "decode failed" once any of the session's decodes failed
//            POST /sessions/<id>/finish  -> flushes the open segment, waits out the queued decodes,
//                                 200 with the same fields plus "done":true and the whole "text";
//                                 500 "decode failed" (the session is deleted) after a decode
//                                 failure, 504 when the 60 s drain bound is hit. Re-decode at
//                                 release (#88): a session that was cut (more than one segment)
//                                 and whose audio fits --redecode-max-s (15; 0 disables) is
//                                 decoded once more whole, through the same padded decode path
//                                 as /transcribe, and that text answers as "text" with
//                                 "redecoded":true; a failed or empty re-decode, or one that
//                                 dropped part of a segment (redecode.h), answers the
//                                 streamed text instead (one stderr line says why). The
//                                 re-decode also needs the session's own measured decode speed
//                                 to predict it inside --redecode-budget-ms (500; 0 disables):
//                                 a slow CPU decode keeps the streamed text (one stderr line)
//            DELETE /sessions/<id>       -> drops the session and its queued work
//          without --vad the session routes answer 501. The Host header must name loopback.
//          Anything else is refused (403, 405, 411, 415); methods other than GET, HEAD, POST
//          and DELETE are refused before their body would be read.
//          Client rule: on any non-200 from a session route the stream is unreliable (a failed
//          decode cannot pass for silence — words would go missing); upload the whole recording
//          to POST /transcribe or the daemon's one-shot route instead.
//
// Output: {"engine","language","duration_s","elapsed_s","text","segments":[{"s","e","text"}],
//          "words":[{"w","s","e","p"}]}, times in seconds.
//
// Parakeet runs on chunks of at most --chunk-s seconds, cut at the quietest 10 ms frame near the end of
// each window: one graph per chunk keeps every GPU command buffer short (a GPU that drives the display
// is killed by the macOS watchdog after a few seconds) and the encoder's attention cost linear in length.
#include "parakeet.h"
#include "whisper.h"

#include "../common/wav_reader.h"
#include "boost.h"
#include "terms_wire.h"
#include "edge_pad.h"
#include "redecode.h"
#include "segmenter.h"

#include "httplib.h"

#include <arpa/inet.h>

#include <algorithm>
#include <atomic>
#include <cctype>
#include <chrono>
#include <cmath>
#include <condition_variable>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <deque>
#include <memory>
#include <mutex>
#include <random>
#include <string>
#include <thread>
#include <unordered_map>
#include <vector>

namespace {

constexpr int SR = 16000;

using word = edge_pad::word;  // {w, s, e, p}

struct segment {
    double s, e;
    std::string text;
};

// A decoded token as the boost reports it: raw (unboosted) probability, and whether the boost changed it.
struct token_rec {
    int id;
    std::string text;
    float p;
    bool boosted;
};

struct result {
    std::string language;
    std::vector<segment> segments;
    std::vector<word> words;
    bool has_tokens = false;  // set when a boost graph was active; the JSON then carries "tokens"
    std::vector<token_rec> tokens;
    std::string text_raw;  // boost active: the text as decoded, before spoken forms became written forms
};

struct args {
    std::string model, file, out, engine = "parakeet", lang, prompt, vad;
    int threads = 6;
    bool gpu = true, verbose = false, serve = false;
    int port = 0;  // set to a valid 1..65535 value by parse, or flagged invalid
    double chunk_s = 30.0;
    double redecode_max_s = 15.0;  // --serve only: re-decode at finish, 0 disables
    double redecode_budget_ms = 500.0;  // --serve only: re-decode only if predicted to fit, 0 disables
    bool terms_stdin = false;  // CLI only: read boost terms from stdin
    float boost_alpha = 0.0f;  // 0 = off
};

void usage(const char * argv0) {
    fprintf(stderr,
            "usage: %s -m model -f audio.wav [--engine parakeet|whisper] [-l lang] [--prompt text]\n"
            "          [-t threads] [-ng] [--chunk-s 30] [-o out.json] [-v]\n"
            "       %s -m parakeet-model -f audio.wav --terms-stdin [--boost-alpha 1]   (terms on stdin)\n"
            "       %s --serve -m model --port port [--vad silero-vad.bin] [-t threads] [-ng]\n"
            "          [--chunk-s 30] [--redecode-max-s 15] [--redecode-budget-ms 500] [-v]\n"
            "audio must be a 16 kHz mono WAV (PCM16 or float32): ffmpeg -i in -ar 16000 -ac 1 out.wav\n"
            "--vad enables the /sessions routes: POST /sessions, then raw little-endian float32\n"
            "mono 16 kHz PCM chunks to /sessions/<id>/audio, POST /sessions/<id>/finish or\n"
            "DELETE /sessions/<id> to end it\n",
            argv0, argv0, argv0);
}

bool parse(int argc, char ** argv, args & a) {
    for (int i = 1; i < argc; ++i) {
        const std::string k = argv[i];
        auto next = [&](std::string & v) {
            if (i + 1 >= argc) {
                return false;
            }
            v = argv[++i];
            return true;
        };
        std::string v;
        if (k == "-m" || k == "--model") {
            if (!next(a.model)) return false;
        } else if (k == "-f" || k == "--file") {
            if (!next(a.file)) return false;
        } else if (k == "-o" || k == "--out") {
            if (!next(a.out)) return false;
        } else if (k == "--engine") {
            if (!next(a.engine)) return false;
        } else if (k == "-l" || k == "--language") {
            if (!next(a.lang)) return false;
        } else if (k == "--prompt") {
            if (!next(a.prompt)) return false;
        } else if (k == "-t" || k == "--threads") {
            if (!next(v)) return false;
            a.threads = std::max(1, atoi(v.c_str()));
        } else if (k == "--chunk-s") {
            if (!next(v)) return false;
            a.chunk_s = atof(v.c_str());
        } else if (k == "--redecode-max-s") {
            if (!next(v)) return false;
            a.redecode_max_s = atof(v.c_str());
        } else if (k == "--redecode-budget-ms") {
            if (!next(v)) return false;
            a.redecode_budget_ms = atof(v.c_str());
        } else if (k == "--terms-stdin") {
            a.terms_stdin = true;
        } else if (k == "--boost-alpha") {
            if (!next(v)) return false;
            if (!oxstt::boost::parse_alpha(v, a.boost_alpha)) return false;
        } else if (k == "--serve") {
            a.serve = true;
        } else if (k == "--vad") {
            if (!next(a.vad)) return false;
        } else if (k == "--port") {
            if (!next(v)) return false;
            char * end = nullptr;
            const long p = strtol(v.c_str(), &end, 10);
            const bool whole = !v.empty() && std::isdigit((unsigned char) v[0]) && *end == '\0';
            a.port = !whole || p < 1 ? -1 : (p > 65535 ? 65536 : (int) p);  // out of range stays invalid
        } else if (k == "-ng" || k == "--no-gpu") {
            a.gpu = false;
        } else if (k == "-v" || k == "--verbose") {
            a.verbose = true;
        } else {
            fprintf(stderr, "unknown argument: %s\n", k.c_str());
            return false;
        }
    }
    if (a.model.empty() || (a.engine != "parakeet" && a.engine != "whisper") ||
        !std::isfinite(a.chunk_s) || a.chunk_s < 5.0 || !std::isfinite(a.redecode_max_s) ||
        a.redecode_max_s < 0.0 || !std::isfinite(a.redecode_budget_ms) || a.redecode_budget_ms < 0.0) {
        return false;
    }
    if ((a.terms_stdin || a.boost_alpha != 0.0f) && (a.serve || a.engine != "parakeet")) {
        return false;  // boosting is a parakeet CLI feature for now
    }
    if (a.serve) {
        // serve mode is parakeet only and takes audio over HTTP, not from flags
        return a.engine == "parakeet" && a.file.empty() && a.out.empty() && a.lang.empty() &&
               a.prompt.empty() && a.port >= 1 && a.port <= 65535;
    }
    return a.port == 0 && !a.file.empty() && a.vad.empty();
}

// 16 kHz mono PCM16 or float32 WAV -> float samples (the reader ox-align shares: engine/common/wav_reader.h)
bool read_wav_bytes(const unsigned char * buf, size_t size, std::vector<float> & out, std::string & err) {
    return oxwav::read_bytes(buf, size, out, err);
}

bool read_wav(const std::string & path, std::vector<float> & out, std::string & err) {
    return oxwav::read_file(path, out, err);
}

// chunk boundaries (sample offsets): windows of at most max_len samples, each cut at the centre of the
// quietest 150 ms stretch in its last fifth. A stretch, not a single 10 ms frame: the closure of a stop
// consonant is quiet for a frame or two and would cut a word in half.
std::vector<size_t> chunk_bounds(const std::vector<float> & x, size_t max_len) {
    std::vector<size_t> b = { 0 };
    const size_t hop  = SR / 100;
    const size_t span = 15;  // hops per stretch
    while (x.size() - b.back() > max_len) {
        const size_t start = b.back();
        const size_t lo    = start + max_len * 4 / 5;
        const size_t hi    = start + max_len;
        std::vector<double> e;  // energy per hop in [lo, hi)
        for (size_t i = lo; i + hop <= hi; i += hop) {
            double v = 0;
            for (size_t j = i; j < i + hop; ++j) {
                v += (double) x[j] * x[j];
            }
            e.push_back(v);
        }
        size_t best = hi - hop;
        if (e.size() >= span) {
            double sum = 0;
            for (size_t k = 0; k < span; ++k) {
                sum += e[k];
            }
            double best_sum = sum;
            size_t best_k   = 0;
            for (size_t k = span; k < e.size(); ++k) {
                sum += e[k] - e[k - span];
                if (sum < best_sum) {
                    best_sum = sum;
                    best_k   = k - span + 1;
                }
            }
            best = lo + (best_k + span / 2) * hop;
        }
        b.push_back(best);
    }
    b.push_back(x.size());
    return b;
}

void no_log(ggml_log_level, const char *, void *) {}

// Loads the model and checks --chunk-s against its audio context once; the returned context is
// reused for every decode (CLI: one run; --serve: one per request).
parakeet_context * load_parakeet(const args & a, std::string & err) {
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
bool decode_parakeet(parakeet_context * ctx, const args & a, const std::vector<float> & x, result & r,
                     std::string & err, const std::shared_ptr<const oxstt::boost::graph> & graph = nullptr,
                     float alpha = 0.0f) {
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

// One request's boost: the graph, the spoken->written speller built from the same terms, and alpha. Empty
// (graph == nullptr) means decode without boosting.
struct boost_plan {
    std::shared_ptr<const oxstt::boost::graph> graph;
    std::shared_ptr<const oxstt::boost::speller> sp;
    float alpha = 0.0f;
};

// Builds a plan from parsed wire terms. Fail-open: no terms, alpha 0 or a list nothing of which the
// vocabulary can spell give an empty plan; diagnostics carry counts and line numbers, never term text.
boost_plan make_plan(parakeet_context * ctx, const std::vector<oxstt::boost::term> & terms, float alpha) {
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

// The last list built: an unchanged list (same text, same alpha) reuses its graph. One entry is enough, the
// daemon sends the same glossary with every request until the glossary file changes.
struct plan_cache {
    std::mutex mu;
    std::string key;
    boost_plan plan;
};

// Wire (session body or header) -> plan. nullptr wire (nothing sent) and every refusal give an empty plan.
boost_plan plan_from_wire(parakeet_context * ctx, plan_cache & pc, const oxstt::boost::wire * w) {
    if (!w) return {};
    const std::string key = std::to_string(w->alpha) + "\n" + w->lines;
    {
        std::lock_guard<std::mutex> l(pc.mu);
        if (!pc.key.empty() && pc.key == key) return pc.plan;
    }
    std::string perr;
    const std::vector<oxstt::boost::term> terms = oxstt::boost::parse_terms(w->lines, perr);
    if (!perr.empty()) fprintf(stderr, "ox-stt: terms: %s", perr.c_str());  // line numbers only
    boost_plan p = make_plan(ctx, terms, w->alpha);
    std::lock_guard<std::mutex> l(pc.mu);
    pc.key = key;
    pc.plan = p;
    return p;
}

// Spoken -> written after a boosted decode (text_raw keeps the decode as it came).
void apply_plan(result & r, const boost_plan & p) {
    if (!p.graph) return;
    for (const segment & sg : r.segments) {
        r.text_raw += (r.text_raw.empty() ? "" : " ") + sg.text;
    }
    for (segment & sg : r.segments) sg.text = p.sp->map(sg.text);
    // "words" is one decoded word per entry, so only a single-word spoken form can match there; a multi-word spoken
    // form ("Окс Сей") is mapped in the segment and text above but its words keep the decoder's spelling. The app
    // reads "text"; the per-word timings stay exactly what the decoder emitted.
    for (word & w : r.words) w.w = p.sp->map(w.w);
}

bool run_parakeet(const args & a, const std::vector<float> & x, result & r, std::string & err,
                  const std::vector<oxstt::boost::term> & terms = {}) {
    parakeet_context * ctx = load_parakeet(a, err);
    if (!ctx) {
        return false;
    }
    const boost_plan plan = make_plan(ctx, terms, a.boost_alpha);
    const auto t_dec = std::chrono::steady_clock::now();
    const bool ok = decode_parakeet(ctx, a, x, r, err, plan.graph, plan.alpha);
    if (ok) apply_plan(r, plan);
    if (a.verbose) {
        fprintf(stderr, "ox-stt: decode_ms=%.1f\n",
                std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t_dec).count());
    }
    parakeet_free(ctx);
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

// length of the well-formed UTF-8 sequence at s[i] (RFC 3629: no overlongs, no surrogates,
// nothing above U+10FFFF), or 0
size_t utf8_len(const std::string & s, size_t i) {
    const unsigned char c = s[i];
    size_t        n  = 0;
    unsigned char lo = 0x80, hi = 0xBF;  // allowed range of the second byte
    if (c < 0x80) {
        return 1;
    } else if (c >= 0xC2 && c <= 0xDF) {
        n = 2;
    } else if (c >= 0xE0 && c <= 0xEF) {
        n  = 3;
        lo = c == 0xE0 ? 0xA0 : 0x80;
        hi = c == 0xED ? 0x9F : 0xBF;
    } else if (c >= 0xF0 && c <= 0xF4) {
        n  = 4;
        lo = c == 0xF0 ? 0x90 : 0x80;
        hi = c == 0xF4 ? 0x8F : 0xBF;
    } else {
        return 0;
    }
    if (i + n > s.size()) {
        return 0;
    }
    const unsigned char c1 = s[i + 1];
    if (c1 < lo || c1 > hi) {
        return 0;
    }
    for (size_t k = 2; k < n; ++k) {
        if (((unsigned char) s[i + k] >> 6) != 0x2) {
            return 0;
        }
    }
    return n;
}

void json_str(std::string & o, const std::string & s0) {
    // model tokens are bytes; replace anything that is not valid UTF-8 with U+FFFD
    std::string s;
    for (size_t i = 0; i < s0.size();) {
        const size_t n = utf8_len(s0, i);
        if (n == 0) {
            s += "\xEF\xBF\xBD";
            ++i;
        } else {
            s.append(s0, i, n);
            i += n;
        }
    }
    o += '"';
    for (unsigned char c : s) {
        switch (c) {
            case '"':  o += "\\\""; break;
            case '\\': o += "\\\\"; break;
            case '\n': o += "\\n"; break;
            case '\r': o += "\\r"; break;
            case '\t': o += "\\t"; break;
            default:
                if (c < 0x20) {
                    char u[8];
                    snprintf(u, sizeof(u), "\\u%04x", c);
                    o += u;
                } else {
                    o += (char) c;
                }
        }
    }
    o += '"';
}

std::string num(double v) {
    char b[32];
    snprintf(b, sizeof(b), "%.3f", v);
    return b;
}

// The one JSON shape of ox-stt, shared by the CLI (stdout/-o) and POST /transcribe. Trailing
// newline included.
std::string result_json(const std::string & engine, const result & r, size_t n_samples, double elapsed) {
    std::string text;
    for (const segment & s : r.segments) {
        text += (text.empty() ? "" : " ") + s.text;
    }
    std::string o = "{\"engine\":";
    json_str(o, engine);
    o += ",\"language\":";
    if (r.language.empty()) {
        o += "null";
    } else {
        json_str(o, r.language);
    }
    o += ",\"duration_s\":" + num((double) n_samples / SR) + ",\"elapsed_s\":" + num(elapsed) + ",\"text\":";
    json_str(o, text);
    o += ",\"segments\":[";
    for (size_t i = 0; i < r.segments.size(); ++i) {
        o += (i ? "," : "") + std::string("{\"s\":") + num(r.segments[i].s) + ",\"e\":" + num(r.segments[i].e) + ",\"text\":";
        json_str(o, r.segments[i].text);
        o += "}";
    }
    o += "],\"words\":[";
    for (size_t i = 0; i < r.words.size(); ++i) {
        o += (i ? "," : "") + std::string("{\"w\":");
        json_str(o, r.words[i].w);
        o += ",\"s\":" + num(r.words[i].s) + ",\"e\":" + num(r.words[i].e) + ",\"p\":" + num(r.words[i].p) + "}";
    }
    o += "]";
    if (r.has_tokens) {
        o += ",\"tokens\":[";
        for (size_t i = 0; i < r.tokens.size(); ++i) {
            char p[32];
            snprintf(p, sizeof(p), "%.6f", r.tokens[i].p);
            o += (i ? "," : "") + std::string("{\"id\":") + std::to_string(r.tokens[i].id) + ",\"t\":";
            json_str(o, r.tokens[i].text);
            o += std::string(",\"p\":") + p + ",\"boosted\":" + (r.tokens[i].boosted ? "true" : "false") + "}";
        }
        o += "],\"text_raw\":";
        json_str(o, r.text_raw);
    }
    o += "}\n";
    return o;
}

std::string error_json(const std::string & err) {
    std::string o = "{\"error\":";
    json_str(o, err);
    o += "}";
    return o;
}

// One decoded VAD segment of a session: absolute times, all its words, and
// the segmenter's own record of why it was cut (cut) and what the VAD saw
// while it was open (min_p, quiet_ms) — the dictation diagnostic.
struct decoded_seg {
    double s, e;
    std::string text;
    std::vector<word> words;
    oxstt::seg_cut cut;
    float min_p;
    int quiet_ms;
};

const char * cut_name(oxstt::seg_cut c) {
    switch (c) {
        case oxstt::seg_cut::pause:  return "pause";
        case oxstt::seg_cut::cap:    return "cap";
        case oxstt::seg_cut::finish: return "finish";
    }
    return "unknown";
}

// Segment/words JSON shared by POST .../audio and .../finish: the segments
// decoded since the session's previous response. `done` adds "done":true and
// the session's full "text" (segments joined with single spaces, as
// result_json joins them); `redecoded` marks that text as the whole-recording
// re-decode the finish ran (#88), not the join of the streamed segments —
// those stay in the answer for their cut diagnostics.
std::string session_json(const std::vector<decoded_seg> & segs, size_t from, size_t pending, bool done,
                         const std::string & text, bool redecoded = false) {
    std::string o = "{\"segments\":[";
    for (size_t i = from; i < segs.size(); ++i) {
        o += (i > from ? "," : "") + std::string("{\"s\":") + num(segs[i].s) + ",\"e\":" +
             num(segs[i].e) + ",\"cut\":\"" + cut_name(segs[i].cut) + "\",\"min_p\":" +
             num(segs[i].min_p) + ",\"quiet_ms\":" + std::to_string(segs[i].quiet_ms) + ",\"text\":";
        json_str(o, segs[i].text);
        o += "}";
    }
    o += "],\"words\":[";
    bool first = true;
    for (size_t i = from; i < segs.size(); ++i) {
        for (const word & w : segs[i].words) {
            o += (first ? "" : ",") + std::string("{\"w\":");
            json_str(o, w.w);
            o += ",\"s\":" + num(w.s) + ",\"e\":" + num(w.e) + ",\"p\":" + num(w.p) + "}";
            first = false;
        }
    }
    o += "],\"pending\":" + std::to_string(pending);
    if (done) {
        o += ",\"done\":true,\"text\":";
        json_str(o, text);
        if (redecoded) {
            o += ",\"redecoded\":true";
        }
    }
    o += "}";
    return o;
}

// A streaming dictation session: its own Silero VAD context (the LSTM state is
// per stream), the segmenter, the audio backlog for not-yet-emitted ranges and
// the decoded results. Everything mutable sits behind mu; the decode worker
// never holds mu while decoding.
struct session {
    std::mutex mu;
    std::condition_variable cv;
    whisper_vad_context * vad = nullptr;
    oxstt::segmenter   seg;
    std::vector<float> audio;        // samples [audio_base, audio_base+size)
    uint64_t           audio_base = 0;
    uint64_t           vad_pos = 0;      // samples already run through VAD
    std::vector<float> re_pcm;       // the whole recording while a finish re-decode stays possible
    boost_plan         plan;        // this session's boost, fixed at creation (a glossary edit mid-dictation cannot change it)
    bool               re_dropped = false;  // re_pcm freed past --redecode-max-s: never re-decode
    double             dec_ms_sum = 0.0;    // decode time (not the decode_mu wait) of this session's segments
    double             dec_s_sum = 0.0;     // audio seconds of those segments (redecode_fits input)
    std::vector<decoded_seg> results;    // decoded segments in order
    size_t             returned = 0;     // results below this were already sent
    size_t             inflight = 0;     // segments queued or decoding
    bool               failed = false;   // a segment decode failed: /audio + /finish answer 500
    bool               dead = false;     // deleted/reaped: keep nothing
    std::atomic<long long> touch{0};     // last request, epoch seconds (steady_clock)

    ~session() {
        if (vad) {
            whisper_vad_free(vad);
        }
    }
};

// One unit of work for the session decode worker. A job without a session is a
// pre-warm (see POST /sessions): its result is discarded.
struct decode_job {
    std::shared_ptr<session> sess;
    uint64_t s, e;
    oxstt::seg_cut cut;
    float min_p;
    int quiet_ms;
    std::vector<float> pcm;
    long long idle_s = 0;  // pre-warm only: seconds since the previous decode
};

// "/sessions/<one path segment>/audio" or ".../finish": the required media
// type for the POST; "/sessions" itself; anything else -> nullptr.
const char * session_post_type(const std::string & path) {
    static const std::string pre = "/sessions/";
    if (path == "/sessions") {
        return "application/json";
    }
    if (path.compare(0, pre.size(), pre) != 0) {
        return nullptr;
    }
    const size_t mid = path.find('/', pre.size());
    if (mid == std::string::npos || mid == pre.size()) {
        return nullptr;
    }
    const std::string tail = path.substr(mid);
    if (tail == "/audio") {
        return "application/octet-stream";
    }
    if (tail == "/finish") {
        return "application/json";
    }
    return nullptr;
}

bool is_session_path(const std::string & path) {
    static const std::string pre = "/sessions/";
    return path == "/sessions" || path.compare(0, pre.size(), pre) == 0;
}

std::string new_session_id() {
    unsigned char b[16];
    std::random_device rd;
    for (int i = 0; i < 16; i += 4) {
        const uint32_t v = rd();
        memcpy(b + i, &v, 4);
    }
    char hex[33];
    for (int i = 0; i < 16; ++i) {
        snprintf(hex + 2 * i, 3, "%02x", b[i]);
    }
    return std::string(hex, 32);
}

// "host:port", "[v6]:port" or "host" -> the host without port or brackets
std::string host_without_port(const std::string & h) {
    if (!h.empty() && h[0] == '[') {
        const size_t e = h.find(']');
        return e == std::string::npos ? h : h.substr(1, e - 1);
    }
    const size_t c = h.find(':');
    if (c != std::string::npos && h.find(':', c + 1) == std::string::npos) {
        return h.substr(0, c);  // one colon: a name or an IPv4 address with a port
    }
    return h;  // no port, or a bare IPv6 literal
}

// localhost, 127.0.0.0/8 or ::1 (strict literals via inet_pton)
bool is_loopback_host(const std::string & h) {
    std::string s = h;
    std::transform(s.begin(), s.end(), s.begin(), [](unsigned char ch) { return (char) std::tolower(ch); });
    if (s == "localhost") {
        return true;
    }
    unsigned char v4[4];
    if (inet_pton(AF_INET, s.c_str(), v4) == 1) {
        return v4[0] == 127;
    }
    unsigned char v6[16];
    if (inet_pton(AF_INET6, s.c_str(), v6) == 1) {
        static const unsigned char loop6[16] = { 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1 };
        return memcmp(v6, loop6, sizeof(loop6)) == 0;
    }
    return false;
}

// Loopback HTTP front for the resident parakeet context. No SIGTERM handler: the default action
// kills the process, which is what the supervisor's TERM-then-KILL expects — prompt exit regardless
// of what the session decode worker is doing. parakeet_context is not thread-safe while httplib
// serves on a thread pool, so decodes run one at a time under decode_mu.
int serve(const args & a) {
    std::string err;
    parakeet_context * ctx = load_parakeet(a, err);
    if (!ctx) {
        fprintf(stderr, "ox-stt: %s\n", err.c_str());
        return 1;
    }
    // Warm up before listening: the first decode after a load pays for allocating the compute
    // buffers and paging in the weights (measured 1.8-4.5 s for a 4.7 s phrase, against 0.9 s
    // warm). One second of silence costs ~0.3 s here, so /health answering means warm, not just
    // loaded.
    {
        result r;
        if (!decode_parakeet(ctx, a, std::vector<float>(SR, 0.0f), r, err)) {
            fprintf(stderr, "ox-stt: warm-up decode failed: %s\n", err.c_str());
            parakeet_free(ctx);
            return 1;
        }
    }
    // The VAD model gates the session routes; fail like the parakeet model before listening.
    if (!a.vad.empty()) {
        whisper_vad_context_params vp = whisper_vad_default_context_params();
        vp.use_gpu = false;  // the VAD stays on the CPU even when parakeet uses the GPU
        whisper_vad_context * probe = whisper_vad_init_from_file_with_params(a.vad.c_str(), vp);
        if (!probe) {
            fprintf(stderr, "ox-stt: failed to load VAD model %s\n", a.vad.c_str());
            parakeet_free(ctx);
            return 1;
        }
        // The model's window comes from the file but SEG_WIN is compiled into
        // the segmenter: a shorter n_window emits more probs than fed windows
        // and pump_session would index past the samples it copied. One silent
        // window must yield exactly one prob.
        std::vector<float> zwin(oxstt::SEG_WIN, 0.0f);
        if (!whisper_vad_detect_speech_no_reset(probe, zwin.data(), oxstt::SEG_WIN) ||
            whisper_vad_n_probs(probe) != 1) {
            fprintf(stderr, "ox-stt: VAD model window is not 512 samples\n");
            whisper_vad_free(probe);
            parakeet_free(ctx);
            return 1;
        }
        whisper_vad_free(probe);
    }
    std::mutex decode_mu;

    // Session store + the single background decode worker (FIFO across sessions).
    // Lock order, everywhere: sessions_mu < session.mu < jobs_mu — never nested
    // the other way, and no lock is held across a decode or a wait.
    plan_cache                                          terms_cache;
    std::mutex                                          sessions_mu;
    std::unordered_map<std::string, std::shared_ptr<session>> sessions;
    std::mutex                                          jobs_mu;
    std::condition_variable                             jobs_cv;
    std::deque<decode_job>                              jobs;
    bool                                                stopping = false;

    const auto now_s = [] {
        return std::chrono::duration_cast<std::chrono::seconds>(
                   std::chrono::steady_clock::now().time_since_epoch())
            .count();
    };
    // When a decode last started or ended (the warm-up above counts), and
    // whether a pre-warm job is already queued — see POST /sessions. Stamping
    // the start too keeps a session opened during a long cold /transcribe
    // from queueing a pre-warm the running decode already does.
    std::atomic<long long> last_decode{now_s()};
    std::atomic<bool>      warm_queued{false};
    // Drop sessions idle past 120 s. Lazy — runs under sessions_mu inside every
    // handler that already touches the map, so no extra thread or lock domain.
    auto reap_idle = [&] {
        const long long now = now_s();
        for (auto it = sessions.begin(); it != sessions.end();) {
            session & s = *it->second;
            if (now - s.touch.load() > 120) {
                {
                    std::lock_guard<std::mutex> sl(s.mu);
                    s.dead = true;
                }
                it = sessions.erase(it);
            } else {
                ++it;
            }
        }
    };
    // Enqueue one emitted segment for background decode. Called with the
    // session's mu held; the job copies its samples so audio can be trimmed.
    auto enqueue_segment = [&](const std::shared_ptr<session> & sp, const oxstt::seg_range & r) {
        if (r.e <= r.s) {
            return;  // the segmenter never emits one; never let one underflow the copy below
        }
        session & s = *sp;
        if (!oxstt::seg_readable(r, s.audio_base, (uint64_t) s.audio.size())) {
            // The floor() invariant broke: the audio this range names is gone
            // (or never arrived). Do not read; fail the session like a failed
            // decode, so /audio and /finish answer 500 and the client falls
            // back to one-shot.
            // One line per failed session: a pump can emit several unreadable
            // segments in a row, and only the first one is news.
            if (!s.failed) {
                fprintf(stderr,
                        "ox-stt: segment [%llu,%llu) is outside the session buffer [%llu,%llu); failing the session\n",
                        (unsigned long long) r.s, (unsigned long long) r.e,
                        (unsigned long long) s.audio_base,
                        (unsigned long long) (s.audio_base + (uint64_t) s.audio.size()));
            }
            s.failed = true;
            s.cv.notify_all();
            return;
        }
        decode_job j;
        j.sess = sp;
        j.s = r.s;
        j.e = r.e;
        j.cut = r.cut;
        j.min_p = r.min_p;
        j.quiet_ms = r.quiet_ms;
        const size_t off = (size_t) (r.s - s.audio_base);
        j.pcm.assign(s.audio.begin() + off, s.audio.begin() + off + (size_t) (r.e - r.s));
        ++s.inflight;
        {
            std::lock_guard<std::mutex> jl(jobs_mu);
            jobs.push_back(std::move(j));
        }
        jobs_cv.notify_one();
    };
    // Run VAD over the whole new windows, feed the segmenter, enqueue whatever
    // it closes. False on a VAD failure (the session is then killed). mu held.
    auto pump_session = [&](const std::shared_ptr<session> & sp) -> bool {
        session & s = *sp;
        const uint64_t total = s.audio_base + (uint64_t) s.audio.size();
        const size_t n_win = (size_t) ((total - s.vad_pos) / oxstt::SEG_WIN);
        if (n_win == 0) {
            return true;
        }
        const float * pcm = s.audio.data() + (size_t) (s.vad_pos - s.audio_base);
        if (!whisper_vad_detect_speech_no_reset(s.vad, pcm, (int) (n_win * oxstt::SEG_WIN))) {
            return false;
        }
        const int np = whisper_vad_n_probs(s.vad);
        std::vector<oxstt::seg_range> segs;
        s.seg.feed(whisper_vad_probs(s.vad), (size_t) np, pcm, (size_t) np * oxstt::SEG_WIN, segs);
        s.vad_pos += (uint64_t) np * oxstt::SEG_WIN;
        for (const oxstt::seg_range & r : segs) {
            enqueue_segment(sp, r);
        }
        // drop audio nothing can reference any more: the segmenter's floor is
        // the lowest offset a future emit can still touch, so memory is bound
        // to the open segment plus a few seconds of slack, silence included
        const uint64_t floor_ = s.seg.floor();
        if (floor_ > s.audio_base && floor_ - s.audio_base > 4u * SR) {
            s.audio.erase(s.audio.begin(), s.audio.begin() + (size_t) (floor_ - s.audio_base));
            s.audio_base = floor_;
        }
        return true;
    };

    std::thread worker([&] {
        for (;;) {
            decode_job j;
            {
                std::unique_lock<std::mutex> jl(jobs_mu);
                jobs_cv.wait(jl, [&] { return stopping || !jobs.empty(); });
                if (stopping) {
                    return;
                }
                j = std::move(jobs.front());
                jobs.pop_front();
            }
            if (!j.sess) {
                const auto t0 = std::chrono::steady_clock::now();
                result r;
                std::string werr;
                bool ok;
                {
                    std::lock_guard<std::mutex> dl(decode_mu);
                    ok = decode_parakeet(ctx, a, j.pcm, r, werr);
                }
                last_decode.store(now_s());
                warm_queued.store(false);
                const long long ms = std::chrono::duration_cast<std::chrono::milliseconds>(
                                         std::chrono::steady_clock::now() - t0)
                                         .count();
                if (ok) {
                    fprintf(stderr, "ox-stt: pre-warm after %lld s idle took %lld ms\n", j.idle_s, ms);
                } else {
                    fprintf(stderr, "ox-stt: pre-warm decode failed: %s\n", werr.c_str());
                }
                continue;
            }
            {
                std::lock_guard<std::mutex> sl(j.sess->mu);
                if (j.sess->dead || j.sess->failed) {
                    // deleted or failed sessions have no consumer for the
                    // result: drop the job before paying decode_mu for it
                    --j.sess->inflight;
                    j.sess->cv.notify_all();
                    continue;
                }
            }
            result r;
            std::string derr;
            bool ok;
            double dec_ms = 0.0;  // the decode alone, taken after decode_mu is held
            {
                std::lock_guard<std::mutex> dl(decode_mu);
                last_decode.store(now_s());
                const auto dt0 = std::chrono::steady_clock::now();
                ok = decode_parakeet(ctx, a, j.pcm, r, derr, j.sess->plan.graph, j.sess->plan.alpha);
                if (ok) apply_plan(r, j.sess->plan);
                dec_ms = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - dt0).count();
            }
            last_decode.store(now_s());
            {
                std::lock_guard<std::mutex> sl(j.sess->mu);
                if (ok) {
                    if (!j.sess->dead) {
                        decoded_seg d;
                        d.s = (double) j.s / SR;
                        d.e = (double) j.e / SR;
                        d.cut = j.cut;
                        d.min_p = j.min_p;
                        d.quiet_ms = j.quiet_ms;
                        for (const segment & sg : r.segments) {
                            d.text += (d.text.empty() ? "" : " ") + sg.text;
                        }
                        d.words = std::move(r.words);
                        for (word & w : d.words) {
                            w.s += d.s;
                            w.e += d.s;
                        }
                        j.sess->results.push_back(std::move(d));
                        // the session's own decode speed, for the finish
                        // re-decode budget (pre-warm jobs never get here)
                        j.sess->dec_ms_sum += dec_ms;
                        j.sess->dec_s_sum += (double) j.pcm.size() / SR;
                    }
                } else {
                    // a failed decode must not pass for an empty segment: the
                    // session is failed and the client restarts one-shot
                    fprintf(stderr, "ox-stt: session segment decode failed: %s\n", derr.c_str());
                    j.sess->failed = true;
                }
                --j.sess->inflight;
            }
            j.sess->cv.notify_all();
        }
    });
    auto join_worker = [&] {
        {
            std::lock_guard<std::mutex> jl(jobs_mu);
            stopping = true;
        }
        jobs_cv.notify_all();
        worker.join();
    };

    httplib::Server srv;
    srv.set_payload_max_length(64 << 20);
    // Local-only, as tts-server (engine/patches/qwentts/0002-tts-server-local-only.patch): the
    // supervising daemon is the one client. The Host header must name loopback (DNS rebinding), and
    // a POST must carry Content-Type audio/wav: a web page can send a cross-site "simple" request
    // (text/plain, form data) without a preflight, but not this type. No request may be chunked:
    // httplib reads a chunked body, for any method, past set_payload_max_length; a POST must carry
    // a Content-Length.
    srv.set_pre_routing_handler([&](const httplib::Request & req, httplib::Response & res) {
        if (!is_loopback_host(host_without_port(req.get_header_value("Host")))) {
            res.status = 403;
            res.set_content(error_json("host not allowed"), "application/json");
            return httplib::Server::HandlerResponse::Handled;
        }
        // GET, HEAD, POST and DELETE are the only routed methods; refuse the
        // rest before any body is read. httplib's pre-routing handler runs
        // before read_content for every method (routing(), httplib.h:7023 vs
        // 7077), and it treats PUT and PATCH as body-bearing
        // (expect_content, httplib.h:5459): with neither Content-Length nor
        // Transfer-Encoding the body is read until the connection closes,
        // past set_payload_max_length (read_content_without_length,
        // httplib.h:4386). DELETE is a real route and exempt: read_content_core
        // returns without reading when a DELETE has no Content-Length
        // (httplib.h:6842).
        if (req.method != "GET" && req.method != "HEAD" && req.method != "POST" &&
            req.method != "DELETE") {
            res.status = 405;
            // RFC 9110 15.5.6: a 405 names the methods the routes accept
            res.set_header("Allow", "GET, HEAD, POST, DELETE");
            res.set_content(error_json("method not allowed"), "application/json");
            return httplib::Server::HandlerResponse::Handled;
        }
        // without --vad the session route space does not exist at all
        if (a.vad.empty() && is_session_path(req.path)) {
            res.status = 501;
            res.set_content(error_json("sessions need --vad"), "application/json");
            return httplib::Server::HandlerResponse::Handled;
        }
        // httplib reads a chunked body for any method, not only POST, so refuse it everywhere
        if (req.has_header("Transfer-Encoding") || (req.method == "POST" && !req.has_header("Content-Length"))) {
            res.status = 411;
            res.set_content(error_json("a Content-Length body is required"), "application/json");
            return httplib::Server::HandlerResponse::Handled;
        }
        if (req.method == "POST") {
            // per route: exact media type, parameters allowed — a web page can
            // send a cross-site "simple" request (text/plain, form data)
            // without a preflight, but none of these types
            const char * want =
                req.path == "/transcribe" ? "audio/wav" : session_post_type(req.path);
            if (want) {
                std::string ctype = req.get_header_value("Content-Type");
                std::transform(ctype.begin(), ctype.end(), ctype.begin(),
                               [](unsigned char ch) { return (char) std::tolower(ch); });
                const size_t semi = ctype.find(';');
                std::string mime = ctype.substr(0, semi);
                mime.erase(mime.find_last_not_of(" \t") + 1);
                if (mime != want) {
                    res.status = 415;
                    res.set_content(error_json(std::string("Content-Type must be ") + want),
                                    "application/json");
                    return httplib::Server::HandlerResponse::Handled;
                }
            }
        }
        return httplib::Server::HandlerResponse::Unhandled;
    });
    // httplib defaults to SO_REUSEPORT: a second server on the same port would bind silently and
    // split requests. SO_REUSEADDR keeps rebind-after-crash fast while an occupied port fails.
    srv.set_socket_options([](socket_t s) {
        int on = 1;
        setsockopt(s, SOL_SOCKET, SO_REUSEADDR, (const char *) &on, sizeof(on));
    });
    srv.Get("/health", [](const httplib::Request &, httplib::Response & res) {
        res.set_content("{\"status\":\"ok\"}", "application/json");
    });
    srv.Post("/transcribe", [&](const httplib::Request & req, httplib::Response & res) {
        {
            std::lock_guard<std::mutex> ml(sessions_mu);
            reap_idle();
        }
        std::vector<float> x;
        std::string err;
        if (!read_wav_bytes((const unsigned char *) req.body.data(), req.body.size(), x, err)) {
            res.status = 400;
            res.set_content(error_json(err), "application/json");
            return;
        }
        const auto t0 = std::chrono::steady_clock::now();
        // Per-request boost list (X-Ox-Terms): refused or malformed means an unboosted decode, never an error.
        boost_plan plan;
        if (req.has_header("X-Ox-Terms")) {
            oxstt::boost::wire tw;
            if (oxstt::boost::parse_header(req.get_header_value("X-Ox-Terms"), tw)) {
                plan = plan_from_wire(ctx, terms_cache, &tw);
            } else {
                fprintf(stderr, "ox-stt: X-Ox-Terms refused (malformed or over 4 KB); decoding without boost\n");
            }
        }
        result r;
        bool ok;
        {
            std::lock_guard<std::mutex> lock(decode_mu);
            last_decode.store(now_s());
            ok = decode_parakeet(ctx, a, x, r, err, plan.graph, plan.alpha);
            if (ok) apply_plan(r, plan);
        }
        last_decode.store(now_s());
        const double elapsed = std::chrono::duration<double>(std::chrono::steady_clock::now() - t0).count();
        if (!ok) {
            res.status = 500;
            res.set_content(error_json(err), "application/json");
            return;
        }
        res.set_content(result_json("parakeet", r, x.size(), elapsed), "application/json");
    });

    // find a live session by hex id: the shared_ptr, or nullptr (404 already
    // set by the caller). Reaps idle sessions while the map is locked.
    auto find_session = [&](const std::string & id) -> std::shared_ptr<session> {
        std::lock_guard<std::mutex> ml(sessions_mu);
        reap_idle();
        const auto it = sessions.find(id);
        return it == sessions.end() ? nullptr : it->second;
    };

    srv.Post("/sessions", [&](const httplib::Request & req, httplib::Response & res) {
        std::shared_ptr<session> s = std::make_shared<session>();
        // The body optionally carries the boost list (terms_wire.h); an empty body is today's session. A
        // refused body means no boosting for this session, never a refused session.
        if (!req.body.empty()) {
            oxstt::boost::wire tw;
            if (oxstt::boost::parse_wire(req.body, tw)) {
                s->plan = plan_from_wire(ctx, terms_cache, &tw);
            } else {
                fprintf(stderr, "ox-stt: session terms refused (malformed or over 16 KB); decoding without boost\n");
            }
        }
        // the VAD context is built before taking the lock: init reads the
        // model file and would serialize every session route behind
        // sessions_mu. A rejected session frees it via ~session.
        whisper_vad_context_params vp = whisper_vad_default_context_params();
        vp.n_threads = a.threads;
        vp.use_gpu   = false;
        s->vad = whisper_vad_init_from_file_with_params(a.vad.c_str(), vp);
        if (!s->vad) {
            res.status = 500;
            res.set_content(error_json("failed to init VAD context"), "application/json");
            return;
        }
        std::string id;
        try {
            // count check and insert under the same lock, or two POSTs could
            // both win the 4-session cap; the id re-rolls while it collides
            std::lock_guard<std::mutex> ml(sessions_mu);
            reap_idle();
            if (sessions.size() >= 4) {
                res.status = 429;
                res.set_content(error_json("at most 4 sessions"), "application/json");
                return;
            }
            do {
                id = new_session_id();
            } while (sessions.count(id) != 0);
            whisper_vad_reset_state(s->vad);
            s->touch.store(now_s());
            sessions.emplace(id, s);
        } catch (...) {
            // std::random_device can throw when the OS refuses entropy; an
            // exception must never escape a request handler
            res.status = 500;
            res.set_content(error_json("no entropy"), "application/json");
            return;
        }
        // Pre-warm: a model idle for a minute or more may have had its pages
        // compressed or swapped out by the OS. On a 16 GB Mac under memory
        // pressure the whole model was compressed 7 min after its last use,
        // and the next 4 s clip then took 5.15 s against 1.2 s warm. A session
        // opens at key-down, so decoding one second of silence now pages the
        // model back in while the operator speaks, not after the release. It
        // is queued ahead of this session's segments (other sessions' queued
        // segments stay ahead of it); at most one is queued. The trade-off: a
        // model that was never paged out still pays the silent decode, so a
        // dictation shorter than it finishes that much later.
        const long long idle = now_s() - last_decode.load();
        if (idle >= 60 && !warm_queued.exchange(true)) {
            decode_job w{};
            w.pcm.assign(SR, 0.0f);
            w.idle_s = idle;
            {
                std::lock_guard<std::mutex> jl(jobs_mu);
                jobs.push_back(std::move(w));
            }
            jobs_cv.notify_one();
        }
        res.set_content("{\"id\":\"" + id + "\"}", "application/json");
    });

    srv.Post(R"(/sessions/([0-9a-f]{32})/audio)", [&](const httplib::Request & req, httplib::Response & res) {
        const std::string id = req.matches[1].str();
        std::shared_ptr<session> s = find_session(id);
        if (!s) {
            res.status = 404;
            res.set_content(error_json("unknown session"), "application/json");
            return;
        }
        s->touch.store(now_s());
        if (req.body.size() % 4 != 0) {
            res.status = 400;
            res.set_content(error_json("body must be a whole number of float32 samples"),
                            "application/json");
            return;
        }
        if (req.body.size() > 30u * SR * 4) {
            res.status = 413;
            res.set_content(error_json("at most 30 s of audio per request"), "application/json");
            return;
        }
        std::vector<float> fresh(req.body.size() / 4);
        memcpy(fresh.data(), req.body.data(), fresh.size() * 4);
        for (const float v : fresh) {
            if (!std::isfinite(v)) {
                res.status = 400;
                res.set_content(error_json("non-finite sample"), "application/json");
                return;
            }
        }
        bool ok = true;
        {
            std::lock_guard<std::mutex> sl(s->mu);
            if (s->dead) {
                res.status = 404;
                res.set_content(error_json("unknown session"), "application/json");
                return;
            }
            if (s->failed) {
                res.status = 500;
                res.set_content(error_json("decode failed"), "application/json");
                return;
            }
            if (s->inflight > 8) {
                // bound the decode backlog per session; the posted audio is
                // NOT taken, so the client can retry or fall back
                res.status = 429;
                res.set_content(error_json("decode backlog"), "application/json");
                return;
            }
            s->audio.insert(s->audio.end(), fresh.begin(), fresh.end());
            // Keep the whole recording while the finish re-decode can still
            // run (#88): s->audio is trimmed under pump_session, so the copy
            // lives here, bounded at --redecode-max-s + 1 s. Past the bound it
            // is freed (swap, not clear) and never refilled — a longer session
            // streams exactly as before.
            oxstt::append_or_drop(s->re_pcm, s->re_dropped, fresh, a.redecode_max_s, SR);
            ok = pump_session(s);
        }
        if (!ok) {
            {
                std::lock_guard<std::mutex> sl(s->mu);
                s->dead = true;
            }
            {
                std::lock_guard<std::mutex> ml(sessions_mu);
                sessions.erase(id);
            }
            fprintf(stderr, "ox-stt: VAD failed, session %s dropped\n", id.c_str());
            res.status = 500;
            res.set_content(error_json("VAD failed"), "application/json");
            return;
        }
        std::string out;
        {
            std::lock_guard<std::mutex> sl(s->mu);
            out = session_json(s->results, s->returned, s->inflight, false, "");
            s->returned = s->results.size();
        }
        res.set_content(out, "application/json");
    });

    srv.Post(R"(/sessions/([0-9a-f]{32})/finish)", [&](const httplib::Request & req, httplib::Response & res) {
        const std::string id = req.matches[1].str();
        std::shared_ptr<session> s;
        {
            // gone from the map at once: nothing new may attach while it drains
            std::lock_guard<std::mutex> ml(sessions_mu);
            reap_idle();
            const auto it = sessions.find(id);
            if (it == sessions.end()) {
                res.status = 404;
                res.set_content(error_json("unknown session"), "application/json");
                return;
            }
            s = it->second;
            sessions.erase(it);
        }
        s->touch.store(now_s());
        int status = 0;  // 0 = ok, else the error response
        std::string out, emsg, text;
        size_t segs_from = 0;            // results index the answer starts at
        std::vector<decoded_seg> segs_snap;  // results snapshot the answer is built from
        size_t pending_snap = 0;         // inflight snapshot the answer is built from
        std::vector<float> re_pcm;       // the whole recording when a re-decode stays possible
        bool   budget_stop = false;      // the time budget alone stopped the re-decode
        double predicted_ms = -1.0;      // its predicted cost (-1: nothing measured)
        {
            std::unique_lock<std::mutex> sl(s->mu);
            if (s->failed) {
                status = 500;
                emsg = "decode failed";
            } else {
                // the carried remainder becomes one zero-padded VAD window; the
                // segmenter sees only the real samples so its ranges stay exact
                const uint64_t total = s->audio_base + (uint64_t) s->audio.size();
                const size_t rem = (size_t) (total - s->vad_pos);
                bool vad_ok = true;
                if (rem > 0) {
                    float pad[oxstt::SEG_WIN];
                    memcpy(pad, s->audio.data() + (size_t) (s->vad_pos - s->audio_base), rem * 4);
                    memset(pad + rem, 0, (oxstt::SEG_WIN - rem) * 4);
                    if (!whisper_vad_detect_speech_no_reset(s->vad, pad, oxstt::SEG_WIN)) {
                        vad_ok = false;
                    } else {
                        std::vector<oxstt::seg_range> segs;
                        s->seg.feed(whisper_vad_probs(s->vad), 1, pad, rem, segs);
                        for (const oxstt::seg_range & r : segs) {
                            enqueue_segment(s, r);
                        }
                    }
                }
                if (vad_ok) {
                    std::vector<oxstt::seg_range> segs;
                    s->seg.finish(segs);
                    for (const oxstt::seg_range & r : segs) {
                        enqueue_segment(s, r);
                    }
                    if (s->cv.wait_until(sl,
                                         std::chrono::steady_clock::now() + std::chrono::seconds(60),
                                         [&] { return s->inflight == 0 || s->failed; })) {
                        if (s->failed) {
                            status = 500;
                            emsg = "decode failed";
                        } else {
                            for (const decoded_seg & d : s->results) {
                                text += (text.empty() ? "" : " ") + d.text;
                            }
                            segs_from = s->returned;
                            s->returned = s->results.size();
                            // Re-decode at release (#88): the decision runs
                            // under mu; the decode runs unlocked below — no
                            // lock is held across a decode (lock order above).
                            const uint64_t drained_total =
                                s->audio_base + (uint64_t) s->audio.size();
                            const double total_s = (double) drained_total / SR;
                            if (!s->re_dropped && oxstt::redecode_buffer_complete(s->re_pcm.size(), drained_total) &&
                                oxstt::should_redecode(s->results.size(), total_s, a.redecode_max_s)) {
                                // Budget gate: the session's own decode speed
                                // (sums taken under this same mu) must predict
                                // the whole-recording decode inside the budget.
                                if (oxstt::redecode_fits(s->dec_ms_sum, s->dec_s_sum, total_s,
                                                         a.redecode_budget_ms)) {
                                    re_pcm.swap(s->re_pcm);
                                } else if (a.redecode_budget_ms > 0.0) {
                                    // A budget of 0 is the operator turning
                                    // the re-decode off (like --redecode-max-s
                                    // 0): skip silently, no line to log.
                                    // dec_s_sum > 0 here: should_redecode
                                    // needs results.size() > 1, every result
                                    // adds its sample count to dec_s_sum under
                                    // this mu, and enqueue_segment never
                                    // queues an empty range.
                                    budget_stop = true;
                                    predicted_ms = s->dec_ms_sum / s->dec_s_sum * total_s;
                                }
                            }
                            // The answer is built after the re-decode, outside
                            // mu — an /audio that found this session before
                            // the erase can still lock mu then, and a live
                            // read would race its enqueued decodes.
                            segs_snap = s->results;
                            pending_snap = s->inflight;
                        }
                    } else {
                        status = 504;
                        emsg = "decode did not finish in time";
                    }
                } else {
                    status = 500;
                    emsg = "VAD failed";
                }
            }
            // Erased from the map and drained, failed or timed out (the 504
            // drain timeout seals it too): dead seals the session — an /audio
            // still holding it sees dead and 404s instead of enqueueing work
            // nobody waits on; on the error path queued and in-flight jobs
            // drop their results.
            s->dead = true;
            if (status != 0) {
                s->cv.notify_all();
            }
        }
        bool redecoded = false;
        if (status == 0 && budget_stop) {
            fprintf(stderr,
                    "ox-stt: session %s re-decode skipped: predicted %.0f ms exceeds the %.0f ms budget"
                    "; answering the streamed text\n",
                    id.c_str(), predicted_ms, a.redecode_budget_ms);
        }
        if (status == 0 && !re_pcm.empty()) {
            // The whole recording once, exactly the decode /transcribe runs —
            // same chunking and edge pad inside decode_parakeet — serialized
            // with the session worker and /transcribe by decode_mu.
            const auto t0 = std::chrono::steady_clock::now();
            result rr;
            std::string rerr;
            bool rok;
            {
                std::lock_guard<std::mutex> dl(decode_mu);
                last_decode.store(now_s());
                rok = decode_parakeet(ctx, a, re_pcm, rr, rerr, s->plan.graph, s->plan.alpha);
                if (rok) apply_plan(rr, s->plan);
            }
            last_decode.store(now_s());
            const long long ms = std::chrono::duration_cast<std::chrono::milliseconds>(
                                     std::chrono::steady_clock::now() - t0)
                                     .count();
            std::string rtext;
            if (rok) {
                for (const segment & sg : rr.segments) {
                    rtext += (rtext.empty() ? "" : " ") + sg.text;
                }
            }
            const bool whole = rok && oxstt::covers(segs_snap, rr.words);
            redecoded = whole && !rtext.empty();
            text = oxstt::final_text(whole, rtext, text);
            if (redecoded) {
                fprintf(stderr, "ox-stt: session %s re-decoded %.2f s in %lld ms\n",
                        id.c_str(), (double) re_pcm.size() / SR, ms);
            } else {
                // a failed, empty or incomplete re-decode must never lose
                // text: the streamed join answers instead, and one line says
                // why (never the text itself)
                fprintf(stderr, "ox-stt: session %s re-decode %s; answering the streamed text\n",
                        id.c_str(),
                        !rok ? rerr.c_str() : rtext.empty() ? "returned no text" : "dropped part of the dictation");
            }
        }
        if (status == 0) {
            // An /audio that found this session before the erase can still
            // hold it: dead (set under mu) turns it away, and the answer
            // builds from the mu-held snapshot — s->results and s->inflight
            // are never read unlocked.
            out = session_json(segs_snap, segs_from, pending_snap, true, text, redecoded);
            res.set_content(out, "application/json");
        } else {
            res.status = status;
            res.set_content(error_json(emsg), "application/json");
        }
    });

    srv.Delete(R"(/sessions/([0-9a-f]{32}))", [&](const httplib::Request & req, httplib::Response & res) {
        const std::string id = req.matches[1].str();
        std::shared_ptr<session> s;
        {
            std::lock_guard<std::mutex> ml(sessions_mu);
            reap_idle();
            const auto it = sessions.find(id);
            if (it == sessions.end()) {
                res.status = 404;
                res.set_content(error_json("unknown session"), "application/json");
                return;
            }
            s = it->second;
            sessions.erase(it);
        }
        {
            std::lock_guard<std::mutex> sl(s->mu);
            s->dead = true;  // queued and in-flight jobs drop their results
        }
        s->cv.notify_all();
        res.set_content("{}", "application/json");
    });

    if (!srv.listen("127.0.0.1", a.port)) {
        fprintf(stderr, "ox-stt: cannot bind 127.0.0.1:%d\n", a.port);
        join_worker();
        parakeet_free(ctx);
        return 1;
    }
    join_worker();
    parakeet_free(ctx);
    return 0;
}

}  // namespace

int main(int argc, char ** argv) {
    args a;
    if (!parse(argc, argv, a)) {
        usage(argv[0]);
        return 2;
    }
    if (!a.gpu) {
        // -ng must not touch Metal at all. The ggml backend registry eagerly creates
        // every Metal device on first enumeration — MTLCreateSystemDefaultDevice plus
        // compiling the whole embedded shader library (~47 s cold per binary, and it
        // can wake a discrete GPU) — before use_gpu is even read. GGML_METAL_DEVICES=0
        // registers none, so -ng sees no GPU and never pays for it.
        setenv("GGML_METAL_DEVICES", "0", 1);
    }
    if (a.engine == "parakeet" && (!a.lang.empty() || !a.prompt.empty())) {
        fprintf(stderr, "ox-stt: parakeet detects the language itself and takes no prompt; -l/--prompt ignored\n");
    }
    if (!a.verbose) {
        parakeet_log_set(no_log, nullptr);
        whisper_log_set(no_log, nullptr);
    }
    if (a.serve) {
        return serve(a);
    }
    std::vector<float> x;
    std::string err;
    if (!read_wav(a.file, x, err)) {
        fprintf(stderr, "ox-stt: %s\n", err.c_str());
        return 1;
    }
    // Terms come from stdin only: argv shows in `ps`, and a file would be a second copy of the user's list.
    std::vector<oxstt::boost::term> terms;
    if (a.terms_stdin) {
        std::string text;
        char buf[4096];
        size_t n;
        while ((n = fread(buf, 1, sizeof(buf), stdin)) > 0) {
            text.append(buf, n);
        }
        std::string perr;
        terms = oxstt::boost::parse_terms(text, perr);
        if (!perr.empty()) {
            fprintf(stderr, "ox-stt: terms: %s", perr.c_str());  // a bad line is skipped, never a failed decode
        }
    }
    const auto t0 = std::chrono::steady_clock::now();
    result r;
    const bool ok = a.engine == "whisper" ? run_whisper(a, x, r, err) : run_parakeet(a, x, r, err, terms);
    if (!ok) {
        fprintf(stderr, "ox-stt: %s\n", err.c_str());
        return 1;
    }
    const double elapsed = std::chrono::duration<double>(std::chrono::steady_clock::now() - t0).count();
    const std::string o = result_json(a.engine, r, x.size(), elapsed);

    if (a.out.empty()) {
        if (fwrite(o.data(), 1, o.size(), stdout) != o.size() || fflush(stdout) != 0 || ferror(stdout)) {
            fprintf(stderr, "ox-stt: cannot write to stdout\n");
            return 1;
        }
    } else {
        FILE * f = fopen(a.out.c_str(), "wb");
        const bool wrote = f && fwrite(o.data(), 1, o.size(), f) == o.size();
        if (!f || fclose(f) != 0 || !wrote) {
            fprintf(stderr, "ox-stt: cannot write %s\n", a.out.c_str());
            return 1;
        }
    }
    return 0;
}
