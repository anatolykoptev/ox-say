package daemon

// The notes engine's one engine-specific seam. Everything after the spawn speaks the same OpenAI-compatible HTTP
// contract (meeting.HTTPChat); a backend owns only how its child is launched, loaded, measured and judged. The
// resolution decides the backend per spawn (notesBackendFor over config.NotesEngineOf): no other function in the
// daemon branches on the engine.

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
)

type notesBackend interface {
	// Name is the engine, as /status notes.engine reports it: mlx or llamacpp.
	Name() string
	// Bin is the executable the child is spawned from — the real one, not a launcher that execs into it, so the
	// restart's orphan reaper matches what runs.
	Bin(cfg *config.Config) string
	// Plan decides one spawn: llamacpp fits the model to the GPU budget, mlx has no fit and a fixed context.
	Plan(d *Daemon, res config.NotesResolution) notesPlan
	Args(cfg *config.Config, port int, p notesPlan) []string
	// Env is added to the child's environment at every spawn, after Prepare wrote the key.
	Env(cfg *config.Config, key string) []string
	// Ready runs once /health is up and the keyless request was refused: the step that makes the server serve the
	// resolved model.
	Ready(ctx context.Context, base string, key func() (string, error), res config.NotesResolution) error
	// Progress says whether the decode is moving when a call ran out of time. known=false means the engine has no
	// such signal; the caller then reads the child's CPU time, and never takes "unknown" for "engine down".
	Progress(ctx context.Context, d *Daemon, base string) (moving, known bool)
	// Weights is the resolved model's weight bytes: the catalog manifest sum, or the user's own file or directory
	// measured on disk. Never a directory's own size.
	Weights(res config.NotesResolution) int64
	// OnStartFailure reports whether a failed start should be retried after the backend's own recovery step.
	OnStartFailure(d *Daemon, mark int64) (retry bool)
	// Model is the id the child knows the loaded model by, sent as the request's model; "" when the engine takes
	// none (llama-server serves the one model it was started with).
	Model(res config.NotesResolution) string
}

// notesBackendFor is the backend a resolution runs on. A custom GGUF, a catalog GGUF row and an unresolved model are
// llama.cpp; a catalog MLX row and a model directory are MLX.
func notesBackendFor(res config.NotesResolution) notesBackend {
	if config.NotesEngineOf(res) == config.NotesEngineMLX {
		return mlxBackend{}
	}
	return llamaBackend{}
}

// notesSpawnRes is the resolution the spawn in progress runs, decided once by Args and read by the other per-spawn
// hooks (BinFunc, EnvFunc, Verify), so one start never mixes two backends when the choice or the files change
// between the hooks.
type notesSpawnRes struct {
	mu  sync.Mutex
	res config.NotesResolution
	set bool
}

func (s *notesSpawnRes) put(res config.NotesResolution) {
	s.mu.Lock()
	s.res, s.set = res, true
	s.mu.Unlock()
}

// get is the spawn's resolution; before any spawn it resolves now.
func (s *notesSpawnRes) get(cfg *config.Config) config.NotesResolution {
	s.mu.Lock()
	res, set := s.res, s.set
	s.mu.Unlock()
	if set {
		return res
	}
	return notesResolveFor(cfg)
}

// notesResolveFor is the notes resolution from the config alone — the supervisor's hooks have no daemon.
func notesResolveFor(cfg *config.Config) config.NotesResolution {
	return cfg.ResolveNotes(readNotesChoice(cfg.Home), notesInstalled)
}

// notesEngineConfig is the notes supervisor's configuration; tests tune it. plan is the spawn-time decision
// (Daemon.notesSpawnPlan); nil means the plain resolution with no fit (tests that check the plain argv need no fit
// check). Every spawn resolves its backend afresh: a switched choice is loaded by the next start without a daemon
// restart.
func notesEngineConfig(cfg *config.Config, logger *slog.Logger, plan func() notesPlan) engine.Config {
	var cur notesSpawnRes
	return engine.Config{
		Name: "notes",
		// Bin is the llama.cpp binary, the answer before any spawn is decided; BinFunc names the real one per spawn.
		Bin:            notesBinPath(cfg),
		BinFunc:        func() string { return notesBackendFor(cur.get(cfg)).Bin(cfg) },
		Port:           cfg.NotesPort,
		StartupTimeout: notesStartupTimeout,
		// The MLX server loads its model in Verify (a few GB off the disk), not in the one loopback request the
		// default budget was sized for.
		VerifyTimeout: notesStartupTimeout,
		IdleStop:      cfg.NotesIdleStop,
		LogName:       "notes.log",
		LogDir:        cfg.EngineLogDir,
		PidPath:       filepath.Join(cfg.RunDir(), "notes.pid"),
		Logger:        logger,
		Args: func(port int) []string {
			var p notesPlan
			if plan != nil {
				p = plan()
			}
			if p.res.ID == "" && p.res.Path == "" {
				// No plan (or one that carries no resolution): the plain resolution.
				res := notesResolveFor(cfg)
				p.res = res
				if p.model == "" {
					p.model = res.Path
					if p.model == "" {
						p.model = cfg.NotesModel
					}
				}
			}
			cur.put(p.res)
			return notesBackendFor(p.res).Args(cfg, port, p)
		},
		// The static part of the environment is the llama.cpp child's (the Metal setting follows the same memory model
		// as its -ngl); EnvFunc adds what a backend decides per spawn.
		Env: notesServerEnv(cfg),
		EnvFunc: func() []string {
			key, err := readNotesKeyFile(cfg)
			if err != nil && logger != nil {
				logger.Warn("notes: the server key is unreadable at spawn; the child gets none and the auth check will refuse it", slog.Any("error", err))
			}
			return notesBackendFor(cur.get(cfg)).Env(cfg, key)
		},
		Prepare: func() error { return notesPrepare(cfg) },
		Verify: func(ctx context.Context, base string) error {
			if err := notesVerifyAuth(ctx, base); err != nil {
				return err
			}
			res := cur.get(cfg)
			return notesBackendFor(res).Ready(ctx, base, func() (string, error) { return readNotesKeyFile(cfg) }, res)
		},
		OnExit: func() { removeNotesMLXBase(cfg, logger) },
	}
}

// llamaBackend is the ox-llm (llama.cpp) child: today's fit plan, argv and OOM ladder, moved behind the interface
// unchanged.
type llamaBackend struct{}

func (llamaBackend) Name() string                  { return config.NotesEngineLlamaCpp }
func (llamaBackend) Bin(cfg *config.Config) string { return notesBinPath(cfg) }
func (llamaBackend) Plan(d *Daemon, res config.NotesResolution) notesPlan {
	return d.llamaSpawnPlan(res)
}
func (llamaBackend) Args(cfg *config.Config, port int, p notesPlan) []string {
	return notesPlanArgs(cfg, port, p)
}

// Env adds nothing per spawn: the llama.cpp child reads its key from --api-key-file, and its one variable is the
// config's static Env (notesServerEnv).
func (llamaBackend) Env(*config.Config, string) []string { return nil }

// Ready needs nothing: llama-server loads its model before /health answers.
func (llamaBackend) Ready(context.Context, string, func() (string, error), config.NotesResolution) error {
	return nil
}
func (llamaBackend) Progress(ctx context.Context, d *Daemon, base string) (moving, known bool) {
	return d.notesSlotsProgressing(ctx, base), true
}
func (llamaBackend) Weights(res config.NotesResolution) int64 { return notesWeightBytes(res) }
func (llamaBackend) OnStartFailure(d *Daemon, mark int64) bool {
	return d.notesStartOOMed(mark) && d.notesEscalate()
}
func (llamaBackend) Model(config.NotesResolution) string { return "" }
