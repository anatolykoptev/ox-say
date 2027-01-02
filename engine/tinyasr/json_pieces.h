// json_pieces.h — reads what tinyasr_file_next returns, a JSON array of
// {"text":"..","start":s,"end":e[,"join":true]} (ffi.rs `words`). It is a reader for that one writer, not a
// JSON library: anything else is refused. Pure C++17, tested by json_pieces_test.cpp.
#pragma once

#include <cstdlib>
#include <cstring>
#include <string>
#include <vector>

namespace oxtiny {

namespace detail {

inline bool eat(const char *& p, const char * lit) {
    const size_t n = strlen(lit);
    if (strncmp(p, lit, n) != 0) return false;
    p += n;
    return true;
}

inline bool number(const char *& p, double & v) {
    char * end = nullptr;
    v = strtod(p, &end);
    if (end == p) return false;
    p = end;
    return true;
}

// The writer escapes only \" \\ \n and \u00XX for other control characters.
inline bool string_body(const char *& p, std::string & s) {
    for (; *p != '\0' && *p != '"'; ++p) {
        if (*p != '\\') {
            s += *p;
            continue;
        }
        ++p;
        if (*p == '"' || *p == '\\') {
            s += *p;
        } else if (*p == 'n') {
            s += '\n';
        } else if (*p == 'u' && p[1] == '0' && p[2] == '0' && p[3] != '\0' && p[4] != '\0') {
            const char hex[3] = { p[3], p[4], '\0' };
            char * end = nullptr;
            const long c = strtol(hex, &end, 16);
            if (end != hex + 2) return false;
            s += (char) c;
            p += 4;
        } else {
            return false;
        }
    }
    return eat(p, "\"");
}

}  // namespace detail

// Appends the words of one piece to out. Word is any {std::string w; double s, e; bool join;}.
template <class Word>
bool parse_words(const char * p, std::vector<Word> & out) {
    using namespace detail;
    if (!p || !eat(p, "[")) return false;
    if (eat(p, "]")) return *p == '\0';
    for (;;) {
        Word w{};
        if (!eat(p, "{\"text\":\"") || !string_body(p, w.w) || !eat(p, ",\"start\":") || !number(p, w.s) ||
            !eat(p, ",\"end\":") || !number(p, w.e)) {
            return false;
        }
        w.join = eat(p, ",\"join\":true");
        if (!eat(p, "}")) return false;
        out.push_back(std::move(w));
        if (eat(p, "]")) return *p == '\0';
        if (!eat(p, ",")) return false;
    }
}

}  // namespace oxtiny
