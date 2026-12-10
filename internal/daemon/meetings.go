package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/glossary"
	"github.com/anatolykoptev/ox-say/internal/meeting"
	"github.com/anatolykoptev/ox-say/internal/stt"
)

const (
	// notesStartupTimeout: loading a 2.7 GB model is seconds when cached, tens
	// of seconds cold.
	notesStartupTimeout = 120 * time.Second
	// notesDiskMargin is the free space kept beyond the model download: the
	// spec is the model's bytes plus 2 GiB of room for the machine while the
	// fetch lands.
	notesDiskMargin = 2 << 30
	// meetingHousekeepEvery: orphaned recordings and retention are checked this
	// often. It must stay under half of staleRecording (3 min) minus a flush.
	meetingHousekeepEvery = time.Minute
	// notesKeyFile is the per-spawn bearer key of the local model server.
	notesKeyFile = "notes.key"
	// fetchModelsScript is where install-release.sh copies scripts/fetch-models.sh.
	fetchModelsScript = "fetch-models.sh"
)

var (
	// notesCallTimeout bounds one model call. A map call may write up to
	// meeting's maxAnswer (8192) tokens, so a call that runs to its cap finishes
	// inside the bound only above ~7 tokens/s of decode (5k prompt plus 3k tokens
	// took 11 s on an M-series Mac); a CPU-only Intel Mac at ~1 token/s times out
	// on any long answer, as it did at the old 3000-token cap.
	// A var so a test can shorten it.
	notesCallTimeout = 20 * time.Minute
	// notesAliveProbe bounds the one /health check that tells a slow-but-alive
	// notes server from a hung one after a call ran out of its deadline: a
	// server still producing answers it at once, a wedged one never does. A var
	// so a test can shorten it.
	notesAliveProbe = 5 * time.Second
)

const stateNotesUnavailable engine.State = "unavailable"

// notesReasonEngineFailed is the reason_code of /status notes while the last
// start was refused by the server check.
const notesReasonEngineFailed = "notes_engine_failed"

// notesReasonWaitingForMemory is the reason_code of /status notes while a notes chunk waits for the notes
// server's memory (another app holds the Mac's RAM): the notes are paused, not failed.
const notesReasonWaitingForMemory = "waiting_for_memory"

// notesWaitingForMemory is the plain-words reason that goes with notesReasonWaitingForMemory.
const notesWaitingForMemory = "Notes paused: another app is using the memory; retrying"

// notesStatus is the /status "notes" value: whether meeting notes can run,
// the model it runs on, and the model download's progress.
type notesStatus struct {
	Available   bool         `json:"available"`
	Reason      string       `json:"reason,omitempty"`
	ReasonCode  string       `json:"reason_code,omitempty"`
	State       engine.State `json:"state"`
	LastErr     string       `json:"last_error,omitempty"`
	Installing  bool         `json:"installing,omitempty"`
	ProgressPct int          `json:"progress_pct,omitempty"`
	InstallErr  string       `json:"install_error,omitempty"`
	// InstallCode is the stable code behind InstallErr: network, disk_full, checksum, server or other. The app shows its own
	// sentence for it; InstallErr stays the fetch's English words for the log and the menu.
	InstallCode string `json:"install_error_code,omitempty"`
	// Model is the catalog id of the resolved notes model, or "custom" for the
	// user's own file. Source says where the answer came from: env
	// (OX_SAY_NOTES_MODEL), saved (the user's stored choice) or automatic.
	Model  string `json:"model,omitempty"`
	Source string `json:"source,omitempty"`
	// Fallback is why the model is not the automatic default: "disk" — the
	// disk held the compact 4B but not the standard 9B.
	Fallback string `json:"fallback,omitempty"`
	// FallbackCause is why the row the fallback replaced could not run here (unsupported_arch: a saved MLX model on
	// an Intel Mac). Empty when the cause is not known.
	FallbackCause string `json:"fallback_cause,omitempty"`
	// Engine is the notes engine the resolved model runs on: mlx (the oMLX pack) or llamacpp (ox-llm). EngineFallbacks
	// counts the starts that ran a substitute engine (the notes_engine_fallback log line).
	Engine          string `json:"engine,omitempty"`
	EngineFallbacks int64  `json:"engine_fallbacks,omitempty"`
	// InstallBytes is what the install of the MLX default would download (its files, and the engine pack while it is
	// missing) — reported while an installed legacy engine stands in for it, so the app can offer "Upgrade notes engine
	// (N GB)" without a catalog of its own. Absent when there is nothing to upgrade to.
	InstallBytes int64 `json:"install_bytes,omitempty"`
	// InstallReused lists the model files the install took from a verified local copy instead of downloading, each as
	// "<file>: <cloned|copied> from <where>" (the Hugging Face cache, LM Studio, or a listed directory).
	InstallReused []string `json:"install_reused,omitempty"`
	// Fit is how the last engine start landed in the free GPU budget:
	// "full" — the plan is a full-offload fit; "fitted" — an out-of-memory
	// start raised the fit target; "fallback_4b" — the compact model ran instead (an
	// automatic choice only); "unchecked" — the GPU budget could not be
	// read, so llama.cpp fitted with its default margin. FitReason says why,
	// in plain words, and carries the --fit-target in MiB. Empty means CPU decode (no fitter) or no start yet. Fit is the
	// PLAN: "full" says what llama.cpp's fitter was asked for, not what it chose (see Offload).
	Fit       string `json:"fit,omitempty"`
	FitReason string `json:"fit_reason,omitempty"`
	// Offload is what the notes child's own log said it placed on the GPU, read after it started: Fit is the plan
	// ("full" is what we asked llama.cpp's fitter for), this is the outcome. gpu_layers below total_layers means
	// part of the model decodes on the CPU. Absent until the child has said (an older engine, a log line that did
	// not parse): unknown, not CPU.
	Offload *notesOffload `json:"offload,omitempty"`
}

// notesBinPath is the path ox-llm is spawned by: always absolute, because the
// binary finds its Metal library next to argv[0] and a relative path would
// resolve against the daemon's working directory, not the install (#238).
// The default NotesBin already is (filepath.Join(engineDir, "ox-llm")); an
// explicit OX_SAY_NOTES_BIN may not be.
func notesBinPath(cfg *config.Config) string {
	if abs, err := filepath.Abs(cfg.NotesBin); err == nil {
		return abs
	}
	return cfg.NotesBin
}

// notesServerArgs is ox-llm's argv at the default offload: llama-server as
// the notes spike ran it. The bearer key is a 0600 file written per spawn by
// notesPrepare — an argv is readable by every process of the machine. CORS
// is limited to localhost origins (v0.7.0's special value): the default is
// "*", which would let any web page the user opens talk to the server.
// Layers go to the GPU only with unified memory; a discrete card stays with
// the speech engines.
//
// The context is meeting.NotesContextTokens — computed from the calls' own
// bounds, not the spike's measured 16384 — and the KV cache is quantized
// q8_0: the pin's llama-server takes -ctk/-ctv (common/arg.cpp lists q8_0 in
// kv_cache_types), the quantized-KV path is built for flash attention (the
// Hadamard-rotation tensors in llama-kv-cache.cpp exist for exactly this
// case), and the hybrid model's Gated-DeltaNet recurrent state keeps its
// own f32 buffers either way (llama-model.cpp's recurrent_type_*).
func notesServerArgs(cfg *config.Config, port int, modelPath string) []string {
	return notesServerArgsKey(cfg, port, modelPath, notesKeyFile)
}

// notesServerArgsKey is notesServerArgs with the key file named: the trial
// child gets the same argv but its own key, so rotating it cannot break a
// resident engine still serving its first key.
func notesServerArgsKey(cfg *config.Config, port int, modelPath, keyFile string) []string {
	return notesArgs(cfg, port, modelPath, meeting.NotesContextTokens(), notesGPULayers(cfg), 0, keyFile)
}

// notesPlanArgs is the argv the spawn-time fit decided: the plan's model
// file, and — with a fit target — no -ngl, so llama.cpp's own fitter picks
// the layer count against --fit-target. A plan without a target (CPU decode)
// keeps the config's -ngl.
func notesPlanArgs(cfg *config.Config, port int, p notesPlan) []string {
	return notesPlanArgsKey(cfg, port, p, notesKeyFile)
}

// notesPlanArgsKey is notesPlanArgs with the key file named: the trial child
// gets the same fitted argv but its own key, so rotating it cannot break a
// resident engine still serving its first key.
func notesPlanArgsKey(cfg *config.Config, port int, p notesPlan, keyFile string) []string {
	ctx := p.ctx
	if ctx <= 0 {
		ctx = meeting.NotesContextTokens()
	}
	if p.fitMiB > 0 {
		return notesArgs(cfg, port, p.model, ctx, "", p.fitMiB, keyFile)
	}
	return notesArgs(cfg, port, p.model, ctx, notesGPULayers(cfg), 0, keyFile)
}

// notesArgs builds the child argv. ctx is the -c value: the meeting-notes
// context normally, the larger llm_endpoint_ctx while the endpoint is on
// (notesSpawnPlan clamps it to what the model and the room allow). ngl is
// the -ngl value verbatim: "99" for full offload, "0" for CPU decode, or ""
// to leave it unset for the fitter (fitMiB > 0 then names its --fit-target).
// Never a verbosity flag: at debug level llama-server logs request bodies
// and every prompt token, which would put the meeting transcript into
// notes.log.
func notesArgs(cfg *config.Config, port int, modelPath string, ctx int, ngl string, fitMiB int, keyFile string) []string {
	args := []string{
		"-m", modelPath, "-c", strconv.Itoa(ctx),
		"-ctk", "q8_0", "-ctv", "q8_0",
		"--host", voxLoopbackHost, "--port", strconv.Itoa(port),
		"-fa", "on", "--jinja", "--no-ui", "-np", "1", "--cache-ram", "0",
		"--cors-origins", "localhost",
	}
	if ngl != "" {
		args = append(args, "-ngl", ngl)
	}
	if fitMiB > 0 {
		args = append(args, "--fit", "on", "--fit-target", strconv.Itoa(fitMiB))
	}
	return append(args, "--api-key-file", filepath.Join(cfg.RunDir(), keyFile))
}

// notesFlagValue is the argument a flag carries in a notes engine argv, or
// "" when the flag is not there.
func notesFlagValue(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// notesGPULayers is the -ngl value: all layers on the GPU with unified memory, none without.
func notesGPULayers(cfg *config.Config) string {
	if cfg.UnifiedMemory() {
		return "99"
	}
	return "0"
}

// notesServerEnv is what ox-llm's spawn adds to the environment. Without unified memory (the CPU decode of
// `-ngl 0`) Metal runs with its graph concurrency off: the engine's own ggml reads the variable through
// engine/patches/ggml/0001, and llama.cpp's ggml has no such patch, so the daemon sets it for the child as defence in
// depth (#238). It is decided from the same memory model as notesGPULayers, so the two cannot disagree.
func notesServerEnv(cfg *config.Config) []string {
	if notesGPULayers(cfg) == "0" {
		return []string{"GGML_METAL_CONCURRENCY_DISABLE=1"}
	}
	return nil
}

// notesKeyWrite puts the key bytes into the open temp file; a test replaces it
// to fail or corrupt the write.
var notesKeyWrite = func(f *os.File, key []byte) error {
	_, err := f.Write(key)
	return err
}

// notesPortTaken marks the start failure for a notes port another process
// holds; /status turns it into the port_blocked reason.
const notesPortTaken = "is in use by another process"

// notesPrepare runs before every ox-llm spawn. llama-server reads the key file
// at start: a missing file stops it, but an EMPTY one yields zero keys and the
// server then runs with no auth at all — so the file must be written whole or
// not exist, and is checked before the child is spawned. The port is checked
// too: whatever else answered on it would receive the private meeting text.
//
// Known window: the port is free when checked (listen, then close) and the child binds it a moment later, so another
// process can take it in between. That cannot leak the key or the text: Verify sends no key, and a foreign server
// that answers on the port fails the start (the notes engine is not reported ready). There is no way to hand the
// listening socket to llama-server, so the check narrows the window and does not close it.
func notesPrepare(cfg *config.Config) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(voxLoopbackHost, strconv.Itoa(cfg.NotesPort)))
	if err != nil {
		return fmt.Errorf("notes: port %d %s; set OX_SAY_NOTES_PORT to a free port", cfg.NotesPort, notesPortTaken)
	}
	_ = ln.Close()
	return notesPrepareKey(cfg)
}

// notesPrepareKey is notesPrepare's key half, split so a test that hands the
// child an already-bound socket (#443) runs the same key work without the
// port probe — the held socket is itself the proof nothing else took it.
func notesPrepareKey(cfg *config.Config) error {
	keyPath := filepath.Join(cfg.RunDir(), notesKeyFile)
	if err := writeNotesKey(keyPath); err != nil {
		return fmt.Errorf("notes: cannot write the server key: %w", err)
	}
	if err := checkNotesKey(keyPath); err != nil {
		_ = os.Remove(keyPath)
		return fmt.Errorf("notes: %w; not starting the server", err)
	}
	return nil
}

// writeNotesKey writes a fresh random bearer key, 0600, into a run dir that
// only this user can enter. The key goes to a temp file (created exclusively,
// never through a symlink) that replaces notes.key by rename, so a failed or
// interrupted write never leaves a truncated key; on any error notes.key is
// removed, so the start fails instead of running on a stale or empty key.
func writeNotesKey(path string) (err error) {
	defer func() {
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	var b [32]byte
	if _, err = rand.Read(b[:]); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err = os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	_ = os.Remove(tmp) // a leftover from a killed run, or a planted link
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	err = notesKeyWrite(f, []byte(hex.EncodeToString(b[:])+"\n"))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// checkNotesKey refuses a key file the server must not be started with: not a
// plain file, not 0600, or holding no key.
func checkNotesKey(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("the server key is unreadable: %w", err)
	}
	if !st.Mode().IsRegular() {
		return errors.New("the server key is not a regular file")
	}
	if st.Mode().Perm() != 0o600 {
		return fmt.Errorf("the server key has mode %o, want 600", st.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the server key is unreadable: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("the server key is empty")
	}
	return nil
}

// notesVerifyAuth runs once the server reports healthy. /v1/models needs the
// key (only /health and the UI are public), so a keyless request must be
// answered 401; anything else means the server runs open — to every local
// process and, through CORS, to web pages — and the start fails.
func notesVerifyAuth(ctx context.Context, baseURL string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/models", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("notes: cannot check the server requires its key: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("notes: the server answered %d to a request without its key; it is running open", resp.StatusCode)
	}
	return nil
}

// newLLMSupervisor builds the notes server's supervisor. The child holds
// 4-7 GB while loaded, so a short idle stop returns it to zero between meetings.
func newLLMSupervisor(d *Daemon, tune func(*engine.Config)) (*engine.Supervisor, error) {
	if d.Cfg.UnifiedMemory() {
		notesGPUWarmup(notesBackendFor(d.notesResolve()).MetalSource(d.Cfg)) // Metal's total, off the spawn path
	}
	ec := notesEngineConfig(d.Cfg, d.log, d.notesSpawnPlan)
	if tune != nil {
		tune(&ec)
	}
	sup, err := engine.New(ec)
	if err != nil {
		return nil, err
	}
	// New reaped any orphan of a crashed daemon; whatever runtime files it left under the MLX base path go with it.
	removeNotesMLXBase(d.Cfg, d.log)
	return sup, nil
}

// llmChat is the meeting.Chat over the supervised local server: it takes the
// engine guard, starts the server on demand, waits its /health so a model
// still loading does not spend the composer's chunk retries on 503s (#235),
// and sends the call.
type llmChat struct{ d *Daemon }

// SelfTimed marks llmChat's call deadline as its own (meeting.SelfTimed): the
// composer's per-call timer would already be running while Complete waits for
// the decode slot behind an agent's stream, and the generation would get only
// what that wait left of it.
func (llmChat) SelfTimed() {}

func (c llmChat) Complete(ctx context.Context, r meeting.Request) (string, error) {
	// A notes model server already running on this Mac takes the call — the pinned OX_SAY_NOTES_URL, or a
	// discovered oMLX — and no child is spawned beside it: a second model would not fit the memory, and the
	// child must not fail on a port the user's server holds (notesdiscover.go).
	if ext := c.d.notesExternalServer(ctx); ext != nil {
		return c.completeExternal(ctx, r, ext)
	}
	if c.d.LLMSup == nil {
		return "", errors.New("the notes engine is not configured")
	}
	// Below config.OneLargeEngineBelowGB the notes model takes its turn: the fast and the studio voice are stopped
	// first, and the call waits (on the composer's own context) while one of them is working. Before the Guard, see
	// residency.
	leave, err := c.d.notesEngineTurn(ctx)
	if err != nil {
		err = fmt.Errorf("the notes model could not take its turn: %w", err)
		if ctx.Err() != nil {
			return "", err
		}
		return "", &meeting.EngineDownError{Err: err, Retryable: true, Reason: meeting.FailNotesEngineStart}
	}
	defer leave()
	// A child spawned on an older resolution — a model downloaded or removed
	// since — still serves the file it loaded. Recycle it before the guard,
	// under the same turn, so the start below loads what the resolver names
	// now.
	if err := c.d.notesStaleChild(ctx); err != nil {
		err = fmt.Errorf("the notes model could not take its turn: %w", err)
		if ctx.Err() != nil {
			return "", err
		}
		return "", &meeting.EngineDownError{Err: err, Retryable: true, Reason: meeting.FailNotesEngineStart}
	}
	// Shared mode: idle voices that leave the model less room than its weights are stopped first (notesfit.go).
	c.d.makeNotesRoom(ctx)
	g := c.d.LLMSup.Acquire()
	defer g.Release()
	mark := notesLogMark(c.d.Cfg.EngineLogDir)
	base, err := c.d.LLMSup.EnsureReady(ctx)
	// A start that failed with an out-of-memory line retries with a higher
	// fit margin, then — an automatic choice with the compact model
	// installed — on the 4B (notesfit.go). The mark is re-read before each
	// attempt so the check sees only what that child wrote.
	backend, spawned := c.d.spawnedBackend()
	for err != nil && ctx.Err() == nil && backend.OnStartFailure(c.d, mark) {
		mark = notesLogMark(c.d.Cfg.EngineLogDir)
		base, err = c.d.LLMSup.EnsureReady(ctx)
	}
	if err == nil {
		c.d.recordNotesOffload(mark)
	}
	if err != nil {
		err = fmt.Errorf("the notes model failed to start: %w", err)
		if ctx.Err() != nil {
			return "", err
		}
		// Not the transcript's fault, so Compose must not go on chunk after
		// chunk (each try loads the model) and the meeting records this text.
		// A verify refusal or a shutdown will repeat: stop at once. A health
		// timeout or a crashed child often succeeds on a second start (the
		// model is then in the page cache): Compose may start once more.
		return "", &meeting.EngineDownError{Err: err, Retryable: !engine.IsVerifyRefusal(err) && !errors.Is(err, engine.ErrShutdown), Reason: engineDownReason(err)}
	}
	// The child decodes one request at a time (-np 1): the daemon's request
	// slot serializes this call against an endpoint request in flight, which
	// holds it for its whole stream (at most llm_endpoint_max_s) — a long
	// agent request can delay this call by the request's own remaining time.
	// The call's own timer starts only once it holds the slot: time spent
	// queued behind an agent is not the model's time, and must not read as an
	// answer timeout. The composer does not start one of its own for llmChat
	// (SelfTimed), so ctx here carries no deadline that the wait has been
	// spending.
	if err := c.d.takeNotesSlot(ctx, true); err != nil {
		return "", err
	}
	callCtx, cancel := context.WithTimeout(ctx, notesCallTimeout)
	defer cancel()
	out, err := meeting.HTTPChat{BaseURL: base, Key: c.d.notesKey, Model: backend.Model(spawned), Extra: backend.ThinkingOff()}.Complete(callCtx, r)
	c.d.notesReqSlot.release()
	if err == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) || callCtx.Err() != context.DeadlineExceeded {
		return out, err
	}
	// Only this call's own deadline ended it — the run's context still lives —
	// so either the answer was too long for this machine or the decode is
	// wedged, and /slots read twice tells them apart: the decode counter of a
	// slow engine moves, a compute-wedged one's does not (/health calls both
	// alive, #552). The alive case is the same class as a token-cap cut, so
	// the caller splits the chunk into halves; a wedged or unreachable engine
	// is engine-down, never a split (the halves would each burn the whole
	// deadline).
	if c.d.notesProgressing(ctx, base) {
		return "", &meeting.AnswerTimeoutError{Err: err}
	}
	// The retry Compose may spend should not re-ask the same wedged process:
	// release the guard and stop the child so the retry spawns a fresh one.
	g.Release()
	// Stop is bounded by the supervisor's own RecycleWait; no second deadline here, which would also cut the wait for
	// the child's exit and turn a stop that did happen into a lost retry.
	stopErr := c.d.LLMSup.Stop(ctx)
	if stopErr != nil {
		c.d.log.Warn("notes: the wedged notes engine could not be stopped before its retry", slog.Any("error", stopErr))
	}
	return "", &meeting.EngineDownError{
		Err: fmt.Errorf("the notes engine stopped producing after a call ran out of time: %w", err),
		// A child that could not be stopped is still the wedged one: a retry
		// would re-ask it, so only a confirmed stop earns the retry (#572).
		Retryable: stopErr == nil,
		Reason:    meeting.FailNotesEngineTimeout,
	}
}

// notesProgressProbe is the gap between the two /slots reads the wedge check
// makes; a decoding engine's counter visibly grows inside it. A var so a
// test can shorten the wait.
var notesProgressProbe = 500 * time.Millisecond

// notesSlot is one /slots row's decode counters, whichever level the pinned
// server reports n_decoded at (top-level on older builds, under next_token
// on newer ones).
type notesSlot struct {
	Decoded    int  `json:"n_decoded"`
	Processing bool `json:"is_processing"`
	NextToken  struct {
		Decoded int `json:"n_decoded"`
	} `json:"next_token"`
}

func (s notesSlot) decoded() int { return max(s.Decoded, s.NextToken.Decoded) }

// notesProgressing asks the notes server that just timed out whether it is
// alive and working. The engine's own signal decides when it has one; an engine
// with none (known=false) is judged by its child's CPU time and a one-token
// probe — an unknown signal is never read as "engine down".
func (d *Daemon) notesProgressing(ctx context.Context, base string) bool {
	backend, spawned := d.spawnedBackend()
	if moving, known := backend.Progress(ctx, d, base); known {
		return moving
	}
	// The engine has no signal of its own. A CPU time that advanced is positive evidence of a decode still running; a
	// flat sample is not evidence of a stall (the request may have ended on its cancel and left a healthy idle child),
	// so it is settled by whether the child still answers a one-token request. Only a child that neither works nor
	// answers is down.
	return d.notesCPUTimeProgressing(ctx) || d.notesAnswers(ctx, base, backend.Model(spawned))
}

// notesSlotsProgressing is the llama.cpp backend's progress signal: /slots is
// read twice, notesProgressProbe apart. A slot that claims to process but
// whose decode counter does not grow is a compute-wedged generation — /health
// would call it alive; an engine with nothing in flight is alive too (the
// request simply ended), as is one whose counter moved.
func (d *Daemon) notesSlotsProgressing(ctx context.Context, base string) bool {
	a, ok := d.notesSlots(ctx, base)
	if !ok || len(a) == 0 {
		return false // no rows says nothing about the decode: inconclusive, never "alive and slow"
	}
	select {
	case <-time.After(notesProgressProbe):
	case <-ctx.Done():
		return false
	}
	b, ok := d.notesSlots(ctx, base)
	if !ok || len(b) == 0 {
		return false
	}
	processing := false
	for i := range a {
		if i >= len(b) {
			break
		}
		if a[i].Processing || b[i].Processing {
			processing = true
			if b[i].decoded() > a[i].decoded() {
				return true // the decode moved between the reads
			}
		}
	}
	return !processing
}

// notesSlots reads the engine's /slots: the decode counters each in-flight
// generation reports, under the server's own key. ok is false when the
// server cannot answer at all.
func (d *Daemon) notesSlots(ctx context.Context, base string) (slots []notesSlot, ok bool) {
	hctx, cancel := context.WithTimeout(ctx, notesAliveProbe)
	defer cancel()
	key, err := d.notesKey()
	if err != nil {
		return nil, false
	}
	req, err := http.NewRequestWithContext(hctx, http.MethodGet, base+"/slots", nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	if err := json.NewDecoder(resp.Body).Decode(&slots); err != nil {
		return nil, false
	}
	return slots, true
}

// notesStaleChild stops the resident notes engine when the model resolution
// changed since it was spawned. The child loads its model at spawn: a
// download landing, a file appearing or one removed flips the resolution
// under it, and without the recycle meetings keep generating on the old
// file until it idles out. The comparison is resolution against resolution
// (the path the last spawn was planned for) — never a fresh fit plan: that
// would read the GPU budget with the resident child's own allocation counted
// as somebody else's, and recycle or relabel an engine nothing changed
// under. The stop waits for a request in flight (Supervisor.Stop's own
// discipline), so it runs under the notes engine's residency turn.
func (d *Daemon) notesStaleChild(ctx context.Context) error {
	if d.LLMSup == nil {
		return nil
	}
	args := d.LLMSup.SpawnArgs()
	if args == nil {
		return nil // no child lives: the next start resolves afresh
	}
	res := d.notesResolve()
	if sp := d.notesSpawnRecord(); sp.set {
		// The spawn record, not the argv: an MLX argv names no -m. sp.model, not the resolution, carries the context
		// ask: a compact-fallback spawn runs a file of its own with its own ceiling.
		if sp.matches(res) && sp.want == d.notesCtxWantFor(sp.model) {
			return nil
		}
	} else {
		// An engine not planned by notesSpawnPlan: its own -m and -c are the record — a context ask that moved under
		// it recycles it too.
		running := notesFlagValue(args, "-m")
		if running == "" {
			return nil
		}
		if running == res.Path || (res.Path == "" && running == d.Cfg.NotesModel) {
			if c := notesFlagValue(args, "-c"); c == "" || c == strconv.Itoa(d.notesCtxWantFor(running)) {
				return nil
			}
		}
	}
	d.log.Info("notes model changed under the resident engine; recycling it")
	if err := d.LLMSup.Stop(ctx); err != nil {
		return fmt.Errorf("the notes engine still runs the previous model: %w", err)
	}
	return nil
}

// engineDownReason is how a failed notes-engine start ended, as the code the meeting records.
func engineDownReason(err error) string {
	switch {
	case engine.IsVerifyRefusal(err):
		return meeting.FailNotesEngineVerify
	case engine.IsStartTimeout(err):
		return meeting.FailNotesEngineTimeout
	}
	return meeting.FailNotesEngineStart
}

// notesKey reads the bearer the current spawn's --api-key-file names. The
// file is rewritten per spawn; reading it per call always matches the live
// child.
func (d *Daemon) notesKey() (string, error) { return readNotesKeyFile(d.Cfg) }

// readNotesKeyFile is notesKey from the config alone: the supervisor's per-spawn hooks have no daemon.
func readNotesKeyFile(cfg *config.Config) (string, error) {
	raw, err := os.ReadFile(filepath.Join(cfg.RunDir(), notesKeyFile))
	key := strings.TrimSpace(string(raw))
	if err == nil && key == "" {
		err = errors.New("the notes server key is empty")
	}
	return key, err
}

// initMeetings builds the meeting store and runner. The runner uses the same
// recognizer as dictation (Transcribe), yields to dictation between calls
// (waitQuiet), asks the notes engine's config whether it can run, and leaves
// meetings waiting on a missing STT model alone until the model lands.
func (d *Daemon) initMeetings() {
	d.live = newLiveManager(d)
	d.hints = newHintManager(d)
	d.Meet = meeting.NewRunner(meeting.Deps{
		Store:    &meeting.Store{Root: filepath.Join(d.Cfg.Home, "meetings"), Log: d.log},
		RosterMu: &d.rosterMu,
		// Hint work in flight is invalidated and cancelled inside the status write's critical section.
		BeforeRecordingEnd: func(id string) { d.hints.closeForRecordingEnd(id) },
		Transcribe: func(ctx context.Context, wav string) (*stt.Result, error) {
			return d.Transcribe(ctx, TranscribeInput{AudioPath: wav})
		},
		Chat:      llmChat{d: d},
		NotesTurn: d.notesJobTurn,
		NotesReady: func() string {
			code, reason := d.notesBlock()
			ready, _ := notesReadyBlock(d.notesExternalServer(context.Background()), code, reason)
			return ready
		},
		TranscribeReady: func() string {
			if _, err := os.Stat(d.Cfg.STTModel); err != nil {
				return meeting.WaitSTTModel
			}
			return ""
		},
		Before: func(ctx context.Context) error { return d.waitQuiet(ctx, func() {}) },
		Log:    d.log,
		// A notes chunk waiting for the notes server's memory shows in /status notes.
		NotesMemoryWait: d.notesMemoryWait,
		// The far side's voices (Task 20): ox-diar when this Mac can run it, one label and a reason when not.
		Diarize:      d.diarizer,
		DiarizeReady: d.diarReady,
		// The mic channel's echo canceller (phase 2b): ox-aec on the meeting
		// dir when meeting_aec is on; the stage decides which file the "me"
		// side is transcribed from.
		AEC: func(ctx context.Context, dir string) (*meeting.AECReport, error) {
			return meeting.RunAECBin(ctx, d.Cfg.AECBin, dir)
		},
		// Without unified memory the recognizer runs on the CPU, far slower than
		// real time, and one call holds it for dictation too: short pieces.
		PieceSeconds: d.pieceSeconds(),
		// The glossary, loaded once per meeting: a pair filed while a meeting
		// transcribes applies from the next one.
		Correct: func() (func(string) string, []string) {
			pairs := d.glossaryPairs()
			ids := make([]string, 0, len(pairs))
			for _, p := range pairs {
				ids = append(ids, p.ID)
			}
			return func(s string) string { out, _ := glossary.Apply(s, pairs); return out }, ids
		},
	})
}

// notesMemoryWait is Deps.NotesMemoryWait: it counts the chunks waiting for the notes server's memory, which
// notesStatus reports.
func (d *Daemon) notesMemoryWait(waiting bool) {
	if waiting {
		d.notesMemWait.Add(1)
	} else {
		d.notesMemWait.Add(-1)
	}
}

// notesJobTurn is Deps.NotesTurn: the turn for one whole notes job, counted in
// notesJobs from the moment it queues until its release, so the endpoint's
// admission can tell that meeting notes are waiting or running.
func (d *Daemon) notesJobTurn(ctx context.Context) (func(), error) {
	d.notesJobs.Add(1)
	d.liftNotesFloor() // a new notes job decides the GPU budget afresh
	leave, err := d.notesEngineTurn(ctx)
	if err != nil {
		d.notesJobs.Add(-1)
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			leave()
			d.notesJobs.Add(-1)
			d.recycleLargeCtxSoon() // a large-context child the endpoint left behind can go now
		})
	}, nil
}

// cpuPieceSeconds is the recognizer piece length on a Mac without unified memory.
const cpuPieceSeconds = 45

func (d *Daemon) pieceSeconds() int {
	if d.Cfg.UnifiedMemory() {
		return meeting.DefaultPieceSeconds
	}
	return cpuPieceSeconds
}

// StartMeetings starts the meeting runner and its housekeeping. Call it once
// the daemon is built; StopMeetings ends both.
func (d *Daemon) StartMeetings() {
	if d.meetCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.meetCancel = cancel
	d.meetDone = make(chan struct{}, 2)
	d.live.reconcile() // a daemon restarted in the middle of a call picks its captions up again
	go func() { d.Meet.Run(ctx); d.meetDone <- struct{}{} }()
	go func() { d.Meet.Housekeep(ctx, meetingHousekeepEvery); d.meetDone <- struct{}{} }()
}

// StopMeetings stops the runner. A job in flight is cancelled and stays
// resumable: its meeting keeps its status and the next start picks it up.
func (d *Daemon) StopMeetings() {
	d.hints.stopAll()
	d.live.stopAll()
	if d.meetCancel == nil {
		return
	}
	d.meetCancel()
	<-d.meetDone
	<-d.meetDone
	d.meetCancel = nil
}

// notesInstall is the one running model download. file/bytes/name describe
// the file being fetched (progress and the failure's disk check read them);
// fallback is "disk" when this fetch is the compact model because the disk
// could not hold the standard one.
type notesInstall struct {
	mu       sync.Mutex
	running  bool
	err      string
	code     string // installFailureCode of err
	file     string // the model file being fetched, absolute
	bytes    int64  // its pinned size
	fallback string
	// progressFn, when set, is the bytes the whole install has fetched so far (an MLX install spans the engine pack and
	// the model directory); nil means the model's single .part file is the measure.
	progressFn func() int64
	// hashes caches the sha256 of local files an install verified (notesreuse.go); reused is what the running or last
	// MLX install took from a local copy instead of downloading.
	reused []notesReuse
	// ctx ends the download with the daemon: Shutdown cancels it and waits on wg.
	ctx     context.Context
	cancel  context.CancelFunc
	stopped bool
	wg      sync.WaitGroup
}

func (n *notesInstall) state() (running bool, err, code string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.running, n.err, n.code
}

// progress is the bytes the running download has fetched: the install's own measure when it has one (an MLX install
// spans the pack and the model directory), else the size of the model's .part file.
func (n *notesInstall) progress(file string) (int64, bool) {
	n.mu.Lock()
	fn := n.progressFn
	n.mu.Unlock()
	if fn != nil {
		return fn(), true
	}
	st, err := os.Stat(file + ".part")
	if err != nil {
		return 0, false
	}
	return st.Size(), true
}

// target is the download's file fields; "" when idle.
func (n *notesInstall) target() (file string, bytes int64, fallback string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.file, n.bytes, n.fallback
}

// curlExit finds curl's exit number in a fetch's last words: curl's own "curl: (N) ..." line, or the script's
// "download of X failed (curl exit N)".
var curlExit = regexp.MustCompile(`curl: \((\d+)\)|curl exit (\d+)`)

// installFailureCode sorts a failed fetch's last words into the few causes a person can act on:
//
//	checksum  the file arrived but does not match its pinned hash
//	disk_full the disk said so ("No space left", a write error); curl's (23) alone is not evidence
//	network   no route: resolve (6), connect (7), partial file (18), timeout (28), empty reply (52), send/recv (55, 56),
//	          or the script's "stalled" line
//	server    curl -f saw an HTTP 4xx/5xx (22): the server answered, so the network is fine
//	other     everything else: TLS (35, 60), a proxy (5, 97), an unknown text
//
// The fetch script (scripts/fetch-models.sh) speaks through curl and its own lines, so those are the texts read here.
func installFailureCode(tail string) string {
	low := strings.ToLower(tail)
	switch {
	case strings.Contains(low, "checksum mismatch"):
		return "checksum"
	case strings.Contains(low, "no space left"), strings.Contains(low, "write error"), strings.Contains(low, "disk full"):
		return "disk_full"
	case strings.Contains(low, "stalled"):
		return "network"
	}
	if m := curlExit.FindStringSubmatch(tail); m != nil {
		n := m[1]
		if n == "" {
			n = m[2]
		}
		switch n {
		case "6", "7", "18", "28", "52", "55", "56":
			return "network"
		case "22":
			return "server"
		}
	}
	return "other"
}

// ErrNotesInstall is a refusal to start the notes model download.
var ErrNotesInstall = errors.New("notes model download")

// freeBytes is the free space under dir; a test replaces it.
var freeBytes = func(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// lockPart takes the exclusive lock that marks a download in progress for a
// model file. The download process inherits the descriptor, so the lock lives
// as long as the fetch does — also when the daemon that started it is gone.
//
// The lock file is removed when a download ends (removePartLock), so a lock taken on a file that was unlinked
// between the open and the flock would guard nothing: the next caller creates a new file and locks that, and two
// writers share the .part. After the flock the path must still name the file that was locked; otherwise the lock is
// dropped and taken again.
func lockPart(path string) (*os.File, error) {
	for range lockPartTries {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			return nil, err
		}
		if lockPartAfterFlock != nil {
			lockPartAfterFlock()
		}
		if sameFile(f, path) {
			return f, nil
		}
		_ = f.Close() // unlinked under us: this lock is on a file nobody else will find
	}
	return nil, fmt.Errorf("the lock file %s keeps being replaced", filepath.Base(path))
}

const lockPartTries = 3

// lockPartAfterFlock is a test seam between the flock and the check that the path still names the locked file.
var lockPartAfterFlock func()

func sameFile(f *os.File, path string) bool {
	a, err := f.Stat()
	if err != nil {
		return false
	}
	b, err := os.Stat(path)
	return err == nil && os.SameFile(a, b)
}

// removePartLock deletes the lock file of a download that has ended: it would otherwise stay next to the model for
// ever, zero bytes. It is deleted only while holding the lock itself: a download that another ox-say started holds
// the lock, and its file must stay. A failure to lock or remove leaves the file, which is harmless.
func removePartLock(path string) {
	f, err := lockPart(path)
	if err != nil {
		return
	}
	_ = os.Remove(path)
	_ = f.Close()
}

// notesPackMissing reports whether a NotesBlock verdict only asks for the MLX engine pack. The install of an MLX model
// fetches the pack first, so that verdict must not refuse the model that brings it; a missing ox-llm still does.
func notesPackMissing(code string, res config.NotesResolution) bool {
	return code == config.NotesReasonEngineMissing && config.NotesEngineOf(res) == config.NotesEngineMLX
}

// notesEntryName is the name a catalog entry has on disk under the models dir: its directory, or its one file.
func notesEntryName(e *config.NotesModelEntry) string {
	if e.Dir != "" {
		return e.Dir
	}
	return e.Files[0].Name
}

// notesAutomaticUpgradeTarget is the row an id-less automatic install downloads when the serving row is a stand-in:
// the MLX default behind a legacy GGUF, or the host's preferred MLX row behind a lower MLX tier a disk fallback left
// installed. NotesAutomaticEntry already applies the host's engine, architecture, macOS and memory gates; the install
// itself keeps the NotesBlock, memory and disk admissions. A lower tier is the row with the smaller memory floor, so an
// unknown-memory host never downloads a smaller row over a larger installed one.
func (d *Daemon) notesAutomaticUpgradeTarget(res config.NotesResolution) *config.NotesModelEntry {
	if res.Source != config.NotesSourceAutomatic || res.Entry == nil {
		return nil
	}
	preferred := config.NotesAutomaticEntry(config.NotesCatalog, res.Host)
	if preferred == nil || preferred.Engine != config.NotesEngineMLX || preferred.ID == res.Entry.ID {
		return nil
	}
	if notesInstalled(preferred.Path(d.Cfg.ModelsDir())) {
		return nil
	}
	if res.Fallback == config.NotesFallbackLegacyEngine {
		return preferred
	}
	if !res.Installed || res.Entry.Engine != config.NotesEngineMLX || res.Entry.MinMemoryGB >= preferred.MinMemoryGB {
		return nil
	}
	if !notesPackInstalled(d.Cfg) {
		return nil
	}
	return preferred
}

// InstallNotesModel downloads a notes model by running the installed
// fetch-models.sh --notes <file> <sha256> <url>: the one place that knows the
// download protocol; the catalog entry supplies the pinned URL and SHA-256.
// With id "" the effective resolution is the target — a saved catalog
// choice's own entry or the automatic pick — except that a serving stand-in climbs back to the preferred automatic row.
// The automatic pick drops to the compact model when the disk holds only that (reported as fallback "disk"). It returns at
// once; /status reports the progress. The download belongs to the daemon:
// Shutdown kills it, and a lock next to the .part file keeps a second daemon
// from starting a second writer on it.
func (d *Daemon) InstallNotesModel(id string) error {
	res := d.notesResolve()
	// The download target. An explicit id gates on the engine, the port and
	// THAT entry's memory floor — never the selected model's: a saved choice
	// this Mac cannot run must not block a smaller download. With no id the
	// target is the model the resolver says is effective — the saved or
	// automatic resolution's own entry, or the preferred automatic row a stand-in climbs to — gated on that model's own
	// floor; a resolution on the user's own file is refused: there is nothing to
	// download. OX_SAY_NOTES_MODEL pins the file name: an id that names
	// another file is refused, and an env file the catalog does not know is
	// the user's own — never downloaded over.
	var target *config.NotesModelEntry
	envPath := d.Cfg.NotesEnvPath()
	switch {
	case id != "":
		target = config.NotesModelByID(config.NotesCatalog, id)
		if target == nil {
			return fmt.Errorf("%w: unknown notes model %q", ErrNotesInstall, id)
		}
		if envPath != "" && filepath.Base(envPath) != notesEntryName(target) {
			return fmt.Errorf("%w: OX_SAY_NOTES_MODEL names a different file; place the model there yourself", ErrNotesInstall)
		}
		// Installed suppresses only the model-missing verdict: the entry's
		// floor, the port and the engine still gate the download.
		tres := config.NotesResolution{Entry: target, Installed: true}
		// model_missing here can only be the engine pack of an MLX model (the model counts as installed): the install fetches it.
		if code, reason := d.Cfg.NotesBlock(tres); code != "" && code != config.NotesReasonModelMissing && !notesPackMissing(code, tres) {
			return fmt.Errorf("%w: %s", ErrNotesInstall, reason)
		}
	case envPath != "":
		if code, reason := d.Cfg.NotesBlock(res); notesUnsupportedHostCode(code) || (code == config.NotesReasonEngineMissing && !notesPackMissing(code, res)) {
			return fmt.Errorf("%w: %s", ErrNotesInstall, reason)
		}
		if target = config.NotesEntryForPath(config.NotesCatalog, envPath); target == nil {
			return fmt.Errorf("%w: OX_SAY_NOTES_MODEL names a different file; place the model there yourself", ErrNotesInstall)
		}
	default:
		if code, reason := d.Cfg.NotesBlock(res); notesUnsupportedHostCode(code) || (code == config.NotesReasonEngineMissing && !notesPackMissing(code, res)) {
			return fmt.Errorf("%w: %s", ErrNotesInstall, reason)
		}
		// A legacy GGUF or a lower MLX tier left by the disk fallback can keep notes serving while the preferred MLX row
		// is missing: the install targets that preferred row rather than calling the stand-in "already installed".
		upgrade := d.notesAutomaticUpgradeTarget(res)
		packWanted := res.Entry != nil && res.Entry.Engine == config.NotesEngineMLX && !notesPackInstalled(d.Cfg)
		if res.Installed && upgrade == nil && !packWanted {
			return fmt.Errorf("%w: the notes model is already installed", ErrNotesInstall)
		}
		if target = res.Entry; target == nil {
			return fmt.Errorf("%w: Your own model file is in use; OxSay does not download it. Choose a model from the list to download one.", ErrNotesInstall)
		}
		if upgrade != nil {
			target = upgrade
		}
	}
	// Where the fetch puts the file. The env pin names the path the engine
	// reads, so a pin outside <home>/models is fetched into its own dir; every
	// other target lives in the models dir.
	file := target.Path(d.Cfg.ModelsDir())
	dest := d.Cfg.ModelsDir()
	if envPath != "" {
		file, dest = envPath, filepath.Dir(envPath)
	}
	// The model's and the engine pack's readiness are separate questions: a complete MLX model whose pack is missing
	// (restored from a backup, copied into place) runs a pack-only install, never "already installed".
	fetchModel, pack, perr := d.planNotesInstall(target, file)
	if perr != nil {
		return perr
	}
	// Install admission, from the real disk state: a model that is not there yet is not downloaded on a guess about
	// memory that could not be read. A complete model (a pack-only install) is not held to it.
	if fetchModel {
		if code, reason := config.NotesInstallMemoryBlock(target, res.Host.HostMem); code != "" {
			return fmt.Errorf("%w: %s", ErrNotesInstall, reason)
		}
	}
	script := filepath.Join(d.Cfg.Home, fetchModelsScript)
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("%w: %s is missing; reinstall ox-say", ErrNotesInstall, fetchModelsScript)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("%w: %w", ErrNotesInstall, err)
	}
	// Disk fallback: the automatic pick drops to the compact model when the
	// disk cannot hold it — the one model that keeps notes working on a
	// tight disk. An explicit id, an env pin or a saved choice reports the
	// failure instead: silently fetching a different file leaves the
	// resolution pointing at the missing one.
	fallback := ""
	// A model with a local copy on this Mac is budgeted AFTER its verified files are cloned in (the install goroutine checks
	// what is still to download); the pack is checked now either way. Without a candidate the whole model is checked here.
	budgetModel := fetchModel && !(target.Engine == config.NotesEngineMLX && d.notesHasReuseCandidates(target))
	if err := d.checkNotesInstallDisk(dest, file, target, budgetModel, pack); err != nil {
		fb := config.NotesDiskFallback(config.NotesCatalog, target, res.Host)
		if fb == nil || id != "" || res.Source != config.NotesSourceAutomatic {
			return err
		}
		fbFile := fb.Path(d.Cfg.ModelsDir())
		if notesInstalled(fbFile) {
			// The fallback already serves: never download or replace it. The preferred row's disk failure is the truth.
			return err
		}
		fbFetch, fbPack, fperr := d.planNotesInstall(fb, fbFile)
		if fperr != nil {
			return fperr
		}
		if ferr := d.checkNotesInstallDisk(d.Cfg.ModelsDir(), fbFile, fb, fbFetch, fbPack); ferr != nil {
			return err // even the fallback does not fit: name the first failure
		}
		target, file, fallback, fetchModel, pack = fb, fbFile, config.NotesFallbackDisk, fbFetch, fbPack
	}
	// Single-flight under the lock (#225): two concurrent requests must not
	// run two fetch processes appending to the same .part file.
	d.notes.mu.Lock()
	defer d.notes.mu.Unlock()
	if d.notes.stopped {
		return fmt.Errorf("%w: the daemon is shutting down", ErrNotesInstall)
	}
	if d.notes.running {
		return fmt.Errorf("%w: a download is already running", ErrNotesInstall)
	}
	lock, err := lockPart(file + ".part.lock")
	if err != nil {
		return fmt.Errorf("%w: a download is already running (another ox-say owns the .part file)", ErrNotesInstall)
	}
	if d.notes.ctx == nil {
		d.notes.ctx, d.notes.cancel = context.WithCancel(context.Background())
	}
	// The target decides the fetch, whichever way it was chosen (id, pin, automatic pick or disk fallback): an MLX
	// model is a directory with a manifest and an engine pack, and never goes through the single-file command.
	if target.Engine == config.NotesEngineMLX {
		d.startMLXInstall(target, file, dest, fallback, script, pack, fetchModel, lock)
		return nil
	}
	cmd := exec.CommandContext(d.notes.ctx, script, "--notes", target.Files[0].Name, target.Files[0].SHA256, target.URL, dest)
	var tail bytes.Buffer
	cmd.Stderr = &tail
	// The fetch gets the lock as fd 3 and its own process group, so killing it
	// takes curl with it.
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if err := cmd.Start(); err != nil {
		_ = lock.Close()
		return fmt.Errorf("%w: %w", ErrNotesInstall, err)
	}
	_ = lock.Close() // the child's copy keeps the lock
	d.notes.running, d.notes.err, d.notes.code = true, "", ""
	d.notes.file, d.notes.bytes, d.notes.fallback = file, target.TotalBytes(), fallback
	d.notes.wg.Add(1)
	go d.runNotesInstall(d.notes.ctx, cmd, &tail)
	return nil
}

// checkNotesDisk refuses a download of want bytes (plus the margin) into dest
// that the disk cannot hold. A .part file from an earlier try already counts;
// a disk whose free space cannot be read does not block the download (the
// fetch itself fails loudly on a full disk), but the log says it was skipped.
func (d *Daemon) checkNotesDisk(dest, file string, want int64) error {
	need := notesDiskNeed(file, want)
	free, err := freeBytes(dest)
	if err != nil {
		d.log.Warn("notes model download: cannot read the free disk space, downloading without the check", slog.Any("error", err))
		return nil
	}
	if free < need {
		return fmt.Errorf("%w: not enough free disk space: %d GB needed, %d GB free",
			ErrNotesInstall, need>>30+1, free>>30)
	}
	return nil
}

// notesDiskNeed is the free space the rest of the model download needs: the model and a margin, less what a .part file
// from an earlier try already holds.
func notesDiskNeed(file string, want int64) int64 {
	need := want + notesDiskMargin
	if part := notesPartBytes(file + ".part"); part > 0 {
		need -= min(part, want)
	}
	return need
}

// planNotesInstall decides what an install of target has to do: fetch the model (not installed yet) and, for an MLX
// model, fetch the engine pack (not installed). "Already installed" is only the answer when neither is needed. An MLX
// model on a Mac no pack fits is refused here, before any disk is spent.
func (d *Daemon) planNotesInstall(target *config.NotesModelEntry, file string) (fetchModel bool, pack *config.NotesMLXPack, err error) {
	fetchModel = !notesInstalled(file)
	if target.Engine == config.NotesEngineMLX {
		if pack, err = d.notesPackToFetch(); err != nil {
			return false, nil, err
		}
	}
	if !fetchModel && pack == nil {
		return false, nil, fmt.Errorf("%w: the notes model is already installed", ErrNotesInstall)
	}
	return fetchModel, pack, nil
}

// checkNotesInstallDisk is the disk admission of an install: the GGUF's single file on the models volume, or an MLX
// install's model and pack on their own volumes (checkMLXInstallDisk).
func (d *Daemon) checkNotesInstallDisk(dest, file string, target *config.NotesModelEntry, fetchModel bool, pack *config.NotesMLXPack) error {
	if target.Engine == config.NotesEngineMLX {
		return d.checkMLXInstallDisk(dest, file, target, pack, fetchModel)
	}
	return d.checkNotesDisk(dest, file, target.TotalBytes())
}

// dirWritable reports whether a file can be created in dir. Only a permission refusal says no: any other error (the disk
// itself is full, say) leaves the question open and counts as writable, so the free-space check decides.
func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".write-probe-*")
	if err != nil {
		return !errors.Is(err, fs.ErrPermission)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// installFailure is installFailureCode, plus one look at the disk: curl's (23), "failure writing output", is what a full
// disk looks like to curl, and its text says nothing about the disk. When the models directory has less free space than
// the rest of the download needs, that (23) is a full disk, unless the directory also refuses the write: then the
// permissions are the cause the person can act on, not the space.
func (d *Daemon) installFailure(tail string) string {
	code := installFailureCode(tail)
	if code != "other" || !strings.Contains(tail, "curl: (23)") && !strings.Contains(tail, "curl exit 23") {
		return code
	}
	file, want, _ := d.notes.target()
	if file == "" {
		return code
	}
	dir := filepath.Dir(file)
	if !dirWritable(dir) {
		return code
	}
	if free, err := freeBytes(dir); err == nil && free < notesDiskNeed(file, want) {
		return "disk_full"
	}
	return code
}

func (d *Daemon) runNotesInstall(ctx context.Context, cmd *exec.Cmd, tail *bytes.Buffer) {
	defer d.notes.wg.Done()
	err := cmd.Wait()
	if err != nil && ctx.Err() == nil {
		// installFailure reads notes.target() — compute it before the lock.
		msg := installTail(tail.String())
		code := d.installFailure(msg)
		d.notes.mu.Lock()
		d.notes.err, d.notes.code = "The download failed: "+msg, code
		d.log.Warn("notes model download failed", slog.Any("error", err), slog.String("stderr", publicMessage(errors.New(msg), d.Cfg.Home)))
		d.notes.mu.Unlock()
	}
	d.notes.mu.Lock()
	defer d.notes.mu.Unlock()
	removePartLock(d.notes.file + ".part.lock")
	d.notes.running = false
}

// installTail is the last words of a fetch's stderr for a person: a progress
// meter redraws one line with carriage returns, so each line keeps only its
// final redraw, and empty lines go.
func installTail(raw string) string {
	var lines []string
	for _, line := range strings.Split(raw, "\n") {
		if i := strings.LastIndex(strings.TrimRight(line, "\r"), "\r"); i >= 0 {
			line = line[i+1:]
		}
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	msg := strings.Join(lines, "; ")
	if len(msg) > 300 {
		msg = msg[len(msg)-300:]
	}
	return msg
}

// StopNotesInstall ends a running model download with the daemon and waits for
// it; the .part file stays and the next download resumes it. Shutdown calls it.
func (d *Daemon) StopNotesInstall() {
	d.notes.mu.Lock()
	d.notes.stopped = true
	if d.notes.cancel != nil {
		d.notes.cancel()
	}
	d.notes.mu.Unlock()
	d.notes.wg.Wait()
}

// notesStatus reports the notes engine for /status. A runtime start failure
// surfaces as the supervisor's state plus last_error — never as
// "unsupported", which is a config-level judgement (#243).
func (d *Daemon) notesStatus() notesStatus {
	running, ierr, icode := d.notes.state()
	if ierr != "" {
		// The fetch's last words can name an absolute path (a destination, a
		// model file); /status gets the path-free text, the log kept the
		// raw stderr (#514).
		ierr = publicMessage(errors.New(ierr), d.Cfg.Home)
	}
	res := d.notesResolve()
	out := notesStatus{Installing: running, InstallErr: ierr, InstallCode: icode,
		Model: res.ID, Source: res.Source, Fallback: d.notesFallback(res), FallbackCause: res.FallbackCause,
		Engine: config.NotesEngineOf(res), EngineFallbacks: d.notesEngineFallbacks.Load()}
	// One evaluation serves availability, reason and the offered size: the installer can finish between two of them.
	blockCode, blockReason := notesBlockOf(d.Cfg, res)
	ext := d.notesExternalKnown() // a read of the memo only: /status never scans the process table
	out.InstallBytes = d.notesOfferBytes(res, blockCode)
	d.notes.mu.Lock()
	for _, r := range d.notes.reused {
		out.InstallReused = append(out.InstallReused, r.String())
	}
	d.notes.mu.Unlock()
	if d.fitDescribes(out.Engine) {
		out.Fit, out.FitReason = d.fitSnapshot()
		out.Offload = d.offloadSnapshot()
	}
	if running {
		if file, want, _ := d.notes.target(); file != "" && want > 0 {
			if got, ok := d.notes.progress(file); ok {
				out.ProgressPct = int(min(99, got*100/want))
			}
		}
	}
	readyCode, readyReason := notesReadyBlock(ext, blockCode, blockReason)
	if readyReason != "" {
		out.State, out.Reason, out.ReasonCode = stateNotesUnavailable, readyReason, readyCode
		return out
	}
	out.Available, out.State = true, engine.StateStopped
	if ext != nil {
		// Notes run on a server that is already up (pinned or discovered): /status names that server's model and
		// calls the engine external. The child's own state — a start failure, a taken port — says nothing about
		// notes that need no child, so it is not reported beside it.
		out.Engine, out.Model = notesEngineExternal, ext.Model
	} else if d.LLMSup != nil {
		st := d.LLMSup.Status()
		out.State, out.LastErr = st.State, st.LastErr
		if st.State == engine.StateFailed {
			// The last start was refused by the server check; say so instead of
			// showing a plain "stopped". Informational: a notes retry starts the
			// engine again (after the short backoff) and a success clears it.
			out.ReasonCode = notesReasonEngineFailed
			out.Reason = "The notes model did not start: its server check failed. Retry the notes to try again."
		}
		if strings.Contains(st.LastErr, notesPortTaken) {
			// A foreign listener holds the port: the app shows the same reason
			// as for a configured collision, and the meetings wait.
			out.Available, out.ReasonCode = false, config.NotesReasonPortBlocked
			out.Reason = fmt.Sprintf("The notes port %d is taken by another program; set OX_SAY_NOTES_PORT to a free port.", d.Cfg.NotesPort)
		}
	}
	if out.Available && out.ReasonCode == "" && d.notesMemWait.Load() > 0 {
		// Informational like notes_engine_failed: the notes can run, a chunk is waiting for the server's memory.
		// It never replaces a reason that is already set.
		out.ReasonCode, out.Reason = notesReasonWaitingForMemory, notesWaitingForMemory
	}
	return out
}

// notesBlockOf is NotesBlock; a variable so a test can count its evaluations.
var notesBlockOf = func(cfg *config.Config, res config.NotesResolution) (string, string) { return cfg.NotesBlock(res) }

// notesOfferBytes is what the install on offer would download, or 0 when none is: the Download of a fresh MLX install
// (the model is missing, and the pack with it when it is) or the upgrade from a stand-in — an installed legacy engine or
// a lower MLX tier — to the preferred MLX row (its files not yet on disk, plus the pack while it is missing). The app
// holds no catalog; this is its only size.
func (d *Daemon) notesOfferBytes(res config.NotesResolution, blockCode string) int64 {
	var target *config.NotesModelEntry
	if upgrade := d.notesAutomaticUpgradeTarget(res); upgrade != nil {
		target = upgrade
		if code, _ := d.Cfg.NotesBlock(config.NotesResolution{Entry: target, Host: res.Host, Installed: true}); code != "" && code != config.NotesReasonModelMissing {
			return 0
		}
	} else if blockCode == config.NotesReasonModelMissing && res.Entry != nil && res.Entry.Engine == config.NotesEngineMLX {
		target = res.Entry
	} else {
		return 0
	}
	fetchModel, pack, err := d.planNotesInstall(target, target.Path(d.Cfg.ModelsDir()))
	if err != nil {
		return 0
	}
	var n int64
	if fetchModel {
		n += target.TotalBytes()
	}
	if pack != nil {
		n += pack.Bytes
	}
	return n
}

// notesFallback is why the resolved model is not the automatic default:
// "disk" — an install fell back to the compact model because the standard one
// did not fit the disk, or the compact model is installed while the standard
// one still cannot fit the disk now. Anything else is no fallback.
func (d *Daemon) notesFallback(res config.NotesResolution) string {
	if running, _, _ := d.notes.state(); running {
		if _, _, fb := d.notes.target(); fb != "" {
			return fb
		}
	}
	if res.Fallback != "" {
		return res.Fallback
	}
	if res.Entry == nil || res.Entry.Kind != config.NotesKindCompact {
		return ""
	}
	if res.Source != config.NotesSourceAutomatic {
		return ""
	}
	target := config.NotesAutomaticEntry(config.NotesCatalog, res.Host)
	if target == nil || target.Kind != config.NotesKindStandard {
		return "" // a compact automatic target is a memory answer, not a disk fallback
	}
	fallback := config.NotesDiskFallback(config.NotesCatalog, target, res.Host)
	if fallback == nil || fallback.ID != res.Entry.ID {
		return ""
	}
	if notesInstalled(target.Path(d.Cfg.ModelsDir())) {
		return ""
	}
	free, err := freeBytes(d.Cfg.ModelsDir())
	if err != nil || free >= notesDiskNeed(target.Path(d.Cfg.ModelsDir()), target.TotalBytes()) {
		return ""
	}
	return config.NotesFallbackDisk
}

// notesInstalling is 1 while the notes model downloads.
func (d *Daemon) notesInstalling() int {
	if running, _, _ := d.notes.state(); running {
		return 1
	}
	return 0
}
