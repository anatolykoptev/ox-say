package stt

// A recognizer that needs the resident server: ox-tinyasr with a language identification model tells the languages of
// one recording apart only there (the per-call run has no voice activity model and would decode the whole recording in
// one of them, losing the other without a sign). So there is no CLI fallback for it, at any length.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/anatolykoptev/ox-say/internal/pcm"
)

// serverPieceSecs is the longest stretch posted at once. The server decodes one request at a time, so a dictation that
// finishes during a long file waits for the piece being decoded: at about 70 times real time 60 s is under a second.
// serverCutSecs is how far before that mark the cut may move to reach a pause. Tests shrink both.
var (
	serverPieceSecs = 60.0
	serverCutSecs   = 15.0
)

const (
	// pauseSecs is the stretch whose energy picks the cut: long enough that a stop inside a word does not win.
	pauseSecs = 0.3
	// minTailSecs keeps a cut from leaving a sliver as the last piece.
	minTailSecs = 1.0
	// leadInSecs is the silence put before every post: ox-tinyasr leaves out an utterance that is already under way at
	// the first sample when more audio follows it (TinyASR's own behaviour, with or without language identification).
	leadInSecs = 1.0
)

// transcribeServerOnly recognizes the converted WAV of secs seconds on the server, a long one in pieces cut at pauses:
// a piece that starts inside a sentence loses the start of it, so a cut at the clock would lose speech.
func transcribeServerOnly(ctx context.Context, wav string, secs float64, opts Options) (*Result, error) {
	if opts.Server == nil {
		return nil, NewModelError("stt: this speech pack needs the resident server, which is off (OX_SAY_STT_SERVER)")
	}
	if secs <= serverPieceSecs+minTailSecs {
		return postLedIn(ctx, wav, opts)
	}
	out := &Result{Words: []Word{}, DurationS: secs}
	var texts []string
	heard, mixed := false, false
	for from, to := 0.0, 0.0; from < secs; from = to {
		to = secs
		if secs-from > serverPieceSecs+minTailSecs {
			var err error
			if to, err = pauseBefore(ctx, wav, from+serverPieceSecs); err != nil {
				return nil, err
			}
		}
		piece, err := CutWAV(ctx, wav, from, to)
		if err != nil {
			return nil, err
		}
		res, err := postLedIn(ctx, piece, opts)
		_ = os.Remove(piece)
		if err != nil {
			return nil, err
		}
		if out.Engine == "" {
			out.Engine = res.Engine
		}
		// A piece with nothing said in it has no language and says nothing about the file's.
		if len(res.Segments) > 0 {
			if !heard {
				heard, out.Language = true, res.Language
			} else if res.Language == nil || out.Language == nil || *res.Language != *out.Language {
				mixed = true
			}
		}
		for _, s := range res.Segments {
			s.S, s.E = from+s.S, from+s.E
			out.Segments = append(out.Segments, s)
		}
		for _, w := range res.Words {
			w.S, w.E = from+w.S, from+w.E
			out.Words = append(out.Words, w)
		}
		if t := strings.TrimSpace(res.Text); t != "" {
			texts = append(texts, t)
		}
		out.ElapsedS += res.ElapsedS
	}
	if mixed {
		out.Language = nil
	}
	out.Text = strings.Join(texts, " ")
	return out, nil
}

// postLedIn posts wav behind leadInSecs of silence and answers in wav's own time.
func postLedIn(ctx context.Context, wav string, opts Options) (*Result, error) {
	clip, err := readClip(wav)
	if err != nil {
		return nil, err
	}
	led := pcm.Silence(clip.Rate, leadInSecs)
	led.S = append(led.S, clip.S...)
	tmp, err := os.CreateTemp("", "ox-say-stt-*.wav")
	if err != nil {
		return nil, fmt.Errorf("stt: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(led.Encode())
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("stt: %w", err)
	}
	res, err := postPiece(ctx, tmp.Name(), opts)
	if err != nil {
		return nil, err
	}
	own := func(t float64) float64 { return min(max(0, t-leadInSecs), clip.Seconds()) }
	for i, s := range res.Segments {
		res.Segments[i].S, res.Segments[i].E = own(s.S), own(s.E)
	}
	for i, w := range res.Words {
		res.Words[i].S, res.Words[i].E = own(w.S), own(w.E)
	}
	res.DurationS = clip.Seconds()
	return res, nil
}

// readClip is the converted WAV (or a piece of it) as samples.
func readClip(path string) (pcm.Clip, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return pcm.Clip{}, fmt.Errorf("stt: %w", err)
	}
	clip, err := pcm.Decode(b)
	if err != nil {
		return pcm.Clip{}, fmt.Errorf("stt: cannot read the audio: %w", err)
	}
	return clip, nil
}

// pauseBefore is the middle of the quietest stretch in the serverCutSecs before mark, on the millisecond grid CutWAV
// cuts on.
func pauseBefore(ctx context.Context, wav string, mark float64) (float64, error) {
	from := math.Round((mark-serverCutSecs)*1000) / 1000
	path, err := CutWAV(ctx, wav, from, mark)
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(path) }()
	clip, err := readClip(path)
	if err != nil {
		return 0, err
	}
	window := int(pauseSecs * float64(clip.Rate))
	at := float64(clip.QuietestWindow(window)+window/2) / float64(clip.Rate)
	return math.Round((from+at)*1000) / 1000, nil
}

// postPiece is one request to the server, tried once more when it gave no answer at all (a child that died).
func postPiece(ctx context.Context, wav string, opts Options) (*Result, error) {
	res, err := transcribeServer(ctx, wav, opts)
	var rejected *ServerRejection
	if err != nil && ctx.Err() == nil && !errors.As(err, &rejected) {
		res, err = transcribeServer(ctx, wav, opts)
	}
	if err != nil && ctx.Err() == nil {
		return nil, fmt.Errorf("stt: the speech pack server failed: %w", err)
	}
	return res, err
}
