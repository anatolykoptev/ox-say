package daemon

// The MLX notes backend: the oMLX server run headless from the engine pack's own interpreter, serving the one
// model directory the resolution names. The key reaches it through its environment (an argv is readable by every
// process of the machine), the model is loaded explicitly once the server is healthy, and its runtime directory —
// where a prompt cache could keep meeting text — is removed before every spawn and after every observed exit.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// notesMLXBaseDir is the oMLX base path's name under the run dir.
const notesMLXBaseDir = "omlx"

// notesMLXProbeTokens bounds the enable_thinking readiness probe's answer.
const notesMLXProbeTokens = 16

type mlxBackend struct{}

func (mlxBackend) Name() string { return config.NotesEngineMLX }

// Bin is the pack's interpreter. The pack's bin/omlx launcher execs into it, and a pidfile naming the launcher would
// leave the real process (a multi-GB server) unmatched by the reaper after a daemon crash.
func (mlxBackend) Bin(cfg *config.Config) string {
	if abs, err := filepath.Abs(cfg.NotesMLXPython()); err == nil {
		return abs
	}
	return cfg.NotesMLXPython()
}

// Plan has no fit: the model is loaded whole by the server, and the context the notes ask for is fixed.
func (mlxBackend) Plan(d *Daemon, res config.NotesResolution) notesPlan {
	ctx := meeting.NotesContextTokens()
	return d.finishPlan(mlxBackend{}, res, notesPlan{model: res.Path, ctx: ctx, want: ctx})
}

// Args is `python -I -m omlx.cli serve` — isolated mode, so nothing of the user's site-packages or environment
// reaches the server's imports. --no-cache turns the SSD KV cache off (S0-e): it would write transcript-derived
// state to disk; the base path's removal stays as the second guard. The memory-guard mode is not set here (S0-h).
func (mlxBackend) Args(cfg *config.Config, port int, p notesPlan) []string {
	return []string{
		"-I", "-m", "omlx.cli", "serve",
		"--headless", "--host", voxLoopbackHost, "--port", strconv.Itoa(port),
		"--model-dir", notesMLXModelRoot(cfg, p.res), "--base-path", notesMLXBasePath(cfg),
		"--log-level", "warning",
		"--no-cache",
	}
}

// Env is the MLX start's pre-start step. The server's bearer key reaches it through the environment (a server started
// without one runs open): a key that cannot be read aborts the start, no child is launched without it. The runtime
// directory of an earlier run is removed first — a failure there aborts the start too, the files may hold meeting
// text. Offline and headless mode come with it.
func (mlxBackend) Env(cfg *config.Config) ([]string, error) {
	key, err := readNotesKeyFile(cfg)
	if err != nil {
		return nil, fmt.Errorf("notes: the MLX server is not started without its key: %w", err)
	}
	if err := clearNotesMLXBase(cfg); err != nil {
		return nil, fmt.Errorf("notes: cannot clear the MLX runtime directory: %w", err)
	}
	return []string{"HF_HUB_OFFLINE=1", "OMLX_HEADLESS=1", "OMLX_API_KEY=" + key}, nil
}

// Cleanup removes the runtime directory after the child's exit.
func (mlxBackend) Cleanup(cfg *config.Config, logger *slog.Logger) { removeNotesMLXBase(cfg, logger) }

// notesMLXModelRoot is the directory oMLX scans for models: the parent of the selected model directory, so a
// directory outside the models dir is visible and a same-named one inside it cannot be loaded instead. The served id
// (Model) is that directory's name.
func notesMLXModelRoot(cfg *config.Config, res config.NotesResolution) string {
	if res.Path == "" {
		return cfg.ModelsDir()
	}
	return filepath.Dir(filepath.Clean(res.Path))
}

// Model is the id oMLX knows a model by: its directory's name under --model-dir.
func (mlxBackend) Model(res config.NotesResolution) string {
	if res.Entry != nil && res.Entry.Dir != "" {
		return res.Entry.Dir
	}
	id := filepath.Base(filepath.Clean(res.Path))
	if id == "." || id == string(filepath.Separator) {
		return ""
	}
	return id
}

// Ready loads the model and checks the backend honours the contract's thinking switch. Either failing refuses the
// start with the reason: a server that cannot load the model serves nothing, and one that ignores
// enable_thinking:false would spend the notes budget on hidden reasoning.
func (b mlxBackend) Ready(ctx context.Context, base string, key func() (string, error), res config.NotesResolution) error {
	id := b.Model(res)
	if id == "" {
		return errors.New("notes: the MLX model directory is not named")
	}
	k, err := key()
	if err != nil {
		return fmt.Errorf("notes: the server key is unreadable: %w", err)
	}
	if err := mlxLoadModel(ctx, base, k, id); err != nil {
		return err
	}
	return mlxCheckThinkingOff(ctx, base, k, id)
}

// mlxHTTP is the authenticated requests' client: it never follows a redirect, so the key goes to the address the daemon
// chose and nowhere a response points to.
var mlxHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// mlxDo sends one authenticated request to the MLX server and returns the status and a bounded body.
func mlxDo(ctx context.Context, method, endpoint, key string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := mlxHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, err
}

func mlxLoadModel(ctx context.Context, base, key, id string) error {
	status, _, err := mlxDo(ctx, http.MethodPost, base+"/v1/models/"+url.PathEscape(id)+"/load", key, nil)
	switch {
	case err != nil:
		return fmt.Errorf("notes: the MLX server could not load model %q: %w", id, err)
	case status == http.StatusNotFound:
		return fmt.Errorf("notes: the MLX server could not load model %q: it answered %d, the model is not in its model directory", id, status)
	case status != http.StatusOK:
		return fmt.Errorf("notes: the MLX server could not load model %q: it answered %d", id, status)
	}
	return nil
}

// mlxCheckThinkingOff asks for one short completion with enable_thinking:false and refuses a server whose answer
// still carries reasoning: a separate reasoning block, or a think tag in the text.
func mlxCheckThinkingOff(ctx context.Context, base, key, id string) error {
	req, err := json.Marshal(map[string]any{
		"model": id, "max_tokens": notesMLXProbeTokens, "temperature": 0,
		"messages":             []map[string]string{{"role": "user", "content": "Reply with one word: ok"}},
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	})
	if err != nil {
		return err
	}
	status, data, err := mlxDo(ctx, http.MethodPost, base+"/v1/chat/completions", key, req)
	if err != nil {
		return fmt.Errorf("notes: the MLX server's readiness check failed: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("notes: the MLX server's readiness check answered %d", status)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Choices) == 0 {
		return errors.New("notes: the MLX server's readiness check sent an answer the daemon cannot read")
	}
	m := out.Choices[0].Message
	if strings.TrimSpace(m.ReasoningContent) != "" || strings.TrimSpace(m.Reasoning) != "" || strings.Contains(strings.ToLower(m.Content), "<think") {
		return errors.New("notes: the MLX server ignores chat_template_kwargs.enable_thinking:false (its answer carries reasoning), so it is not used")
	}
	return nil
}

// Progress: oMLX has no per-slot decode counter the daemon reads yet (S0-l); the caller falls back to the child's CPU
// time.
func (mlxBackend) Progress(context.Context, *Daemon, string) (moving, known bool) {
	return false, false
}

// Weights is the catalog manifest's sum, or — for the user's own directory — the sum of the files under it.
func (mlxBackend) Weights(res config.NotesResolution) int64 {
	if res.Entry != nil {
		return res.Entry.TotalBytes()
	}
	var total int64
	_ = filepath.WalkDir(res.Path, func(_ string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		if info, err := e.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// OnStartFailure: nothing to escalate. The MLX server loads one model whole; there is no fit target to raise and no
// smaller model swapped in behind the user's back.
func (mlxBackend) OnStartFailure(*Daemon, int64) bool { return false }

// notesMLXBasePath is the oMLX base path: settings, logs and the prompt cache the server writes.
func notesMLXBasePath(cfg *config.Config) string { return filepath.Join(cfg.RunDir(), notesMLXBaseDir) }

// clearNotesMLXBase removes the oMLX base path: the literal `omlx` entry of the run directory, through a handle on that
// directory, never following a link. The run directory itself must be a real directory of this user — one swapped for
// a symlink would make the removal land elsewhere. A missing run directory is nothing to clear.
func clearNotesMLXBase(cfg *config.Config) error {
	run := cfg.RunDir()
	if !filepath.IsAbs(run) {
		return nil
	}
	st, err := os.Lstat(run)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !st.IsDir():
		return errors.New("the run directory is not a plain directory")
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		return errors.New("the run directory belongs to another user")
	}
	root, err := os.OpenRoot(run)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(st, opened) {
		return errors.New("the run directory changed while it was opened")
	}
	if err := root.RemoveAll(notesMLXBaseDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// removeNotesMLXBase is clearNotesMLXBase after an observed child exit: a failure is logged, never silent — the
// directory may hold prompt-derived files.
func removeNotesMLXBase(cfg *config.Config, logger *slog.Logger) {
	if err := clearNotesMLXBase(cfg); err != nil && logger != nil {
		logger.Warn("notes: the MLX runtime directory could not be removed", slog.Any("error", err))
	}
}

// spawnedBackend is the backend and resolution of the child the daemon last planned, as the spawn decided them;
// llama.cpp before any plan.
func (d *Daemon) spawnedBackend() (notesBackend, config.NotesResolution) {
	sp := d.notesSpawnRecord()
	if !sp.set {
		return llamaBackend{}, config.NotesResolution{}
	}
	return notesBackendByName(sp.engine), sp.res
}

// notesCPUTimeProgressing is the engine-agnostic progress signal: the notes child's CPU time, read twice
// notesProgressProbe apart, grew. A decode in flight spends CPU; a wedged child, or one that is gone, does not.
func (d *Daemon) notesCPUTimeProgressing(ctx context.Context) bool {
	if d.LLMSup == nil {
		return false
	}
	pid := d.LLMSup.Status().PID
	if pid <= 0 {
		return false
	}
	before, err := notesProcessCPUTime(pid)
	if err != nil {
		return false
	}
	select {
	case <-time.After(notesProgressProbe):
	case <-ctx.Done():
		return false
	}
	if d.LLMSup.Status().PID != pid {
		return false // replaced under the probe: the old child's progress says nothing
	}
	after, err := notesProcessCPUTime(pid)
	return err == nil && after > before
}

// notesAnswers reports whether the notes child answers a one-token completion within notesAliveProbe: a healthy child
// that finished the timed-out request does, a wedged one (its decode slot never frees) does not.
func (d *Daemon) notesAnswers(ctx context.Context, base, model string) bool {
	key, err := d.notesKey()
	if err != nil {
		return false
	}
	body := map[string]any{
		"max_tokens": 1, "temperature": 0,
		"messages":             []map[string]string{{"role": "user", "content": "ok"}},
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	}
	if model != "" {
		body["model"] = model
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, notesAliveProbe)
	defer cancel()
	status, _, err := mlxDo(pctx, http.MethodPost, base+"/v1/chat/completions", key, raw)
	return err == nil && status == http.StatusOK
}

// notesMLXDirError is the static gate of a user's own MLX model folder: it holds a config.json that names a model_type
// the notes engine serves. The sentence is the 400's reason; "" accepts. A folder with no readable config.json is not
// a model at all and keeps the folder sentence every directory got before.
func notesMLXDirError(path string) string {
	raw, err := os.ReadFile(filepath.Join(path, "config.json"))
	if err != nil {
		return "The model path is a folder or a device, not a model file."
	}
	var cfg struct {
		ModelType string `json:"model_type"`
	}
	if json.Unmarshal(raw, &cfg) != nil || cfg.ModelType == "" {
		return "The model folder's config.json names no model_type."
	}
	if !config.NotesMLXModelTypeAllowed(cfg.ModelType) {
		return "The notes engine does not serve this kind of model; the folder's config.json names a model_type it cannot run."
	}
	return ""
}

// notesMLXDirVerdict is the own-model check for an MLX folder: the static gate, then the same memory limit a GGUF
// gets. There is no trial child — the manifest and the load are the install and the start's checks, and a start that
// cannot load the model refuses with its reason.
func (d *Daemon) notesMLXDirVerdict(path string) notesModelTrial {
	var out notesModelTrial
	if why := notesMLXDirError(path); why != "" {
		out.Reason, out.status = why, http.StatusBadRequest
		return out
	}
	var cfg struct {
		ModelType string `json:"model_type"`
	}
	if raw, err := os.ReadFile(filepath.Join(path, "config.json")); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	out.Architecture = cfg.ModelType
	out.Bytes = mlxBackend{}.Weights(config.NotesResolution{Path: path})
	ram := d.Cfg.HostMemoryBytes
	switch {
	case ram == 0:
		out.Reason, out.status = "This Mac's memory size could not be read; the model cannot be checked.", http.StatusBadRequest
	case out.Bytes > int64(ram*notesOwnRAMShare/10):
		out.Reason = fmt.Sprintf("The model folder is %.1f GB; a notes model must fit in %d%% of this Mac's %d GB of memory.",
			float64(out.Bytes)/1e9, notesOwnRAMShare*10, ram>>30)
		out.status = http.StatusBadRequest
	default:
		out.OK = true
	}
	return out
}
