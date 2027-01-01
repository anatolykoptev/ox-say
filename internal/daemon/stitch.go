package daemon

// English speech heard by a language pack that has no English. The pack marks each segment with the language it heard,
// and its text for English is worthless, so Parakeet recognizes those stretches. Dictations, files, meetings and live
// captions splice the two answers here. Parakeet failing costs a dictation or a file only its part: the pack's text
// of it stays.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/stt"
)

// englishRecognizer is Parakeet's answer for the stretch from..to seconds of the audio, its times counted from the
// stretch's start; to == 0 asks for the whole audio.
type englishRecognizer func(from, to float64) (*stt.Result, error)

// uploadError is a stretch a dictation cannot recognize and the upload of its recording can: the dictation fails, so
// the app uploads the recording, instead of answering without it.
type uploadError string

func (e uploadError) Error() string { return string(e) }

// spliceEnglish is the pack's answer with the stretches Parakeet has to recognize recognized by english: its English
// speech when the pack has no English, and any segment with empty text, which is speech the pack wrote nothing for
// (its label there is no evidence of the language: English comes back labelled as the pack's own). nil leaves the
// pack's answer as it is: there is no such stretch, or they have no text and Parakeet heard nothing in them. Parakeet's answer for the
// whole audio when all the speech is such; else the pack's own segments and Parakeet's, in order and in the audio's
// time. Words are those of Parakeet's stretches only. A stretch that fails keeps the pack's text of it, and failed is
// told once how much audio that was and why; the whole answer fails instead when the pack has no text at all, when
// the failure is an uploadError, and when failed is nil. A stretch where
// Parakeet hears nothing keeps the pack's own text of it: that text is poor, and dropping it would lose speech without
// a sign; when there is no text either, unheard is told how long it was.
func spliceEnglish(pack *stt.Result, packEnglish bool, english englishRecognizer, unheard func(seconds float64), failed func(seconds float64, err error)) (*stt.Result, error) {
	keeps := func(err error) bool {
		var upload uploadError
		return failed != nil && !errors.As(err, &upload)
	}
	taken := func(seg stt.Segment) bool { return parakeets(seg, packEnglish) }
	en := 0
	for _, seg := range pack.Segments {
		if taken(seg) {
			en++
		}
	}
	wholeEnglish := !packEnglish && pack.Language != nil && *pack.Language == "en"
	english1 := func(seg stt.Segment) bool { return seg.Language == "en" }
	switch {
	case en == 0 && !wholeEnglish:
		return nil, nil
	case en == len(pack.Segments) || en == 0:
		res, err := english(0, 0)
		if err != nil {
			if !keeps(err) || strings.TrimSpace(pack.Text) == "" && !slices.ContainsFunc(pack.Segments, spoken) {
				return nil, err
			}
			failed(cmp.Or(segmentsSeconds(pack.Segments), pack.DurationS), err)
			return nil, nil
		}
		if strings.TrimSpace(res.Text) == "" {
			if len(pack.Segments) > 0 && !slices.ContainsFunc(pack.Segments, spoken) {
				unheard(segmentsSeconds(pack.Segments))
			}
			return nil, nil
		}
		if wholeEnglish || slices.ContainsFunc(pack.Segments, english1) {
			lang := "en"
			res.Language = &lang
		}
		return res, nil
	}
	out := &stt.Result{Engine: pack.Engine, DurationS: pack.DurationS, ElapsedS: pack.ElapsedS, Words: []stt.Word{}}
	var texts []string
	add := func(seg stt.Segment) {
		if t := strings.TrimSpace(seg.Text); t != "" {
			texts = append(texts, t)
			out.Segments = append(out.Segments, seg)
		}
	}
	heard := false
	lost, lostErr := 0.0, error(nil)
	for i := 0; i < len(pack.Segments); i++ {
		seg := pack.Segments[i]
		if !taken(seg) {
			add(seg)
			continue
		}
		from, to, first := seg.S, seg.E, i
		for i+1 < len(pack.Segments) && taken(pack.Segments[i+1]) {
			i++
			to = pack.Segments[i].E
		}
		run := pack.Segments[first : i+1]
		res, err := english(from, to)
		if err != nil {
			if !keeps(err) {
				return nil, err
			}
			// a run is never the whole answer here: a segment outside it has the pack's text
			lost, lostErr = lost+to-from, err
			for _, own := range run {
				add(own)
			}
			continue
		}
		out.ElapsedS += res.ElapsedS
		if strings.TrimSpace(res.Text) == "" {
			if !slices.ContainsFunc(run, spoken) {
				unheard(to - from)
			}
			for _, own := range run {
				add(own)
			}
			continue
		}
		heard = true
		lang := seg.Language
		if slices.ContainsFunc(run, english1) {
			lang = "en"
		}
		if len(res.Segments) == 0 {
			add(stt.Segment{S: from, E: to, Text: res.Text, Language: lang})
		}
		for _, s := range res.Segments {
			add(stt.Segment{S: from + s.S, E: min(to, from+s.E), Text: s.Text, Language: lang})
		}
		for _, w := range res.Words {
			w.S, w.E = from+w.S, min(to, from+w.E)
			out.Words = append(out.Words, w)
		}
	}
	if lostErr != nil {
		failed(lost, lostErr)
	}
	// Only stretches without text came to nothing: the pack's answer, its re-decode included, says more than the pieces.
	if !heard && !slices.ContainsFunc(pack.Segments, func(s stt.Segment) bool { return taken(s) && spoken(s) }) {
		return nil, nil
	}
	out.Text = strings.Join(texts, " ")
	return out, nil
}

// segmentsSeconds is the audio the segments cover.
func segmentsSeconds(segs []stt.Segment) float64 {
	seconds := 0.0
	for _, seg := range segs {
		seconds += seg.E - seg.S
	}
	return seconds
}

// parakeets reports a segment that is Parakeet's to recognize.
func parakeets(seg stt.Segment, packEnglish bool) bool {
	return !spoken(seg) || seg.Language == "en" && !packEnglish
}

// noteUnheard is the one trace of speech that neither recognizer wrote anything for.
func (d *Daemon) noteUnheard(seconds float64) {
	d.log.Info("stt: speech heard by neither recognizer", slog.Float64("dur_s", math.Round(seconds*1000)/1000))
}

// noteUnanswered is the one trace of speech whose text stays the pack's because Parakeet did not answer for it. No
// transcript goes with it. Silent once the request ended: it fails then, and nothing of it is kept.
func (d *Daemon) noteUnanswered(ctx context.Context) func(seconds float64, err error) {
	return func(seconds float64, err error) {
		if ctx.Err() != nil {
			return
		}
		d.log.Warn("stt: the main recognizer did not answer; keeping the pack's text",
			slog.Float64("dur_s", math.Round(seconds*1000)/1000), slog.Any("error", err))
	}
}

// englishBase is what Parakeet gets for a stretch on top of a second per second of it: its server's cold start, or the
// per-call engine's model load. A dictation's client waits 90 s for the finish.
var englishBase = 20 * time.Second

// boundedEnglish is Parakeet for one dictation or file: each call has a deadline from the length of its audio, counted
// from when it holds the recognition slot (the wait for the slot is the request's), and after a call that ran out of it
// no further one is tried.
func (d *Daemon) boundedEnglish(ctx context.Context) func(in TranscribeInput, seconds float64) (*stt.Result, error) {
	var late error
	return func(in TranscribeInput, seconds float64) (*stt.Result, error) {
		if late != nil {
			return nil, late
		}
		bound := englishBase + time.Duration(seconds*float64(time.Second))
		bctx, cancel := ctx, context.CancelFunc(func() {})
		in.onSlot = func(ctx context.Context) context.Context {
			bctx, cancel = context.WithTimeout(ctx, bound)
			return bctx
		}
		defer func() { cancel() }()
		res, err := d.transcribeEnglish(ctx, in)
		if err != nil && ctx.Err() == nil && bctx.Err() != nil {
			late = fmt.Errorf("stt: no answer for %.0f s of audio within %s", seconds, bound.Round(time.Second))
			err = late
		}
		return res, err
	}
}

// unheardSecs is ox-tinyasr's own bound: a stretch this long without a word is reported (kUnheardGap).
const unheardSecs = 2.0

// redecoded is a dictation's re-decode as a pack answer: its text, cut where Parakeet has to fill it in. Those are
// the stretches the session's pieces wrote nothing for and that no word of the re-decode falls in. Where words fall
// in part of such a stretch, what they leave free is still one, if it is unheardSecs long: the re-decode writes the
// speaker's language and leaves out English beside it. What only the re-decode left out is not one: the
// pieces heard it, and it is their own language.
func redecoded(engine, text string, words []stt.Word, pieces []stt.Segment) *stt.Result {
	said := func(w stt.Word) bool {
		return strings.ContainsFunc(w.W, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
	}
	var holes []stt.Segment
	for _, c := range pieces {
		if spoken(c) {
			continue
		}
		var in []stt.Word
		for _, w := range words {
			if mid := (w.S + w.E) / 2; said(w) && mid >= c.S && mid <= c.E {
				in = append(in, w)
			}
		}
		if len(in) == 0 {
			holes = append(holes, c)
			continue
		}
		from := c.S
		for _, w := range append(in, stt.Word{S: c.E, E: c.E}) {
			if w.S-from >= unheardSecs {
				holes = append(holes, stt.Segment{S: from, E: w.S, Language: c.Language})
			}
			from = max(from, w.E)
		}
	}
	slices.SortFunc(holes, func(a, b stt.Segment) int { return cmp.Compare(a.S, b.S) })
	merged := holes[:0]
	for _, h := range holes {
		if n := len(merged); n > 0 && h.S <= merged[n-1].E {
			merged[n-1].E = max(merged[n-1].E, h.E)
			continue
		}
		merged = append(merged, h)
	}
	res := &stt.Result{Engine: engine, Text: text}
	// at is the text up to which it is cut into segments, seen up to which its words are found.
	at, seen, next, from := 0, 0, 0, 0.0
	add := func(to int, until float64) {
		if t := strings.TrimSpace(text[at:to]); t != "" {
			res.Segments = append(res.Segments, stt.Segment{S: from, E: until, Text: t})
		}
		at = to
	}
	for _, h := range merged {
		cut := len(text)
		for ; next < len(words); next++ {
			w := strings.TrimSpace(words[next].W)
			i := strings.Index(text[seen:], w)
			if w == "" || i < 0 {
				continue
			}
			if (words[next].S+words[next].E)/2 > h.E {
				cut = seen + i
				break
			}
			seen += i + len(w)
		}
		add(cut, h.S)
		res.Segments, from = append(res.Segments, h), h.E
	}
	end := from
	if n := len(words); n > 0 {
		end = max(end, words[n-1].E)
	}
	add(len(text), end)
	return res
}

// spokenOnly is res without the segments that have no text.
func spokenOnly(res *stt.Result) *stt.Result {
	if res != nil {
		res.Segments = slices.DeleteFunc(res.Segments, func(s stt.Segment) bool { return !spoken(s) })
	}
	return res
}

// spoken reports a segment the pack wrote words for.
func spoken(s stt.Segment) bool { return strings.TrimSpace(s.Text) != "" }

// labelled reports that the pack named the language of its segments.
func labelled(res *stt.Result) bool {
	return slices.ContainsFunc(res.Segments, func(s stt.Segment) bool { return s.Language != "" })
}

// englishInFile is the pack's answer for a file with its English speech recognized by Parakeet; stretches are cut from
// the file on disk.
func (d *Daemon) englishInFile(ctx context.Context, pack config.Recognizer, in TranscribeInput, res *stt.Result) (*stt.Result, error) {
	english := d.boundedEnglish(ctx)
	if !labelled(res) { // an engine that names one language for the whole file
		if !englishOnly(pack, res) {
			return res, nil
		}
		out, err := english(in, res.DurationS)
		if err != nil && ctx.Err() == nil && strings.TrimSpace(res.Text) != "" {
			d.noteUnanswered(ctx)(res.DurationS, err)
			return res, nil
		}
		return out, err
	}
	out, err := spliceEnglish(res, pack.English, func(from, to float64) (*stt.Result, error) {
		if to == 0 {
			return english(in, res.DurationS)
		}
		wav, err := stt.CutWAV(ctx, in.AudioPath, from, to)
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.Remove(wav) }()
		part := in
		part.AudioPath = wav
		return english(part, to-from)
	}, d.noteUnheard, d.noteUnanswered(ctx))
	// A request that ended before Parakeet answered gets no answer, not one without its English.
	if err = cmp.Or(ctx.Err(), err); err != nil {
		return nil, err
	}
	if out == nil {
		return spokenOnly(res), nil
	}
	if out.Engine == res.Engine { // mixed: the words of the pack's segments that stay, stay too
		for _, w := range res.Words {
			mid := (w.S + w.E) / 2
			if slices.ContainsFunc(res.Segments, func(s stt.Segment) bool { return slices.Contains(out.Segments, s) && mid >= s.S && mid <= s.E }) {
				out.Words = append(out.Words, w)
			}
		}
		slices.SortStableFunc(out.Words, func(a, b stt.Word) int {
			switch {
			case a.S < b.S:
				return -1
			case a.S > b.S:
				return 1
			}
			return 0
		})
	}
	return out, nil
}
