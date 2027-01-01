// json_pieces_test.cpp — standalone: c++ -std=c++17 json_pieces_test.cpp && ./a.out
#include "json_pieces.h"

#include <cstdio>

struct w {
    std::string w;
    double s, e;
    bool join;
};

static int failures = 0;

static void check(const char * name, bool ok) {
    if (!ok) {
        fprintf(stderr, "FAIL %s\n", name);
        ++failures;
    }
}

int main() {
    std::vector<struct w> out;
    check("two words", oxtiny::parse_words(
        "[{\"text\":\"Hi,\",\"start\":0.52,\"end\":0.90},{\"text\":\"世\",\"start\":1.00,\"end\":1.20,\"join\":true}]", out));
    check("count", out.size() == 2);
    check("first", out.size() == 2 && out[0].w == "Hi," && out[0].s == 0.52 && out[0].e == 0.90 && !out[0].join);
    check("joined", out.size() == 2 && out[1].w == "世" && out[1].join);
    check("appends", oxtiny::parse_words("[{\"text\":\"a\\\"\\\\b\\u0009\",\"start\":0,\"end\":1}]", out) &&
                         out.size() == 3 && out[2].w == "a\"\\b\t");
    check("empty array", oxtiny::parse_words("[]", out) && out.size() == 3);
    check("truncated", !oxtiny::parse_words("[{\"text\":\"a\",\"start\":0,\"end\"", out));
    check("trailing bytes", !oxtiny::parse_words("[]x", out));
    check("other shape", !oxtiny::parse_words("{\"type\":\"commit\"}", out));
    check("null", !oxtiny::parse_words(nullptr, out));
    if (failures == 0) fprintf(stderr, "json_pieces_test: ok\n");
    return failures == 0 ? 0 : 1;
}
