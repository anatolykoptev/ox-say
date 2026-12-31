// Tests for redecode.h (issue #88): the finish re-decode decision and the
// answer-text fallback. Plain asserts, no framework — every check prints what
// failed and exits 1. Each test names the mutation that turns it RED.
#include "redecode.h"

#include <cstdio>
#include <string>
#include <vector>

static int failures = 0;

#define CHECK(cond, msg)                                                                          \
    do {                                                                                          \
        if (!(cond)) {                                                                            \
            fprintf(stderr, "FAIL %s:%d: %s\n", __FILE__, __LINE__, msg);                          \
            ++failures;                                                                           \
        }                                                                                         \
    } while (0)

// should_redecode(): the session had a cut (more than one decoded segment),
// its audio fits the bound, and the feature is on.
// RED if: the segment gate drops below 2 (single-segment sessions would
// pay the re-decode for nothing), the length gate turns strict (<), or the
// max_s <= 0 disable is lost.
static void t_should_redecode() {
    CHECK(oxstt::should_redecode(2, 10.0, 15.0), "a cut session inside the bound re-decodes");
    CHECK(oxstt::should_redecode(3, 15.0, 15.0), "exactly max_s still re-decodes");
    CHECK(!oxstt::should_redecode(1, 10.0, 15.0), "a single segment has no join to lose");
    CHECK(!oxstt::should_redecode(0, 10.0, 15.0), "an empty session does not re-decode");
    CHECK(!oxstt::should_redecode(2, 15.001, 15.0), "past the bound is out");
    CHECK(!oxstt::should_redecode(2, 10.0, 0.0), "0 disables");
    CHECK(!oxstt::should_redecode(2, 10.0, -1.0), "a negative bound disables");
    // Only the max_s > 0.0 clause decides these: an empty recording fits any
    // bound, so losing the "0 disables" rule would let them through.
    CHECK(!oxstt::should_redecode(2, 0.0, 0.0), "0 disables even an empty recording");
    CHECK(!oxstt::should_redecode(2, 0.0, -1.0), "a negative bound disables even an empty recording");
}

// redecode_fits(): the session's own measured decode speed (ms per second of
// audio) predicts what the whole-recording decode costs; it runs only inside
// the budget. Apple Silicon: 30 ms for 3 s of segments -> 150 ms for 15 s.
// Intel CPU decode: 1020 ms for 3 s -> 5100 ms for 15 s (#378 item 4).
// RED if: the function returns true unconditionally (the F1 mutant: Intel
// would wait seconds), the comparison turns strict (<), the no-measurement or
// budget <= 0 guards are lost, or the prediction stops scaling by
// total_s / decoded_s_sum.
static void t_redecode_fits() {
    CHECK(oxstt::redecode_fits(30.0, 3.0, 15.0, 500.0), "Apple Silicon numbers fit");
    CHECK(!oxstt::redecode_fits(1020.0, 3.0, 15.0, 500.0), "Intel numbers do not fit");
    CHECK(!oxstt::redecode_fits(0.0, 0.0, 15.0, 500.0), "no measurement does not fit");
    CHECK(!oxstt::redecode_fits(30.0, 0.0, 15.0, 500.0), "no decoded audio does not fit");
    CHECK(!oxstt::redecode_fits(30.0, -1.0, 15.0, 500.0), "a negative audio sum does not fit");
    // 0 audio with a negative time is -30/0 = -inf, which is <= any budget:
    // only the decoded_s_sum guard keeps it out (the two cases above are NaN
    // and +inf, which fail the comparison anyway). No finite non-negative
    // time gives a finite quotient at a zero sum, so -inf is the only way to
    // pin the guard at 0.
    CHECK(!oxstt::redecode_fits(-30.0, 0.0, 15.0, 500.0), "a zero audio sum with a negative time does not fit");
    CHECK(!oxstt::redecode_fits(0.0, 3.0, 15.0, 0.0), "budget 0 disables even a free decode");
    CHECK(!oxstt::redecode_fits(30.0, 3.0, 15.0, -5.0), "a negative budget disables");
    // 100 ms/s * 15 s = 1500 ms exactly.
    CHECK(oxstt::redecode_fits(300.0, 3.0, 15.0, 1500.0), "the boundary is inclusive");
    CHECK(!oxstt::redecode_fits(300.0, 3.0, 15.0, 1499.999), "just under the boundary is out");
    // Longer recording, same speed: the prediction scales with total_s.
    CHECK(oxstt::redecode_fits(30.0, 3.0, 15.0, 150.0), "10 ms/s * 15 s = 150 ms fits a 150 ms budget");
    CHECK(!oxstt::redecode_fits(30.0, 3.0, 16.0, 150.0), "a longer recording at the same speed exceeds it");
}

// final_text(): the re-decoded text answers only when the re-decode ran and
// produced text; anything else keeps the streamed join — a failed or empty
// re-decode must never lose the words the stream already decoded.
// RED if: the re-decoded text is returned unconditionally (an empty
// re-decode would erase a non-empty streamed text — the F2 mutant), or the
// streamed join is returned unconditionally (the re-decode's answer would
// never be used — the F1 mutant's unit-level twin).
static void t_final_text_fallback() {
    const std::string re = "the whole thing";
    const std::string str = "streamed in pieces";
    CHECK(oxstt::final_text(true, re, str) == re, "a good re-decode answers its text");
    CHECK(oxstt::final_text(true, "", str) == str, "an empty re-decode must not erase the streamed text");
    CHECK(oxstt::final_text(false, re, str) == str, "a failed re-decode must not ship its text");
    CHECK(oxstt::final_text(false, "", str) == str, "failure and empty still answers streamed");
    CHECK(oxstt::final_text(true, "", "").empty(), "both empty stays empty");
}

// append_or_drop(): the session's whole-recording copy grows while it fits
// cap = (max_s + 1 s) * sr, and is freed for good (sticky) the first time an
// append would pass it, including one 30 s-sized chunk that alone overflows.
// RED if: the cap loses its + 1 s, the comparison turns strict (<), the drop
// is not sticky (a later small chunk would refill a buffer with a hole in
// it), the drop keeps the old samples, or max_s <= 0 stops being a no-op.
static void t_append_or_drop() {
    const int sr = 10;  // 10 samples/s keeps the numbers readable; cap for max_s=2 is 30
    std::vector<float> buf;
    bool dropped = false;
    const std::vector<float> ten(10, 1.0f);
    oxstt::append_or_drop(buf, dropped, ten, 2.0, sr);
    CHECK(!dropped && buf.size() == 10, "a fitting chunk is kept");
    oxstt::append_or_drop(buf, dropped, ten, 2.0, sr);
    oxstt::append_or_drop(buf, dropped, ten, 2.0, sr);
    CHECK(!dropped && buf.size() == 30, "exactly the cap (max + 1 s) still fits");
    oxstt::append_or_drop(buf, dropped, std::vector<float>(1, 1.0f), 2.0, sr);
    CHECK(dropped && buf.empty() && buf.capacity() == 0, "one sample past the cap frees the buffer");
    oxstt::append_or_drop(buf, dropped, std::vector<float>(1, 1.0f), 2.0, sr);
    CHECK(dropped && buf.empty(), "the drop is sticky: a later small chunk is not appended");

    // One chunk on its own bigger than the cap (a 30 s chunk against a 15 s bound).
    std::vector<float> big;
    bool big_dropped = false;
    oxstt::append_or_drop(big, big_dropped, std::vector<float>(31, 1.0f), 2.0, sr);
    CHECK(big_dropped && big.empty(), "a single chunk over the cap drops at once");

    // Feature off: nothing is kept, nothing is flagged.
    std::vector<float> off;
    bool off_dropped = false;
    oxstt::append_or_drop(off, off_dropped, ten, 0.0, sr);
    CHECK(!off_dropped && off.empty(), "max_s <= 0 keeps nothing and drops nothing");
}

// redecode_buffer_complete(): the copy may be decoded only if it holds every
// sample the session received (audio_base + audio.size()); a buffer with a
// hole, or a stale longer one, must not be re-decoded.
// RED if: the size equality is dropped (always true), or loosened to >= / <=.
static void t_redecode_buffer_complete() {
    CHECK(oxstt::redecode_buffer_complete(160, 160), "equal sizes are complete");
    CHECK(!oxstt::redecode_buffer_complete(159, 160), "a short copy has a hole");
    CHECK(!oxstt::redecode_buffer_complete(161, 160), "a longer copy is not the recording");
    CHECK(!oxstt::redecode_buffer_complete(0, 160), "an empty copy of a non-empty session");
}

// covers(): the re-decode answers only when every segment with words is still
// in it, at its time and in its script.
// RED if: the time window is dropped or widened past the gap, the script test
// is dropped, the quarter share is dropped, or a wordless segment rejects.
struct t_word {
    std::string w;
    double s, e;
};
struct t_seg {
    double s, e;
    std::string text;
    std::vector<t_word> words;
};

static void t_covers() {
    const t_seg ru{ 0.0, 2.0, "Мы идём домой.", { { "Мы", 0.2, 0.4 }, { "идём", 0.6, 1.0 }, { "домой.", 1.2, 1.8 } } };
    const t_seg en{ 4.0, 6.0, "The Amazon.", { { "The", 4.2, 4.4 }, { "Amazon.", 4.6, 5.4 } } };
    const std::vector<t_seg> segs{ ru, en };
    const std::vector<t_word> ru_words = ru.words;
    std::vector<t_word> both = ru_words;
    both.push_back({ "the", 4.2, 4.4 });
    both.push_back({ "Amazon", 4.6, 5.4 });
    CHECK(oxstt::covers(segs, both), "both sentences kept");
    CHECK(!oxstt::covers(segs, ru_words), "the second sentence is gone");

    std::vector<t_word> stretched = ru_words;
    stretched.back() = { "домой.", 1.2, 6.0 };
    CHECK(!oxstt::covers(segs, stretched), "a word of the first sentence over the second is not it");
    std::vector<t_word> other = ru_words;
    other.push_back({ "Амазонка.", 4.2, 5.4 });
    CHECK(!oxstt::covers(segs, other), "the other alphabet is not the sentence");

    std::vector<t_word> digits = ru_words;
    digits.push_back({ "70", 4.2, 5.4 });
    CHECK(oxstt::covers(segs, digits), "a word with no letters counts");
    std::vector<t_word> near = ru_words;
    near.push_back({ "Amazon", 6.2, 6.6 });
    CHECK(oxstt::covers(segs, near), "a midpoint 0.4 s past the segment counts");
    near.back() = { "Amazon", 6.5, 6.9 };
    CHECK(!oxstt::covers(segs, near), "a midpoint 0.7 s past the segment does not");

    t_seg longer = en;
    longer.words.assign(9, { "word", 4.5, 4.6 });
    std::vector<t_word> two = ru_words;
    two.push_back({ "word", 4.2, 4.4 });
    two.push_back({ "word", 4.6, 4.8 });
    CHECK(!oxstt::covers(std::vector<t_seg>{ ru, longer }, two), "2 of 9 words is under a quarter");
    two.push_back({ "word", 5.0, 5.2 });
    CHECK(oxstt::covers(std::vector<t_seg>{ ru, longer }, two), "3 of 9 words is enough");

    const t_seg silent{ 8.0, 9.0, "", {} };
    CHECK(oxstt::covers(std::vector<t_seg>{ ru, en, silent }, both), "a segment without words needs nothing");
}

int main() {
    t_covers();
    t_should_redecode();
    t_redecode_fits();
    t_final_text_fallback();
    t_append_or_drop();
    t_redecode_buffer_complete();
    if (failures) {
        fprintf(stderr, "%d check(s) failed\n", failures);
        return 1;
    }
    printf("ok\n");
    return 0;
}
