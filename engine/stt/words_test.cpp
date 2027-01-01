// Tests of words.h: no model needed. c++ -std=c++17 -o words-test words_test.cpp && ./words-test
#include "words.h"

#include <cmath>
#include <cstdio>
#include <string>
#include <vector>

static int failures = 0;

#define CHECK(c)                                                     \
    do {                                                             \
        if (!(c)) {                                                  \
            fprintf(stderr, "FAIL %s:%d: %s\n", __FILE__, __LINE__, #c); \
            ++failures;                                              \
        }                                                            \
    } while (0)

using namespace oxstt::words;

#define M "\xe2\x96\x81"

static bool near(double a, double b) { return std::fabs(a - b) < 1e-9; }

int main() {
    {  // pieces and punctuation join the word opened by the mark; times span first to last token
        std::vector<word> w;
        std::vector<segment> s;
        from_tokens({ { M "при", 0.04, 0.08, 0 }, { "вет", 0.12, 0.16, 0 }, { ",", 0.20, 0.24, 0 },
                      { M "мир", 0.40, 0.44, 0 }, { ".", 0.48, 0.52, 0 }, { M "Да", 1.00, 1.04, 0 } },
                    10.0, 40.0, w, s);
        CHECK(w.size() == 3);
        CHECK(w[0].w == "привет," && near(w[0].s, 10.04) && near(w[0].e, 10.24));
        CHECK(w[1].w == "мир." && near(w[1].s, 10.40) && near(w[1].e, 10.52));
        CHECK(w[2].w == "Да");
        CHECK(s.size() == 2);
        CHECK(s[0].text == "привет, мир." && near(s[0].s, 10.04) && near(s[0].e, 10.52));
        CHECK(s[1].text == "Да" && near(s[1].s, 11.00));
    }
    {  // a bare mark opens a word for the next token; a leading space counts as the mark
        std::vector<word> w;
        std::vector<segment> s;
        from_tokens({ { M, 0.0, 0.04, 0 }, { "3", 0.04, 0.08, 0 }, { M, 0.2, 0.24, 0 }, { "a", 0.24, 0.28, 0 },
                      { " b", 0.4, 0.44, 0 } },
                    0.0, 40.0, w, s);
        CHECK(w.size() == 3);
        CHECK(w[0].w == "3" && w[1].w == "a" && w[2].w == "b");
    }
    {  // no probability is 0, never NaN; times never pass the chunk's end
        std::vector<word> w;
        std::vector<segment> s;
        from_tokens({ { M "a", 0.96, 1.00, NAN } }, 0.0, 0.98, w, s);
        CHECK(w.size() == 1 && w[0].p == 0.0 && near(w[0].e, 0.98));
    }
    {  // a one-shot clip is empty only when the VAD hears no speech AND the padded decode writes nothing
        std::vector<float> x(400, 0.5f), seen;
        const char *       says = "";
        vad_says           hears = vad_says::silence;
        auto vad   = [&](const float *, size_t) { return hears; };
        auto probe = [&](const float * p, size_t n) { seen.assign(p, p + n); return says; };
        CHECK(listen(x.data(), x.size(), vad, probe) == heard::nothing);
        CHECK(seen.size() == 32400 && seen[31999] == 0.0f && seen[32000] == 0.5f && seen[32399] == 0.5f);
        says = " \n";
        CHECK(listen(x.data(), x.size(), vad, probe) == heard::nothing);
        says = "Okay.";
        CHECK(listen(x.data(), x.size(), vad, probe) == heard::speech);
        says = nullptr;
        CHECK(listen(x.data(), x.size(), vad, probe) == heard::failed);
        // the VAD hears speech, or cannot tell: speech, whatever the padded decode would say, and it is not asked
        says = "";
        for (vad_says v : { vad_says::speech, vad_says::unknown }) {
            hears = v;
            seen.clear();
            CHECK(listen(x.data(), x.size(), vad, probe) == heard::speech && seen.empty());
        }
        // too short for the model: nothing, whatever the VAD says
        hears = vad_says::speech;
        CHECK(listen(x.data(), 319, vad, probe) == heard::nothing && seen.empty());
        CHECK(listen(x.data(), 320, vad, probe) == heard::speech);
        // a long clip is not checked
        hears = vad_says::silence;
        x.assign(CHECK_MAX + 1, 0.0f);
        CHECK(listen(x.data(), x.size(), vad, probe) == heard::speech && seen.empty());
    }
    {  // no tokens: no words, no segments
        std::vector<word> w;
        std::vector<segment> s;
        from_tokens({}, 0.0, 1.0, w, s);
        CHECK(w.empty() && s.empty());
    }
    if (failures) return 1;
    puts("words-test: ok");
    return 0;
}
