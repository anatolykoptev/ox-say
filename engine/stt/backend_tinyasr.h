// The ox-tinyasr backend of ox-stt.cpp: a TinyASR language pack (engine/tinyasr), with tinylid choosing between
// the user's language and English. Included once by ox-stt.cpp after the shared types; not a standalone header.
// The library has its own term biasing with other semantics, so terms are accepted and ignored, and it reports no
// word probability: every word's "p" is 0 (no confidence, not low confidence).
#pragma once

#include "recognizer.h"

#include "vad_whisper.h"  // the session VAD: the same ggml Silero file as ox-stt, on the CPU

namespace {

struct model_t {
    oxtiny::recognizer rec;
    vad_t * vad = nullptr;  // cuts a buffer into stretches of speech; null without --vad
};

void no_log(ggml_log_level, const char *, void *) {}

void quiet_logs() { whisper_log_set(no_log, nullptr); }

void free_model(model_t * m) {
    if (m && m->vad) vad_close(m->vad);
    delete m;
}

model_t * load_model(const args & a, std::string & err) {
    auto * m = new model_t;
    if (!m->rec.load(a.model, a.lid, a.lang, a.threads, err)) {
        free_model(m);
        return nullptr;
    }
    if (!a.vad.empty() && !(m->vad = vad_open(a.vad, a.threads))) {
        err = "failed to load VAD model " + a.vad;
        free_model(m);
        return nullptr;
    }
    return m;
}

bool ends_sentence(const std::string & w) {
    for (const char * mark : { ".", "?", "!", "\xe2\x80\xa6", "\xe3\x80\x82", "\xef\xbc\x9f", "\xef\xbc\x81",
                              "\xd8\x9f", "\xdb\x94", "\xe0\xa5\xa4", "\xd6\x89", "\xe1\x81\x8b", "\xe1\x9f\x94",
                              "\xe1\x8d\xa2" }) {
        const size_t n = strlen(mark);
        if (w.size() >= n && w.compare(w.size() - n, n, mark) == 0) return true;
    }
    return false;
}

// The stretches of speech of a buffer, cut as a session cuts its stream. Empty without a VAD model.
std::vector<std::pair<size_t, size_t>> speech_of(model_t * m, const std::vector<float> & x) {
    std::vector<std::pair<size_t, size_t>> out;
    if (!m->vad || x.empty()) return out;
    vad_reset(m->vad);
    if (!vad_feed(m->vad, x.data(), (int) x.size())) return out;
    oxstt::segmenter seg;
    std::vector<oxstt::seg_range> ranges;
    seg.feed(vad_probs(m->vad), (size_t) vad_n_probs(m->vad), x.data(), x.size(), ranges);
    seg.finish(ranges);
    for (const oxstt::seg_range & g : ranges) out.emplace_back((size_t) g.s, (size_t) g.e);
    return out;
}

// The library windows long audio itself (tinyasr_file), so there is no chunking here. A segment is one sentence,
// or speech nothing was written for: its text is empty, so the caller can send that audio to another model.
bool decode_audio(model_t * m, const args &, const std::vector<float> & x, result & r, std::string & err,
                  const std::shared_ptr<const oxstt::boost::graph> & = nullptr, float = 0.0f,
                  bool /*one_shot: ox-gigaam's speech check*/ = false) {
    oxtiny::decoded d;
    if (!m->rec.decode(x.data(), x.size(), speech_of(m, x), r.want_language, d, err)) {
        return false;
    }
    r.language = d.language;
    const double end = (double) x.size() / SR;
    bool         open = false;
    size_t       u = 0;
    const auto   unheard_until = [&](double t) {
        for (; u < d.unheard.size() && d.unheard[u].s <= t; ++u) {
            const double ue = std::min(d.unheard[u].e, end);
            double       us = d.unheard[u].s;
            // the last word before it may run a few tens of ms past the stretch's start
            if (!r.segments.empty() && r.segments.back().e < ue) us = std::max(us, r.segments.back().e);
            r.segments.push_back({ us, ue, "", d.unheard[u].lang, true });
            open = false;
        }
    };
    for (const oxtiny::word & w : d.words) {
        const double s = std::min(w.s, end), e = std::min(w.e, end);
        unheard_until(s);
        r.words.push_back({ w.w, s, e, 0.0 });
        if (!open || r.segments.back().lang != w.lang) {
            r.segments.push_back({ s, e, w.w, w.lang });
        } else {
            r.segments.back().text += (w.join ? "" : " ") + w.w;
            r.segments.back().e = e;
        }
        open = !ends_sentence(w.w);
    }
    unheard_until(end);
    return true;
}

boost_plan make_plan(model_t *, const std::vector<oxstt::boost::term> &, float) { return {}; }

bool run_cli(const args & a, const std::vector<float> & x, result & r, std::string & err,
             const std::vector<oxstt::boost::term> &) {
    std::unique_ptr<model_t, void (*)(model_t *)> m(load_model(a, err), free_model);
    if (!m) {
        return false;
    }
    const auto t_dec = std::chrono::steady_clock::now();
    const bool ok = decode_audio(m.get(), a, x, r, err);
    if (a.verbose) {
        fprintf(stderr, "ox-stt: decode_ms=%.1f\n",
                std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t_dec).count());
    }
    return ok;
}

}  // namespace
