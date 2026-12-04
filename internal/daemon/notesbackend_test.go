package daemon

// The notes backends behind one interface: the MLX (oMLX) child, the llama.cpp child's unchanged behaviour, and
// every llama-only path the MLX engine must not inherit. The MLX child is the test binary re-exec'd as a fake oMLX
// server (testutil/fakemlx.go) running from a stand-in pack interpreter, so the real spawn, key, Verify and reaper
// wiring is exercised end to end.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/meeting"
	"github.com/anatolykoptev/ox-say/internal/testutil"
)

// mlxTestRows are two MLX catalog rows (the shipped catalog has none until its rows land): A is selectable, B is the
// model a switch moves to.
func mlxTestRows() []config.NotesModelEntry {
	row := func(id, dir, kind string) config.NotesModelEntry {
		return config.NotesModelEntry{
			ID: id, Kind: kind, Name: id, Engine: config.NotesEngineMLX, Dir: dir,
			Files: []config.NotesFile{
				{Name: "model.safetensors", Bytes: mlxWeightsSize, SHA256: strings.Repeat("a", 64)},
				{Name: "config.json", Bytes: int64(len(mlxConfigJSON("qwen3_5"))), SHA256: strings.Repeat("b", 64)},
			},
			URL:         "https://huggingface.co/example/" + dir + "/resolve/0123456789abcdef0123456789abcdef01234567",
			MinMemoryGB: 16, MinMacOS: 15, Arch: "arm64",
		}
	}
	return []config.NotesModelEntry{
		row("mlx-a", "mlx-a-dir", config.NotesKindStandard),
		row("mlx-b", "mlx-b-dir", config.NotesKindCompact),
	}
}

func withMLXCatalog(t *testing.T) {
	t.Helper()
	old := config.NotesCatalog
	config.NotesCatalog = append(mlxTestRows(), old...)
	t.Cleanup(func() { config.NotesCatalog = old })
}

// mlxPack lays out a stand-in pack: the interpreter is the test binary (symlinked, so the daemon spawns a path that
// is not the test binary's own, the way the real interpreter is not ox-llm).
func mlxPack(t *testing.T, dir string) string {
	t.Helper()
	pack := filepath.Join(dir, "pack")
	py := filepath.Join(pack, "python", "bin", "python3")
	if err := os.MkdirAll(filepath.Dir(py), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.Args[0], py); err != nil {
		t.Fatal(err)
	}
	return pack
}

// mlxHost makes the config an Apple Silicon Mac on macOS 26.2 with the stand-in pack and a dummy ox-llm: the static
// notes binary is NOT the interpreter the MLX server runs from.
func mlxHost(t *testing.T, dir string) func(*config.Config) {
	llm := filepath.Join(dir, "ox-llm")
	if err := os.WriteFile(llm, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(c *config.Config) {
		c.HostArch, c.HostMacOSMajor, c.HostMacOSMinor = "arm64", 26, 2
		c.HostMemoryBytes = 32 << 30
		c.GPUMemory = config.GPUMemoryUnified
		c.NotesBin, c.NotesPackagedBin = llm, llm
		c.NotesMLXPackDir = filepath.Join(dir, "pack")
	}
}

func saveNotesChoice(t *testing.T, home, id string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeNotesChoice(home, config.NotesChoice{ID: id}); err != nil {
		t.Fatal(err)
	}
}

// startMLXFake is a meeting daemon whose notes engine resolves to the MLX row mlx-a and runs the fake oMLX child.
// withModels puts both rows' model directories on disk under the models dir, each with its config.json.
func startMLXFake(t *testing.T, withModels bool, edits ...func(*config.Config)) (*Daemon, http.Handler, string) {
	t.Helper()
	withMLXCatalog(t)
	dir := t.TempDir()
	t.Setenv("OXSAY_FAKE_MLX", "1")
	t.Setenv("OXSAY_FAKE_DIR", dir)
	t.Setenv("OXSAY_FAKE_MLX_REQLOG", filepath.Join(dir, "mlx-req.log"))
	oldProbe, oldWarm := notesGPUWired, notesGPUWarmup
	notesGPUWired = func(metalSource) (uint64, uint64) { return 0, 0 }
	notesGPUWarmup = func(metalSource) {}
	t.Cleanup(func() { notesGPUWired, notesGPUWarmup = oldProbe, oldWarm })
	mlxPack(t, dir)
	host := mlxHost(t, dir)
	d, mux := meetingFixture(t, func(c *config.Config) {
		host(c)
		for _, e := range edits {
			e(c)
		}
	})
	if withModels {
		if err := os.MkdirAll(d.Cfg.ModelsDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"mlx-a-dir", "mlx-b-dir"} {
			mlxModelDir(t, filepath.Join(d.Cfg.ModelsDir(), name), "qwen3_5")
		}
	}
	saveNotesChoice(t, d.Cfg.Home, "mlx-a")
	return d, mux, dir
}

// mlxWeightsSize is the size of the test models' weights file; the catalog rows pin it, so a directory made by
// mlxModelDir is a complete install of its row.
const mlxWeightsSize = 64

func mlxConfigJSON(modelType string) string { return `{"model_type":"` + modelType + `"}` }

// mlxModelDir makes a model directory with a config.json of the given model_type and one weights file.
func mlxModelDir(t *testing.T, dir, modelType string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(mlxConfigJSON(modelType)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model.safetensors"), make([]byte, mlxWeightsSize), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mlxStamps(t *testing.T, dir, kind string) []string {
	t.Helper()
	marks, err := filepath.Glob(filepath.Join(dir, "mlx-"+kind+"-*"))
	if err != nil {
		t.Fatal(err)
	}
	return marks
}

// (1) The key rides the child's environment, never its argv, and the environment is built per spawn after Prepare:
// the second Prepare's key is the one the next child gets.
// Mutation: mlxBackend.Args, append "--api-key <key>" to the argv -> RED.
func TestNotesBackendMLXKeyIsInTheEnvNeverTheArgv(t *testing.T) {
	// Serial: swaps config.NotesCatalog, a parallel test would race every reader of it.
	withMLXCatalog(t)
	dir := t.TempDir()
	mlxPack(t, dir)
	cfg := testCfg(t, dir)
	mlxHost(t, dir)(cfg)
	cfg.NotesPort = testutil.FreePort(t)
	saveNotesChoice(t, cfg.Home, "mlx-a")
	ec := notesEngineConfig(cfg, nil, nil)
	if ec.EnvFunc == nil || ec.BinFunc == nil {
		t.Fatalf("the notes engine config has no per-spawn BinFunc/EnvFunc (BinFunc nil=%v, EnvFunc nil=%v)", ec.BinFunc == nil, ec.EnvFunc == nil)
	}
	keyOf := func() string {
		raw, err := os.ReadFile(filepath.Join(cfg.RunDir(), notesKeyFile))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	if err := ec.Prepare(); err != nil {
		t.Fatal(err)
	}
	first := keyOf()
	args := ec.Args(cfg.NotesPort)
	for i, a := range args {
		if strings.Contains(a, first) {
			t.Fatalf("the key is in the MLX argv (element %d, after %q)", i, args[max(i-1, 0)]) // never the value itself
		}
	}
	for _, want := range []string{"serve", "--headless", "--model-dir", "--base-path", "--port", "--no-cache"} {
		if !slices.Contains(args, want) {
			t.Fatalf("the MLX argv %v lacks %s", args, want)
		}
	}
	if got := notesFlagValue(args, "--base-path"); got != filepath.Join(cfg.RunDir(), "omlx") {
		t.Fatalf("--base-path = %q, want the run dir's omlx", got)
	}
	if got, want := ec.BinFunc(), filepath.Join(dir, "pack", "python", "bin", "python3"); got != want {
		t.Fatalf("the MLX child's binary = %q, want the pack interpreter %q", got, want)
	}
	env, err := ec.EnvFunc()
	if err != nil || !slices.Contains(env, "OMLX_API_KEY="+first) {
		t.Fatalf("the env lacks the spawn's key (err %v)", err)
	}
	if err := ec.Prepare(); err != nil {
		t.Fatal(err)
	}
	second := keyOf()
	if second == first {
		t.Fatal("Prepare did not rotate the key")
	}
	if env, err := ec.EnvFunc(); err != nil || !slices.Contains(env, "OMLX_API_KEY="+second) || slices.Contains(env, "OMLX_API_KEY="+first) {
		t.Fatalf("the env after the second Prepare must carry the NEW key (err %v)", err)
	}
}

// (2) A server that answers a keyless /v1/models is running open: the start fails and the meeting text never goes
// to it.
// Mutation: skip the auth Verify for the MLX engine -> RED (the open server is used).
func TestNotesBackendMLXOpenServerFailsTheStart(t *testing.T) {
	t.Setenv("OXSAY_FAKE_MLX_OPEN", "1")
	d, _, _ := startMLXFake(t, true)
	_, err := d.LLMSup.EnsureReady(context.Background())
	if err == nil || !engine.IsVerifyRefusal(err) || !strings.Contains(err.Error(), "running open") {
		t.Fatalf("EnsureReady = %v; want a verify refusal saying the server runs open", err)
	}
}

// (3) A 404 on the model load is not Ready, and the reason names the load.
// Mutation: mlxBackend.Ready, return nil without the load POST -> RED.
func TestNotesBackendMLXLoad404IsNotReady(t *testing.T) {
	d, _, _ := startMLXFake(t, false) // the model is not under the models dir: the server answers 404
	_, err := d.LLMSup.EnsureReady(context.Background())
	if err == nil || !strings.Contains(err.Error(), "load") || !strings.Contains(err.Error(), "404") {
		t.Fatalf("EnsureReady = %v; want a refusal that names the failed load and its 404", err)
	}
	if st := d.LLMSup.Status().State; st == engine.StateReady {
		t.Fatalf("the engine is %s after a failed load", st)
	}
}

// (4) Switching the saved MLX id while idle recycles the resident child; the same id does not. The MLX argv carries
// no -m, so the old comparison saw nothing to compare.
// Mutation: notesStaleChild, restore the `-m` comparison (return nil when the argv has no -m) -> RED.
func TestNotesStaleChildRecyclesOnAnMLXModelSwitch(t *testing.T) {
	d, _, dir := startMLXFake(t, true)
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("the MLX child did not start: %v", err)
	}
	if err := d.notesStaleChild(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := d.LLMSup.Status().State; st != engine.StateReady {
		t.Fatalf("an unchanged choice recycled the child (state %s)", st)
	}
	saveNotesChoice(t, d.Cfg.Home, "mlx-b")
	if err := d.notesStaleChild(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := d.LLMSup.Status(); st.State != engine.StateStopped {
		t.Fatalf("after switching mlx-a to mlx-b the child is %s, want it recycled", st.State)
	}
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "mlx-req.log")); !strings.Contains(string(raw), "load mlx-b-dir") {
		t.Fatalf("the respawned child did not load mlx-b-dir; requests: %q", raw)
	}
}

// (5) A server whose progress signal is unknown (no /slots) is judged by the child's CPU time: a decode that burns
// CPU is slow, not down, so the chunk is split; a child that sleeps is wedged. An unknown signal is never "down".
// Mutation: llmChat.Complete/notesProgressing, treat known=false as not progressing -> the burning row goes RED.
func TestNotesProgressUnknownSignalFallsBackToCPUTime(t *testing.T) {
	for _, tc := range []struct {
		name, burn string
		wantSlow   bool
	}{
		{"decoding: the CPU advances", "1", true},
		{"wedged: the CPU sleeps", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OXSAY_FAKE_MLX_HANG_MS", "30000")
			t.Setenv("OXSAY_FAKE_MLX_HANG_AFTER", "1") // the readiness probe answers; the notes call hangs
			t.Setenv("OXSAY_FAKE_MLX_BURN", tc.burn)
			d, _, _ := startMLXFake(t, true)
			shortNotesCallTimeout(t)
			keep := notesProgressProbe
			notesProgressProbe = 300 * time.Millisecond
			t.Cleanup(func() { notesProgressProbe = keep })
			_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
			var slow *meeting.AnswerTimeoutError
			var down *meeting.EngineDownError
			switch {
			case tc.wantSlow && !errors.As(err, &slow):
				t.Fatalf("err = %v (%T); a decode that advances the CPU must be the too-long mark, not engine-down", err, err)
			case !tc.wantSlow && (!errors.As(err, &down) || down.Reason != meeting.FailNotesEngineTimeout):
				t.Fatalf("err = %v (%T); a child whose CPU is idle must be engine-down", err, err)
			}
		})
	}
}

// (6) The weights of an MLX directory are its manifest (catalog) sum or, for the user's own directory, the files'
// sum — never the directory's own st_size, which made the room gate see about nothing.
// Mutation: mlxBackend.Weights, return the directory's own size -> RED.
func TestNotesBackendMLXWeightsAreTheManifestSum(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "own-model")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]int{"a.safetensors": 3000, "config.json": 120, "sub/tokenizer.json": 80} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	custom := config.NotesResolution{Source: config.NotesSourceEnv, ID: config.NotesCustomID, Path: dir, Installed: true}
	if b := notesBackendFor(custom); b.Name() != config.NotesEngineMLX {
		t.Fatalf("a custom directory runs on %q, want mlx", b.Name())
	} else if got := b.Weights(custom); got != 3000 {
		t.Fatalf("custom directory weights = %d, want 3000 (the weight files' sum, not the directory inode)", got)
	}
	row := mlxTestRows()[0]
	cat := config.NotesResolution{Source: config.NotesSourceSaved, ID: row.ID, Entry: &row, Path: dir, Installed: true}
	if got := notesBackendFor(cat).Weights(cat); got != 88 {
		t.Fatalf("catalog row weights = %d, want its manifest sum 88 whatever is on disk", got)
	}
}

// (7) The oMLX base path holds prompt-derived cache files: it is removed before a spawn and after the observed
// exit.
// Mutation: drop the OnExit removal of the base path -> RED.
func TestNotesMLXBasePathIsRemovedBeforeASpawnAndAfterTheExit(t *testing.T) {
	d, _, dir := startMLXFake(t, true)
	base := filepath.Join(d.Cfg.RunDir(), "omlx")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "old.bin"), []byte("an earlier run's transcript"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("the MLX child did not start: %v", err)
	}
	if got := mlxStamps(t, dir, "base"); len(got) != 1 {
		t.Fatalf("base stamps = %v, want 1", got)
	} else if raw, _ := os.ReadFile(got[0]); string(raw) != "clean" {
		t.Fatalf("the child found %q in its base path; the earlier run's files must be gone before the spawn", raw)
	}
	if _, err := os.Stat(filepath.Join(base, "cache", "kv.bin")); err != nil {
		t.Fatalf("the child wrote no cache file: %v", err)
	}
	pid := d.LLMSup.Status().PID
	if err := d.LLMSup.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	testutil.WaitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(base)
		return errors.Is(err, os.ErrNotExist)
	}, "the base path to be removed after the stop (pid "+strconv.Itoa(pid)+")")
}

// (8) /status names the engine that serves the notes, and the llama-only plan labels stay empty for MLX — also when
// an earlier llama.cpp start left its label behind. A substitution keeps its cause.
// Mutation: notesStatus, drop the Engine field -> RED.
func TestNotesStatusNamesTheEngineAndKeepsFitEmptyForMLX(t *testing.T) {
	d, _, _ := startMLXFake(t, true)
	d.fit.mu.Lock()
	d.fit.fit, d.fit.why = fitFull, "left by an earlier llama.cpp start"
	d.fit.offload = &notesOffload{GPULayers: 33, TotalLayers: 33}
	d.fit.spawn = notesSpawn{set: true, resPath: "/old.gguf", model: "/old.gguf", res: config.NotesResolution{ID: config.NotesCustomID, Path: "/old.gguf"}}
	d.fit.mu.Unlock()
	st := d.notesStatus()
	if st.Engine != config.NotesEngineMLX || st.Model != "mlx-a" {
		t.Fatalf("status engine=%q model=%q, want mlx / mlx-a", st.Engine, st.Model)
	}
	if st.Fit != "" || st.FitReason != "" || st.Offload != nil {
		t.Fatalf("fit=%q reason=%q offload=%v; an MLX engine has neither", st.Fit, st.FitReason, st.Offload)
	}
}

// (8b) A saved MLX choice on an Intel host runs the llama.cpp row — said out loud: the fallback, its cause and the
// engine are in /status, one log line and one counted fallback per start.
// Mutation: notesStatus, drop the FallbackCause field -> RED.
func TestNotesFallbackIsReportedLoggedAndCounted(t *testing.T) {
	d, _, _ := startMLXFake(t, true, func(c *config.Config) {
		c.HostArch, c.HostMacOSMajor, c.HostMacOSMinor = "amd64", 14, 0
	})
	st := d.notesStatus()
	if st.Fallback != config.NotesFallbackLegacyEngine || st.FallbackCause != config.NotesFallbackCauseUnsupportedArch || st.Engine != config.NotesEngineLlamaCpp {
		t.Fatalf("status fallback=%q cause=%q engine=%q, want legacy_engine / unsupported_arch / llamacpp", st.Fallback, st.FallbackCause, st.Engine)
	}
	if n := d.notesEngineFallbacks.Load(); n != 0 {
		t.Fatalf("counter = %d before any start", n)
	}
	d.notesSpawnPlan()
	if n := d.notesEngineFallbacks.Load(); n != 1 {
		t.Fatalf("notes_engine_fallback counter = %d after one start, want 1", n)
	}
	if !testLogSaw(t, "notes_engine_fallback") {
		t.Fatal("no notes_engine_fallback log line")
	}
	if d.notesStatus().EngineFallbacks != 1 {
		t.Fatal("/status does not carry the counter")
	}
}

// (9) The endpoint names the model by the catalog id; the oMLX child knows it by its directory. The proxied body's
// model is rewritten, and every other field passes through.
// Mutation: llmProxy, skip the model rewrite -> RED.
func TestLLMEndpointRewritesTheModelForMLX(t *testing.T) {
	d, mux, dir := startMLXFake(t, true)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	rec := llmReq(mux, http.MethodPost, "/v1/chat/completions", d.currentLLMKey(),
		`{"model":"mlx-a","messages":[{"role":"user","content":"hi"}],"temperature":0.7}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat -> %d %s", rec.Code, rec.Body)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "mlx-req.log"))
	var chat string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "chat body=") && strings.Contains(line, `"hi"`) {
			chat = line
		}
	}
	if !strings.Contains(chat, `"model":"mlx-a-dir"`) || strings.Contains(chat, `"model":"mlx-a"`) {
		t.Fatalf("the child saw %q; want model rewritten to its directory name mlx-a-dir", chat)
	}
	if !strings.Contains(chat, `"temperature":0.7`) {
		t.Fatalf("the rewrite dropped a client field: %q", chat)
	}
}

// (11) A backend that ignores enable_thinking:false would spend the notes budget on hidden reasoning: it is refused,
// not used. The fake honours the knob unless told to ignore it.
// Mutation: mlxBackend.Ready, drop the enable_thinking probe -> RED.
func TestNotesMLXRefusesAServerThatIgnoresEnableThinking(t *testing.T) {
	t.Setenv("OXSAY_FAKE_MLX_IGNORE_THINKING", "1")
	d, _, _ := startMLXFake(t, true)
	_, err := d.LLMSup.EnsureReady(context.Background())
	if err == nil || !engine.IsVerifyRefusal(err) || !strings.Contains(err.Error(), "thinking") {
		t.Fatalf("EnsureReady = %v; want a verify refusal that names enable_thinking", err)
	}
}

// ... and a server that honours it is used (the probe is not a blanket refusal).
func TestNotesMLXUsesAServerThatHonoursEnableThinking(t *testing.T) {
	d, _, _ := startMLXFake(t, true)
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("a server that honours enable_thinking:false was refused: %v", err)
	}
}

// The served model decides the switch: Inkling's chat template has no enable_thinking and reads reasoning_effort, so a
// server whose template only honours the effort must be accepted with the thinking-off fields production sends, and the
// production request must carry exactly those fields. Before this, the probe sent enable_thinking alone and the gate run
// refused the default model.
// Mutation: mlxCheckThinkingOff, probe with chat_template_kwargs only -> the first test RED; llamaBackend.ThinkingOff
// returning fields, or mlxBackend.ThinkingOff returning nil -> the last two RED.
func TestNotesMLXAcceptsAnEffortOnlyTemplateWithTheThinkingOffFields(t *testing.T) {
	t.Setenv("OXSAY_FAKE_MLX_EFFORT_ONLY", "1")
	d, _, _ := startMLXFake(t, true)
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("an Inkling-style server that honours reasoning_effort:none was refused: %v", err)
	}
}

func TestNotesMLXStillRefusesAnEffortOnlyServerThatIgnoresTheEffort(t *testing.T) {
	t.Setenv("OXSAY_FAKE_MLX_EFFORT_ONLY", "1")
	t.Setenv("OXSAY_FAKE_MLX_IGNORE_THINKING", "1")
	d, _, _ := startMLXFake(t, true)
	if _, err := d.LLMSup.EnsureReady(context.Background()); err == nil || !engine.IsVerifyRefusal(err) {
		t.Fatalf("EnsureReady = %v, want a verify refusal for a server that returns reasoning under the thinking-off fields", err)
	}
}

func TestNotesProductionRequestCarriesTheEnginesThinkingOffFields(t *testing.T) {
	t.Setenv("OXSAY_FAKE_MLX_EFFORT_ONLY", "1")
	d, _, dir := startMLXFake(t, true)
	if _, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "a notes call"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "mlx-req.log"))
	var chat string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "chat body=") && strings.Contains(line, "a notes call") {
			chat = line
		}
	}
	for _, want := range []string{`"reasoning_effort":"none"`, `"thinking_budget":0`, `"enable_thinking":false`} {
		if !strings.Contains(chat, want) {
			t.Fatalf("the production request lacks %s: %s", want, chat)
		}
	}
}

// F1's body is the production request: the release gate's chunk body (meeting.ChunkProbeBody with the MLX backend's
// fields, as cmd/ox-say-gate-info prints it) equals, byte for byte, what the production path sends the MLX child.
// Mutation: ChunkProbeBody, serialize without the extras (or with a different serializer than HTTPChat.Body) -> RED.
func TestGateBodyIsTheProductionMLXChunkRequest(t *testing.T) {
	d, _, dir := startMLXFake(t, true)
	req := meeting.ChunkProbeRequest()
	if _, err := (llmChat{d: d}).Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "mlx-req.log"))
	var sent string
	for _, line := range strings.Split(string(raw), "\n") {
		if body, ok := strings.CutPrefix(line, "chat body="); ok && strings.Contains(body, "Dana will update the changelog") {
			sent = body
		}
	}
	if sent == "" {
		t.Fatal("the fake saw no chunk request")
	}
	var model struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(sent), &model); err != nil {
		t.Fatal(err)
	}
	gate, err := meeting.ChunkProbeBody(model.Model, NotesThinkingOff(config.NotesEngineMLX))
	if err != nil {
		t.Fatal(err)
	}
	if string(gate) != sent {
		t.Fatalf("the gate's F1 body differs from the production request:\n gate: %.400s\n sent: %.400s", gate, sent)
	}
}

func TestThinkingOffFieldsComeFromTheBackend(t *testing.T) {
	t.Parallel()
	if got := (llamaBackend{}).ThinkingOff(); got != nil {
		t.Fatalf("llama.cpp adds %v: the Qwen rows were measured with enable_thinking alone", got)
	}
	got := (mlxBackend{}).ThinkingOff()
	if got["reasoning_effort"] != "none" || got["thinking_budget"] != 0 {
		t.Fatalf("mlx adds %v, want reasoning_effort none and thinking_budget 0", got)
	}
}

// (carried 4) A daemon that died with a live MLX child leaves it running; the restarted daemon reaps it by the
// interpreter recorded at spawn — its own static binary is ox-llm, not the interpreter.
// Mutation: engine.reapOrphan, compare against Bin only -> RED.
func TestNotesRestartedDaemonReapsAnOrphanedMLXChild(t *testing.T) {
	d, _, _ := startMLXFake(t, true)
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("the MLX child did not start: %v", err)
	}
	orphan := d.LLMSup.Status().PID
	// The restarted daemon builds its notes supervisor over the same run dir while the old child still lives.
	if _, err := newLLMSupervisor(d, func(ec *engine.Config) { ec.Port = testutil.FreePort(t) }); err != nil {
		t.Fatal(err)
	}
	waitProcessGone(t, orphan, "the orphaned MLX child")
}

// (10) The llama.cpp backend is today's behaviour: its argv for a fixed plan is pinned as literals (not computed by
// the code under test), so moving the code behind the interface cannot change it silently.
func TestNotesBackendLlamaArgvAndEnvAreUnchanged(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Home: "/h", NotesPort: 8098, GPUMemory: config.GPUMemoryDiscrete}
	key := filepath.Join(cfg.RunDir(), "notes.key")
	b := notesBackendFor(config.NotesResolution{Path: "/m/q.gguf", ID: config.NotesCustomID})
	if b.Name() != config.NotesEngineLlamaCpp {
		t.Fatalf("a .gguf path runs on %q, want llamacpp", b.Name())
	}
	got, ok := b.(interface {
		Args(*config.Config, int, notesPlan) []string
	})
	if !ok {
		t.Fatal("the backend has no Args")
	}
	for name, tc := range map[string]struct {
		plan notesPlan
		want []string
	}{
		"fit plan": {
			notesPlan{model: "/m/q.gguf", ctx: 16384, fitMiB: 4608},
			[]string{"-m", "/m/q.gguf", "-c", "16384", "-ctk", "q8_0", "-ctv", "q8_0", "--host", "127.0.0.1", "--port", "1234",
				"-fa", "on", "--jinja", "--no-ui", "-np", "1", "--cache-ram", "0", "--cors-origins", "localhost",
				"--fit", "on", "--fit-target", "4608", "--api-key-file", key},
		},
		"cpu plan": {
			notesPlan{model: "/m/q.gguf", ctx: 16384},
			[]string{"-m", "/m/q.gguf", "-c", "16384", "-ctk", "q8_0", "-ctv", "q8_0", "--host", "127.0.0.1", "--port", "1234",
				"-fa", "on", "--jinja", "--no-ui", "-np", "1", "--cache-ram", "0", "--cors-origins", "localhost",
				"-ngl", "0", "--api-key-file", key},
		},
	} {
		if args := got.Args(cfg, 1234, tc.plan); !slices.Equal(args, tc.want) {
			t.Errorf("%s: argv\n got %v\nwant %v", name, args, tc.want)
		}
	}
}

// ---- review round 1 ----

// A credential that cannot be had aborts the MLX start: the key file vanishes between Prepare and the spawn, and no
// child is launched without OMLX_API_KEY.
// Mutation: mlxBackend.Env, carry on with an empty key -> RED (a child starts open and only the auth check stops it).
func TestNotesMLXWithoutItsKeyIsNotSpawned(t *testing.T) {
	d, _, dir := startMLXFake(t, true)
	cfg := notesEngineConfig(d.Cfg, d.log, d.notesSpawnPlan)
	inheritBoundNotesPort(t, &cfg, d.Cfg)
	cfg.Prepare = func() error { // the key is lost between Prepare and the spawn
		if err := notesPrepareKey(d.Cfg); err != nil {
			return err
		}
		return os.Remove(filepath.Join(d.Cfg.RunDir(), notesKeyFile))
	}
	sup, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.LLMSup.Shutdown()
	d.LLMSup = sup
	t.Cleanup(sup.Shutdown)
	_, err = sup.EnsureReady(context.Background())
	if err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("EnsureReady = %v; want the start refused because the key is unreadable", err)
	}
	if got := mlxStamps(t, dir, "spawn"); len(got) != 0 {
		t.Fatalf("an MLX child was launched without its key: %v", got)
	}
}

// The backend is decided once per spawn: a custom path that turns from a file into a directory between the hooks
// does not give one start llama.cpp's argv and Python's binary.
// Mutation: notesEngineConfig, classify the resolution again in BinFunc/EnvFunc -> RED.
func TestNotesBackendIsDecidedOncePerSpawn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mlxPack(t, dir)
	cfg := testCfg(t, dir)
	mlxHost(t, dir)(cfg)
	cfg.NotesPort = testutil.FreePort(t)
	model := filepath.Join(dir, "own-model")
	if err := os.WriteFile(model, []byte("GGUFxxxx"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.NotesModel, cfg.NotesModelEnv = model, true
	ec := notesEngineConfig(cfg, nil, nil)
	if err := ec.Prepare(); err != nil {
		t.Fatal(err)
	}
	args := ec.Args(cfg.NotesPort)
	if !slices.Contains(args, "-m") {
		t.Fatalf("a regular file runs on llama.cpp; argv %v", args)
	}
	// The path turns into a directory between Args and the other hooks.
	if err := os.Remove(model); err != nil {
		t.Fatal(err)
	}
	mlxModelDir(t, model, "qwen3_5")
	if got, want := ec.BinFunc(), notesBinPath(cfg); got != want {
		t.Fatalf("BinFunc = %q after the path changed, want the spawn's own llama.cpp binary %q", got, want)
	}
	if env, err := ec.EnvFunc(); err != nil || len(env) != 0 {
		t.Fatalf("EnvFunc = %v, %v; a llama.cpp spawn adds nothing", env, err)
	}
}

// The stale check compares the engine the resident child was spawned with: a file that became a directory makes the
// same path a different engine, even though both sides now classify as MLX.
// Mutation: notesSpawn.matches, compare sp.res's classification instead of the recorded engine -> RED.
func TestNotesSpawnRecordKeepsTheEngineItWasSpawnedWith(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "own-model")
	mlxModelDir(t, p, "qwen3_5") // today the path is a directory
	res := config.NotesResolution{ID: config.NotesCustomID, Path: p}
	sp := notesSpawn{set: true, resPath: p, res: res, engine: config.NotesEngineLlamaCpp} // it was a file at the spawn
	if sp.matches(res) {
		t.Fatal("a child spawned on llama.cpp for this path still matches after the path became an MLX directory")
	}
	sp.engine = config.NotesEngineMLX
	if !sp.matches(res) {
		t.Fatal("an unchanged resolution must match its own spawn record")
	}
}

// The run-directory cleanup follows no link: a run dir (or an omlx entry) that is a symlink never leads the removal
// into its target, and a llama.cpp start is not blocked by it.
// Mutation: clearNotesMLXBase, os.RemoveAll(base) again -> RED (the victim's files are gone).
func TestNotesMLXCleanupFollowsNoSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := &config.Config{Home: filepath.Join(dir, "home")}
	victim := filepath.Join(dir, "victim")
	if err := os.MkdirAll(filepath.Join(victim, "omlx"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(victim, "omlx", "keep.txt")
	if err := os.WriteFile(keep, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.Home, 0o755); err != nil {
		t.Fatal(err)
	}
	// 1. The run dir is a link to somebody else's directory.
	if err := os.Symlink(victim, cfg.RunDir()); err != nil {
		t.Fatal(err)
	}
	if err := clearNotesMLXBase(cfg); err == nil {
		t.Fatal("a symlinked run directory was accepted for cleanup")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("the cleanup followed the run-dir link and deleted the target's files: %v", err)
	}
	// A llama.cpp start is untouched by it: the key half of Prepare no longer clears anything.
	if err := notesPrepareKey(cfg); err != nil {
		t.Fatalf("an MLX cleanup problem blocked the llama.cpp start: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("Prepare deleted the target's files: %v", err)
	}
	// 2. The run dir is real, but omlx inside it is a link: only the link goes.
	if err := os.Remove(cfg.RunDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.RunDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(victim, "omlx"), filepath.Join(cfg.RunDir(), "omlx")); err != nil {
		t.Fatal(err)
	}
	if err := clearNotesMLXBase(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("removing a linked omlx entry deleted its target's files: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.RunDir(), "omlx")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the omlx link itself was not removed")
	}
}

// A stop followed at once by a start must not lose the new child's runtime directory to the old child's cleanup.
// Mutation: engine waiter, run OnExit after the exit is published -> RED (engine TestOnExitFinishesBeforeAReplacement...).
func TestNotesMLXRestartKeepsTheNewChildsRuntimeDir(t *testing.T) {
	d, _, _ := startMLXFake(t, true)
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.LLMSup.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // a late cleanup of the first child would have landed by now
	if _, err := os.Stat(filepath.Join(d.Cfg.RunDir(), "omlx", "cache", "kv.bin")); err != nil {
		t.Fatalf("the replacement child's runtime files are gone: %v", err)
	}
}

// The authenticated readiness requests never follow a redirect: the key stays with the address the daemon chose.
// Mutation: mlxHTTP, follow redirects (default client) -> RED (the second server gets the bearer).
func TestMLXReadinessDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Add(1)
		}
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	if err := mlxLoadModel(context.Background(), first.URL, "a-disposable-bearer", "m"); err == nil {
		t.Fatal("a redirected load was treated as loaded")
	}
	if leaked.Load() != 0 {
		t.Fatal("the bearer key followed a redirect to another server")
	}
}

// An unknown progress signal is judged by CPU time AND by whether the child still answers: a request that ended on its
// cancel leaves a healthy idle child, which must not be recycled as wedged.
// Mutation: notesProgressing, drop the answers probe (CPU alone) -> the "ended on cancel" row goes RED.
func TestNotesProgressUnknownSignalSparesAHealthyIdleChild(t *testing.T) {
	t.Setenv("OXSAY_FAKE_MLX_HANG_MS", "250")
	t.Setenv("OXSAY_FAKE_MLX_HANG_AFTER", "1") // the readiness probe answers
	t.Setenv("OXSAY_FAKE_MLX_HANG_COUNT", "1") // only the notes call is slow; the probe after it is not
	d, _, _ := startMLXFake(t, true)
	shortNotesCallTimeout(t)
	keep, keepAlive := notesProgressProbe, notesAliveProbe
	notesProgressProbe, notesAliveProbe = 400*time.Millisecond, 2*time.Second
	t.Cleanup(func() { notesProgressProbe, notesAliveProbe = keep, keepAlive })
	_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
	var slow *meeting.AnswerTimeoutError
	if !errors.As(err, &slow) {
		t.Fatalf("err = %v (%T); a request that ended after its caller gave up left an idle healthy child: split the chunk, do not recycle", err, err)
	}
	if st := d.LLMSup.Status().State; st != engine.StateReady {
		t.Fatalf("the healthy idle child was stopped (state %s)", st)
	}
}

// A custom MLX directory is served from where it is: its parent is the scan root and its name the served id — also
// outside the models dir — and the directory counts as installed once it holds its config.json.
// Mutation: mlxBackend.Args, --model-dir cfg.ModelsDir() again -> RED.
func TestNotesMLXCustomDirectoryIsServedFromItsOwnParent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mlxPack(t, dir)
	cfg := testCfg(t, dir)
	mlxHost(t, dir)(cfg)
	cfg.NotesPort = testutil.FreePort(t)
	own := filepath.Join(dir, "elsewhere", "my-model")
	if notesInstalled(own) {
		t.Fatal("a missing directory is not installed")
	}
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if notesInstalled(own) {
		t.Fatal("a directory with no config.json is not an installed model")
	}
	mlxModelDir(t, own, "qwen3_5")
	if !notesInstalled(own) {
		t.Fatal("a model directory with its config.json must count as installed")
	}
	cfg.NotesModel, cfg.NotesModelEnv = own, true
	ec := notesEngineConfig(cfg, nil, nil)
	args := ec.Args(cfg.NotesPort)
	if got, want := notesFlagValue(args, "--model-dir"), filepath.Dir(own); got != want {
		t.Fatalf("--model-dir = %q, want the selected directory's parent %q", got, want)
	}
	if got := (mlxBackend{}).Model(config.NotesResolution{Path: own}); got != "my-model" {
		t.Fatalf("served id = %q, want my-model", got)
	}
}

// PUT {"path"} and the validate route take an MLX folder through the backend's own gate: config.json with a
// model_type the catalog serves; a GGUF goes the llama path as before.
// Mutation: notesModelPathError, drop the directory case -> RED.
func TestNotesModelPathAcceptsAnMLXFolderByItsModelType(t *testing.T) {
	_, mux, dir := startMLXFake(t, true)
	good := filepath.Join(dir, "own", "good")
	mlxModelDir(t, good, "qwen3_5")
	bare := filepath.Join(dir, "own", "bare") // no config.json
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	noType := filepath.Join(dir, "own", "notype")
	mlxModelDir(t, noType, "")
	for _, tc := range []struct {
		name, path string
		want       int
	}{
		{"a model folder", good, http.StatusOK},
		{"a folder with no config.json", bare, http.StatusBadRequest},
		{"a config.json with no model_type", noType, http.StatusBadRequest},
	} {
		body := `{"path":` + strconv.Quote(tc.path) + `}`
		if rec := call(t, mux, http.MethodPost, "/v1/meetings/notes-model/validate", body); rec.Code != http.StatusOK {
			t.Fatalf("%s: validate -> %d", tc.name, rec.Code)
		} else if ok := strings.Contains(rec.Body.String(), `"ok":true`); ok != (tc.want == http.StatusOK) {
			t.Fatalf("%s: validate answered %s", tc.name, rec.Body)
		}
		if rec := call(t, mux, http.MethodPut, "/v1/meetings/notes-model", body); rec.Code != tc.want {
			t.Fatalf("%s: PUT -> %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
	// The catalog names a family: a folder of another one is still admitted (the catalog is not an allowlist).
	old := config.NotesCatalog
	config.NotesCatalog = append([]config.NotesModelEntry{{ID: "fam", Engine: config.NotesEngineMLX, ModelType: "llama"}}, old...)
	t.Cleanup(func() { config.NotesCatalog = old })
	if rec := call(t, mux, http.MethodPut, "/v1/meetings/notes-model", `{"path":`+strconv.Quote(good)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("a folder whose model_type is outside the catalog's family: PUT -> %d %s, want 200", rec.Code, rec.Body)
	}
}

// ---- re-review of round 1 ----

// A folder whose weights are missing, or whose index lists shards that are not there, is refused before the PUT saves
// it and stops the running engine; the engine and the saved choice stay as they were.
// Mutation: inspectMLXFolder, drop the weights and shard checks -> RED (the PUT answers 200 and stops the engine).
func TestNotesMLXFolderVerdictNeedsUsableWeights(t *testing.T) {
	d, mux, dir := startMLXFake(t, true)
	if _, err := d.LLMSup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	noWeights := filepath.Join(dir, "own", "noweights")
	mlxModelDir(t, noWeights, "qwen3_5")
	if err := os.Remove(filepath.Join(noWeights, "model.safetensors")); err != nil {
		t.Fatal(err)
	}
	shards := filepath.Join(dir, "own", "shards")
	mlxModelDir(t, shards, "qwen3_5")
	if err := os.WriteFile(filepath.Join(shards, "model.safetensors.index.json"),
		[]byte(`{"weight_map":{"a":"model.safetensors","b":"model-00002-of-00002.safetensors"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"no weights": noWeights, "a listed shard is missing": shards} {
		rec := call(t, mux, http.MethodPut, "/v1/meetings/notes-model", `{"path":`+strconv.Quote(path)+`}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: PUT -> %d %s, want 400 and nothing changed", name, rec.Code, rec.Body)
		}
		if st := d.LLMSup.Status().State; st != engine.StateReady {
			t.Fatalf("%s: the refused folder stopped the running engine (state %s)", name, st)
		}
		if ch := readNotesChoice(d.Cfg.Home); ch == nil || ch.ID != "mlx-a" {
			t.Fatalf("%s: the saved choice changed to %+v", name, ch)
		}
	}
	// Every listed shard present: accepted.
	if err := os.WriteFile(filepath.Join(shards, "model-00002-of-00002.safetensors"), make([]byte, 8), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, mux, http.MethodPost, "/v1/meetings/notes-model/validate", `{"path":`+strconv.Quote(shards)+`}`); !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("a folder with all its shards was refused: %s", rec.Body)
	}
}

// The MLX host gate (Apple Silicon, macOS floor, the engine pack installed) applies to a folder before it is saved.
// Mutation: notesMLXDirVerdict, skip the NotesBlock host gate -> RED.
func TestNotesMLXFolderVerdictAppliesTheHostGate(t *testing.T) {
	for name, edit := range map[string]func(*config.Config){
		"an Intel Mac": func(c *config.Config) { c.HostArch = "amd64" },
		"macOS 14":     func(c *config.Config) { c.HostMacOSMajor, c.HostMacOSMinor = 14, 0 },
	} {
		t.Run(name, func(t *testing.T) {
			d, mux, dir := startMLXFake(t, true, edit)
			folder := filepath.Join(dir, "own", "m")
			mlxModelDir(t, folder, "qwen3_5")
			body := `{"path":` + strconv.Quote(folder) + `}`
			if rec := call(t, mux, http.MethodPut, "/v1/meetings/notes-model", body); rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT -> %d %s; a folder this Mac cannot run must be refused", rec.Code, rec.Body)
			}
			if ch := readNotesChoice(d.Cfg.Home); ch == nil || ch.ID != "mlx-a" {
				t.Fatalf("the refused folder changed the saved choice to %+v", ch)
			}
		})
	}
}

// A Mac that no engine pack fits cannot take a folder either (its pack is installable otherwise: the Download row fetches it).
// Mutation: notesMLXDirVerdict, skip the host gate -> RED.
func TestNotesMLXFolderVerdictRefusesAMacNoPackFits(t *testing.T) {
	old := config.NotesMLXPacks
	config.NotesMLXPacks = nil
	t.Cleanup(func() { config.NotesMLXPacks = old })
	d, mux, dir := startMLXFake(t, true, func(c *config.Config) { c.NotesMLXPackDir = filepath.Join(c.Home, "no-pack") })
	folder := filepath.Join(dir, "own", "m")
	mlxModelDir(t, folder, "qwen3_5")
	if rec := call(t, mux, http.MethodPut, "/v1/meetings/notes-model", `{"path":`+strconv.Quote(folder)+`}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT -> %d %s; a folder on a Mac no pack fits must be refused", rec.Code, rec.Body)
	}
	if ch := readNotesChoice(d.Cfg.Home); ch == nil || ch.ID != "mlx-a" {
		t.Fatalf("the refused folder changed the saved choice to %+v", ch)
	}
}

// config.json is read only when it is a bounded regular file: a FIFO cannot block the validation, and a huge file is
// refused instead of read whole.
// Mutation: readMLXMeta, os.ReadFile(path) again -> RED (the FIFO blocks; the check times out).
func TestNotesMLXFolderMetadataIsReadBounded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	mlxModelDir(t, fifo, "qwen3_5")
	if err := os.Remove(filepath.Join(fifo, "config.json")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(fifo, "config.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	huge := filepath.Join(dir, "huge")
	mlxModelDir(t, huge, "qwen3_5")
	if err := os.WriteFile(filepath.Join(huge, "config.json"), append([]byte(`{"model_type":"qwen3_5"}`), make([]byte, 2<<20)...), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, folder := range map[string]string{"a FIFO": fifo, "a 2 MiB file": huge} {
		got := make(chan string, 1)
		go func() { _, why := inspectMLXFolder(folder); got <- why }()
		select {
		case why := <-got:
			if why == "" {
				t.Fatalf("%s as config.json was accepted", name)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s as config.json blocked the validation", name)
		}
	}
}

// The GET's per-choice installed flag is the resolver's predicate: an installed MLX folder is installed there too.
// Mutation: notesModelChoices, fileSize again -> RED.
func TestNotesModelChoicesReportAnInstalledMLXFolder(t *testing.T) {
	_, mux, _ := startMLXFake(t, true)
	rec := call(t, mux, http.MethodGet, "/v1/meetings/notes-model", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET -> %d", rec.Code)
	}
	var got notesModelGet
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, c := range got.Choices {
		if c.ID == "mlx-a" {
			found = true
			if !c.Installed {
				t.Fatal("the choice mlx-a is installed (its folder holds config.json) but the GET says it is not")
			}
		}
	}
	if !found || !got.Installed {
		t.Fatalf("choice found=%v, resolved installed=%v", found, got.Installed)
	}
}

// ---- second re-review ----

// The memory gate sizes the weight files admission accepts, links followed (Hugging Face snapshots link their shards);
// one helper enumerates them for both. A zero-byte weights file is no weight, and an index that is present but
// unusable refuses the folder instead of skipping shard validation.
// Mutation: mlxBackend.Weights, WalkDir regular entries again -> the linked-shard row RED; weights counted without
// the size check -> the empty-file row RED; the index error swallowed -> the index rows RED.
func TestNotesMLXFolderAdmissionSizesAndChecksTheFilesItAccepts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	blobs := filepath.Join(root, "blobs")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(root, "snapshot")
	mlxModelDir(t, snap, "qwen3_5")
	if err := os.Remove(filepath.Join(snap, "model.safetensors")); err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(blobs, "abc123")
	if err := os.WriteFile(blob, make([]byte, 3000), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(blob, filepath.Join(snap, "model.safetensors")); err != nil { // as a snapshot links its shards
		t.Fatal(err)
	}
	if got := (mlxBackend{}).Weights(config.NotesResolution{Path: snap}); got != 3000 {
		t.Fatalf("weights of a snapshot with a linked shard = %d, want the shard's real 3000 bytes", got)
	}
	if folder, why := inspectMLXFolder(snap); why != "" || folder.Bytes != 3000 {
		t.Fatalf("admission of the same folder: bytes %d, refusal %q; it must count the same weights", folder.Bytes, why)
	}
	empty := filepath.Join(root, "empty")
	mlxModelDir(t, empty, "qwen3_5")
	if err := os.Truncate(filepath.Join(empty, "model.safetensors"), 0); err != nil {
		t.Fatal(err)
	}
	if _, why := inspectMLXFolder(empty); why == "" {
		t.Fatal("a zero-byte .safetensors was admitted as the model's weights")
	}
	for name, index := range map[string]string{
		"an unparseable index": `{not json`,
		"an oversized index":   `{"weight_map":{}}` + strings.Repeat(" ", 2<<20),
	} {
		f := filepath.Join(root, strings.ReplaceAll(name, " ", "-"))
		mlxModelDir(t, f, "qwen3_5")
		if err := os.WriteFile(filepath.Join(f, "model.safetensors.index.json"), []byte(index), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, why := inspectMLXFolder(f); why == "" {
			t.Fatalf("%s: the folder was admitted with its shard validation skipped", name)
		}
	}
}

// The metadata file is opened without blocking and the OPENED file is checked: a regular file swapped for a FIFO
// between the caller's look and the open cannot block the daemon.
// Mutation: readMLXMeta, plain os.Open (blocking) -> RED (the read blocks).
func TestNotesMLXMetadataSwappedForAFIFOBeforeOpenDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"model_type":"qwen3_5"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var swapped atomic.Bool
	mlxMetaBeforeOpen = func(p string) {
		if p == path && mkfifoOver(t, p) { // the swap, after whatever look came before
			swapped.Store(true)
		}
	}
	t.Cleanup(func() { mlxMetaBeforeOpen = nil })
	done := make(chan error, 1)
	go func() { _, err := readMLXMeta(path); done <- err }()
	defer func() {
		if !swapped.Load() {
			t.Error("the swap never happened: the test did not exercise the FIFO")
		}
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO was read as metadata")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("opening a FIFO swapped in before the open blocked the daemon")
	}
}

// One request reads the folder's config.json once: the PUT's gate and its verdict share one inspection.
// Mutation: notesModelPathError, inspect the folder again for a directory -> RED (two reads).
func TestNotesMLXFolderPutInspectsTheFolderOnce(t *testing.T) {
	_, mux, dir := startMLXFake(t, true)
	folder := filepath.Join(dir, "own", "once")
	mlxModelDir(t, folder, "qwen3_5")
	var reads atomic.Int32
	mlxMetaBeforeOpen = func(p string) {
		if p == filepath.Join(folder, "config.json") {
			reads.Add(1)
		}
	}
	t.Cleanup(func() { mlxMetaBeforeOpen = nil })
	if rec := call(t, mux, http.MethodPut, "/v1/meetings/notes-model", `{"path":`+strconv.Quote(folder)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT -> %d %s", rec.Code, rec.Body)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("config.json was read %d times for one request, want 1", n)
	}
}
