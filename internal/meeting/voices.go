package meeting

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/anatolykoptev/ox-say/internal/stt"
)

// minDiarWords: a far side that said fewer words has nothing to tell apart.
const minDiarWords = 20

// voiceResult is the diarizer's contribution to one transcription.
type voiceResult struct {
	of     map[[2]float64]string // word (start, end) -> "them:<n>"
	mode   string
	voices int
	warn   string // WarnNoDiarization or WarnDiarUnavailable, "" when voices were told apart or none were looked for
	reason string // Manifest.DiarReason
}

// voices tells the far side's speakers apart. It never fails the meeting: a Mac that cannot run the diarizer
// (Deps.DiarizeReady) leaves one far-side label and WarnDiarUnavailable; a diarizer that breaks leaves it and
// WarnNoDiarization; both carry a reason code. Only a daemon shutdown (ctx) is an error, so the meeting resumes.
// The embeddings in ox-diar's answer are used here and dropped: nothing of them reaches the meeting directory
// outside work/, where the daemon wrote them for the length of the call.
func (r *Runner) voices(ctx context.Context, dir string, words []stt.Word, sl *stageLog) (voiceResult, error) {
	if r.Diarize == nil || len(words) < minDiarWords {
		reason := "too_few_words"
		if r.Diarize == nil {
			reason = "no_engine"
		}
		sl.skip(stageDiarize, reason)
		sl.skip(stageVoices, reason)
		return voiceResult{}, nil
	}
	if r.DiarizeReady != nil {
		if code := r.DiarizeReady(); code != "" {
			r.Log.Info("meeting: diarization unavailable", slog.String("reason", code))
			sl.skip(stageDiarize, code)
			sl.skip(stageVoices, code)
			return voiceResult{warn: WarnDiarUnavailable, reason: code}, nil
		}
	}
	done := sl.begin(stageDiarize)
	if err := r.waitBefore(ctx, sl); err != nil {
		done(stageFailed, errClass(err))
		return voiceResult{}, err
	}
	raw, err := r.Diarize(ctx, filepath.Join(dir, ThemPCM))
	// The daemon wrote the answer, voiceprints included, into work/ for this call: it goes the moment it has been
	// read, on every way out (a failure, a shutdown, a run that a later Finish supersedes), not with the work dir.
	defer r.dropVoiceprints(dir)
	if ctx.Err() != nil {
		done(stageFailed, errClass(ctx.Err()))
		return voiceResult{}, ctx.Err()
	}
	var unavailable *DiarUnavailableError
	if errors.As(err, &unavailable) {
		r.Log.Info("meeting: diarization unavailable", slog.String("reason", unavailable.Reason), slog.String("error_class", errClass(err)))
		done(stageSkipped, unavailable.Reason)
		sl.skip(stageVoices, unavailable.Reason)
		return voiceResult{warn: WarnDiarUnavailable, reason: unavailable.Reason}, nil
	}
	reason := DiarEngineError
	var d *Diarization
	if err == nil {
		if d, err = ParseDiarization(raw); err != nil {
			reason = DiarBadOutput
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		reason = DiarTimeout
	}
	if err != nil {
		r.Log.Warn("meeting: diarization failed", slog.String("reason", reason), slog.String("error_class", errClass(err)))
		done(stageFailed, reason)
		sl.skip(stageVoices, reason)
		return voiceResult{warn: WarnNoDiarization, reason: reason}, nil
	}
	done(stageOK, "")
	done = sl.begin(stageVoices)
	if err := dropVoiceState(dir); err != nil {
		done(stageFailed, errClass(err))
		return voiceResult{}, err
	}
	splitSkipped := timingFlag(d.Timing, "split_skipped")
	cpuFallback := timingFlag(d.Timing, "cpu_fallback")
	if splitSkipped || cpuFallback {
		r.Log.Warn("meeting: diarization degraded", slog.Bool("split_skipped", splitSkipped), slog.Bool("cpu_fallback", cpuFallback))
	}
	plan := Decide(d)
	res := voiceResult{mode: plan.Mode, voices: plan.Voices}
	if plan.Mode == "" {
		done(stageSkipped, "one_voice")
		return res, nil
	}
	res.of = map[[2]float64]string{}
	for i, v := range AssignVoices(words, d, plan) {
		res.of[[2]float64{words[i].S, words[i].E}] = v
	}
	done(stageOK, "", slog.Int("voices", plan.Voices))
	return res, nil
}

// timingFlag reads one of ox-diar's timing_s flags: the engine writes the integer 1 for a set flag, which
// arrives from JSON as float64, but the key may also arrive as a bool. A missing key or any other type is false.
func timingFlag(m map[string]any, key string) bool {
	switch v := m[key].(type) {
	case float64:
		return v != 0
	case bool:
		return v
	}
	return false
}

// dropVoiceState forgets what the user decided about the voices of an earlier diarization: a new one numbers
// the voices again, so "them:2" no longer means the same person. The name of the single far-side label stays.
// An unreadable speakers.json is removed: its ids cannot be trusted either.
func dropVoiceState(dir string) error {
	st, err := LoadSpeakers(dir)
	if err != nil {
		if rerr := os.Remove(filepath.Join(dir, SpeakersJSON)); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return rerr
		}
		return nil
	}
	keep := SpeakerState{}
	if n := st.Names[SpeakerThem]; n != "" {
		keep.Names = map[string]string{SpeakerThem: n}
	}
	return SaveSpeakers(dir, keep)
}

// dropVoiceprints removes the diarizer's answer file from work/. A file that is already gone is the usual case.
func (r *Runner) dropVoiceprints(dir string) {
	if err := os.Remove(filepath.Join(dir, WorkDir, DiarizationJSON)); err != nil && !errors.Is(err, os.ErrNotExist) {
		r.Log.Warn("meeting: cannot remove the diarizer's answer", slog.Any("error", err))
	}
}
