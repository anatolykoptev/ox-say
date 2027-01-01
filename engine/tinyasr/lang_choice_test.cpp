// lang_choice_test.cpp — standalone: c++ -std=c++17 lang_choice_test.cpp && ./a.out
#include "lang_choice.h"

#include <cstdio>

static int failures = 0;

static void check(const char * name, const std::string & got, const std::string & want) {
    if (got != want) {
        fprintf(stderr, "FAIL %s: got '%s', want '%s'\n", name, got.c_str(), want.c_str());
        ++failures;
    }
}

static std::string show(const std::vector<oxtiny::span> & spans) {
    std::string out;
    for (const oxtiny::span & s : spans) {
        char b[64];
        snprintf(b, sizeof(b), "[%g,%g]", s.s, s.e);
        out += b;
    }
    return out;
}

int main() {
    using namespace oxtiny;
    const std::vector<std::string> en_ru_uk = { "en", "ru", "uk" };
    const std::vector<std::string> tr_az = { "tr", "az" };
    const std::vector<std::string> uz = { "uz-Latn", "uz-mix", "uz-Cyrl" };
    plan p;
    std::string err;

    check("no words: the whole stretch, however short", show(unheard({ { 1, 1.5 }, { 3, 15 } }, {}, 2)), "[1,1.5][3,15]");
    check("words throughout", show(unheard({ { 0, 6 } }, { { 0, 2 }, { 2.5, 4 }, { 4.5, 5.9 } }, 2)), "");
    check("head, middle and tail without words",
          show(unheard({ { 0, 12 } }, { { 3, 3.5 }, { 6, 6.5 } }, 2)), "[0,3][3.5,6][6.5,12]");
    check("a neighbour's word reaching in does not hide a stretch",
          show(unheard({ { 0, 2 }, { 2.4, 3.4 } }, { { 1, 2.6 } }, 2)), "[2.4,3.4]");
    check("a word across two stretches counts in both ends",
          show(unheard({ { 0, 5 }, { 5, 10 } }, { { 0, 6 } }, 2)), "[5,10]");

    check("one long word spanning stretches hides them",
          show(unheard({ { 0, 6 }, { 7, 9 }, { 10, 11 } }, { { 0, 11 } }, 2)), "");
    check("a sliver is not speech", show(unheard({ { 5, 5.1 } }, {}, 2)), "");

    check("exact", pack_code(uz, "uz-cyrl"), "uz-Cyrl");
    check("plain to first variant", pack_code(uz, "uz"), "uz-Latn");
    check("unknown variant", pack_code(uz, "uz-Arab"), "");
    check("unknown", pack_code(tr_az, "de"), "");

    check("bokmal", pack_code({ "no-Bokmål", "no-Nynorsk" }, "nb"), "no-Bokmål");
    check("nynorsk", pack_code({ "no-Bokmål", "no-Nynorsk" }, "nn"), "no-Nynorsk");
    check("sorani", pack_code({ "ku-Kurmanji", "ku-Sorani" }, "ckb"), "ku-Sorani");
    check("underscore script", pack_code({ "sr", "sr_latn" }, "sr-Latn"), "sr_latn");
    check("underscore base", base_of("sr_latn"), "sr");

    make_plan(en_ru_uk, "uk", true, p, err);
    check("candidates", p.candidates, "uk,en");
    check("heard en, pack has en: decode", choose(p, "en").decode, "en");
    check("heard en, pack has en: detected", choose(p, "en").detected, "en");
    check("heard own", choose(p, "uk").decode, "uk");
    check("no speech falls back to own", choose(p, "").detected, "uk");

    make_plan(tr_az, "tr", true, p, err);
    check("heard en, no en in pack: decode", choose(p, "en").decode, "tr");
    check("heard en, no en in pack: detected", choose(p, "en").detected, "en");

    make_plan(uz, "uz", true, p, err);
    check("script variant candidates", p.candidates, "uz,en");

    make_plan(en_ru_uk, "en", true, p, err);
    check("english only needs no identification", p.candidates, "");
    make_plan(tr_az, "az", false, p, err);
    check("no tinylid", p.candidates, "");

    check("several languages need one", make_plan(tr_az, "", true, p, err) ? "ok" : "refused", "refused");
    check("single language is implied", make_plan({ "ko" }, "", true, p, err) ? p.own : err, "ko");
    check("language the pack lacks", make_plan(tr_az, "ja", true, p, err) ? "ok" : "refused", "refused");

    // Stretches of speech -> parts, written "start-end:language " in seconds.
    const auto parts = [&](const std::vector<run> & runs, size_t seconds) {
        std::string out;
        for (const part & x : parts_of(p, runs, seconds * 16000)) {
            out += std::to_string(x.s / 16000) + "-" + std::to_string(x.e / 16000) + ":" + x.c.detected + " ";
        }
        return out;
    };
    const auto at = [](size_t s, size_t e, const char * heard) { return run{ s * 16000, e * 16000, heard }; };
    make_plan(en_ru_uk, "uk", true, p, err);
    check("two languages split in the pause", parts({ at(0, 4, "uk"), at(6, 9, "en") }, 10), "0-5:uk 5-10:en ");
    check("the other order", parts({ at(0, 4, "en"), at(6, 9, "uk") }, 10), "0-5:en 5-10:uk ");
    check("one language is one part", parts({ at(0, 4, "uk"), at(6, 9, "uk") }, 10), "0-10:uk ");
    check("no answer takes the previous", parts({ at(0, 4, "en"), at(6, 7, ""), at(9, 13, "uk") }, 14),
          "0-8:en 8-14:uk ");
    check("leading ones take the next", parts({ at(0, 1, ""), at(2, 6, "en") }, 6), "0-6:en ");
    check("a short reply keeps its own language", parts({ at(0, 4, "uk"), at(5, 6, "en"), at(7, 11, "uk") }, 11),
          "0-4:uk 4-6:en 6-11:uk ");
    check("nothing answered", parts({ at(0, 1, ""), at(2, 3, "") }, 3), "");

    if (failures == 0) fprintf(stderr, "lang_choice_test: ok\n");
    return failures == 0 ? 0 : 1;
}
