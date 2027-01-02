// Package config loads ox-say daemon configuration from OX_SAY_* environment
// variables with optional flag overrides.
package config

import (
	"flag"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Defaults.
const (
	DefaultAddr           = "127.0.0.1:8094"
	DefaultEnginePort     = 8095
	DefaultMaxBatch       = 2
	DefaultIdleStopSecs   = 300
	DefaultStartupTimeout = 180
	DefaultSTTTimeout     = 600
	DefaultSTTMaxUploadMB = 200
	DefaultSTTMaxAudio    = 4 * 3600
	DefaultSTTPort        = 8096
	DefaultSTTPackPort    = 8099
	DefaultSTTIdleStop    = 600
	DefaultSTTBoostAlpha  = 1.5 // decoder term boosting strength; 0 = off
	maxSTTBoostAlpha      = 100.0
	DefaultVoxCPM2Port    = 8097
	DefaultNotesPort      = 8098
	DefaultNotesIdleStop  = 120
	maxSTTUploadMB        = 1 << 20 // keeps MB<<20 far from int64 overflow
	// maxSTTSecs caps the STT timeout base and the audio length: the engine
	// deadline is base + k×duration, and the MCP tool timeout doubles it, so
	// an unbounded value overflows time.Duration into a negative deadline
	// that times every transcription out at once.
	maxSTTSecs = 24 * 3600
)

// TTS models a speech request can name (OX_SAY_TTS_MODEL, the request's model).
const (
	TTSModelQwen    = "qwen3-tts"
	TTSModelVoxCPM2 = "voxcpm2"
)

// DefaultProduceOutDir is where finished voiceovers land, relative to the
// user's home (plan QF5: provisional, pending the owner's confirmation).
const DefaultProduceOutDir = "Movies/ox-say"

// VoxCPM2ModelFile is the one model filename fetch-models.sh and the default
// path share (the Q8_0 variant, chosen in the engine gate).
const VoxCPM2ModelFile = "voxcpm2-q8_0.gguf"

// VoxCPM2MinMemoryGB is the smallest Mac the quality engine is offered on: a
// 16 GB Mac is unmeasured and Metal wires at most about 2/3 of RAM.
const VoxCPM2MinMemoryGB = 24

// OneLargeEngineBelowGB is the memory below which an Apple Silicon Mac holds one large GPU engine at a time (the fast
// voice, the studio voice, the notes model): VoxCPM2 peaks near 7.5 GB, the fast voice holds about 5 GB and the notes
// model about 7 GB while Metal wires at most about 2/3 of RAM (issue #501). It is its own number, not
// VoxCPM2MinMemoryGB: lowering the studio-voice gate to 16 GB must not switch the eviction off for 16-23 GB Macs.
const OneLargeEngineBelowGB = 24

// NotesModelFile is the compact catalog entry's filename and the default
// OX_SAY_NOTES_MODEL path (Qwen3.5-4B Q4_K_M): an install that already has it
// keeps resolving to it after the catalog lands.
const NotesModelFile = "Qwen3.5-4B-Q4_K_M.gguf"

// STTModelFile is the one model filename fetch-models.sh and the default
// OX_SAY_STT_MODEL path share (the q8_0 variant, chosen in the engine gate).
const STTModelFile = "ggml-parakeet-ultra-q8_0.bin"

// NotesModelBytes is that file's size. The download's progress and integrity
// pin come from the catalog entry for the selected model.
const NotesModelBytes = 2740937888

// NotesMinMemoryGB is the smallest Mac any catalog model is offered on: the
// 4B peaked at 4.4 GB (7.2 GB resident) in the spike, next to the resident
// speech engines; an 8 GB Mac is unmeasured and gets the transcript without
// notes until it is. Models with a higher floor gate on their own
// NotesModelEntry.MinMemoryGB.
const NotesMinMemoryGB = 16

// DiarModelsRevision is the Hugging Face revision of FluidInference/speaker-diarization-coreml, the community-1 Core ML
// set whose embedding model ox-diar runs over the segments Nemotron finds. scripts/fetch-models.sh downloads that
// revision (diar_rev), engine/diar names it in Pins.swift, and a test compares the three. It is also the revision
// FluidAudio 0.18.0 itself asks for, which is why its loader accepts our `.fluidaudio-revision` marker.
const DiarModelsRevision = "df2625ac79a7ac6b65ad868fee6d80f320da4232"

// NemotronModelsRevision is the Hugging Face revision of the Nemotron 3 Diarization fast128 Core ML set, the models
// ox-diar runs. scripts/fetch-models.sh downloads that revision (nem_rev), engine/diar names it in Pins.swift, and a
// test compares the three.
const NemotronModelsRevision = "25a90f97f254428d4b30374b76af9c74fdee8327"

// CleanModelsRevision is the Hugging Face commit of the MossFormer2 voice-cleanup Core ML set
// (Koptev/mossformer2-se-48k-coreml). scripts/fetch-models.sh --clean-only downloads that commit (clean_rev); a test
// compares the two, and Task 3 adds the third copy in engine/clean's Pins.swift.
const CleanModelsRevision = "da0d6b45be2fe7f2ec495ee76280132848a789c0"

// CleanModelsBytes is the exact byte sum of the files --clean-only downloads (the 8 model files and 4 documents),
// for the models row and the download's progress only; the integrity pin is the SHA-256 per file in fetch-models.sh.
// Derived from the published files (stat -f %z, summed): 130931995. The budget is 135 MB.
// On a bump, refetch (`scripts/fetch-models.sh --clean-only <dest>`) and re-sum every regular file under
// <dest>/clean/mossformer2-se-48k except .ox-say-revision: 12 files; nothing else ties this number to the pins (#457).
const CleanModelsBytes = 130931995

const bytesPerGB = 1 << 30

// GPU memory models (OX_SAY_GPU_MEMORY). auto is resolved at load, so a
// loaded Config holds unified or discrete.
const (
	GPUMemoryAuto     = "auto"
	GPUMemoryUnified  = "unified"
	GPUMemoryDiscrete = "discrete"
)

// OX_SAY_STT_GPU values: which device the per-call ox-stt CLI runs on (and,
// with unified memory, the resident server too). STTGPUOff is the only one
// the daemon and the stt package branch on besides STTGPUOn.
const (
	STTGPUAuto = "auto"
	STTGPUOn   = "on"
	STTGPUOff  = "off"
)

// hostUnifiedMemory reports whether this machine's GPU shares system memory:
// every darwin/arm64 Mac is Apple Silicon. Intel Macs — and the linux CI
// host — keep the discrete-card behaviour. A variable so tests can pin
// either answer on any host.
var hostUnifiedMemory = func() bool { return runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" }

// daemonExe is os.Executable behind a variable so tests can pin the daemon's
// own path — the installer's bin/ox-say symlink or a plain file — without a
// real binary to exec. See defaultEngineDir.
var daemonExe = os.Executable

// Config is the resolved daemon configuration.
type Config struct {
	Home       string // OX_SAY_HOME: engine, models, voices, run dir
	Addr       string // OX_SAY_ADDR: daemon listen address (host:port, loopback only)
	Host       string // host part of Addr
	Port       string // port part of Addr
	EnginePort int    // OX_SAY_ENGINE_PORT: loopback port the child binds
	// EnginePortSet, STTPortSet, VoxCPM2PortSet and NotesPortSet: the port was given (variable or flag), so a taken
	// one is refused; a default one moves to a free port.
	EnginePortSet  bool
	EngineBin      string // OX_SAY_ENGINE_BIN: path to tts-server
	Model          string // OX_SAY_MODEL: talker GGUF
	Codec          string // OX_SAY_CODEC: tokenizer/codec GGUF
	MaxBatch       int    // OX_SAY_MAX_BATCH
	IdleStop       time.Duration
	StartupTimeout time.Duration
	Lang           string // OX_SAY_LANG: default language; empty = engine auto
	Voice          string // OX_SAY_VOICE: default cloned voice; empty = engine random
	// Seed is OX_SAY_SEED: the seed a speech request gets when its caller
	// passes none, so the voice stays the same between requests. nil = unset
	// (every request draws its own).
	Seed         *int64
	VoiceRU      string // OX_SAY_VOICE_RU: default for Russian speech; empty = Voice
	VoiceEN      string // OX_SAY_VOICE_EN: default for English speech; empty = Voice
	EngineLogDir string // OX_SAY_ENGINE_LOG_DIR: child stdout/stderr log dir
	CacheDir     string // OX_SAY_CACHE_DIR: default output dir for speak
	// ProduceOutDir is OX_SAY_PRODUCE_OUT_DIR: where `produce` publishes a
	// finished voiceover when the request names no out_path. The default
	// (DefaultProduceOutDir under the user's home) is the owner's provisional
	// answer to plan question QF5 and a two-way door: this is its one place.
	ProduceOutDir string

	STTBin         string // OX_SAY_STT_BIN: path to ox-stt
	STTModel       string // OX_SAY_STT_MODEL: parakeet weights
	STTModelPinned bool   // OX_SAY_STT_MODEL (or --stt-model) was given
	STTGigaAMBin   string // OX_SAY_STT_GIGAAM_BIN: path to ox-gigaam
	STTGigaAMModel string // OX_SAY_STT_GIGAAM_MODEL: GigaAM weights
	// STTGigaAMModelOwn: OX_SAY_STT_GIGAAM_MODEL names a file of the user's own, which the daemon never downloads.
	STTGigaAMModelOwn bool
	STTLanguages      []string      // OX_SAY_STT_LANGUAGES: the user's languages; default the Mac's preferred ones (see Recognizers)
	STTLanguagesSet   bool          // OX_SAY_STT_LANGUAGES (or --stt-languages) was given
	STTPackBin        string        // OX_SAY_STT_PACK_BIN: path to ox-tinyasr
	STTPackPort       int           // OX_SAY_STT_PACK_PORT: loopback port the language pack server binds
	STTVADModel       string        // OX_SAY_STT_VAD_MODEL: silero VAD model enabling streaming sessions
	STTWhisperModel   string        // OX_SAY_STT_WHISPER_MODEL: whisper weights
	STTGPU            string        // OX_SAY_STT_GPU: auto | on | off
	STTTimeout        time.Duration // OX_SAY_STT_TIMEOUT_SECS: fixed allowance; the engine's budget adds k×audio duration on top
	STTMaxUploadMB    int64         // OX_SAY_STT_MAX_UPLOAD_MB
	STTMaxAudio       time.Duration // OX_SAY_STT_MAX_AUDIO_SECS: longer audio is refused (400), not cut
	STTServer         string        // OX_SAY_STT_SERVER: on | off — resident ox-stt server
	STTPort           int           // OX_SAY_STT_PORT: loopback port the STT server binds
	STTPortSet        bool
	STTPackPortSet    bool
	STTIdleStop       time.Duration // OX_SAY_STT_IDLE_STOP_SECS
	STTBoostAlpha     float64       // OX_SAY_STT_BOOST_ALPHA: decoder boost of glossary terms, 0..100, 0 = off

	// GPUMemory is OX_SAY_GPU_MEMORY resolved by load: GPUMemoryUnified
	// (Apple Silicon: TTS and STT share the GPU, no lease) or
	// GPUMemoryDiscrete (a 4 GB card: the lease and the CPU-only resident
	// STT server, issue #11). A Config literal leaves it "", which is
	// discrete.
	GPUMemory string

	VoxCPM2Bin     string // OX_SAY_VOXCPM2_BIN: path to audiocpp_server
	VoxCPM2Model   string // OX_SAY_VOXCPM2_MODEL: VoxCPM2 GGUF
	VoxCPM2Port    int    // OX_SAY_VOXCPM2_PORT: loopback port the child binds
	VoxCPM2PortSet bool
	TTSModel       string // OX_SAY_TTS_MODEL: default model of a speech request
	NotesBin       string // OX_SAY_NOTES_BIN: path to ox-llm (llama-server)
	NotesModel     string // OX_SAY_NOTES_MODEL: the notes GGUF the operator pinned, or the built-in default
	NotesModelEnv  bool   // OX_SAY_NOTES_MODEL (or --notes-model) was given: it wins over a saved choice
	NotesPort      int    // OX_SAY_NOTES_PORT: loopback port the child binds
	NotesPortSet   bool
	// NotesURL is OX_SAY_NOTES_URL: the base URL of a notes model server already running on this Mac (an oMLX, say).
	// Set, notes calls go to that server and no child is spawned beside it; loopback hosts only. Empty leaves the
	// daemon to spawn its own child (or find a running one — see notesdiscover.go).
	NotesURL string
	// NotesModelID is OX_SAY_NOTES_MODEL_ID: the model id NotesURL serves. Required with NotesURL — the daemon never
	// asks a pinned server for a model of its own choosing. ""
	NotesModelID string
	// NotesKeyFile is OX_SAY_NOTES_KEY_FILE: a file holding NotesURL's bearer, read per call. Optional: a server
	// without auth needs none.
	NotesKeyFile string
	// CommandURL, CommandModelID and CommandKeyFile (OX_SAY_COMMAND_URL, OX_SAY_COMMAND_MODEL_ID,
	// OX_SAY_COMMAND_KEY_FILE) pin the model server command-mode turns call, apart from the notes model: a small
	// local model or a cloud model reached through a loopback gateway. Same rules as the notes trio (loopback URL,
	// the model id required with it, optional key file read per call). Unset, a command turn uses the notes model.
	CommandURL     string
	CommandModelID string
	CommandKeyFile string
	NotesIdleStop  time.Duration // OX_SAY_NOTES_IDLE_STOP_SECS
	DiarBin        string        // OX_SAY_DIAR_BIN: path to ox-diar (speaker diarization)
	CleanBin       string        // OX_SAY_CLEAN_BIN: path to ox-clean (voice cleanup)
	AECBin         string        // OX_SAY_AEC_BIN: path to ox-aec (meeting echo cancellation)

	// NotesPackagedBin is the ox-llm the release package stages in the engine
	// dir, never the OX_SAY_NOTES_BIN override: its presence is the package
	// fact that keeps the llama.cpp transition open (NotesHost).
	NotesPackagedBin string
	// HostMemoryBytes is the installed RAM read by load; 0 (a Config literal,
	// or an unreadable host) means unknown and never blocks VoxCPM2.
	HostMemoryBytes uint64
	// HostArch is the process architecture read by load (arm64, amd64). A
	// Config literal may leave it empty, meaning runtime.GOARCH.
	HostArch string
	// NotesModelsFrom is OX_SAY_MODELS_FROM: one more directory the notes installer looks in for a local copy of a model
	// (<dir>/<repo name>/), beside the Hugging Face cache, LM Studio and the notes_model_sources setting.
	NotesModelsFrom string
	// HostMacOSMajor is the running macOS major version read by load, 0 off
	// macOS or when it cannot be read. A Config literal may leave it 0, meaning
	// the host value is read when the notes gate asks for it.
	HostMacOSMajor int
	// HostMacOSMinor is the minor version read by load (26.2 → 2); 0 when unread, which only ever selects the
	// older notes engine pack.
	HostMacOSMinor int
	// NotesMLXPackDir is where the MLX notes engine pack is unpacked; its interpreter is the MLX notes server's
	// binary. The pack is downloaded with the first MLX notes model.
	NotesMLXPackDir string

	// AssumedMemoryBytes is OX_SAY_ASSUME_MEMORY_GB: a test and diagnostic knob that makes OneLargeEngine decide as if the
	// Mac had this much memory. 0 (unset) means the real HostMemoryBytes decides. It feeds that decision ONLY: the
	// VoxCPM2 and notes memory gates keep reading HostMemoryBytes, so the knob can switch the eviction on for a
	// 48 GB Mac without taking the gate's protection away from a small one.
	AssumedMemoryBytes uint64
}

// flagNames maps flag names to env var names for ApplyFlags.
var flagNames = map[string]string{
	"home":              "OX_SAY_HOME",
	"addr":              "OX_SAY_ADDR",
	"engine-port":       "OX_SAY_ENGINE_PORT",
	"engine-bin":        "OX_SAY_ENGINE_BIN",
	"model":             "OX_SAY_MODEL",
	"codec":             "OX_SAY_CODEC",
	"max-batch":         "OX_SAY_MAX_BATCH",
	"idle-stop":         "OX_SAY_IDLE_STOP_SECS",
	"startup-timeout":   "OX_SAY_STARTUP_TIMEOUT_SECS",
	"lang":              "OX_SAY_LANG",
	"voice":             "OX_SAY_VOICE",
	"seed":              "OX_SAY_SEED",
	"voice-ru":          "OX_SAY_VOICE_RU",
	"voice-en":          "OX_SAY_VOICE_EN",
	"engine-log-dir":    "OX_SAY_ENGINE_LOG_DIR",
	"cache-dir":         "OX_SAY_CACHE_DIR",
	"produce-out-dir":   "OX_SAY_PRODUCE_OUT_DIR",
	"stt-bin":           "OX_SAY_STT_BIN",
	"stt-model":         "OX_SAY_STT_MODEL",
	"stt-gigaam-bin":    "OX_SAY_STT_GIGAAM_BIN",
	"stt-pack-bin":      "OX_SAY_STT_PACK_BIN",
	"stt-pack-port":     "OX_SAY_STT_PACK_PORT",
	"stt-gigaam-model":  "OX_SAY_STT_GIGAAM_MODEL",
	"stt-languages":     "OX_SAY_STT_LANGUAGES",
	"stt-vad-model":     "OX_SAY_STT_VAD_MODEL",
	"stt-whisper-model": "OX_SAY_STT_WHISPER_MODEL",
	"stt-gpu":           "OX_SAY_STT_GPU",
	"stt-timeout":       "OX_SAY_STT_TIMEOUT_SECS",
	"stt-max-upload":    "OX_SAY_STT_MAX_UPLOAD_MB",
	"stt-max-audio":     "OX_SAY_STT_MAX_AUDIO_SECS",
	"stt-server":        "OX_SAY_STT_SERVER",
	"stt-port":          "OX_SAY_STT_PORT",
	"stt-idle-stop":     "OX_SAY_STT_IDLE_STOP_SECS",
	"stt-boost-alpha":   "OX_SAY_STT_BOOST_ALPHA",
	"gpu-memory":        "OX_SAY_GPU_MEMORY",
	"voxcpm2-bin":       "OX_SAY_VOXCPM2_BIN",
	"voxcpm2-model":     "OX_SAY_VOXCPM2_MODEL",
	"voxcpm2-port":      "OX_SAY_VOXCPM2_PORT",
	"tts-model":         "OX_SAY_TTS_MODEL",
	"notes-bin":         "OX_SAY_NOTES_BIN",
	"notes-model":       "OX_SAY_NOTES_MODEL",
	"notes-port":        "OX_SAY_NOTES_PORT",
	"notes-url":         "OX_SAY_NOTES_URL",
	"notes-model-id":    "OX_SAY_NOTES_MODEL_ID",
	"notes-key-file":    "OX_SAY_NOTES_KEY_FILE",
	"command-url":       "OX_SAY_COMMAND_URL",
	"command-model-id":  "OX_SAY_COMMAND_MODEL_ID",
	"command-key-file":  "OX_SAY_COMMAND_KEY_FILE",
	"models-from":       "OX_SAY_MODELS_FROM",
	"notes-idle-stop":   "OX_SAY_NOTES_IDLE_STOP_SECS",
	"diar-bin":          "OX_SAY_DIAR_BIN",
	"clean-bin":         "OX_SAY_CLEAN_BIN",
	"aec-bin":           "OX_SAY_AEC_BIN",
	// A test and diagnostic knob: see Config.AssumedMemoryBytes.
	"assume-memory-gb": "OX_SAY_ASSUME_MEMORY_GB",
}

// RegisterFlags registers one flag per supported env var on fs. Values set on
// the command line override the environment in Load.
func RegisterFlags(fs *flag.FlagSet) {
	for name, env := range flagNames {
		fs.String(name, "", "override "+env)
	}
}

// EnvKeys returns the sorted set of OX_SAY_* variables the daemon reads — the
// one table the loader draws on. `ox-say env-keys` prints them for
// the installers, which write exactly these into the LaunchAgent (and carry
// over exactly these on re-install), so a variable the daemon does not read —
// an installer knob like OX_SAY_BINDIR — cannot leak into the agent's
// environment.
func EnvKeys() []string {
	keys := make([]string, 0, len(flagNames))
	for _, env := range flagNames {
		keys = append(keys, env)
	}
	sort.Strings(keys)
	return keys
}

// defaultHome is the app-support dir the daemon's files live under when
// OX_SAY_HOME is unset.
func defaultHome(homeDir string) string {
	return filepath.Join(homeDir, "Library", "Application Support", "ox-say")
}

// Home resolves the daemon home the way Load does — OX_SAY_HOME, else the
// default app-support dir — so the CLI finds the files the daemon writes
// next to glossary.json (owner.token) without loading the whole config.
func Home() string {
	if h := os.Getenv("OX_SAY_HOME"); h != "" {
		return h
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return defaultHome(homeDir)
}

// Load reads configuration from the environment, then applies any flags that
// were explicitly set on fs (see RegisterFlags). It refuses a non-loopback
// listen address: the API has no auth and must never bind a LAN interface.
func Load(fs *flag.FlagSet) (*Config, error) {
	overrides := map[string]string{}
	if fs != nil {
		fs.Visit(func(f *flag.Flag) {
			overrides[flagNames[f.Name]] = f.Value.String()
		})
	}
	return load(os.Getenv, overrides)
}

func load(getenv func(string) string, overrides map[string]string) (*Config, error) {
	get := func(key string) string {
		if v, ok := overrides[key]; ok {
			return v
		}
		return getenv(key)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("config: user home dir: %w", err)
	}

	c := &Config{
		Home:            get("OX_SAY_HOME"),
		Addr:            orDefault(get("OX_SAY_ADDR"), DefaultAddr),
		EngineLogDir:    orDefault(get("OX_SAY_ENGINE_LOG_DIR"), filepath.Join(homeDir, "Library", "Logs", "ox-say")),
		CacheDir:        orDefault(get("OX_SAY_CACHE_DIR"), filepath.Join(homeDir, "Library", "Caches", "ox-say")),
		ProduceOutDir:   orDefault(get("OX_SAY_PRODUCE_OUT_DIR"), filepath.Join(homeDir, DefaultProduceOutDir)),
		Lang:            get("OX_SAY_LANG"),
		Voice:           get("OX_SAY_VOICE"),
		VoiceRU:         get("OX_SAY_VOICE_RU"),
		VoiceEN:         get("OX_SAY_VOICE_EN"),
		HostArch:        runtime.GOARCH,
		NotesModelsFrom: get("OX_SAY_MODELS_FROM"),
		HostMacOSMajor:  hostMacOSMajor(),
		HostMacOSMinor:  hostMacOSMinor(),
	}
	if c.Seed, err = seedVar(get("OX_SAY_SEED")); err != nil {
		return nil, err
	}
	if c.Home == "" {
		c.Home = defaultHome(homeDir)
	}
	engineDir := defaultEngineDir(c.Home)

	if c.EngineBin = get("OX_SAY_ENGINE_BIN"); c.EngineBin == "" {
		c.EngineBin = filepath.Join(engineDir, "tts-server")
	}
	if c.Model = get("OX_SAY_MODEL"); c.Model == "" {
		c.Model = filepath.Join(c.Home, "models", "qwen-talker-0.6b-base-Q8_0.gguf")
	}
	if c.Codec = get("OX_SAY_CODEC"); c.Codec == "" {
		c.Codec = filepath.Join(c.Home, "models", "qwen-tokenizer-12hz-F32.gguf")
	}

	if c.EnginePort, err = intVar(get("OX_SAY_ENGINE_PORT"), DefaultEnginePort); err != nil {
		return nil, fmt.Errorf("config: OX_SAY_ENGINE_PORT: %w", err)
	}
	c.EnginePortSet = get("OX_SAY_ENGINE_PORT") != ""
	if c.MaxBatch, err = intVar(get("OX_SAY_MAX_BATCH"), DefaultMaxBatch); err != nil {
		return nil, fmt.Errorf("config: OX_SAY_MAX_BATCH: %w", err)
	}
	idleSecs, err := intVar(get("OX_SAY_IDLE_STOP_SECS"), DefaultIdleStopSecs)
	if err != nil {
		return nil, fmt.Errorf("config: OX_SAY_IDLE_STOP_SECS: %w", err)
	}
	c.IdleStop = time.Duration(idleSecs) * time.Second
	startSecs, err := intVar(get("OX_SAY_STARTUP_TIMEOUT_SECS"), DefaultStartupTimeout)
	if err != nil {
		return nil, fmt.Errorf("config: OX_SAY_STARTUP_TIMEOUT_SECS: %w", err)
	}
	c.StartupTimeout = time.Duration(startSecs) * time.Second

	if err := loadSTT(c, get, engineDir); err != nil {
		return nil, err
	}

	c.Host, c.Port, err = splitLoopbackAddr(c.Addr)
	if err != nil {
		return nil, err
	}
	// The STT server binds its own loopback port; a collision with either
	// of the other two listeners is a config error, not a bind-time one.
	if c.STTPort == c.EnginePort {
		return nil, fmt.Errorf("config: OX_SAY_STT_PORT %d collides with OX_SAY_ENGINE_PORT", c.STTPort)
	}
	if p, perr := strconv.Atoi(c.Port); perr == nil && c.STTPort == p {
		return nil, fmt.Errorf("config: OX_SAY_STT_PORT %d collides with OX_SAY_ADDR", c.STTPort)
	}
	if err := loadVoxCPM2(c, get, engineDir); err != nil {
		return nil, err
	}
	if err := loadNotes(c, get, engineDir); err != nil {
		return nil, err
	}
	// After the other ports are parsed: an explicit pack port must collide with none that was chosen.
	if err := loadSTTPackPort(c, get); err != nil {
		return nil, err
	}
	if c.DiarBin = get("OX_SAY_DIAR_BIN"); c.DiarBin == "" {
		c.DiarBin = filepath.Join(engineDir, "ox-diar")
	}
	if c.CleanBin = get("OX_SAY_CLEAN_BIN"); c.CleanBin == "" {
		c.CleanBin = filepath.Join(engineDir, "ox-clean")
	}
	if c.AECBin = get("OX_SAY_AEC_BIN"); c.AECBin == "" {
		c.AECBin = filepath.Join(engineDir, "ox-aec")
	}
	return c, nil
}

// OtherPorts is every configured ox-say port (the daemon's address and the five engines') but the one the variable
// except sets ("" keeps all).
func (c *Config) OtherPorts(except string) []int {
	addrPort, _ := strconv.Atoi(c.Port)
	var ports []int
	for _, p := range []struct {
		env  string
		port int
	}{
		{"OX_SAY_ADDR", addrPort},
		{"OX_SAY_ENGINE_PORT", c.EnginePort},
		{"OX_SAY_STT_PORT", c.STTPort},
		{"OX_SAY_STT_PACK_PORT", c.STTPackPort},
		{"OX_SAY_VOXCPM2_PORT", c.VoxCPM2Port},
		{"OX_SAY_NOTES_PORT", c.NotesPort},
	} {
		if p.env != except {
			ports = append(ports, p.port)
		}
	}
	return ports
}

// DiarModelsDir is what ox-diar takes as --models: scripts/fetch-models.sh writes nemotron-3-diarization/ and
// speaker-diarization/ inside it.
func (c *Config) DiarModelsDir() string { return filepath.Join(c.Home, "models", "diar") }

// DiarModelsReady reports whether the diarization models are all there: the Nemotron set's marker
// (nemotron-3-diarization/.ox-say-revision) names NemotronModelsRevision AND the speaker-embedding set's marker
// (speaker-diarization/.fluidaudio-revision) names DiarModelsRevision. ox-diar loads both, so a Mac with one of them
// would only fail the run. fetch-models.sh writes each marker last, after every file of its set passed its checksum, so
// a fetch that was cut short, or an older revision, reads as not ready. The markers are read per call: a model fetched
// later works at once.
func (c *Config) DiarModelsReady() bool {
	return markerIs(filepath.Join(c.DiarModelsDir(), "nemotron-3-diarization", ".ox-say-revision"), NemotronModelsRevision) &&
		markerIs(filepath.Join(c.DiarModelsDir(), "speaker-diarization", ".fluidaudio-revision"), DiarModelsRevision)
}

// CleanModelsDir is where scripts/fetch-models.sh --clean-only writes the voice-cleanup set: mossformer2-se-48k/ inside it.
func (c *Config) CleanModelsDir() string { return filepath.Join(c.Home, "models", "clean") }

// CleanModelsReady reports whether the voice-cleanup set is all there: the marker fetch-models.sh writes last, after
// every file passed its checksum, names CleanModelsRevision. A cut-short fetch, a failed re-fetch and an older
// revision all read as not ready. The marker is read per call: a set fetched later works at once.
func (c *Config) CleanModelsReady() bool {
	return markerIs(filepath.Join(c.CleanModelsDir(), "mossformer2-se-48k", ".ox-say-revision"), CleanModelsRevision)
}

// markerIs: the file holds exactly want (a trailing newline allowed).
func markerIs(path, want string) bool {
	raw, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(raw)) == want
}

// loadSTT reads the speech-to-text keys: paths, device, budgets and the
// resident server. Its port is checked against the other listeners by load.
func loadSTT(c *Config, get func(string) string, engineDir string) error {
	var err error
	if c.STTBin = get("OX_SAY_STT_BIN"); c.STTBin == "" {
		c.STTBin = filepath.Join(engineDir, "ox-stt")
	}
	if c.STTModel = get("OX_SAY_STT_MODEL"); c.STTModel == "" {
		c.STTModel = filepath.Join(c.Home, "models", STTModelFile)
	}
	loadRecognizers(c, get, engineDir)
	if c.STTVADModel = get("OX_SAY_STT_VAD_MODEL"); c.STTVADModel == "" {
		c.STTVADModel = filepath.Join(c.Home, "models", "ggml-silero-v5.1.2.bin")
	}
	if c.STTWhisperModel = get("OX_SAY_STT_WHISPER_MODEL"); c.STTWhisperModel == "" {
		c.STTWhisperModel = filepath.Join(c.Home, "models", "ggml-large-v3-turbo.bin")
	}
	if c.STTGPU, err = resolveSTTGPU(get("OX_SAY_STT_GPU")); err != nil {
		return err
	}
	if c.GPUMemory, err = resolveGPUMemory(get("OX_SAY_GPU_MEMORY")); err != nil {
		return err
	}
	sttSecs, err := intVar(get("OX_SAY_STT_TIMEOUT_SECS"), DefaultSTTTimeout)
	if err != nil {
		return fmt.Errorf("config: OX_SAY_STT_TIMEOUT_SECS: %w", err)
	}
	if sttSecs < 1 || sttSecs > maxSTTSecs {
		return fmt.Errorf("config: OX_SAY_STT_TIMEOUT_SECS %d: want 1..%d", sttSecs, maxSTTSecs)
	}
	c.STTTimeout = time.Duration(sttSecs) * time.Second
	if c.STTMaxUploadMB, err = int64Var(get("OX_SAY_STT_MAX_UPLOAD_MB"), DefaultSTTMaxUploadMB); err != nil {
		return fmt.Errorf("config: OX_SAY_STT_MAX_UPLOAD_MB: %w", err)
	}
	if c.STTMaxUploadMB < 1 || c.STTMaxUploadMB > maxSTTUploadMB {
		return fmt.Errorf("config: OX_SAY_STT_MAX_UPLOAD_MB %d: want 1..%d", c.STTMaxUploadMB, maxSTTUploadMB)
	}
	audioSecs, err := intVar(get("OX_SAY_STT_MAX_AUDIO_SECS"), DefaultSTTMaxAudio)
	if err != nil {
		return fmt.Errorf("config: OX_SAY_STT_MAX_AUDIO_SECS: %w", err)
	}
	if audioSecs < 1 || audioSecs > maxSTTSecs {
		return fmt.Errorf("config: OX_SAY_STT_MAX_AUDIO_SECS %d: want 1..%d", audioSecs, maxSTTSecs)
	}
	c.STTMaxAudio = time.Duration(audioSecs) * time.Second

	c.STTServer = orDefault(get("OX_SAY_STT_SERVER"), "on")
	switch c.STTServer {
	case "on", "off":
	default:
		return fmt.Errorf("config: OX_SAY_STT_SERVER %q: want on|off", c.STTServer)
	}
	if c.STTPort, err = intVar(get("OX_SAY_STT_PORT"), DefaultSTTPort); err != nil {
		return fmt.Errorf("config: OX_SAY_STT_PORT: %w", err)
	}
	if c.STTPort < 1 || c.STTPort > 65535 {
		return fmt.Errorf("config: OX_SAY_STT_PORT %d: want 1..65535", c.STTPort)
	}
	c.STTPortSet = get("OX_SAY_STT_PORT") != ""
	sttIdleSecs, err := intVar(get("OX_SAY_STT_IDLE_STOP_SECS"), DefaultSTTIdleStop)
	if err != nil {
		return fmt.Errorf("config: OX_SAY_STT_IDLE_STOP_SECS: %w", err)
	}
	if sttIdleSecs < 1 {
		return fmt.Errorf("config: OX_SAY_STT_IDLE_STOP_SECS %d: want >= 1", sttIdleSecs)
	}
	c.STTIdleStop = time.Duration(sttIdleSecs) * time.Second
	c.STTBoostAlpha = DefaultSTTBoostAlpha
	if v := strings.TrimSpace(get("OX_SAY_STT_BOOST_ALPHA")); v != "" {
		a, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(a) || a < 0 || a > maxSTTBoostAlpha {
			return fmt.Errorf("config: OX_SAY_STT_BOOST_ALPHA %q: want a number in 0..%g (0 = off)", v, maxSTTBoostAlpha)
		}
		c.STTBoostAlpha = a
	}
	return nil
}

// loadVoxCPM2 reads the quality-engine keys and the default TTS model. It
// runs after the other ports are parsed: its port must collide with none.
func loadVoxCPM2(c *Config, get func(string) string, engineDir string) error {
	if c.VoxCPM2Bin = get("OX_SAY_VOXCPM2_BIN"); c.VoxCPM2Bin == "" {
		c.VoxCPM2Bin = filepath.Join(engineDir, "audiocpp_server")
	}
	if c.VoxCPM2Model = get("OX_SAY_VOXCPM2_MODEL"); c.VoxCPM2Model == "" {
		c.VoxCPM2Model = filepath.Join(c.Home, "models", VoxCPM2ModelFile)
	}
	var err error
	if c.VoxCPM2Port, err = intVar(get("OX_SAY_VOXCPM2_PORT"), DefaultVoxCPM2Port); err != nil {
		return fmt.Errorf("config: OX_SAY_VOXCPM2_PORT: %w", err)
	}
	if c.VoxCPM2Port < 1 || c.VoxCPM2Port > 65535 {
		return fmt.Errorf("config: OX_SAY_VOXCPM2_PORT %d: want 1..65535", c.VoxCPM2Port)
	}
	c.VoxCPM2PortSet = get("OX_SAY_VOXCPM2_PORT") != ""
	addrPort, _ := strconv.Atoi(c.Port)
	switch c.VoxCPM2Port {
	case c.EnginePort, c.STTPort, addrPort:
		return fmt.Errorf("config: OX_SAY_VOXCPM2_PORT %d collides with another ox-say listener", c.VoxCPM2Port)
	}
	c.TTSModel = orDefault(get("OX_SAY_TTS_MODEL"), TTSModelQwen)
	if c.TTSModel != TTSModelQwen && c.TTSModel != TTSModelVoxCPM2 {
		return fmt.Errorf("config: OX_SAY_TTS_MODEL %q: want %s|%s", c.TTSModel, TTSModelQwen, TTSModelVoxCPM2)
	}
	c.HostMemoryBytes = hostMemoryBytes()
	if raw := get("OX_SAY_ASSUME_MEMORY_GB"); raw != "" {
		gb, err := intVar(raw, 0)
		if err != nil {
			return fmt.Errorf("config: OX_SAY_ASSUME_MEMORY_GB: %w", err)
		}
		if gb < 1 {
			return fmt.Errorf("config: OX_SAY_ASSUME_MEMORY_GB %d: want >= 1 (or unset)", gb)
		}
		c.AssumedMemoryBytes = uint64(gb) * bytesPerGB
	}
	return nil
}

// loadNotes reads the meeting-notes engine keys. Its port must collide with
// no other listener.
func loadNotes(c *Config, get func(string) string, engineDir string) error {
	c.NotesPackagedBin = filepath.Join(engineDir, "ox-llm")
	c.NotesMLXPackDir = filepath.Join(c.Home, "engine-packs", "notes-mlx")
	if c.NotesBin = get("OX_SAY_NOTES_BIN"); c.NotesBin == "" {
		c.NotesBin = c.NotesPackagedBin
	}
	if c.NotesModel = get("OX_SAY_NOTES_MODEL"); c.NotesModel == "" {
		c.NotesModel = filepath.Join(c.Home, "models", NotesModelFile)
	} else {
		c.NotesModelEnv = true
	}
	rawPort := get("OX_SAY_NOTES_PORT")
	var err error
	if c.NotesPort, err = intVar(rawPort, DefaultNotesPort); err != nil {
		return fmt.Errorf("config: OX_SAY_NOTES_PORT: %w", err)
	}
	if c.NotesPort < 1 || c.NotesPort > 65535 {
		return fmt.Errorf("config: OX_SAY_NOTES_PORT %d: want 1..65535", c.NotesPort)
	}
	// Only an explicitly set colliding port is a config error: a user who
	// moved another engine to the default notes port before notes existed
	// must not lose the daemon (#243); the notes port then moves at spawn.
	c.NotesPortSet = rawPort != ""
	if c.NotesPortSet && slices.Contains(c.OtherPorts("OX_SAY_NOTES_PORT"), c.NotesPort) {
		return fmt.Errorf("config: OX_SAY_NOTES_PORT %d collides with another ox-say listener", c.NotesPort)
	}
	if c.NotesURL = get("OX_SAY_NOTES_URL"); c.NotesURL != "" {
		if err := notesURL(c, get); err != nil {
			return err
		}
	}
	if c.CommandURL = get("OX_SAY_COMMAND_URL"); c.CommandURL != "" {
		c.CommandModelID = get("OX_SAY_COMMAND_MODEL_ID")
		if c.CommandModelID != "" && strings.Trim(strings.ReplaceAll(c.CommandModelID, ",", ""), " \t") == "" {
			return fmt.Errorf("config: OX_SAY_COMMAND_MODEL_ID %q has no model id: want one or more comma-separated ids", c.CommandModelID)
		}
		if c.CommandURL, err = pinnedServer("OX_SAY_COMMAND_URL", c.CommandURL, "OX_SAY_COMMAND_MODEL_ID", c.CommandModelID); err != nil {
			return err
		}
		c.CommandKeyFile = get("OX_SAY_COMMAND_KEY_FILE")
	}
	idle, err := intVar(get("OX_SAY_NOTES_IDLE_STOP_SECS"), DefaultNotesIdleStop)
	if err != nil {
		return fmt.Errorf("config: OX_SAY_NOTES_IDLE_STOP_SECS: %w", err)
	}
	if idle < 1 {
		return fmt.Errorf("config: OX_SAY_NOTES_IDLE_STOP_SECS %d: want >= 1", idle)
	}
	c.NotesIdleStop = time.Duration(idle) * time.Second
	return nil
}

// notesURL reads OX_SAY_NOTES_URL and the keys that come with it: a pinned notes server is a loopback base URL (the
// API carries its bearer and never leaves the Mac), with the model id it serves — required, the daemon never asks a
// pinned server for a model of its own choosing — and an optional key file. The URL is stored without its trailing
// slash: callers append /v1 themselves.
func notesURL(c *Config, get func(string) string) error {
	var err error
	c.NotesModelID = get("OX_SAY_NOTES_MODEL_ID")
	if c.NotesURL, err = pinnedServer("OX_SAY_NOTES_URL", c.NotesURL, "OX_SAY_NOTES_MODEL_ID", c.NotesModelID); err != nil {
		return err
	}
	c.NotesKeyFile = get("OX_SAY_NOTES_KEY_FILE")
	return nil
}

// pinnedServer validates one pinned model server — a loopback base URL — and its model id (idVar names it; empty is
// refused: the daemon never asks a pinned server for a model of its own choosing). It returns the URL without its trailing slash. Shared by the notes and the command-model settings.
func pinnedServer(urlVar, raw, idVar, id string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("config: %s %q: want an http(s) loopback URL like http://127.0.0.1:8098", urlVar, raw)
	}
	switch u.Hostname() {
	case "127.0.0.1", "::1", "localhost":
	default:
		return "", fmt.Errorf("config: %s %q: only loopback hosts (127.0.0.1, ::1, localhost) are allowed", urlVar, raw)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("config: %s %q: want the server base only, without a path, query or fragment", urlVar, raw)
	}
	if id == "" {
		return "", fmt.Errorf("config: %s needs %s, the model the server serves", urlVar, idVar)
	}
	return strings.TrimSuffix(raw, "/"), nil
}

// Codes for why the notes engine is unavailable. engine_missing: this install
// has no ox-llm (update ox-say); model_missing: the download adds it;
// unsupported: this Mac has too little memory; unsupported_os: the macOS
// version is below the model engine's floor; unsupported_engine: the resolved
// model's engine cannot run on this architecture any more; port_blocked: the
// explicitly set notes port is held by another program (set OX_SAY_NOTES_PORT).
const (
	NotesReasonEngineMissing     = "engine_missing"
	NotesReasonModelMissing      = "model_missing"
	NotesReasonUnsupported       = "unsupported"
	NotesReasonUnsupportedOS     = "unsupported_os"
	NotesReasonUnsupportedEngine = "unsupported_engine"
	NotesReasonPortBlocked       = "port_blocked"
)

// NotesBlock reports why the notes engine cannot run, as a code for a program
// and a sentence for a person; both are "" when it can. The resolved model's
// engine and memory floors gate it (a 16 GB Mac runs the 4B but not the 27B).
// Files are stat'ed per call, so a model downloaded later works without a
// restart.
func (c *Config) NotesBlock(res NotesResolution) (code, reason string) {
	host := res.Host
	if host.HostMem == 0 && host.Arch == "" && host.MacOSMajor == 0 && !host.Transition {
		host = c.NotesHost()
	}
	engineName := NotesEngineOf(res)
	entryArch := ""
	minMacOS := 0
	if res.Entry != nil {
		entryArch = res.Entry.Arch
		minMacOS = notesMinMacOSFor(res.Entry, host)
	} else {
		if engineName == NotesEngineMLX {
			minMacOS = notesMLXMinMacOS
		}
		minMacOS = max(minMacOS, notesHostMinMacOS(host)) // a custom GGUF on Apple Silicon below macOS 15 has no engine either
	}
	if engineName != "" && !notesEngineArchSupported(engineName, entryArch, host) {
		if engineName == NotesEngineLlamaCpp {
			return NotesReasonUnsupportedEngine, "This notes model uses llama.cpp, which ox-say no longer runs on Apple Silicon. Choose an MLX notes model."
		}
		return NotesReasonUnsupportedEngine, "This notes model needs Apple Silicon; this Mac cannot run MLX notes."
	}
	if engineName != "" && !notesOSCompatible(minMacOS, host) {
		if host.MacOSMajor != 0 {
			return NotesReasonUnsupportedOS, fmt.Sprintf("Meeting notes need macOS %d or later on Apple Silicon; this Mac runs macOS %d.", minMacOS, host.MacOSMajor)
		}
		return NotesReasonUnsupportedOS, fmt.Sprintf("Meeting notes need macOS %d or later on Apple Silicon.", minMacOS)
	}
	if res.Entry != nil && host.HostMem != 0 && host.HostMem < uint64(res.Entry.MinMemoryGB)*bytesPerGB {
		return NotesReasonUnsupported, fmt.Sprintf("%s needs at least %d GB of memory; this Mac has %d GB.",
			res.Entry.Name, res.Entry.MinMemoryGB, host.HostMem/bytesPerGB)
	}
	if res.Entry == nil && host.HostMem != 0 && host.HostMem < NotesMinMemoryGB*bytesPerGB {
		return NotesReasonUnsupported, fmt.Sprintf("Meeting notes need at least %d GB of memory; this Mac has %d GB.",
			NotesMinMemoryGB, host.HostMem/bytesPerGB)
	}
	if engineName == NotesEngineMLX {
		// The MLX server runs from its own pack, which the installer fetches with the model (or alone, when the model is
		// complete): ox-llm plays no part. A pack this Mac can take is a download away — the verdict is the one that
		// shows the Download row — and only a Mac no pack fits has no engine at all.
		if !isRegularFile(c.NotesMLXPython()) {
			pack := NotesMLXPackFor(host)
			if pack == nil {
				return NotesReasonEngineMissing, "There is no notes engine for this version of macOS."
			}
			if res.Entry == nil {
				// The installer fetches catalog models, with their pack: a folder of the user's own is not one it can install.
				return NotesReasonEngineMissing, "The notes engine is not installed yet. It comes with a notes model from the list; download one first."
			}
			size := pack.Bytes
			if !res.Installed && res.Entry != nil {
				size += res.Entry.TotalBytes()
				return NotesReasonModelMissing, fmt.Sprintf("The notes model and its engine are not downloaded yet (about %.1f GB).", float64(size)/1e9)
			}
			return NotesReasonModelMissing, fmt.Sprintf("The notes engine is not downloaded yet (about %.1f GB).", float64(size)/1e9)
		}
	} else if !isRegularFile(c.NotesBin) {
		return NotesReasonEngineMissing, "This ox-say install has no notes engine. Update ox-say."
	}
	if !res.Installed {
		return NotesReasonModelMissing, res.MissingText()
	}
	return "", ""
}

// Codes for why VoxCPM2 is unavailable, for a UI that must tell "an install
// would fix this" from "this Mac cannot run it".
const (
	// VoxReasonUnsupported: the hardware cannot run it (no Apple Silicon, too
	// little memory). No install helps.
	VoxReasonUnsupported = "unsupported"
	// VoxReasonModelMissing: the engine or its model is not on disk. The
	// installer with OX_SAY_WITH_VOXCPM2=1 adds both.
	VoxReasonModelMissing = "model_missing"
)

// VoxCPM2Unavailable reports, in plain words for a UI, why the VoxCPM2 engine
// cannot serve on this host, or "" when it can.
func (c *Config) VoxCPM2Unavailable() string {
	_, reason := c.VoxCPM2Block()
	return reason
}

// VoxCPM2Block is VoxCPM2Unavailable with a machine-readable code
// (VoxReasonUnsupported or VoxReasonModelMissing); both are "" when it can
// serve. The model file — not the binary alone — enables it: a release install
// on arm64 carries the binary without the 3 GB model. Files are stat'ed per
// call, so a model fetched later works without a daemon restart.
func (c *Config) VoxCPM2Block() (code, reason string) {
	if !c.UnifiedMemory() {
		return VoxReasonUnsupported, "Studio voices (VoxCPM2) need a Mac with Apple Silicon; this computer cannot run them."
	}
	if c.HostMemoryBytes != 0 && c.HostMemoryBytes < VoxCPM2MinMemoryGB*bytesPerGB {
		return VoxReasonUnsupported, fmt.Sprintf("Studio voices (VoxCPM2) need at least %d GB of memory; this Mac has %d GB.",
			VoxCPM2MinMemoryGB, c.HostMemoryBytes/bytesPerGB)
	}
	if !isRegularFile(c.VoxCPM2Bin) {
		return VoxReasonModelMissing, "The studio voice engine is not installed. Reinstall ox-say with OX_SAY_WITH_VOXCPM2=1."
	}
	if !isRegularFile(c.VoxCPM2Model) {
		return VoxReasonModelMissing, "The studio voice model is not downloaded yet. Run the installer with OX_SAY_WITH_VOXCPM2=1 to add it."
	}
	return "", ""
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// defaultEngineDir is where the engine binaries default to. When the daemon's
// own executable resolves into <X>.app/Contents/Helpers — the launchd agent
// runs bin/ox-say, a symlink into the bundle — the engines travel with the
// daemon, so the dir is the resolved executable's own (the one-version plan,
// 2026-10-15: one bundle is the versioned unit). Everywhere else it stays
// <home>/engine, the only layout in production today. A failed exe lookup or
// EvalSymlinks falls back to <home>/engine: the daemon must still start.
func defaultEngineDir(home string) string {
	fallback := filepath.Join(home, "engine")
	exe, err := daemonExe()
	if err != nil {
		return fallback
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return fallback
	}
	if dir := filepath.Dir(resolved); isBundleHelpersDir(dir) {
		return dir
	}
	return fallback
}

// isBundleHelpersDir reports whether dir is <X>.app/Contents/Helpers.
func isBundleHelpersDir(dir string) bool {
	if filepath.Base(dir) != "Helpers" {
		return false
	}
	if filepath.Base(filepath.Dir(dir)) != "Contents" {
		return false
	}
	return filepath.Ext(filepath.Base(filepath.Dir(filepath.Dir(dir)))) == ".app"
}

// resolveSTTGPU validates OX_SAY_STT_GPU; empty means auto.
func resolveSTTGPU(v string) (string, error) {
	switch v = orDefault(v, STTGPUAuto); v {
	case STTGPUAuto, STTGPUOn, STTGPUOff:
		return v, nil
	}
	return "", fmt.Errorf("config: OX_SAY_STT_GPU %q: want %s|%s|%s", v, STTGPUAuto, STTGPUOn, STTGPUOff)
}

// resolveGPUMemory validates OX_SAY_GPU_MEMORY and resolves auto (the
// default) against the host.
func resolveGPUMemory(v string) (string, error) {
	switch orDefault(v, GPUMemoryAuto) {
	case GPUMemoryAuto:
		if hostUnifiedMemory() {
			return GPUMemoryUnified, nil
		}
		return GPUMemoryDiscrete, nil
	case GPUMemoryUnified:
		return GPUMemoryUnified, nil
	case GPUMemoryDiscrete:
		return GPUMemoryDiscrete, nil
	}
	return "", fmt.Errorf("config: OX_SAY_GPU_MEMORY %q: want auto|unified|discrete", v)
}

// UnifiedMemory reports whether the GPU shares system memory with the CPU
// (Apple Silicon): the TTS engine and the resident STT server then run on
// the GPU side by side and no GPU lease is taken. Anything else — the zero
// value included — keeps the discrete-card arbitration (issue #11).
func (c *Config) UnifiedMemory() bool { return c.GPUMemory == GPUMemoryUnified }

// OneLargeEngine reports whether the large GPU engines take turns: Apple Silicon with less memory than
// OneLargeEngineBelowGB, where two of them do not fit what Metal may wire. An unknown size (0) never turns it on, like
// the memory gates. OX_SAY_ASSUME_MEMORY_GB, when set, replaces the size for this decision alone.
func (c *Config) OneLargeEngine() bool {
	if !c.UnifiedMemory() {
		return false
	}
	mem := c.HostMemoryBytes
	if c.AssumedMemoryBytes != 0 {
		mem = c.AssumedMemoryBytes
	}
	return mem != 0 && mem < OneLargeEngineBelowGB*bytesPerGB
}

func intVar(v string, def int) (int, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q", v)
	}
	return n, nil
}

// MaxSeed is the largest seed either speech engine takes (an unsigned 32-bit
// integer; VoxCPM2 refuses more, and qwen3-tts treats a negative one as "draw
// a random seed").
const MaxSeed = 1<<32 - 1

// seedVar parses OX_SAY_SEED: empty = no daemon default (nil), else 0..MaxSeed.
// A value outside it is an error, not a silent fallback to a random voice.
func seedVar(v string) (*int64, error) {
	if v == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 || n > MaxSeed {
		return nil, fmt.Errorf("config: OX_SAY_SEED %q: want an integer in 0..%d", v, int64(MaxSeed))
	}
	return &n, nil
}

func int64Var(v string, def int64) (int64, error) {
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q", v)
	}
	return n, nil
}

// splitLoopbackAddr splits host:port and refuses anything that is not a
// loopback address. The daemon has no authentication; binding a public
// interface would expose TTS and voice registration to the network.
func splitLoopbackAddr(addr string) (host, port string, err error) {
	host, port, err = net.SplitHostPort(addr)
	if err != nil {
		return "", "", fmt.Errorf("config: OX_SAY_ADDR %q: %w", addr, err)
	}
	if host == "" {
		return "", "", fmt.Errorf("config: OX_SAY_ADDR %q: empty host binds all interfaces; use a loopback address", addr)
	}
	if ip, perr := netip.ParseAddr(host); perr == nil {
		if !ip.IsLoopback() {
			return "", "", fmt.Errorf("config: OX_SAY_ADDR %q: %s is not a loopback address", addr, host)
		}
		return host, port, nil
	}
	// Hostname form (e.g. "localhost"): every resolved address must be loopback.
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return "", "", fmt.Errorf("config: OX_SAY_ADDR %q: cannot resolve host %q", addr, host)
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return "", "", fmt.Errorf("config: OX_SAY_ADDR %q: %s resolves to non-loopback %s", addr, host, ip)
		}
	}
	return host, port, nil
}

// VoicesDir is where voice clips and metadata are persisted.
func (c *Config) VoicesDir() string { return filepath.Join(c.Home, "voices") }

// RunDir holds runtime state (the engine pidfile).
func (c *Config) RunDir() string { return filepath.Join(c.Home, "run") }

// PidPath is the child pidfile.
func (c *Config) PidPath() string { return filepath.Join(c.RunDir(), "engine.pid") }

// loadSTTPackPort reads the language pack server's port. Only an explicit one that collides with a chosen port is a
// config error; the default is moved at spawn like every engine port (OtherPorts keeps the other engines off it).
func loadSTTPackPort(c *Config, get func(string) string) error {
	raw := get("OX_SAY_STT_PACK_PORT")
	port, err := intVar(raw, DefaultSTTPackPort)
	if err != nil {
		return fmt.Errorf("config: OX_SAY_STT_PACK_PORT: %w", err)
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("config: OX_SAY_STT_PACK_PORT %d: want 1..65535", port)
	}
	c.STTPackPort, c.STTPackPortSet = port, raw != ""
	addrPort, _ := strconv.Atoi(c.Port)
	if c.STTPackPortSet && (port == c.STTPort || port == c.EnginePort || port == addrPort ||
		c.VoxCPM2PortSet && port == c.VoxCPM2Port || c.NotesPortSet && port == c.NotesPort) {
		return fmt.Errorf("config: OX_SAY_STT_PACK_PORT %d collides with another ox-say listener", port)
	}
	return nil
}
