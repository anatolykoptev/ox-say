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

// MetalSource is the pack's own interpreter: an MLX install has no ox-llm to ask.
func (b mlxBackend) MetalSource(cfg *config.Config) metalSource {
	return metalSource{Bin: b.Bin(cfg), Args: []string{"-I", "-c", mlxMetalScript}, Parse: parseMetalBytes}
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

// mlxThinkingOffFields are the top-level fields oMLX needs, beside chat_template_kwargs.enable_thinking:false, to turn
// reasoning off for the model it serves. Templates differ in the switch they read: Qwen's reads enable_thinking, Inkling's
// chat_template.jinja has no enable_thinking and reads reasoning_effort (default 0.9, "none" is 0). oMLX's OpenAI-style
// reasoning_effort:"none" sets enable_thinking:false AND forwards the effort to the template, so one field covers both
// (api/utils.py merge_reasoning_effort_chat_template_kwargs); thinking_budget:0 ends a reasoning phase an
// effort-ignoring template would still open. One definition: production requests and the readiness probe use it.
func mlxThinkingOffFields() map[string]any {
	return map[string]any{"reasoning_effort": "none", "thinking_budget": 0}
}

func (mlxBackend) ThinkingOff() map[string]any { return mlxThinkingOffFields() }

// mlxCheckThinkingOff asks for one short completion with the same thinking-off fields production sends and refuses a
// server whose answer still carries reasoning: a separate reasoning block, or a think tag in the text.
func mlxCheckThinkingOff(ctx context.Context, base, key, id string) error {
	body := meeting.ThinkingOffFields(mlxThinkingOffFields()) // the same builder production's request uses
	body["model"], body["max_tokens"], body["temperature"] = id, notesMLXProbeTokens, 0
	body["messages"] = []map[string]string{{"role": "user", "content": "Reply with one word: ok"}}
	req, err := json.Marshal(body)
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
		return errors.New("notes: the MLX server ignores the thinking-off request (enable_thinking:false, reasoning_effort:none, thinking_budget:0; its answer carries reasoning), so it is not used")
	}
	return nil
}

// Progress: oMLX has no per-slot decode counter the daemon reads yet (S0-l); the caller falls back to the child's CPU
// time.
func (mlxBackend) Progress(context.Context, *Daemon, string) (moving, known bool) {
	return false, false
}

// Weights is the catalog manifest's sum, or — for the user's own directory — the size of the weight files admission
// accepts (mlxWeightFiles): the same enumeration, so the memory gate sees what the load will read.
func (mlxBackend) Weights(res config.NotesResolution) int64 {
	if res.Entry != nil {
		return res.Entry.TotalBytes()
	}
	_, total := mlxWeightFiles(res.Path)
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
	body := meeting.ThinkingOffFields(mlxThinkingOffFields())
	body["max_tokens"], body["temperature"] = 1, 0
	body["messages"] = []map[string]string{{"role": "user", "content": "ok"}}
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

// mlxConfigMaxBytes bounds the metadata files read from a user's folder: a config.json or weights index is kilobytes.
const mlxConfigMaxBytes = 1 << 20

// mlxFolderRefusal is the sentence for a folder that is not a model at all (no readable config.json): the one every
// directory got before MLX folders were admitted.
const mlxFolderRefusal = "The model path is a folder or a device, not a model file."

// mlxMetaBeforeOpen is a test seam: called with the path right before a metadata file is opened.
var mlxMetaBeforeOpen func(path string)

// readMLXMeta reads a small metadata file of an MLX folder: a regular file (or a link to one — Hugging Face snapshot
// folders link their files), at most mlxConfigMaxBytes. The file is opened without blocking and the OPENED file is
// checked, so a FIFO or device swapped in after any earlier look cannot block the daemon, and nothing larger than the
// bound is read.
func readMLXMeta(path string) ([]byte, error) {
	if mlxMetaBeforeOpen != nil {
		mlxMetaBeforeOpen(path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if st.Size() > mlxConfigMaxBytes {
		return nil, errors.New("too large")
	}
	data, err := io.ReadAll(io.LimitReader(f, mlxConfigMaxBytes+1))
	if err != nil || len(data) > mlxConfigMaxBytes {
		return nil, errors.New("too large")
	}
	return data, nil
}

// mlxWeightFile is one weights file of a user's MLX folder.
type mlxWeightFile struct {
	Name string
	Size int64
}

// mlxWeightFiles is the one enumeration of a folder's weights: the non-empty regular *.safetensors files, links to
// regular files followed (Hugging Face snapshots link their shards). Admission counts them and the memory gate sizes
// them from this same list.
func mlxWeightFiles(dir string) ([]mlxWeightFile, int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0
	}
	var files []mlxWeightFile
	var total int64
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".safetensors") {
			continue
		}
		if st, err := os.Stat(filepath.Join(dir, e.Name())); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			files = append(files, mlxWeightFile{e.Name(), st.Size()})
			total += st.Size()
		}
	}
	return files, total
}

// mlxFolder is what the admission gate learned about a user's MLX folder, parsed once.
type mlxFolder struct {
	ModelType string
	Bytes     int64 // the weight files' size, from mlxWeightFiles
}

// inspectMLXFolder reads the folder's config.json and weights: a model_type the notes engine serves, at least one
// weights file, and — when model.safetensors.index.json lists shards — every listed shard. The sentence is the 400's
// reason; "" accepts. A folder with no usable config.json keeps the folder sentence every directory got before.
func inspectMLXFolder(path string) (mlxFolder, string) {
	var out mlxFolder
	raw, err := readMLXMeta(filepath.Join(path, "config.json"))
	if err != nil {
		return out, mlxFolderRefusal
	}
	var cfg struct {
		ModelType string `json:"model_type"`
	}
	if json.Unmarshal(raw, &cfg) != nil || cfg.ModelType == "" {
		return out, "The model folder's config.json names no model_type."
	}
	out.ModelType = cfg.ModelType
	if !config.NotesMLXModelTypeAllowed(cfg.ModelType) {
		return out, "The notes engine does not serve this kind of model; the folder's config.json names a model_type it cannot run."
	}
	files, total := mlxWeightFiles(path)
	if len(files) == 0 {
		return out, "The model folder has no .safetensors weights."
	}
	out.Bytes = total
	// A catalog model must be the catalog's own: the manifest the install checks, file by file and byte by byte.
	if e := config.NotesEntryForPath(config.NotesCatalog, path); e != nil && e.Dir != "" && !notesManifestComplete(path, e) {
		return out, "The model folder is not a complete copy of the catalog model it is named after."
	}
	indexPath := filepath.Join(path, "model.safetensors.index.json")
	if _, err := os.Lstat(indexPath); err == nil { // present, whatever it points at: a dangling link is an unusable index
		idx, err := readMLXMeta(indexPath)
		if err != nil {
			return out, "The model folder's weights index cannot be read."
		}
		var index struct {
			WeightMap map[string]string `json:"weight_map"`
		}
		if json.Unmarshal(idx, &index) != nil {
			return out, "The model folder's weights index is not valid."
		}
		if len(index.WeightMap) == 0 {
			return out, "The model folder's weights index lists no files."
		}
		for _, shard := range index.WeightMap {
			if shard != filepath.Base(shard) || shard == "." || shard == ".." {
				return out, "The model folder's weights index names a file outside the folder."
			}
			if st, err := os.Stat(filepath.Join(path, shard)); err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
				return out, "The model folder is missing weight files its index lists."
			}
		}
	}
	return out, ""
}

// notesMLXDirVerdict is the own-model check for an MLX folder, run before the PUT saves the choice and stops the
// running engine: the folder's own gate (config.json, family, weights), the MLX backend's host gate (Apple Silicon,
// macOS floor, the engine pack installed — NotesBlock's verdicts, with the folder as the resolved model) and the same
// memory limit a GGUF gets. There is no trial child — the manifest and the load are the install and the start's
// checks, and a start that cannot load the model refuses with its reason. A refusal changes nothing.
func (d *Daemon) notesMLXDirVerdict(path string) notesModelTrial {
	var out notesModelTrial
	refuse := func(why string) notesModelTrial {
		out.Reason, out.status = why, http.StatusBadRequest
		return out
	}
	folder, why := inspectMLXFolder(path)
	if why != "" {
		return refuse(why)
	}
	out.Architecture = folder.ModelType
	res := config.NotesResolution{Source: config.NotesSourceSaved, ID: config.NotesCustomID, Path: path, Installed: true, Host: d.Cfg.NotesHost()}
	if code, reason := d.Cfg.NotesBlock(res); notesUnsupportedHostCode(code) || code == config.NotesReasonEngineMissing {
		return refuse(reason)
	}
	out.Bytes = folder.Bytes
	ram := d.Cfg.HostMemoryBytes
	switch {
	case ram == 0:
		return refuse("This Mac's memory size could not be read; the model cannot be checked.")
	case out.Bytes > int64(ram*notesOwnRAMShare/10):
		return refuse(fmt.Sprintf("The model folder is %.1f GB; a notes model must fit in %d%% of this Mac's %d GB of memory.",
			float64(out.Bytes)/1e9, notesOwnRAMShare*10, ram>>30))
	}
	out.OK = true
	return out
}
