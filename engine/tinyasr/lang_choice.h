// lang_choice.h — which language a TinyASR recognition runs in.
//
// The library takes exactly one language per recognition and never guesses it, so the engine decides: the
// user's own language, or English when tinylid (limited to those two) hears English. Pure C++17 with no
// library dependency: engine/tinyasr/lang_choice_test.cpp builds standalone.
#pragma once

#include <algorithm>
#include <cctype>
#include <cstddef>
#include <string>
#include <vector>

namespace oxtiny {

// Comparison form of a code: ASCII lower case, '_' as '-' (packs write "sr_latn" and "no-Bokmål").
inline std::string lower(std::string s) {
    for (char & c : s) c = c == '_' ? '-' : (char) std::tolower((unsigned char) c);
    return s;
}

// "uz-Cyrl" -> "uz". tinylid identifies the spoken language, not the script.
inline std::string base_of(const std::string & code) {
    const std::string c = lower(code);
    return c.substr(0, c.find('-'));
}

// The pack's own code for `want`: the exact code (any case), else the first variant of a plain language
// ("uz" -> "uz-Latn"). Empty when the pack has neither. "nb" and "nn" (the Norwegian codes macOS reports) and
// "ckb" (Sorani) name the pack's own spelling of those languages.
inline std::string pack_code(const std::vector<std::string> & pack, const std::string & want) {
    std::string w = lower(want);
    if (w == "nb") w = "no-bokmål";
    if (w == "nn") w = "no-nynorsk";
    if (w == "ckb") w = "ku-sorani";
    for (const std::string & c : pack) {
        if (lower(c) == w) return c;
    }
    for (const std::string & c : pack) {
        if (w.find('-') == std::string::npos && base_of(c) == w) return c;
    }
    return "";
}

struct plan {
    std::string own;       // pack code of the user's language; the fallback for every recognition
    std::string english;   // pack code of English, empty when the pack has none
    std::string candidates;  // tinylid candidates ("uk,en"), empty when no identification is needed
};

// own_lang may be empty only for a pack with a single language. False with a reason in err.
inline bool make_plan(const std::vector<std::string> & pack, const std::string & own_lang, bool have_lid,
                      plan & out, std::string & err) {
    if (pack.empty()) {
        err = "the model pack names no language";
        return false;
    }
    std::string own = own_lang;
    if (own.empty()) {
        if (pack.size() != 1) {
            err = "this pack has several languages: pass --language with one of them";
            return false;
        }
        own = pack[0];
    }
    out = plan{};
    out.own = pack_code(pack, own);
    if (out.own.empty()) {
        std::string have;
        for (const std::string & c : pack) have += (have.empty() ? "" : ", ") + c;
        err = "the model pack has no language '" + own + "' (it has: " + have + ")";
        return false;
    }
    out.english = pack_code(pack, "en");
    if (have_lid && base_of(out.own) != "en") out.candidates = base_of(out.own) + ",en";
    return true;
}

struct choice {
    std::string decode;    // the pack code to recognize in
    std::string detected;  // the language the response reports: "en", or the own code
};

// heard: tinylid's answer among plan.candidates, empty when it found no speech or was not asked.
// English audio in a pack without English is still decoded in the own language; the response says "en" so
// the caller can send that audio to an English model.
inline choice choose(const plan & p, const std::string & heard) {
    if (base_of(heard) == "en" && base_of(p.own) != "en") {
        return { p.english.empty() ? p.own : p.english, "en" };
    }
    return { p.own, p.own };
}

struct run {
    size_t s, e;        // a stretch of speech [s, e) of the recording
    std::string heard;  // tinylid's answer for it; empty when it heard no speech
};

struct part {
    size_t s, e;  // a piece of the recording decoded in one language
    choice c;
};

// The recording [0, n) cut into parts by the language of its stretches of speech. A stretch without an answer
// takes the previous one's, the leading ones the next one's. Neighbours of one language are one part; two
// languages meet in the middle of the pause between them, so the parts cover every sample, speech the VAD
// missed included. Empty when no stretch has an answer: the caller then identifies the recording as a whole.
inline std::vector<part> parts_of(const plan & p, const std::vector<run> & runs, size_t n) {
    std::vector<part> out;
    std::string heard;
    for (const run & r : runs) {
        if (!r.heard.empty()) {
            heard = r.heard;
            break;
        }
    }
    if (heard.empty()) return out;
    for (size_t i = 0; i < runs.size(); ++i) {
        if (!runs[i].heard.empty()) heard = runs[i].heard;
        const choice c = choose(p, heard);
        if (!out.empty() && out.back().c.decode == c.decode && out.back().c.detected == c.detected) continue;
        const size_t cut = out.empty() ? 0 : (runs[i - 1].e + runs[i].s) / 2;
        if (!out.empty()) out.back().e = cut;
        out.push_back({ cut, n, c });
    }
    return out;
}

struct span {
    double s, e;  // seconds
};

// The stretches of speech nothing was written for, so the caller still learns that somebody spoke there: a
// whole stretch in which no word is centred and words cover less than half (a Japanese "word" can be a whole
// sentence), and min_gap seconds or more without a word inside a stretch that has words. A sliver under a
// quarter of a second is not speech. words: in time order.
inline std::vector<span> unheard(const std::vector<span> & speech, const std::vector<span> & words, double min_gap) {
    std::vector<span> out;
    for (const span & t : speech) {
        if (t.e - t.s < 0.25) continue;
        std::vector<span> gaps;
        double at = t.s, covered = 0;
        bool any = false;
        for (const span & w : words) {
            if (w.e < t.s || w.s >= t.e) continue;
            const double mid = (w.s + w.e) / 2;
            any = any || (mid >= t.s && mid < t.e);
            covered += std::max(0.0, std::min(w.e, t.e) - std::max(w.s, at));
            if (w.s - at >= min_gap) gaps.push_back({ at, w.s });
            at = std::max(at, w.e);
        }
        if (t.e - at >= min_gap) gaps.push_back({ at, t.e });
        if (!any && covered < (t.e - t.s) / 2) gaps.assign(1, t);
        out.insert(out.end(), gaps.begin(), gaps.end());
    }
    return out;
}

}  // namespace oxtiny
