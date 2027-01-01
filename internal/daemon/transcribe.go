package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/stt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TranscribeInput is the shared STT request of the HTTP route and the MCP
// transcribe tool.
type TranscribeInput struct {
	AudioPath string // absolute path (HTTP: the upload's temp file)
	Engine    string // parakeet (default) | whisper
	Language  string // whisper only; parakeet auto-detects
	Prompt    string // whisper only
	// NoBoost keeps the glossary out of the decoder for this call. Set where the text must follow the audio
	// literally: voice cloning's reference transcript.
	NoBoost bool
	// onSlot is stt.Options.OnSlot: boundedEnglish starts its deadline there.
	onSlot func(context.Context) context.Context
}

// Transcribe runs one stt.Transcribe with the daemon's config. On a
// discrete card the CLI device choice goes through the GPU lease the TTS
// supervisor holds for its child's whole lifetime, so a per-call ox-stt
// never takes GPU memory the engine is holding — including the
// Stopped-but-not-exited teardown window (issue #11). With unified memory
// no lease is passed and the CLI runs on the GPU unless OX_SAY_STT_GPU=off,
// at any length: auto's 5-minute cap (stt.autoGPUMaxAudio) bounds a lease
// hold, and without a lease nothing waits on it. Parakeet clips go to the
// resident server when it is enabled and fall back to the CLI on a server
// failure.
func (d *Daemon) Transcribe(ctx context.Context, in TranscribeInput) (*stt.Result, error) {
	// Counted from entry: /status reports it under busy.transcribing — the
	// MCP transcribe tool and voice_add's STT pass have no HTTP wrapper.
	d.transcribing.Add(1)
	defer d.transcribing.Add(-1)
	if pack := d.Cfg.Route().Pack; pack != nil && in.Engine != "whisper" {
		return d.transcribePack(ctx, *pack, in)
	}
	return d.transcribeMain(ctx, in)
}

// transcribePack recognizes the user's own language with the selected pack, and hands English speech the pack cannot
// recognize to the main recognizer. The pack's failure is the request's: there is no backup for its language.
func (d *Daemon) transcribePack(ctx context.Context, pack config.Recognizer, in TranscribeInput) (*stt.Result, error) {
	if err := packUnusable(pack); err != nil {
		return nil, err
	}
	res, err := stt.Transcribe(ctx, in.AudioPath, d.packOptions(pack))
	if err != nil {
		return nil, err
	}
	if res, err = d.englishInFile(ctx, pack, in, res); err != nil {
		return nil, err
	}
	d.noteAnswered(res.Engine)
	return res, nil
}

// transcribeEnglish is Parakeet's answer for the English speech a pack cannot recognize. It asks Parakeet by name: the
// route may have moved on to another recognizer since the dictation began, and the resident server may still hold it.
func (d *Daemon) transcribeEnglish(ctx context.Context, in TranscribeInput) (*stt.Result, error) {
	parakeet := d.Cfg.Parakeet()
	main, _ := d.Cfg.Recognizers()
	held := d.STTSup != nil && d.spawnedRecognizer().ID != "" && d.spawnedRecognizer().ID != parakeet.ID &&
		d.sessionsOn(d.STTSup) > 0
	return d.transcribeWith(ctx, in, parakeet, nil, main.ID == parakeet.ID && !held)
}

// transcribeMain is one transcription on the main recognizer (or whisper).
func (d *Daemon) transcribeMain(ctx context.Context, in TranscribeInput) (*stt.Result, error) {
	main, backup := d.Cfg.Recognizers()
	return d.transcribeWith(ctx, in, main, backup, true)
}

func (d *Daemon) transcribeWith(ctx context.Context, in TranscribeInput, main config.Recognizer, backup *config.Recognizer, server bool) (*stt.Result, error) {
	opts := stt.Options{
		Engine:       in.Engine,
		Language:     in.Language,
		Prompt:       in.Prompt,
		Bin:          main.Bin,
		Model:        main.Model,
		Recognizer:   main.ID,
		WhisperBin:   d.Cfg.STTBin,
		OnFallback:   d.noteFallback,
		WhisperModel: d.Cfg.STTWhisperModel,
		VADModel:     d.Cfg.STTVADModel,
		GPU:          d.Cfg.STTGPU,
		Timeout:      d.Cfg.STTTimeout,
		MaxAudio:     d.Cfg.STTMaxAudio,
		Log:          d.log,
		OnSlot:       in.onSlot,
	}
	if backup != nil {
		opts.Backup = &stt.Backup{Recognizer: backup.ID, Bin: backup.Bin, Model: backup.Model}
	}
	if !in.NoBoost {
		opts.Boost = d.sttBoost()
	}
	// Assign the lease only on a discrete card: opts.GPULease is an
	// interface, and leaving it nil is stt's "no arbitration".
	if !d.Cfg.UnifiedMemory() {
		opts.GPULease = d.gpu
	}
	if d.STTSup != nil && server {
		opts.Server = d.sttServer
		opts.OnServerError = func(err error) {
			d.log.Warn("stt server failed; retrying via CLI", slog.Any("error", err))
		}
	}
	res, err := stt.Transcribe(ctx, in.AudioPath, opts)
	if err == nil && res.Engine != "whisper" {
		d.noteAnswered(res.Engine)
	}
	return res, err
}

// transcribeFields are the multipart fields /v1/audio/transcriptions reads;
// anything else is ignored unread beyond its first 4 KB.
var transcribeFields = map[string]bool{"model": true, "language": true, "prompt": true, "response_format": true}

// receiveUpload reads the multipart body of an upload route: the "file" part is
// streamed to a temp file under the size cap, the other parts named in allowed
// are returned as fields. It extends the connection's read deadline (the
// server's 30 s covers a whole body; a large upload from slow storage needs
// longer, and the size cap still bounds it).
//
// On a refusal it has already answered the request, removed any temp file and
// returns a non-nil err; the caller just returns. On success the caller must
// call cleanup (idempotent, never nil) once it is done with path, success or
// failure.
func (d *Daemon) receiveUpload(w http.ResponseWriter, r *http.Request, allowed map[string]bool) (path string, fields map[string]string, cleanup func(), err error) {
	maxUp := d.Cfg.STTMaxUploadMB << 20
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(d.Cfg.STTTimeout)); err != nil {
		d.log.Warn("upload: cannot extend the read deadline; large uploads hit the server read timeout", slog.Any("error", err))
	}
	refuse := func(status int, msg string) (string, map[string]string, func(), error) {
		writeErr(w, status, msg)
		return "", nil, func() {}, errors.New(msg)
	}
	if stt.QueueFull(0) {
		return refuse(http.StatusServiceUnavailable, stt.ErrBusy.Error())
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUp+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		return refuse(http.StatusBadRequest, "expected a multipart/form-data body")
	}
	var tmp string
	cleanup = func() {
		if tmp != "" {
			_ = os.Remove(tmp)
			tmp = ""
		}
	}
	refuseAndClean := func(status int, msg string) (string, map[string]string, func(), error) {
		cleanup()
		return refuse(status, msg)
	}
	fields = map[string]string{}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var mbErr *http.MaxBytesError
			if errors.As(err, &mbErr) {
				return refuseAndClean(http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d MB", d.Cfg.STTMaxUploadMB))
			}
			return refuseAndClean(http.StatusBadRequest, "invalid multipart body")
		}
		if part.FormName() == "file" {
			if tmp != "" {
				return refuseAndClean(http.StatusBadRequest, "multiple file parts")
			}
			f, err := os.CreateTemp("", "ox-say-upload-*")
			if err != nil {
				return refuseAndClean(http.StatusInternalServerError, err.Error())
			}
			n, err := io.Copy(f, io.LimitReader(part, maxUp+1))
			_ = f.Close()
			tmp = f.Name()
			var mbErr *http.MaxBytesError
			if n > maxUp || errors.As(err, &mbErr) {
				return refuseAndClean(http.StatusRequestEntityTooLarge, fmt.Sprintf("upload exceeds %d MB", d.Cfg.STTMaxUploadMB))
			}
			if err != nil {
				return refuseAndClean(http.StatusBadRequest, fmt.Sprintf("upload failed: %v", err))
			}
			continue
		}
		v, err := io.ReadAll(io.LimitReader(part, 4<<10+1))
		if err != nil {
			return refuseAndClean(http.StatusBadRequest, "invalid multipart body")
		}
		if allowed[part.FormName()] {
			if len(v) > 4<<10 {
				return refuseAndClean(http.StatusBadRequest, fmt.Sprintf("field %q exceeds 4 KB", part.FormName()))
			}
			fields[part.FormName()] = string(v)
		}
	}
	if tmp == "" {
		return refuse(http.StatusBadRequest, `"file" is required`)
	}
	return tmp, fields, cleanup, nil
}

// engineFor maps the OpenAI "model" field to an stt engine.
func engineFor(model string) (string, error) {
	switch model {
	case "", "parakeet":
		return "parakeet", nil
	case "whisper", "whisper-1":
		return "whisper", nil
	}
	return "", fmt.Errorf("unsupported model %q (want parakeet|whisper)", model)
}

// handleTranscribe is OpenAI-compatible /v1/audio/transcriptions. The
// multipart body is streamed: the "file" part goes to a temp file under the
// size cap and is removed when the request ends, success or failure.
func (d *Daemon) handleTranscribe(w http.ResponseWriter, r *http.Request) {
	tmp, fields, cleanup, err := d.receiveUpload(w, r, transcribeFields)
	if err != nil {
		return
	}
	defer cleanup()

	eng, err := engineFor(fields["model"])
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	format := fields["response_format"]
	switch format {
	case "", "json", "text", "verbose_json", "srt", "vtt", "ox_json":
	default:
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported response_format %q (want json|text|verbose_json|srt|vtt|ox_json)", format))
		return
	}
	if format == "" {
		format = "json"
	}

	res, err := d.Transcribe(r.Context(), TranscribeInput{
		AudioPath: tmp,
		Engine:    eng,
		Language:  fields["language"],
		Prompt:    fields["prompt"],
	})
	if err != nil {
		writeErr(w, transcribeStatus(err), err.Error())
		return
	}
	d.correctResult(res, "transcriptions")
	writeTranscription(w, res, format)
}

// writeTranscription answers a finished transcription in one of the formats
// handleTranscribe accepts; the transcripts route serves its stored result
// through the same writers.
func writeTranscription(w http.ResponseWriter, res *stt.Result, format string) {
	switch format {
	case "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, res.Text)
	case "srt", "vtt":
		// A result with text but no timed segments renders as an empty
		// file; say so instead of answering one.
		if len(res.Segments) == 0 && res.Text != "" {
			writeErr(w, http.StatusUnprocessableEntity, "the transcription has text but no timed segments to render as "+format)
			return
		}
		if format == "srt" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, toSRT(res.Segments))
		} else {
			w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
			_, _ = io.WriteString(w, toVTT(res.Segments))
		}
	case "verbose_json":
		writeJSON(w, http.StatusOK, toOpenAIVerbose(res))
	case "ox_json":
		// ox-say extension: ox-stt's own JSON (words as w/s/e/p, times in seconds)
		writeJSON(w, http.StatusOK, res)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"text": res.Text})
	}
}

// transcribeStatus maps an stt error to an HTTP status.
func transcribeStatus(err error) int {
	var iErr *stt.InputError
	var tErr *stt.TimeoutError
	var mErr *stt.ModelError
	switch {
	case errors.As(err, &iErr):
		return http.StatusBadRequest
	case errors.As(err, &tErr):
		return http.StatusGatewayTimeout
	case errors.As(err, &mErr), errors.Is(err, stt.ErrBusy):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// openAIVerbose is OpenAI's verbose_json transcription shape, which OpenAI
// clients parse; words are always included. Fields the engines do not produce
// (tokens, compression_ratio, no_speech_prob) carry neutral values;
// avg_logprob is the mean log probability of the segment's words. language is
// the engine's code ("" for parakeet), not OpenAI's full name.
type openAIVerbose struct {
	Task     string          `json:"task"`
	Language string          `json:"language"`
	Duration float64         `json:"duration"`
	Text     string          `json:"text"`
	Segments []openAISegment `json:"segments"`
	Words    []openAIWord    `json:"words"`
}

type openAISegment struct {
	ID               int     `json:"id"`
	Seek             int     `json:"seek"`
	Start            float64 `json:"start"`
	End              float64 `json:"end"`
	Text             string  `json:"text"`
	Tokens           []int   `json:"tokens"`
	Temperature      float64 `json:"temperature"`
	AvgLogprob       float64 `json:"avg_logprob"`
	CompressionRatio float64 `json:"compression_ratio"`
	NoSpeechProb     float64 `json:"no_speech_prob"`
}

type openAIWord struct {
	Word  string  `json:"word"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

func toOpenAIVerbose(res *stt.Result) openAIVerbose {
	v := openAIVerbose{
		Task:     "transcribe",
		Duration: res.DurationS,
		Text:     res.Text,
		Segments: make([]openAISegment, 0, len(res.Segments)),
		Words:    make([]openAIWord, 0, len(res.Words)),
	}
	if res.Language != nil {
		v.Language = *res.Language
	}
	for i, s := range res.Segments {
		v.Segments = append(v.Segments, openAISegment{
			ID: i, Start: s.S, End: s.E, Text: s.Text,
			Tokens: []int{}, AvgLogprob: avgLogprob(res.Words, s.S, s.E),
		})
	}
	for _, w := range res.Words {
		v.Words = append(v.Words, openAIWord{Word: w.W, Start: w.S, End: w.E})
	}
	return v
}

// avgLogprob is the mean ln(p) of the words that start inside [s, e).
func avgLogprob(words []stt.Word, s, e float64) float64 {
	sum, n := 0.0, 0
	for _, w := range words {
		if w.S >= s && w.S < e && w.P > 0 {
			sum += math.Log(w.P)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// srtStamp renders seconds as HH:MM:SS,mmm.
func srtStamp(t float64) string {
	ms := int64(math.Round(t * 1000))
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d,%03d",
		ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// vttStamp renders seconds as HH:MM:SS.mmm.
func vttStamp(t float64) string {
	ms := int64(math.Round(t * 1000))
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d.%03d",
		ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

func toSRT(segs []stt.Segment) string {
	var b strings.Builder
	for i, s := range segs {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, srtStamp(s.S), srtStamp(s.E), s.Text)
	}
	return b.String()
}

func toVTT(segs []stt.Segment) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, s := range segs {
		fmt.Fprintf(&b, "%s --> %s\n%s\n\n", vttStamp(s.S), vttStamp(s.E), s.Text)
	}
	return b.String()
}

type transcribeToolIn struct {
	AudioPath string `json:"audio_path" jsonschema:"Absolute path to the audio file (any format ffmpeg reads; converted to 16 kHz mono WAV)"`
	Engine    string `json:"engine,omitempty" jsonschema:"parakeet (default) | whisper"`
	Language  string `json:"language,omitempty" jsonschema:"Language hint for whisper (e.g. en, ru); parakeet auto-detects and ignores this"`
	Prompt    string `json:"prompt,omitempty" jsonschema:"Initial prompt for whisper; ignored by parakeet"`
	Words     bool   `json:"words,omitempty" jsonschema:"Include per-word timings in the result"`
	OutPath   string `json:"out_path,omitempty" jsonschema:"Absolute .json path for the full result; parent must exist; an existing file is refused"`
}

type transcribeToolOut struct {
	Text      string     `json:"text"`
	Language  *string    `json:"language,omitempty"`
	DurationS float64    `json:"duration_s"`
	ElapsedS  float64    `json:"elapsed_s"`
	Engine    string     `json:"engine"`
	Path      string     `json:"path,omitempty"`
	Words     []stt.Word `json:"words,omitempty"`
}

func (d *Daemon) toolTranscribe(ctx context.Context, _ *mcp.CallToolRequest, in transcribeToolIn) (*mcp.CallToolResult, transcribeToolOut, error) {
	defer d.beginInteractive()()
	if in.AudioPath == "" {
		return nil, transcribeToolOut{}, fmt.Errorf("audio_path is required")
	}
	if in.OutPath != "" {
		if err := validateOutPath(in.OutPath, []string{".json"}, false); err != nil {
			return nil, transcribeToolOut{}, err
		}
	}
	res, err := d.Transcribe(ctx, TranscribeInput{
		AudioPath: in.AudioPath,
		Engine:    in.Engine,
		Language:  in.Language,
		Prompt:    in.Prompt,
	})
	if err != nil {
		return nil, transcribeToolOut{}, err
	}
	d.correctResult(res, "mcp_transcribe")
	if in.OutPath != "" {
		raw, err := json.Marshal(res)
		if err != nil {
			return nil, transcribeToolOut{}, err
		}
		if err := writeFile(in.OutPath, raw, false); err != nil {
			// the transcription itself succeeded: do not lose it
			return nil, transcribeToolOut{}, fmt.Errorf("transcript not saved to %s (%v); text: %s", in.OutPath, err, res.Text)
		}
	}
	out := transcribeToolOut{
		Text:      res.Text,
		Language:  res.Language,
		DurationS: res.DurationS,
		ElapsedS:  res.ElapsedS,
		Engine:    res.Engine,
		Path:      in.OutPath,
	}
	if in.Words {
		out.Words = res.Words
	}
	return nil, out, nil
}
