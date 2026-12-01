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
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	return d.finishPlan(res, notesPlan{model: res.Path, ctx: ctx, want: ctx})
}

// Args is `python -I -m omlx.cli serve` — isolated mode, so nothing of the user's site-packages or environment
// reaches the server's imports. The SSD prompt cache and the memory-guard mode are not set here: their flags are
// confirmed against the pinned build by the engine spike (S0-e, S0-h); the base path's removal is what keeps cached
// meeting text off the disk meanwhile.
func (mlxBackend) Args(cfg *config.Config, port int, _ notesPlan) []string {
	return []string{
		"-I", "-m", "omlx.cli", "serve",
		"--headless", "--host", voxLoopbackHost, "--port", strconv.Itoa(port),
		"--model-dir", cfg.ModelsDir(), "--base-path", notesMLXBasePath(cfg),
		"--log-level", "warning",
	}
}

// Env: the server's bearer key (a server started without one runs open, which the start's auth check refuses),
// offline mode and headless mode.
func (mlxBackend) Env(_ *config.Config, key string) []string {
	env := []string{"HF_HUB_OFFLINE=1", "OMLX_HEADLESS=1"}
	if key != "" {
		env = append(env, "OMLX_API_KEY="+key)
	}
	return env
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
	resp, err := http.DefaultClient.Do(req)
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

// clearNotesMLXBase removes the oMLX base path. A relative path is never touched (an unset home would make it
// relative to the working directory).
func clearNotesMLXBase(cfg *config.Config) error {
	base := notesMLXBasePath(cfg)
	if !filepath.IsAbs(base) {
		return nil
	}
	return os.RemoveAll(base)
}

// removeNotesMLXBase is clearNotesMLXBase after an observed child exit: a failure is logged, never silent — the
// directory may hold prompt-derived files.
func removeNotesMLXBase(cfg *config.Config, logger *slog.Logger) {
	if err := clearNotesMLXBase(cfg); err != nil && logger != nil {
		logger.Warn("notes: the MLX runtime directory could not be removed", slog.Any("error", err))
	}
}

// spawnedBackend is the backend and resolution of the child the daemon last planned; llama.cpp before any plan.
func (d *Daemon) spawnedBackend() (notesBackend, config.NotesResolution) {
	sp := d.notesSpawnRecord()
	if !sp.set {
		return llamaBackend{}, config.NotesResolution{}
	}
	return notesBackendFor(sp.res), sp.res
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
