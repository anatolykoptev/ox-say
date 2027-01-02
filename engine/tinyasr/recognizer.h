// recognizer.h — one TinyASR pack (and optionally tinylid) loaded, and the decode of one buffer.
#pragma once

#include "lang_choice.h"

#include "tinyasr.h"
#include "tinylid.h"

#include <cstddef>
#include <string>
#include <utility>
#include <vector>

namespace oxtiny {

struct word {
    std::string w;
    double s, e;
    bool join;         // written without a space before it (Chinese characters, Khmer syllables)
    std::string lang;  // the language of the part it was decoded in, as decoded::language
};

// Speech the VAD heard and the pack wrote nothing for (lang_choice.h): another language than the pack's, or
// audio the library's pass passed over.
struct silent {
    double s, e;
    std::string lang;  // as word::lang
};

struct decoded {
    std::string language;  // "en" or the own code (lang_choice.h); empty when the words are in both
    std::vector<word> words;
    std::vector<silent> unheard;  // in time order; empty when decode() got no stretches of speech
    std::string text() const;
};

class recognizer {
public:
    recognizer() = default;
    recognizer(const recognizer &) = delete;
    recognizer & operator=(const recognizer &) = delete;
    ~recognizer();

    // model: an uncompressed .tzf pack. lid: an uncompressed tinylid.bin, or empty (then every recognition
    // runs in the own language). lang: the user's language, may be empty for a single-language pack.
    bool load(const std::string & model, const std::string & lid, const std::string & lang, int threads,
              std::string & err);

    // 16 kHz mono float in [-1, 1]. Silence and noise give no words. Not thread-safe.
    // speech: its stretches of speech as [start, end) samples; with two or more the language is chosen per
    // stretch, however short, else once for the buffer. want: a language already decided ("en" or the own code), or empty.
    bool decode(const float * pcm, size_t n, const std::vector<std::pair<size_t, size_t>> & speech,
                const std::string & want, decoded & out, std::string & err);

    const std::vector<std::string> & languages() const { return pack_; }

private:
    bool identify(const float * pcm, size_t n, std::string & heard, std::string & err);
    bool decode_part(const float * pcm, const part & p, std::vector<word> & out, std::string & err);

    tinyasr_models * m_ = nullptr;
    TinylidModel * lid_ = nullptr;
    std::vector<std::string> pack_;
    plan plan_;
};

}  // namespace oxtiny
