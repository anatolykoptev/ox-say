package daemon

// The notes backends behind one interface: the MLX (oMLX) child, the llama.cpp child's unchanged behaviour, and
// every llama-only path the MLX engine must not inherit. The MLX child is the test binary re-exec'd as a fake oMLX
// server (testutil/fakemlx.go) running from a stand-in pack interpreter, so the real spawn, key, Verify and reaper
// wiring is exercised end to end.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
			Files:       []config.NotesFile{{Name: "model.safetensors", Bytes: 1000}, {Name: "config.json", Bytes: 200}},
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
// withModels puts both rows' model on disk under the models dir (as regular files: the directory install check is
// the install task's, and a present model is all the fake's load route asks for).
func startMLXFake(t *testing.T, withModels bool, edits ...func(*config.Config)) (*Daemon, http.Handler, string) {
	t.Helper()
	withMLXCatalog(t)
	dir := t.TempDir()
	t.Setenv("OXSAY_FAKE_MLX", "1")
	t.Setenv("OXSAY_FAKE_DIR", dir)
	t.Setenv("OXSAY_FAKE_MLX_REQLOG", filepath.Join(dir, "mlx-req.log"))
	oldProbe, oldWarm := notesGPUWired, notesGPUWarmup
	notesGPUWired = func(string) (uint64, uint64) { return 0, 0 }
	notesGPUWarmup = func(string) {}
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
			if err := os.WriteFile(filepath.Join(d.Cfg.ModelsDir(), name), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	saveNotesChoice(t, d.Cfg.Home, "mlx-a")
	return d, mux, dir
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
	if !slices.Contains(ec.EnvFunc(), "OMLX_API_KEY="+first) {
		t.Fatalf("the env lacks the spawn's key")
	}
	if err := ec.Prepare(); err != nil {
		t.Fatal(err)
	}
	second := keyOf()
	if second == first {
		t.Fatal("Prepare did not rotate the key")
	}
	if env := ec.EnvFunc(); !slices.Contains(env, "OMLX_API_KEY="+second) || slices.Contains(env, "OMLX_API_KEY="+first) {
		t.Fatalf("the env after the second Prepare must carry the NEW key")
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
	} else if got := b.Weights(custom); got != 3200 {
		t.Fatalf("custom directory weights = %d, want 3200 (the files' sum, not the directory inode)", got)
	}
	row := mlxTestRows()[0]
	cat := config.NotesResolution{Source: config.NotesSourceSaved, ID: row.ID, Entry: &row, Path: dir, Installed: true}
	if got := notesBackendFor(cat).Weights(cat); got != 1200 {
		t.Fatalf("catalog row weights = %d, want its manifest sum 1200 whatever is on disk", got)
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
	if err == nil || !engine.IsVerifyRefusal(err) || !strings.Contains(err.Error(), "enable_thinking") {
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
