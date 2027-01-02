// Words and segments from the timed tokens of a SentencePiece model that reports no word table (GigaAM through
// transcribe.cpp): a token starting with U+2581 ("▁") or a space opens a word, any other token, punctuation
// included, joins the word before it. A word starts at its first token's start and ends at its last token's end.
// A segment is one sentence: it closes after a word ending in . ? ! or …, and at the end of the chunk.
// And the check that a clip holds speech at all.
// No model, ggml or httplib dependency.
#pragma once

#include <algorithm>
#include <cmath>
#include <cstddef>
#include <string>
#include <vector>

namespace oxstt::words {

struct token {
    std::string text;
    double      t0, t1;  // seconds from the start of the chunk
    float       p;       // NaN or 0 when the model reports none
};

struct word {
    std::string w;
    double      s, e, p;
};

struct segment {
    double      s, e;
    std::string text;
};

inline bool ends_sentence(const std::string & w) {
    if (w.empty()) return false;
    const char c = w.back();
    if (c == '.' || c == '?' || c == '!') return true;
    return w.size() >= 3 && w.compare(w.size() - 3, 3, "\xe2\x80\xa6") == 0;
}

// GigaAM writes a word ("Okay.", "Да.") for a few seconds of room noise, a key click or hum. A session is not
// affected: its VAD segmenter cuts the noise away. A one-shot clip has no such gate, so it is declared empty only
// when two checks agree: the VAD hears no speech in it, and the model writes nothing for it after two seconds of
// digital silence. Either check alone loses real speech: the silence makes the model drop some short words it
// otherwise gets right, and those the VAD mostly hears. The text always comes from the clip as it is.
// The lead was picked over FLEURS words and phrases, clean and in noise, and recorded room noise. On the clips it
// was picked on it kept every word the plain decode had right, where 1.75 s, 2.5 s and silence on both sides did
// not; on other FLEURS clips it lost 1 of 5024. Some clicks and hum still get a word.
constexpr size_t PAD         = 32000;       // 2 s of silence before the clip, at 16 kHz
constexpr size_t MIN_SAMPLES = 320;         // the model refuses anything shorter
constexpr size_t CHECK_MAX   = 30 * 16000;  // noise from 12 s on was never written; longer clips are not checked
// One VAD window at this probability is speech (the segmenter's warm_p). The VAD hears the clip after half a second
// of silence: started cold on the first sound it misses more words. No threshold keeps every word and rejects every
// noise clip on its own, hence the second check.
constexpr float  HEARS_P  = 0.15f;
constexpr size_t VAD_LEAD = 8000;

inline std::vector<float> padded(const float * x, size_t n) {
    std::vector<float> out(PAD + n, 0.0f);
    std::copy(x, x + n, out.begin() + PAD);
    return out;
}

enum class heard { nothing, speech, failed };

// What the VAD says about a clip; `unknown`: there is no VAD, or it failed.
enum class vad_says { speech, silence, unknown };

// `vad(pcm, n)` answers a vad_says; `probe(pcm, n)` decodes and returns the text, or nullptr when the decode failed.
// Without the VAD's "silence" the clip is speech: a stray word is better than a lost dictation.
template <class Vad, class Probe>
heard listen(const float * x, size_t n, Vad && vad, Probe && probe) {
    if (n < MIN_SAMPLES) return heard::nothing;
    if (n > CHECK_MAX || vad(x, n) != vad_says::silence) return heard::speech;
    const std::vector<float> in   = padded(x, n);
    const char *             text = probe(in.data(), in.size());
    if (!text) return heard::failed;
    return std::string(text).find_first_not_of(" \t\n") == std::string::npos ? heard::nothing : heard::speech;
}

// Appends the words and segments of one chunk that starts at `off` seconds and ends at `end` seconds.
inline void from_tokens(const std::vector<token> & toks, double off, double end, std::vector<word> & words,
                        std::vector<segment> & segments) {
    static const std::string mark = "\xe2\x96\x81";
    std::vector<word> out;
    std::vector<int>  n;          // tokens in each word, for the mean p
    bool              open = true;  // the next text opens a word
    for (const token & t : toks) {
        std::string piece = t.text;
        for (;;) {
            if (piece.compare(0, mark.size(), mark) == 0) {
                piece.erase(0, mark.size());
            } else if (!piece.empty() && piece.front() == ' ') {
                piece.erase(0, 1);
            } else {
                break;
            }
            open = true;
        }
        if (piece.empty()) continue;  // a bare mark: the word begins with the next token
        const double s = std::fmin(off + t.t0, end), e = std::fmin(off + t.t1, end);
        const double p = std::isfinite(t.p) ? t.p : 0.0;
        if (open || out.empty()) {
            out.push_back({ piece, s, e, p });
            n.push_back(1);
        } else {
            out.back().w += piece;
            out.back().e = e;
            out.back().p += p;
            ++n.back();
        }
        open = false;
    }
    bool   fresh = true;
    double s0    = 0;
    std::string text;
    for (size_t i = 0; i < out.size(); ++i) {
        word & w = out[i];
        w.p /= n[i];
        if (fresh) s0 = w.s;
        text += (fresh ? "" : " ") + w.w;
        fresh = false;
        if (ends_sentence(w.w) || i + 1 == out.size()) {
            segments.push_back({ s0, w.e, text });
            text.clear();
            fresh = true;
        }
        words.push_back(w);
    }
}

}  // namespace oxstt::words
