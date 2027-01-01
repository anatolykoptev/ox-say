// Package stt transcribes audio with the ox-stt engine: input of any format
// is converted to a 16 kHz mono PCM16 WAV with ffmpeg, then decoded either
// by the resident `ox-stt --serve` process (the default for parakeet clips
// up to serverMaxAudio — the model is loaded once, so a warm call is far
// faster than a cold CLI start) or by a per-call ox-stt child. One
// transcription runs at a time per process. On a discrete card the
// resident server runs on the CPU (-ng) and per-call CLI runs arbitrate the
// GPU with the TTS engine through Options.GPULease (issue #11); with
// unified memory (Apple Silicon) the daemon passes no lease and both run on
// the GPU.
package stt

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/oneshot"
)

// warnedUnboosted is the logger the usage-error retry (an ox-stt without the boost flags) was last reported to:
// reported once per logger, so a daemon says it once and a test with its own logger hears it again.
var warnedUnboosted atomic.Pointer[slog.Logger]

// InputError marks a failure caused by caller input — a relative path, an
// unreadable file, a clip ffmpeg cannot decode. The HTTP layer maps it to
// 400; everything else is a 500.
type InputError struct{ msg string }

func (e *InputError) Error() string { return e.msg }

// EngineError is an ox-stt run failure (nonzero exit): the input was
// decodable but the engine failed. Mapped to 500 by the HTTP layer.
type EngineError struct{ msg string }

func (e *EngineError) Error() string { return e.msg }

// Word is one timed token from the engine's "words" array.
type Word struct {
	W string  `json:"w"`
	S float64 `json:"s"`
	E float64 `json:"e"`
	P float64 `json:"p"`
}

// Segment is one timed span from the engine's "segments" array.
type Segment struct {
	S    float64 `json:"s"`
	E    float64 `json:"e"`
	Text string  `json:"text"`
	// Language is what a language pack heard in the segment; other recognizers report none.
	Language string `json:"language,omitempty"`
}

// Result is ox-stt's JSON output, times in seconds.
type Result struct {
	Engine    string    `json:"engine"`
	Language  *string   `json:"language"` // string or null (parakeet reports none)
	DurationS float64   `json:"duration_s"`
	ElapsedS  float64   `json:"elapsed_s"`
	Text      string    `json:"text"`
	Segments  []Segment `json:"segments"`
	Words     []Word    `json:"words"`
}

// GPULease is the daemon's single-token GPU mutex, shared between the TTS
// engine child and per-call ox-stt CLI runs (issue #11). A run that goes
// without -ng must hold it for the whole run; on a discrete card the
// resident server is CPU-only and never touches it, and on unified memory
// no lease is wired at all. Implemented by *engine.GPULease. A
// transcription only ever tries the lease, never waits for it: a run that
// waited would hold its place in the queue (or the lease itself) while
// doing no work. The owner tag lets the supervisor's Status name who a
// parked engine start is waiting on.
type GPULease interface {
	// TryAs takes the lease only if free, tagging the holder with owner.
	TryAs(owner string) bool
	// Release returns the token — exactly once per acquisition.
	Release()
}

// Options controls one Transcribe call. The daemon fills the Bin/Model/GPU
// fields from config; GPULease carries the shared GPU lease the TTS
// engine also holds while its child lives.
type Options struct {
	Engine   string // "parakeet" (default) | "whisper"
	Language string // whisper only; parakeet auto-detects
	Prompt   string // whisper only

	Bin        string // binary of the default recognizer (ox-stt, or ox-gigaam)
	Model      string // model of the default recognizer
	Recognizer string // what Bin and Model are, the --engine value: "" → "parakeet" | "gigaam" | "tinyasr"
	// RecognizerArgs is what that engine's per-call run takes besides the model (a language pack's -l and --lid).
	RecognizerArgs []string
	Backup         *Backup       // answers when the default recognizer cannot; nil → none
	WhisperBin     string        // whisper's ox-stt; empty → Bin
	WhisperModel   string        // whisper model
	VADModel       string        // silero VAD model for ox-gigaam's one-shot speech check; absent → no check
	GPU            string        // config.STTGPUAuto (default) | STTGPUOn | STTGPUOff
	GPULease       GPULease      // nil → no arbitration (auto/on behave as if the GPU were free)
	Timeout        time.Duration // fixed allowance: bounds the conversion alone and seeds the engine's base + k×duration budget; 0 → DefaultTimeout
	MaxAudio       time.Duration // audio past this is not decoded; 0 → DefaultMaxAudio
	MaxQueue       int           // callers allowed to wait; 0 → DefaultMaxQueue

	// OnSlot, when non-nil, is called once the call holds the recognition slot and returns the context the recognition
	// then runs under, so a deadline of the caller's does not count the wait for the slot. nil → ctx.
	OnSlot func(ctx context.Context) context.Context

	// Boost is the glossary term list pushed into the decoder for this one request (parakeet only; see Boost).
	// The zero value decodes without boosting.
	Boost Boost

	// OnFallback hears why the backup answered instead of the default recognizer (a Fallback* cause); nil → ignore.
	OnFallback func(cause string, err error)

	// Log receives the engine/daemon version-skew warning (the unboosted retry); nil → slog.Default().
	Log *slog.Logger

	// Server, when non-nil, acquires the resident ox-stt server: it returns
	// its base URL plus a release func the caller runs once the response
	// body is read. A nil Server means CLI only. The daemon wires it to the
	// STT supervisor's Acquire+EnsureReady.
	Server func(ctx context.Context) (baseURL string, release func(), err error)
	// ServerOnly never falls back to the CLI (see serveronly.go).
	ServerOnly bool
	// OnServerError is called with the error that sent a request back to
	// the CLI path; nil → ignore.
	OnServerError func(error)
}

// Backup is the recognizer behind the default one.
type Backup struct{ Recognizer, Bin, Model string }

// Why the backup answered.
const (
	FallbackModelMissing  = "model_missing"
	FallbackEngineMissing = "engine_missing"
	FallbackEngineStart   = "engine_start_failed" // reported by the daemon, whose server it is
	FallbackDecodeFailed  = "decode_failed"
)

// Unusable says why a recognizer cannot run at all: a FallbackModelMissing or FallbackEngineMissing cause, or "".
func Unusable(bin, model string) (string, error) {
	if _, err := os.Stat(model); err != nil {
		return FallbackModelMissing, err
	}
	if _, err := exec.LookPath(bin); err != nil {
		return FallbackEngineMissing, err
	}
	return "", nil
}

// Defaults and bounds.
const (
	DefaultTimeout  = 10 * time.Minute
	DefaultMaxAudio = 4 * time.Hour
	DefaultMaxQueue = 8
	stderrTail      = 4 << 10
	usageExit       = 2 // ox-stt exits 2 on an argument it does not know
)

// sttK is the decode budget's per-second rate: seconds of engine time
// allowed per second of audio, by engine and device. Both engines scale
// linearly — fixed start + per-second slope, measured with `ox-stt -ng`
// on this Mac at v0.1.5 (issue #16):
//
//	parakeet   70 s → 11.6 s, 630 s → 68.0 s   (≈4.5 s fixed + 0.10 s/s)
//	whisper    70 s → 111.2 s, 630 s → 487.0 s (≈64 s fixed + 0.67 s/s)
//
// The rates carry a ≈4.5–5× safety factor over those slopes; the fixed
// part (model load, spawn) is covered by base. The GPU cells reuse the
// CPU rate: the GPU is strictly faster, so the budget stays
// conservative there.
var sttK = map[string]map[bool]float64{
	"parakeet": {false: 0.5, true: 0.5},
	"whisper":  {false: 3.0, true: 3.0},
}

// serverMaxAudio caps the clips routed to the resident server: a cancelled
// server decode is not killed the way a CLI child is, so long files stay on
// the CLI. Tests shrink it.
var serverMaxAudio = 300 * time.Second

// autoGPUMaxAudio caps the decoded length for which OX_SAY_STT_GPU=auto may
// take the GPU lease. A run that holds the card parks a speak's engine
// start for the whole transcription — past the MCP tool's timeout once the
// audio is long — and the operator wants the GPU idle anyway, because the
// Mac's display lags under load. So auto never holds the card longer than
// a speak may reasonably be asked to wait: longer audio runs with -ng and
// never touches the lease. `on` lifts the cap but still only takes a free
// lease.
const autoGPUMaxAudio = 5 * time.Minute

// serverHTTP has no Timeout: the caller's ctx carries the deadline.
var serverHTTP = &http.Client{}

// ErrBusy means the queue of waiting transcriptions is full.
var ErrBusy = errors.New("stt: busy, too many transcriptions queued")

// ModelError means the model file is missing; the daemon is not set up.
type ModelError struct{ msg string }

func (e *ModelError) Error() string { return e.msg }

// NewModelError is a ModelError for a caller that knows why a recognizer's files are not usable.
func NewModelError(msg string) *ModelError { return &ModelError{msg} }

// TimeoutError means the transcription hit a phase budget — the
// conversion's base allowance or the engine's scaled deadline; After
// names the one that fired.
type TimeoutError struct{ After time.Duration }

func (e *TimeoutError) Error() string { return fmt.Sprintf("stt: timed out after %s", e.After) }

// sttTimeout is the engine-run budget for one clip: the fixed base
// (Options.Timeout, from OX_SAY_STT_TIMEOUT_SECS) plus sttK seconds per
// second of audio. A flat cap cannot fit both a 10 s clip and a 4 h
// file — the old 600 s covered only ~3.2 h of parakeet-CPU audio
// (issue #16). engine is validated before this is called.
func sttTimeout(engine string, gpu bool, secs float64, base time.Duration) time.Duration {
	if base <= 0 {
		base = DefaultTimeout
	}
	return base + time.Duration(sttK[engine][gpu]*secs*float64(time.Second))
}

// WorstTimeout bounds one transcription at the longest allowed clip on
// the slowest engine/device: the conversion's base plus the engine's
// scaled budget, both burned in full. The daemon sizes the transcribe
// tool's MCP timeout on it.
func WorstTimeout(maxAudio, base time.Duration) time.Duration {
	if maxAudio <= 0 {
		maxAudio = DefaultMaxAudio
	}
	if base <= 0 {
		base = DefaultTimeout
	}
	var worst time.Duration
	for engine, dev := range sttK {
		for gpu := range dev {
			if d := sttTimeout(engine, gpu, maxAudio.Seconds(), base); d > worst {
				worst = d
			}
		}
	}
	return base + worst
}

// sem serializes transcriptions: a second ox-stt would contend for GPU
// memory with the one already running (and with the TTS child). waiting
// counts callers queued for it, so a burst cannot pile up uploads on disk.
var (
	sem     = make(chan struct{}, 1)
	waiting atomic.Int32
)

// ffmpeg is a variable so tests can point it at a missing binary.
var ffmpeg = "ffmpeg"

// Transcribe converts audioPath (absolute) to a 16 kHz mono PCM16 WAV and
// runs ox-stt on it under ctx — a cancelled context kills the engine child.
func Transcribe(ctx context.Context, audioPath string, opts Options) (*Result, error) {
	if !filepath.IsAbs(audioPath) {
		return nil, &InputError{fmt.Sprintf("stt: audio path %q is not absolute", audioPath)}
	}
	if _, err := os.Stat(audioPath); err != nil {
		return nil, &InputError{fmt.Sprintf("stt: audio: %v", err)}
	}
	engine := opts.Engine
	if engine == "" {
		engine = "parakeet"
	}
	if engine != "parakeet" && engine != "whisper" {
		return nil, &InputError{fmt.Sprintf("stt: unsupported engine %q (want parakeet|whisper)", engine)}
	}
	// The request's "parakeet" is the default recognizer, whichever model that is (opts.Recognizer).
	rec, bin, model := cmp.Or(opts.Recognizer, "parakeet"), opts.Bin, opts.Model
	backup := opts.Backup
	if engine == "whisper" {
		rec, bin, model, backup = "whisper", cmp.Or(opts.WhisperBin, opts.Bin), opts.WhisperModel, nil
	}
	if backup != nil {
		if c, _ := Unusable(backup.Bin, backup.Model); c != "" {
			backup = nil // nothing to fall back to: the default recognizer's own error is the answer
		}
	}
	if backup != nil {
		if cause, err := Unusable(bin, model); cause != "" {
			opts.fellBack(cause, err)
			rec, bin, model, backup = backup.Recognizer, backup.Bin, backup.Model, nil
		}
	}
	if _, err := os.Stat(model); err != nil {
		return nil, &ModelError{fmt.Sprintf("stt: model %s not found — fetch it with scripts/fetch-models.sh", filepath.Base(model))}
	}

	maxQueue := queueLimit(opts.MaxQueue)
	if waiting.Add(1) > int32(maxQueue) {
		waiting.Add(-1)
		return nil, ErrBusy
	}
	// A server-only recognizer's server may be waiting out a restart for half a minute: it is waited for here, before
	// the slot every other recognition queues on. A server that cannot start is not waited for a second time.
	if opts.ServerOnly && opts.Server != nil {
		_, release, err := opts.Server(ctx)
		if err != nil {
			waiting.Add(-1)
			return nil, err
		}
		release()
	}
	select {
	case sem <- struct{}{}:
		waiting.Add(-1)
	case <-ctx.Done():
		waiting.Add(-1)
		return nil, ctx.Err()
	}
	defer func() { <-sem }()
	if opts.OnSlot != nil {
		ctx = opts.OnSlot(ctx)
	}

	base := opts.Timeout
	if base <= 0 {
		base = DefaultTimeout
	}
	maxAudio := opts.MaxAudio
	if maxAudio <= 0 {
		maxAudio = DefaultMaxAudio
	}
	parent := ctx

	// Conversion runs under the base alone: the duration that would
	// scale its budget is only known once ffmpeg has run, and ffmpeg
	// self-caps the decode at maxAudio + 1 s anyway.
	cctx, ccancel := context.WithTimeout(parent, base)
	wav, secs, err := convert(cctx, audioPath, maxAudio)
	// Snapshot the timeout check BEFORE ccancel — after it, cctx.Err()
	// is Canceled regardless of why convert failed.
	convTimedOut := cctx.Err() != nil && parent.Err() == nil
	ccancel()
	if err != nil {
		if convTimedOut {
			return nil, &TimeoutError{After: base}
		}
		return nil, err
	}
	defer func() { _ = os.Remove(wav) }()

	// The engine budget scales with the real duration (issue #16). sttK
	// gives the GPU the CPU's rate, so whichever device the run lands on —
	// the resident server is on the GPU with unified memory — the budget
	// stays the conservative CPU one.
	timeout := sttTimeout(engine, opts.GPU == config.STTGPUOn, secs, base)
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	// a deadline of ours, not the caller going away
	timedOut := func() bool { return ctx.Err() != nil && parent.Err() == nil }

	if opts.ServerOnly {
		res, err := transcribeServerOnly(ctx, wav, secs, opts)
		switch {
		case err == nil:
			return res, nil
		case timedOut():
			return nil, &TimeoutError{After: timeout}
		}
		return nil, err
	}

	// The resident server serves the default recognizer (or its backup, when that is what it started) and returns
	// the CLI's JSON shape; short clips go to it whatever the GPU state is (the server never holds the lease). Long
	// files stay on the CLI: a cancelled CLI run is killed, a cancelled server decode is not.
	if engine == "parakeet" && opts.Server != nil && secs <= serverMaxAudio.Seconds() {
		res, err := transcribeServer(ctx, wav, opts)
		switch {
		case err == nil:
			return res, nil
		case timedOut():
			return nil, &TimeoutError{After: timeout}
		case ctx.Err() != nil:
			return nil, ctx.Err()
		}
		if opts.OnServerError != nil {
			opts.OnServerError(err)
		}
	}

	// A run without -ng must hold the shared GPU lease for its whole
	// lifetime: the TTS engine start waits on the same token before it may
	// spawn (issue #11). A transcription only tries the lease and falls
	// back to -ng when it is taken, so it never waits holding sem or the
	// lease while doing no work. off never touches it. auto also caps the
	// audio length (autoGPUMaxAudio), so a speak's parked start waits out a
	// short run at worst; on takes the GPU whenever it is free, whatever
	// the length.
	gpu := opts.GPU != config.STTGPUOff
	if l := opts.GPULease; gpu && l != nil {
		// The 0.05 s mirrors convert's duration slop (the WAV header is
		// wider than the 44 bytes secs subtracts).
		short := secs <= autoGPUMaxAudio.Seconds()+0.05
		gpu = (opts.GPU == config.STTGPUOn || short) && l.TryAs("transcription")
		if gpu {
			defer l.Release()
		}
	}

	res, err := decodeCLI(ctx, wav, engine, Backup{rec, bin, model}, gpu, opts)
	if err != nil && backup != nil && ctx.Err() == nil {
		opts.fellBack(FallbackDecodeFailed, err)
		res, err = decodeCLI(ctx, wav, engine, *backup, gpu, opts)
	}
	switch {
	case err == nil:
		return res, nil
	case timedOut():
		return nil, &TimeoutError{After: timeout}
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	return nil, err
}

func (o Options) fellBack(cause string, err error) {
	if o.OnFallback != nil {
		o.OnFallback(cause, err)
	}
}

// decodeCLI runs one per-call engine child over the converted WAV.
func decodeCLI(ctx context.Context, wav, engine string, r Backup, gpu bool, opts Options) (*Result, error) {
	name := "ox-stt"
	switch r.Recognizer {
	case "gigaam":
		name = "ox-gigaam"
	case "tinyasr":
		name = "ox-tinyasr"
	}
	// r.Recognizer is the --engine value; for a whisper request it is "whisper".
	args := []string{"-m", r.Model, "-f", wav, "--engine", r.Recognizer}
	if engine == "whisper" {
		if opts.Language != "" {
			args = append(args, "-l", opts.Language)
		}
		if opts.Prompt != "" {
			args = append(args, "--prompt", opts.Prompt)
		}
	}
	if engine != "whisper" {
		args = append(args, opts.RecognizerArgs...)
	}
	if !gpu {
		args = append(args, "-ng")
	}
	// only ox-gigaam's CLI takes --vad; the server gets it at spawn
	if r.Recognizer == "gigaam" && opts.VADModel != "" {
		if _, err := os.Stat(opts.VADModel); err == nil {
			args = append(args, "--vad", opts.VADModel)
		}
	}

	oo := oneshot.Options{StderrTail: stderrTail}
	boosted := r.Recognizer == "parakeet" && opts.Boost.Active()
	baseArgs := args
	if boosted {
		// the terms are the user's glossary text: stdin, never argv
		args = append(slices.Clone(baseArgs), "--terms-stdin", "--boost-alpha", strconv.FormatFloat(opts.Boost.Alpha, 'g', -1, 64))
		oo.Stdin = strings.NewReader(opts.Boost.Stdin())
	}
	out, err := oneshot.Run(ctx, r.Bin, args, oo)
	var exitErr *oneshot.ExitError
	if boosted && errors.As(err, &exitErr) && exitErr.Code() == usageExit {
		// An ox-stt that predates the boost flags refuses them with a usage error: decode without the list
		// rather than fail the transcription. Said once per process (an engine and a daemon of different
		// versions stay that way until the next install); the terms are never in the line.
		lg := cmp.Or(opts.Log, slog.Default())
		if warnedUnboosted.Swap(lg) != lg {
			lg.Warn("stt: ox-stt refused the boost flags (engine older than the daemon?); decoding without the glossary list", slog.Int("exit", exitErr.Code()))
		}
		out, err = oneshot.Run(ctx, r.Bin, baseArgs, oneshot.Options{StderrTail: stderrTail})
	}
	if err != nil {
		if errors.As(err, &exitErr) {
			return nil, &EngineError{"stt: " + name + " failed: " + engineFailureReason(exitErr)}
		}
		return nil, fmt.Errorf("stt: cannot run %s: %w", r.Bin, err)
	}
	var res Result
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, &EngineError{fmt.Sprintf("stt: %s returned invalid JSON: %v", name, err)}
	}
	return &res, nil
}

// engineFailureReason says why a per-call ox-stt ended: its last words on stderr plus how it ended (the exit status
// or the signal). A child killed from outside prints nothing, so the status is the whole reason then (#372.1).
func engineFailureReason(e *oneshot.ExitError) string {
	status := e.Err.Error() // "exit status 1", "signal: killed"
	if tail := strings.TrimSpace(e.Tail); tail != "" {
		return tail + " (" + status + ")"
	}
	return "the speech engine stopped (" + status + ")"
}

// transcribeServer posts the converted WAV to the resident ox-stt server.
// Any failure — acquire, transport, non-200, invalid JSON — is the caller's
// fallback signal; a caller-side cancellation surfaces as the ctx error.
func transcribeServer(ctx context.Context, wav string, opts Options) (*Result, error) {
	base, release, err := opts.Server(ctx)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(wav)
	if err != nil {
		release()
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		release()
		return nil, err
	}
	return postWAV(ctx, base, f, fi.Size(), release, opts)
}

// ServerRejection is the resident server answering a decode request with an error or an unreadable body: it
// received the audio and said no. Acquire and transport failures are not one — the audio never got a verdict.
type ServerRejection struct{ msg string }

func (e *ServerRejection) Error() string { return e.msg }

// postWAV sends one WAV body (size bytes) to the server at base and reads the answer. release runs once the
// response body is read, before the JSON is parsed, and also on every failure path.
func postWAV(ctx context.Context, base string, body io.Reader, size int64, release func(), opts Options) (*Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/transcribe", body)
	if err != nil {
		release()
		return nil, err
	}
	req.ContentLength = size
	// ox-stt's httplib caps a form-urlencoded body at 8 KB; a raw WAV body
	// under its own content type is unlimited.
	req.Header.Set("Content-Type", "audio/wav")
	if h := opts.Boost.Header(); h != "" {
		req.Header.Set("X-Ox-Terms", h)
	}
	resp, err := serverHTTP.Do(req)
	if err != nil {
		release()
		return nil, err
	}
	out, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	_ = resp.Body.Close()
	release()
	if rerr != nil {
		return nil, rerr
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 256 {
			msg = msg[:256]
		}
		return nil, &ServerRejection{fmt.Sprintf("stt: server %s: %s", resp.Status, msg)}
	}
	var res Result
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, &ServerRejection{fmt.Sprintf("stt: server returned invalid JSON: %v", err)}
	}
	return &res, nil
}

// TranscribeWAVViaServer decodes an in-memory 16 kHz mono WAV on the resident server and nowhere else: no
// conversion, no queue slot shared with the per-call path, no CLI fallback. Live captions use it so that a server
// that is down or cooling down means "no caption now", never a second model loaded beside the call. A server that
// answered with an error returns *ServerRejection.
func TranscribeWAVViaServer(ctx context.Context, wav []byte, opts Options) (*Result, error) {
	if opts.Server == nil {
		return nil, errors.New("stt: the resident server is off")
	}
	base, release, err := opts.Server(ctx)
	if err != nil {
		return nil, err
	}
	return postWAV(ctx, base, bytes.NewReader(wav), int64(len(wav)), release, opts)
}

func queueLimit(n int) int {
	if n <= 0 {
		return DefaultMaxQueue
	}
	return n
}

// QueueFull reports whether a new transcription would be refused with ErrBusy
// right now; the HTTP route checks it before accepting an upload.
func QueueFull(maxQueue int) bool { return waiting.Load() >= int32(queueLimit(maxQueue)) }

// CutWAV writes the stretch of audioPath between from and to (seconds) as a 16 kHz mono PCM16 WAV temp file; the caller
// removes it.
func CutWAV(ctx context.Context, audioPath string, from, to float64) (string, error) {
	tmp, err := os.CreateTemp("", "ox-say-stt-*.wav")
	if err != nil {
		return "", fmt.Errorf("stt: %w", err)
	}
	_ = tmp.Close()
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y", "-protocol_whitelist", "file",
		"-ss", strconv.FormatFloat(from, 'f', 3, 64), "-t", strconv.FormatFloat(to-from, 'f', 3, 64),
		"-i", "file:" + audioPath,
		"-ar", "16000", "-ac", "1", "-c:a", "pcm_s16le", tmp.Name(),
	}
	if _, err := oneshot.Run(ctx, ffmpeg, args, oneshot.Options{StderrTail: stderrTail}); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("stt: ffmpeg cannot cut the audio: %w", err)
	}
	return tmp.Name(), nil
}

// convert turns any input ffmpeg reads into a 16 kHz mono PCM16 WAV temp
// file of at most maxAudio and reports the decoded duration. A clip ffmpeg
// ran against and refused is caller input; a missing binary or a kill on
// the timeout is a daemon fault — same split as voices.Prepare. It runs
// under the caller's context, which carries the overall transcription
// timeout.
func convert(ctx context.Context, audioPath string, maxAudio time.Duration) (wav string, secs float64, err error) {
	tmp, err := os.CreateTemp("", "ox-say-stt-*.wav")
	if err != nil {
		return "", 0, fmt.Errorf("stt: %w", err)
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-protocol_whitelist", "file",
		"-i", "file:" + audioPath,
		// a small compressed upload can decode to hours of PCM: stop a second
		// past the cap, and refuse (below) what is still longer than the cap
		"-t", strconv.FormatFloat(maxAudio.Seconds()+1, 'f', 3, 64),
		"-ar", "16000",
		"-ac", "1",
		"-c:a", "pcm_s16le",
		tmpName,
	}
	if _, err := oneshot.Run(ctx, ffmpeg, args, oneshot.Options{StderrTail: stderrTail}); err != nil {
		// no path in messages: over HTTP it is the upload's temp file
		var exitErr *oneshot.ExitError
		if errors.As(err, &exitErr) {
			tail := strings.TrimSpace(strings.ReplaceAll(exitErr.Tail, audioPath, "<input>"))
			return "", 0, &InputError{fmt.Sprintf("stt: cannot decode audio: %s", tail)}
		}
		return "", 0, fmt.Errorf("stt: ffmpeg: %w", err)
	}
	fi, err := os.Stat(tmpName)
	if err != nil {
		return "", 0, fmt.Errorf("stt: %w", err)
	}
	// 16 kHz mono PCM16 after a 44-byte header
	secs = float64(fi.Size()-44) / (16000 * 2)
	if secs > maxAudio.Seconds()+0.05 {
		return "", 0, &InputError{fmt.Sprintf("stt: audio is longer than the %s limit (OX_SAY_STT_MAX_AUDIO_SECS)", maxAudio)}
	}
	ok = true
	return tmpName, secs, nil
}
