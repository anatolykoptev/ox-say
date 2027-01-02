// Re-decode at release for ox-stt --serve sessions (issue #88): a streamed
// session decodes every VAD segment alone and loses ~1.5-2 WER points at the
// joins, so POST .../finish on a session that had cuts and is short enough
// decodes the whole recording once — the same padded path /transcribe runs —
// and answers that text, unless it dropped part of what the segments heard
// (covers(), below). Pure C++17, no whisper/ggml — the decision is
// unit-tested in CI (redecode_test.cpp), the decode itself needs the model.
#ifndef OX_STT_REDECODE_H
#define OX_STT_REDECODE_H

#include <string>
#include <utility>
#include <vector>

namespace oxstt {

// The one language of a session, gathered piece by piece. A piece without text
// says nothing about it. mixed: two pieces with text were heard differently (a
// piece that names no language differs from one that does); lang is then empty.
struct session_language {
    std::string lang;
    bool any = false;
    bool mixed = false;
};

inline void hear_language(session_language & h, const std::string & text, const std::string & lang) {
    if (text.empty() || h.mixed) {
        return;
    }
    if (!h.any) {
        h.lang = lang;
        h.any = true;
    } else if (lang != h.lang) {
        h.lang.clear();
        h.mixed = true;
    }
}

// Whether the whole-recording decode fits the time budget, judged by the
// session's own measured speed: decode_ms_sum milliseconds spent decoding
// decoded_s_sum seconds of segments predicts decode_ms_sum / decoded_s_sum
// ms per second of audio, times the recording's total_s. The re-decode runs
// only when that prediction is at most budget_ms (inclusive). No measurement
// (decoded_s_sum <= 0) or a budget <= 0 never fits: with nothing known the
// cheap answer (the streamed text) wins. Apple Silicon predicts ~100 ms for
// 15 s; an Intel CPU decode ~5 s (#378 item 4).
inline bool redecode_fits(double decode_ms_sum, double decoded_s_sum, double total_s,
                          double budget_ms) {
    // The decoded_s_sum guard is load-bearing for a nonsense measurement: a
    // zero sum with a negative time divides to -inf, which passes <= budget.
    // (With a zero sum and time >= 0 the quotient is NaN/+inf and fails anyway.)
    if (!(decoded_s_sum > 0.0) || !(budget_ms > 0.0)) {
        return false;
    }
    return decode_ms_sum / decoded_s_sum * total_s <= budget_ms;
}

// The script of most of a text's letters: 1 Cyrillic (U+0400..U+04FF), 2 Latin
// (ASCII), 0 none of either (digits, punctuation, another script).
inline int script_of(const std::string & s) {
    int cyrillic = 0, latin = 0;
    for (const char ch : s) {
        const unsigned char c = (unsigned char) ch;
        if (c >= 0xD0 && c <= 0xD3) ++cyrillic;  // the lead byte of U+0400..U+04FF
        if ((c | 0x20) >= 'a' && (c | 0x20) <= 'z') ++latin;
    }
    if (cyrillic == 0 && latin == 0) return 0;
    return cyrillic >= latin ? 1 : 2;
}

// Whether the segments are written in two alphabets: one with words is mostly
// Cyrillic and another mostly Latin. The whole-recording decode takes one
// language and writes the other in its alphabet or drops it, more often than
// covers() can tell, so such a session keeps the segments' text.
template <class Segments>
inline bool two_scripts(const Segments & segments) {
    bool seen[3] = {};
    for (const auto & sg : segments) {
        if (!sg.words.empty()) seen[script_of(sg.text)] = true;
    }
    return seen[1] && seen[2];
}

// A decoded piece as [first, end) ranges of its segments: one range for the whole piece, or, when some segment is
// unheard speech (it has no text, and the caller must learn where it is), each such segment alone and the runs of
// the others between them. Segments: {unheard}.
template <class Segments>
inline std::vector<std::pair<size_t, size_t>> unheard_groups(const Segments & segments) {
    std::vector<std::pair<size_t, size_t>> out;
    for (size_t i = 0; i < segments.size(); ++i) {
        if (!out.empty() && !segments[i].unheard && !segments[i - 1].unheard) {
            out.back().second = i + 1;
        } else {
            out.push_back({ i, i + 1 });
        }
    }
    if (out.empty()) out.push_back({ 0, 0 });
    return out;
}

// What a session keeps of one decoded piece running from..to seconds: the piece as a whole, or, when some speech in
// it got no text, its stretches in order with that speech as entries of their own (unheard_groups), as /transcribe
// reports it. A word goes to the last stretch with text that had started by its middle. Segment and word times are
// counted from the piece's start, the entries' and their words' from the session's.
// Segments: {s, e, text, lang, unheard}; words: {w, s, e}; Out: {s, e, text, lang, words}.
template <class Out, class Segments, class Words>
inline std::vector<Out> piece_split(const Segments & segments, const Words & words, double from, double to,
                                    const std::string & language) {
    const auto groups = unheard_groups(segments);
    const bool split = groups.size() > 1;
    std::vector<Out> out;
    for (const auto & [first, end] : groups) {
        Out d;
        d.s = split ? from + segments[first].s : from;
        d.e = split ? from + segments[end - 1].e : to;
        d.lang = split ? segments[first].lang : language;
        for (size_t i = first; i < end; ++i) {
            const auto & sg = segments[i];
            if (!sg.text.empty()) d.text += (d.text.empty() ? "" : " ") + sg.text;
            if (split && sg.lang != d.lang) d.lang.clear();
        }
        out.push_back(std::move(d));
    }
    for (auto w : words) {
        Out * into = split ? nullptr : &out.front();
        for (Out & d : out) {
            if (!d.text.empty() && (!into || d.s <= from + (w.s + w.e) / 2)) into = &d;
        }
        w.s += from;
        w.e += from;
        if (into) into->words.push_back(std::move(w));
    }
    return out;
}

// Whether a finished session is worth one more decode: the stream was cut
// (more than one decoded segment — a single-segment session has no join to
// lose), its audio is at most max_s seconds, the feature is on (max_s > 0;
// 0 disables) and the segments are not in two alphabets. A recognizer that
// takes one language per decode also passes `mixed` when the segments were
// heard in different languages: one decode would lose one of them.
template <class Segments>
inline bool should_redecode(const Segments & segments, double total_s, double max_s, bool mixed = false) {
    return !mixed && max_s > 0.0 && segments.size() > 1 && total_s <= max_s && !two_scripts(segments);
}

// Whether the re-decode still holds what every segment heard. The whole-
// recording decode can drop a sentence in a second language that the segment
// decoded alone got right: it leaves no words at that time, or stretches words
// of the first language over it, or writes the sentence in the other alphabet.
// So each segment with words needs re-decoded words of its own script (or with
// no letters of either, such as a number) whose midpoint lies within 0.5 s of
// the segment, at least one and at least a quarter as many as it has. A word of
// punctuation alone is not one. Words are matched by time, not by text: the
// re-decode is there to correct the segments' words.
// Segments: {s, e, text, words}; words: {w, s, e}; times in seconds.
template <class Segments, class Words>
inline bool covers(const Segments & segments, const Words & redecoded) {
    constexpr double SLACK = 0.5;
    for (const auto & sg : segments) {
        if (sg.words.empty()) continue;
        const int script = script_of(sg.text);
        size_t found = 0;
        for (const auto & w : redecoded) {
            // nothing but punctuation bytes: no letter or digit of any script
            if (w.w.find_first_not_of(" .,;:!?-\"'()…—–«»“”„’") == std::string::npos) continue;
            const double mid = (w.s + w.e) / 2.0;
            const int ws = script_of(w.w);
            if (mid >= sg.s - SLACK && mid <= sg.e + SLACK && (script == 0 || ws == 0 || ws == script)) ++found;
        }
        if (found == 0 || found * 4 < sg.words.size()) return false;
    }
    return true;
}

// What the finish answer's "text" is: the re-decoded text only when the
// re-decode ran, produced text AND covers() the segments. A failed, empty or
// incomplete re-decode must never lose the text the streamed segments already
// decoded — it answers the streamed join (the caller logs why).
inline const std::string & final_text(bool redecoded_ok, const std::string & redecoded_text,
                                      const std::string & streamed_text) {
    return redecoded_ok && !redecoded_text.empty() ? redecoded_text : streamed_text;
}

// Keep the whole recording while the finish re-decode can still run (#88):
// appends `fresh` to re_pcm while the total stays within the cap
// ((max_s + 1 s) * sr samples); the first append that would pass it frees the
// buffer (swap, not clear) and sets `dropped`, which is sticky: a buffer with
// a hole in it must never be refilled and decoded. A single chunk larger than
// the cap drops at once. max_s <= 0 (feature off) or an already-dropped
// buffer is a no-op.
inline void append_or_drop(std::vector<float> & re_pcm, bool & dropped,
                           const std::vector<float> & fresh, double max_s, int sr) {
    if (max_s <= 0.0 || dropped) {
        return;
    }
    const size_t cap = (size_t) ((max_s + 1.0) * sr);
    if (re_pcm.size() + fresh.size() <= cap) {
        re_pcm.insert(re_pcm.end(), fresh.begin(), fresh.end());
    } else {
        std::vector<float>().swap(re_pcm);
        dropped = true;
    }
}

// Whether the re-decode copy holds every sample the session received
// (audio_base + audio.size() at finish). A copy with a hole or a stale
// longer one is not the recording and must not be decoded.
inline bool redecode_buffer_complete(size_t re_pcm_size, unsigned long long total) {
    return (unsigned long long) re_pcm_size == total;
}

}  // namespace oxstt

#endif  // OX_STT_REDECODE_H
