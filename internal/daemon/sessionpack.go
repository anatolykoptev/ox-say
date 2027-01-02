package daemon

// A dictation on a language pack. The daemon keeps the session's audio and, at finish, has Parakeet recognize what the
// pack cannot: the speech it wrote nothing for, and its English when the pack has none. Those segments are hidden while
// the dictation runs.

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/pcm"
	"github.com/anatolykoptev/ox-say/internal/stt"
)

// sessionKeepSamples bounds the audio kept per dictation: 10 minutes at 16 kHz, 19 MB as PCM16.
var sessionKeepSamples = 10 * 60 * 16000

// sttSession is what the daemon keeps of one open dictation.
type sttSession struct {
	sup *engine.Supervisor // the server holding it
	rec config.Recognizer  // the pack it runs on; zero on the main server

	mu    sync.Mutex
	audio []int16 // mono 16 kHz
	over  bool    // the audio passed the bound and was dropped
	heard []stt.Segment
}

// stitches reports that the session may have speech that is Parakeet's to recognize.
func (s *sttSession) stitches() bool { return s.rec.Pack != "" }

func (d *Daemon) openSTTSession(id string, s *sttSession) {
	d.sessMu.Lock()
	d.sessSeen[id] = time.Now()
	d.sessInfo[id] = s
	d.sessMu.Unlock()
}

// session is what the daemon knows of id; an unknown one belongs to the main server.
func (d *Daemon) session(id string) *sttSession {
	d.sessMu.Lock()
	defer d.sessMu.Unlock()
	if s := d.sessInfo[id]; s != nil {
		return s
	}
	return &sttSession{sup: d.STTSup}
}

// sessionsOn counts the open sessions held by sup's server.
func (d *Daemon) sessionsOn(sup *engine.Supervisor) int {
	d.sessMu.Lock()
	defer d.sessMu.Unlock()
	d.reapSessionsLocked()
	n := 0
	for id := range d.sessSeen {
		held := d.STTSup
		if s := d.sessInfo[id]; s != nil {
			held = s.sup
		}
		if held == sup {
			n++
		}
	}
	return n
}

// packSessions counts the open sessions on pack.
func (d *Daemon) packSessions(pack string) int {
	d.sessMu.Lock()
	defer d.sessMu.Unlock()
	d.reapSessionsLocked()
	n := 0
	for _, s := range d.sessInfo {
		if s.rec.Pack == pack {
			n++
		}
	}
	return n
}

// keep records a chunk the server accepted and its answer, and returns the answer without the segments that are
// Parakeet's and their words.
func (s *sttSession) keep(chunk, answer []byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.over {
		if len(s.audio)+len(chunk)/4 > sessionKeepSamples {
			s.over, s.audio = true, nil
		} else {
			for i := 0; i+4 <= len(chunk); i += 4 {
				v := float64(math.Float32frombits(binary.LittleEndian.Uint32(chunk[i:])))
				if math.IsNaN(v) {
					v = 0
				}
				v = max(-1, min(1, v))
				s.audio = append(s.audio, int16(math.Round(v*math.MaxInt16)))
			}
		}
	}
	return s.take(answer)
}

// take records the answer's segments and returns it without Parakeet's ones. The caller holds mu.
func (s *sttSession) take(answer []byte) []byte {
	var top map[string]json.RawMessage
	var segs []json.RawMessage
	if json.Unmarshal(answer, &top) != nil || json.Unmarshal(top["segments"], &segs) != nil {
		return answer
	}
	var english []stt.Segment
	kept := []json.RawMessage{}
	for _, raw := range segs {
		var seg stt.Segment
		if err := json.Unmarshal(raw, &seg); err != nil {
			return answer
		}
		s.heard = append(s.heard, seg)
		switch {
		case parakeets(seg, s.rec.English):
			english = append(english, seg)
		default:
			kept = append(kept, raw)
		}
	}
	if len(english) == 0 {
		return answer
	}
	top["segments"], _ = json.Marshal(kept)
	var words []json.RawMessage
	if json.Unmarshal(top["words"], &words) == nil {
		own := []json.RawMessage{}
		for _, raw := range words {
			var w struct {
				S float64 `json:"s"`
				E float64 `json:"e"`
			}
			if json.Unmarshal(raw, &w) != nil {
				continue
			}
			mid := (w.S + w.E) / 2
			inEnglish := false
			for _, e := range english {
				inEnglish = inEnglish || (mid >= e.S && mid <= e.E)
			}
			if !inEnglish {
				own = append(own, raw)
			}
		}
		top["words"], _ = json.Marshal(own)
	}
	b, err := json.Marshal(top)
	if err != nil {
		return answer
	}
	return b
}

// stitch is the finish answer of a dictation on a pack, and the engine it names. It stays as the server answered it
// unless spliceEnglish has Parakeet's text for a part of it. Where the server answered with its re-decode of the
// whole recording, that text is the one filled in (redecoded); it keeps the pieces' segments otherwise, and also when
// a piece was written in English the pack cannot recognize, or when the re-decode came without word times, which an
// older ox-tinyasr does not send and without which nothing can be placed in its text.
func (d *Daemon) stitch(ctx context.Context, s *sttSession, answer []byte) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.take(answer)
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		return nil, "", fmt.Errorf("the pack server's answer: %w", err)
	}
	var re struct {
		Redecoded bool       `json:"redecoded"`
		Text      string     `json:"text"`
		Words     []stt.Word `json:"redecoded_words"`
	}
	_ = json.Unmarshal(out, &re)
	if top["redecoded_words"] != nil { // the daemon's to read, not the client's
		delete(top, "redecoded_words")
		b, err := json.Marshal(top)
		if err != nil {
			return nil, "", err
		}
		out = b
	}
	whole := &stt.Result{Engine: s.rec.ID, Segments: s.heard}
	_ = json.Unmarshal(top["language"], &whole.Language)
	inEnglish := func(seg stt.Segment) bool { return spoken(seg) && parakeets(seg, s.rec.English) }
	if re.Redecoded && len(re.Words) > 0 && !slices.ContainsFunc(s.heard, inEnglish) {
		whole = redecoded(s.rec.ID, re.Text, re.Words, s.heard)
	}
	english := d.boundedEnglish(ctx)
	res, err := spliceEnglish(whole, s.rec.English, func(from, to float64) (*stt.Result, error) {
		if s.over {
			return nil, uploadError("the dictation is too long to recognize all of its speech; transcribe the recording as a file")
		}
		audio := s.audio
		if to != 0 {
			audio = audioSlice(audio, from, to)
		}
		if len(audio) == 0 {
			return nil, uploadError("the dictation's audio does not reach the speech the pack could not recognize")
		}
		return englishText(english, audio)
	}, d.noteUnheard, d.noteUnanswered(ctx))
	// A finish the client gave up on fails, so the app uploads the recording: no answer without its English.
	if err = cmp.Or(ctx.Err(), err); err != nil {
		return nil, "", err
	}
	if res == nil {
		return out, s.rec.ID, nil
	}
	top["text"], _ = json.Marshal(res.Text)
	delete(top, "language")
	if res.Language != nil {
		top["language"], _ = json.Marshal(*res.Language)
	}
	delete(top, "redecoded") // the server's whole re-decode was in the pack's language
	b, err := json.Marshal(top)
	return b, res.Engine, err
}

// audioSlice is the audio between two times in seconds.
func audioSlice(audio []int16, from, to float64) []int16 {
	at := func(sec float64) int { return max(0, min(len(audio), int(sec*16000))) }
	a, b := at(from), at(to)
	return audio[a:max(a, b)]
}

// englishText recognizes a stretch of a dictation's audio with Parakeet.
func englishText(english func(TranscribeInput, float64) (*stt.Result, error), audio []int16) (*stt.Result, error) {
	f, err := os.CreateTemp("", "ox-say-english-*.wav")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(pcm.Clip{Rate: 16000, S: audio}.Encode())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return english(TranscribeInput{AudioPath: f.Name()}, float64(len(audio))/16000)
}
