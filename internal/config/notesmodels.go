package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The notes engines a catalog row can run on. mlx is the Apple Silicon
// engine; llamacpp is the llama.cpp build today's releases install.
const (
	NotesEngineMLX      = "mlx"
	NotesEngineLlamaCpp = "llamacpp"
)

// NotesFile is one pinned file of a notes model. llama.cpp rows have one;
// MLX rows name every file of their model directory.
type NotesFile struct {
	Name   string
	Bytes  int64
	SHA256 string
}

// The notes-model catalog: the one place that names the files the daemon can
// download for meeting notes. Kind drives behaviour, not order: standard and
// compact are the automatic choices (in this order); uncensored is offered
// only where it fits and is never picked automatically. custom is not a row —
// it is the user's own file, which ox-say never downloads and never deletes.
type NotesModelEntry struct {
	ID       string // catalog id, as PUT /v1/meetings/notes-model takes it
	Kind     string // standard | compact | uncensored
	Name     string // shown in the app's model list
	Engine   string // mlx | llamacpp
	Files    []NotesFile
	Dir      string // MLX model directory inside <home>/models; empty for a single-file GGUF
	Revision string // pinned Hugging Face revision of a directory model
	URL      string // https://huggingface.co/<repo>/resolve/<rev> a GGUF file is fetched from
	// ResidentBytes is the memory the loaded model itself occupies. It is not
	// TotalBytes: TotalBytes is download/disk size, while resident bytes feed
	// the memory-floor validation. 0 means the row does not know its residency.
	ResidentBytes int64
	MinMemoryGB   int    // the smallest Mac this model is offered on
	MinMacOS      int    // the oldest macOS major version this row runs on; 0 = no row-specific floor
	Arch          string // the one host architecture this row serves; "" = the legacy llama.cpp rule
	// ModelType is the model family an MLX row declares: the model_type of its config.json. A user's own model
	// directory must match one of the declared families (NotesMLXModelTypeAllowed).
	ModelType string
}

const (
	NotesKindStandard   = "standard"
	NotesKindCompact    = "compact"
	NotesKindUncensored = "uncensored"
	// NotesCustomID is the resolved id of a model that is not in the catalog:
	// the user's own GGUF (OX_SAY_NOTES_MODEL or a saved {"path"} choice).
	NotesCustomID = "custom"
)

// NotesCatalog is ordered for the automatic choice: the standard model first,
// the compact one as its lighter fallback. The uncensored entry is offered to
// a user who asks for it, never picked on its own. Today's rows are all
// llama.cpp GGUFs: they serve Intel Macs, and Apple Silicon Macs while the
// engine transition is open.
var NotesCatalog = []NotesModelEntry{
	{
		ID: "qwen3.5-9b", Kind: NotesKindStandard, Name: "Qwen3.5-9B Q4_K_M",
		Engine: NotesEngineLlamaCpp,
		Files: []NotesFile{
			{
				Name: "Qwen3.5-9B-Q4_K_M.gguf", Bytes: 5680522464,
				SHA256: "03b74727a860a56338e042c4420bb3f04b2fec5734175f4cb9fa853daf52b7e8",
			},
		},
		URL: "https://huggingface.co/unsloth/Qwen3.5-9B-GGUF/resolve/3885219b6810b007914f3a7950a8d1b469d598a5",
		// 24 GB: below it the 9B (about 7 GB resident, plus its KV cache) leaves
		// the browser running the call (1.5-4 GB) and macOS too little room; an
		// emulated 16 GB run fitted it with ~300 MB of GPU headroom.
		MinMemoryGB: 24,
		Arch:        "",
	},
	{
		ID: "qwen3.5-4b", Kind: NotesKindCompact, Name: "Qwen3.5-4B Q4_K_M",
		Engine: NotesEngineLlamaCpp,
		Files: []NotesFile{
			{
				Name: NotesModelFile, Bytes: NotesModelBytes,
				SHA256: "00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4",
			},
		},
		URL: "https://huggingface.co/unsloth/Qwen3.5-4B-GGUF/resolve/e87f176479d0855a907a41277aca2f8ee7a09523",
		// NotesMinMemoryGB: the smallest Mac any catalog model is offered on.
		MinMemoryGB: NotesMinMemoryGB,
		Arch:        "",
	},
	{
		ID: "qwen3.8-27b-uncensored", Kind: NotesKindUncensored, Name: "Qwen3.8-27B abliterated UD Q5_K_XL",
		Engine: NotesEngineLlamaCpp,
		Files: []NotesFile{
			{
				Name: "Huihui-Qwen3.8-27B-abliterated-UD-Q5_K_XL.gguf", Bytes: 20673612704,
				SHA256: "a6ff520853eba5cad302a2a16144b7fe683792cca7fb2830a08479e78ebe12b6",
			},
		},
		URL:         "https://huggingface.co/huihui-ai/Huihui-Qwen3.8-27B-abliterated-GGUF/resolve/1c69098e9c32db6dc06fc48f1d6cc75ad07da89e",
		MinMemoryGB: 32,
		Arch:        "",
	},
}

// NotesMLXPack is one pinned oMLX engine build: a release asset of this
// repository, verified by size and sha256 before it is unpacked. Model rows
// must never rely on a floating pack, so every row names an immutable release
// tag. MinMacOS and MinMinor are the macOS version floor: macos26 runs from
// 26.2 (its mlx wheels carry a 26.2 deployment target), so 26.0 and 26.1 get
// macos15. NotesMLXPackFor derives the choice from these two fields alone.
type NotesMLXPack struct {
	Variant  string
	URL      string
	Bytes    int64
	SHA256   string
	MinMacOS int
	// UnpackedBytes is the pack's size once unpacked: the sum of the regular files' sizes in the tarball's own listing
	// (python tarfile over the published asset). The installer needs the archive and the unpacked tree on disk together
	// at its peak, so its disk check adds this to the remaining download.
	UnpackedBytes int64
	// MinMinor is the minor floor within MinMacOS (26.2 → MinMacOS 26, MinMinor 2): the one place the pack's
	// deployment target is written. NotesMLXPackFor picks from it; no second constant names 26.2.
	MinMinor int
}

// NotesMLXPacks pins the notes-mlx-omlx-0.8.4-r2 release (oMLX 0.8.4 with
// engine/mlx/patches). A bump is a new release tag and a new pin here; the
// values are the release's SHA256SUMS and asset sizes.
var NotesMLXPacks = []NotesMLXPack{
	{
		Variant:  "macos15",
		URL:      "https://github.com/anatolykoptev/ox-say/releases/download/notes-mlx-omlx-0.8.4-r2/notes-mlx-macos15.tar.gz",
		Bytes:    372546663,
		SHA256:   "76ac980bb43550ec1629fab6ca933d698a197914a7ccbae354eb862fd54def87",
		MinMacOS: 15,
		// 31697 tar entries; the regular files' sizes summed over the published asset (python tarfile, r2 release).
		UnpackedBytes: 1176351152,
	},
	{
		Variant:  "macos26",
		URL:      "https://github.com/anatolykoptev/ox-say/releases/download/notes-mlx-omlx-0.8.4-r2/notes-mlx-macos26.tar.gz",
		Bytes:    407072891,
		SHA256:   "8464f3784e4216b1275bd86c1c815b98421c7acfdd6044061cc57b9bd14e4ecb",
		MinMacOS: 26,
		// 31697 tar entries; the regular files' sizes summed over the published asset (python tarfile, r2 release).
		UnpackedBytes: 1248066474,
		MinMinor:      2, // the macosx_26_0 mlx wheels carry minos 26.2 (libmlx.dylib, mlx/core.so)
	},
}

// NotesMLXModelTypeAllowed reports whether a user's own MLX directory with this config.json model_type is a family
// the notes engine serves. The catalog's MLX rows declare the families; before any row does there is no family to
// match against and any non-empty model_type passes (the load itself is the next check).
func NotesMLXModelTypeAllowed(modelType string) bool {
	if modelType == "" {
		return false
	}
	declared := false
	for i := range NotesCatalog {
		e := &NotesCatalog[i]
		if e.Engine != NotesEngineMLX || e.ModelType == "" {
			continue
		}
		declared = true
		if e.ModelType == modelType {
			return true
		}
	}
	return !declared
}

// NotesMLXPackFor is the pack variant this host runs: of the packs whose OS
// floor the host meets, the one with the highest floor (macos26 over macos15
// from macOS 26.2; macos15 below that). nil when no pack fits — macOS older
// than every floor, or a host whose version could not be read.
func NotesMLXPackFor(h NotesHost) *NotesMLXPack {
	var best *NotesMLXPack
	for i := range NotesMLXPacks {
		p := &NotesMLXPacks[i]
		if h.MacOSMajor == 0 || h.MacOSMajor < p.MinMacOS || (h.MacOSMajor == p.MinMacOS && h.MacOSMinor < p.MinMinor) {
			continue
		}
		if best == nil || p.MinMacOS > best.MinMacOS || (p.MinMacOS == best.MinMacOS && p.MinMinor > best.MinMinor) {
			best = p
		}
	}
	return best
}

// TotalBytes is the model's download and disk size: the sum of its pinned
// files, not a second number that can drift from them.
func (e NotesModelEntry) TotalBytes() int64 {
	var total int64
	for _, f := range e.Files {
		total += f.Bytes
	}
	return total
}

// Path is where the resolved model lives under modelsDir: the GGUF file for
// llama.cpp, the model directory for MLX.
func (e NotesModelEntry) Path(modelsDir string) string {
	if e.Dir != "" {
		return filepath.Join(modelsDir, e.Dir)
	}
	if len(e.Files) == 0 {
		return ""
	}
	return filepath.Join(modelsDir, e.Files[0].Name)
}

// NotesExclusiveBytes is the size above which a notes model is a large
// exclusive engine (see NotesExclusiveBelowGB); below it the notes engine may
// stay resident next to the voices on a big Mac.
const NotesExclusiveBytes = 12 << 30

// NotesExclusiveBelowGB is the Mac size under which a notes model over
// NotesExclusiveBytes takes turns with the other large engines — a wider net
// than OneLargeEngineBelowGB, because a 20 GB model does not share a 32 GB Mac.
const NotesExclusiveBelowGB = 48

// NotesModelEnv records that OX_SAY_NOTES_MODEL (or --notes-model) was given,
// so the resolver can tell an operator's pin from the built-in default even
// when the pin names the default path.

// Sources of the resolved notes model: env (OX_SAY_NOTES_MODEL, fixed by the
// install), saved (the user's stored choice), automatic (the catalog default).
const (
	NotesSourceEnv       = "env"
	NotesSourceSaved     = "saved"
	NotesSourceAutomatic = "automatic"
)

// Why the resolved model is not the preferred one. disk is the compact-model
// disk fallback today's installer already reports; legacy_engine is a
// llama.cpp row standing in for MLX during the engine transition.
const (
	NotesFallbackDisk         = "disk"
	NotesFallbackLegacyEngine = "legacy_engine"
)

// Why the row a fallback replaced could not run on this host.
const (
	NotesFallbackCauseUnsupportedArch = "unsupported_arch"
)

// NotesChoice is the user's stored pick of notes model — the contents of
// $OX_SAY_HOME/notes-model.json: {"id":"<catalog id>"} or {"path":"/abs/x.gguf"}.
// Exactly one of ID and Path is set; a file that holds neither (or an unknown
// id, or a relative path) is treated as no choice by the loader.
type NotesChoice struct {
	ID   string `json:"id,omitempty"`
	Path string `json:"path,omitempty"`
}

// NotesHost is what model resolution needs to know about this Mac. Arch is
// the process architecture (arm64, amd64; x86_64 is accepted as an alias).
// MacOSMajor is 15 for macOS 15.x, 0 when it cannot be read. Transition is
// true while llama.cpp is still allowed to serve Apple Silicon.
type NotesHost struct {
	HostMem    uint64
	Arch       string
	MacOSMajor int
	// MacOSMinor is the minor version (26.2 → 2), 0 when unread. Only a pack's finer OS floor reads it.
	MacOSMinor int
	Transition bool
}

// NotesResolveInput is what ResolveNotesModel needs; the caller gathers the
// IO (env, saved file, host facts, installed checks) so the choice itself
// stays pure and table-tested.
type NotesResolveInput struct {
	EnvPath   string            // OX_SAY_NOTES_MODEL, "" when unset
	Choice    *NotesChoice      // nil: no saved choice (absent, unreadable or unknown)
	ModelsDir string            // <home>/models
	Host      NotesHost         // memory, architecture, macOS and transition state
	Catalog   []NotesModelEntry // the rows the choice may name
	Installed func(string) bool // regular-file check on a model path
}

// NotesResolution is the answer: which file or directory the notes engine
// loads next, why that model, and whether it is on disk. Entry is nil for a
// custom file. Fallback names an engine substitution; it is empty whenever
// the resolution is the host's preferred engine.
type NotesResolution struct {
	Source    string           // env | saved | automatic
	ID        string           // catalog id, or "custom"
	Path      string           // the file or directory the notes engine names
	Entry     *NotesModelEntry // the catalog row, nil for a custom file
	Installed bool
	Host      NotesHost
	// Fallback names the substitution (legacy_engine); FallbackCause keeps why
	// the replaced row was unusable here (unsupported_arch) when that is known.
	Fallback      string
	FallbackCause string
}

// NotesModelByID finds a catalog entry by id.
func NotesModelByID(catalog []NotesModelEntry, id string) *NotesModelEntry {
	for i := range catalog {
		if catalog[i].ID == id {
			return &catalog[i]
		}
	}
	return nil
}

// NotesEntryForPath finds the catalog entry a model path belongs to. A GGUF
// path names its file; an MLX path names the model directory or a file inside
// it. This is the one by-path lookup, shared by the resolver and the daemon.
func NotesEntryForPath(catalog []NotesModelEntry, p string) *NotesModelEntry {
	if p == "" {
		return nil
	}
	clean := filepath.Clean(p)
	base := filepath.Base(clean)
	for i := range catalog {
		e := &catalog[i]
		if e.Dir != "" && notesPathHasSegment(clean, e.Dir) {
			return e
		}
		for _, f := range e.Files {
			if filepath.Base(f.Name) == base {
				return e
			}
		}
	}
	return nil
}

func notesPathHasSegment(path, want string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == want {
			return true
		}
	}
	return false
}

// NotesEngineOf is the engine the resolution needs: the catalog row's engine,
// or the custom-path rule — a directory is MLX, a regular file is llama.cpp
// whatever its suffix. The .gguf suffix decides only a path that is not on
// disk yet, so a missing download keeps the gate it had before the stat.
func NotesEngineOf(r NotesResolution) string {
	if r.Entry != nil {
		return r.Entry.Engine
	}
	path := filepath.Clean(r.Path)
	if path == "." || path == string(filepath.Separator) {
		return ""
	}
	if st, err := os.Stat(path); err == nil {
		if st.IsDir() {
			return NotesEngineMLX
		}
		if st.Mode().IsRegular() {
			return NotesEngineLlamaCpp
		}
	}
	if strings.EqualFold(filepath.Ext(path), ".gguf") {
		return NotesEngineLlamaCpp
	}
	return NotesEngineMLX
}

// notesFits reports whether this Mac's memory runs the entry; an unknown size
// (0) never blocks, the same convention as the other memory gates.
func notesFits(e *NotesModelEntry, hostMem uint64) bool {
	return hostMem == 0 || hostMem >= uint64(e.MinMemoryGB)*bytesPerGB
}

func notesNormalizedArch(arch string) string {
	switch strings.ToLower(arch) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	default:
		return strings.ToLower(arch)
	}
}

func notesKnownEngine(engine string) bool {
	return engine == NotesEngineMLX || engine == NotesEngineLlamaCpp
}

const notesMLXMinMacOS = 15

func notesEntryMinMacOS(e *NotesModelEntry) int {
	if e == nil {
		return 0
	}
	if e.Engine == NotesEngineMLX && e.MinMacOS == 0 {
		return notesMLXMinMacOS
	}
	return e.MinMacOS
}

// notesEngineArchSupported is the architecture half of the engine rule. The
// legacy rows have Arch "": llama.cpp serves Intel, and arm64 only while the
// transition is open. MLX is native Apple Silicon only.
func notesEngineArchSupported(engine, entryArch string, h NotesHost) bool {
	arch := notesNormalizedArch(h.Arch)
	if want := notesNormalizedArch(entryArch); want != "" && arch != want {
		return false
	}
	switch engine {
	case NotesEngineMLX:
		return arch == "arm64"
	case NotesEngineLlamaCpp:
		return arch == "amd64" || (arch == "arm64" && h.Transition)
	default:
		return false
	}
}

// notesMinMacOSFor is the oldest macOS this row runs on for this host: the row's own floor, and on Apple Silicon at least
// macOS 15 whatever the engine — ox-llm is no longer an arm64 notes engine below it, so the transition's installed GGUF
// must not keep notes running there. A macOS version that could not be read raises no floor of its own.
func notesMinMacOSFor(e *NotesModelEntry, h NotesHost) int {
	return max(notesEntryMinMacOS(e), notesHostMinMacOS(h))
}

// notesHostMinMacOS is the host's own floor, whatever the model: macOS 15 on Apple Silicon (when the version is known),
// none elsewhere. The one place the arm64 floor is written; a custom model without a catalog row takes it directly.
func notesHostMinMacOS(h NotesHost) int {
	if notesNormalizedArch(h.Arch) == "arm64" && h.MacOSMajor != 0 {
		return notesMLXMinMacOS
	}
	return 0
}

func notesOSCompatible(minMacOS int, h NotesHost) bool {
	return minMacOS == 0 || (h.MacOSMajor != 0 && h.MacOSMajor >= minMacOS)
}

// notesEngineCompatible is the engine/architecture/OS gate without the memory
// floor. A saved choice that fails it can fall back to the automatic row; a
// choice that merely needs more memory stays the user's choice and blocks.
func notesEngineCompatible(e *NotesModelEntry, h NotesHost) bool {
	return e != nil && len(e.Files) > 0 && notesKnownEngine(e.Engine) &&
		notesEngineArchSupported(e.Engine, e.Arch, h) &&
		notesOSCompatible(notesMinMacOSFor(e, h), h)
}

// NotesOffered reports whether this host can run the entry: engine,
// architecture, macOS floor and memory. It is the row-level gate the catalog
// UI and the automatic resolver share.
func NotesOffered(e *NotesModelEntry, h NotesHost) bool {
	return notesEngineCompatible(e, h) && notesFits(e, h.HostMem)
}

func notesPreferredEngine(h NotesHost) string {
	if notesNormalizedArch(h.Arch) == "arm64" && h.MacOSMajor >= notesMLXMinMacOS {
		return NotesEngineMLX
	}
	return NotesEngineLlamaCpp
}

func notesAutomaticKindRank(kind string) int {
	switch kind {
	case NotesKindStandard:
		return 0
	case NotesKindCompact:
		return 1
	default:
		return 2
	}
}

type notesAutomaticCandidate struct {
	entry *NotesModelEntry
	index int
}

// notesAutomaticCandidates is the automatic catalog in priority order:
// standard before compact, and within a kind the host's preferred engine
// first. Catalog order breaks remaining ties. requireOS=false is used only to
// find a row whose sole blocker is an old macOS, so the user-facing gate can
// name that floor instead of reporting a generic missing model.
func notesAutomaticCandidates(catalog []NotesModelEntry, h NotesHost, requireOS bool) []notesAutomaticCandidate {
	out := make([]notesAutomaticCandidate, 0, len(catalog))
	for i := range catalog {
		e := &catalog[i]
		if e.Kind == NotesKindUncensored || len(e.Files) == 0 || !notesKnownEngine(e.Engine) {
			continue
		}
		if !notesEngineArchSupported(e.Engine, e.Arch, h) {
			continue
		}
		if requireOS && !notesOSCompatible(notesMinMacOSFor(e, h), h) {
			continue
		}
		out = append(out, notesAutomaticCandidate{entry: e, index: i})
	}
	preferred := notesPreferredEngine(h)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		// The host's preferred engine ranks first, the kind only within an engine: an installed compact MLX row beats an
		// installed standard GGUF on a supported Apple Silicon Mac, and with nothing installed the target is the MLX row.
		if a.entry.Engine != b.entry.Engine {
			return a.entry.Engine == preferred
		}
		if ka, kb := notesAutomaticKindRank(a.entry.Kind), notesAutomaticKindRank(b.entry.Kind); ka != kb {
			return ka < kb
		}
		return a.index < b.index
	})
	return out
}

func notesAutomaticOSBlocked(catalog []NotesModelEntry, h NotesHost) []notesAutomaticCandidate {
	all := notesAutomaticCandidates(catalog, h, false)
	out := all[:0]
	for _, c := range all {
		if !notesOSCompatible(notesMinMacOSFor(c.entry, h), h) {
			out = append(out, c)
		}
	}
	return out
}

// automaticEntry picks the model an install with no id downloads and a
// resolution with nothing installed reports: the first automatic entry that
// fits this Mac, or the compact entry when nothing fits (the lightest file,
// for a sensible -m and size). When every compatible row is excluded only by
// the macOS floor, the first such row is returned so NotesBlock can name the
// required macOS version.
func automaticEntry(catalog []NotesModelEntry, host NotesHost) *NotesModelEntry {
	candidates := notesAutomaticCandidates(catalog, host, true)
	for _, c := range candidates {
		if notesFits(c.entry, host.HostMem) {
			return c.entry
		}
	}
	for _, c := range candidates {
		if c.entry.Kind == NotesKindCompact {
			return c.entry
		}
	}
	if len(candidates) == 0 {
		if blocked := notesAutomaticOSBlocked(catalog, host); len(blocked) > 0 {
			return blocked[0].entry
		}
	}
	return nil
}

// NotesDiskFallback is the model a no-id install drops to when the disk
// cannot hold the target: the first compact row in the resolver's eligible
// automatic set that runs on the target's own engine family. The host gate is
// the resolver's gate — an Intel Mac must not receive an MLX compact row, and
// a post-transition Apple Silicon Mac must not receive a llama.cpp one.
func NotesDiskFallback(catalog []NotesModelEntry, target *NotesModelEntry, host NotesHost) *NotesModelEntry {
	if target == nil || !notesKnownEngine(target.Engine) {
		return nil
	}
	for _, c := range notesAutomaticCandidates(catalog, host, true) {
		e := c.entry
		if e.Kind != NotesKindCompact || e.ID == target.ID || e.Engine != target.Engine {
			continue
		}
		if !notesFits(e, host.HostMem) {
			continue
		}
		return e
	}
	return nil
}

// NotesAutomaticEntry is the resolver's automatic target for a host before
// the disk check runs: the same candidate set and memory floors as a real
// resolution, exported so the install status reports the disk fallback
// against exactly the target the installer would have chosen.
func NotesAutomaticEntry(catalog []NotesModelEntry, host NotesHost) *NotesModelEntry {
	return automaticEntry(catalog, host)
}

// notesAutomaticMLXTarget is the MLX row an automatic choice on this host would download: the first eligible, fitting MLX
// candidate, whatever its kind. nil when the host cannot run MLX or no row fits.
func notesAutomaticMLXTarget(catalog []NotesModelEntry, h NotesHost) *NotesModelEntry {
	for _, c := range notesAutomaticCandidates(catalog, h, true) {
		if c.entry.Engine == NotesEngineMLX && notesFits(c.entry, h.HostMem) {
			return c.entry
		}
	}
	return nil
}

// ResolveNotesModel is the one place the notes model file is chosen, in order:
//
//  1. OX_SAY_NOTES_MODEL set (an operator's pin, written by the installer):
//     it wins over a saved choice. Its path matching a catalog model is that
//     entry; anything else is a custom file.
//  2. A saved choice: a catalog id resolves to its model path when that
//     engine can run here; a custom path resolves to the path itself. A known
//     catalog id whose engine cannot run here falls through to automatic and
//     the substitution is reported in Fallback.
//  3. Automatic: the first of the automatic entries (standard, then compact)
//     that fits this Mac's memory AND is installed; when none is installed,
//     the first that fits. The host's preferred engine wins inside one kind:
//     MLX on Apple Silicon macOS 15+, llama.cpp on Intel and during the
//     transition where an installed GGUF is what the Mac already has.
//
// It runs per notes-engine start and per status read: a model deleted or
// fetched between calls is picked up without a restart.
func ResolveNotesModel(in NotesResolveInput) NotesResolution {
	installed := in.Installed
	if installed == nil {
		installed = func(string) bool { return false }
	}
	if in.EnvPath != "" {
		out := NotesResolution{Source: NotesSourceEnv, Path: in.EnvPath, Host: in.Host}
		if e := NotesEntryForPath(in.Catalog, in.EnvPath); e != nil {
			out.ID, out.Entry = e.ID, e
		} else {
			out.ID = NotesCustomID
		}
		out.Installed = installed(in.EnvPath)
		return out
	}
	var incompatibleSaved *NotesModelEntry
	if in.Choice != nil {
		out := NotesResolution{Source: NotesSourceSaved, Host: in.Host}
		switch {
		case in.Choice.Path != "":
			out.ID, out.Path = NotesCustomID, in.Choice.Path
		default:
			if e := NotesModelByID(in.Catalog, in.Choice.ID); e != nil {
				if notesEngineCompatible(e, in.Host) {
					out.ID, out.Entry = e.ID, e
					out.Path = e.Path(in.ModelsDir)
				} else {
					incompatibleSaved = e
				}
			}
		}
		if out.ID != "" {
			out.Installed = installed(out.Path)
			return out
		}
		// A choice the loader should never have passed (unknown id), or one
		// whose engine this host cannot run: fall through to automatic rather
		// than resolving nothing. The second case is reported in Fallback.
	}
	out := NotesResolution{Source: NotesSourceAutomatic, Host: in.Host}
	// The first fitting model that is already here wins; only when none is
	// installed does the reported model become the first fitting download.
	var firstFit *NotesModelEntry
	for _, c := range notesAutomaticCandidates(in.Catalog, in.Host, true) {
		e := c.entry
		if !notesFits(e, in.Host.HostMem) {
			continue
		}
		if firstFit == nil {
			firstFit = e
		}
		path := e.Path(in.ModelsDir)
		if installed(path) {
			out.ID, out.Entry, out.Path, out.Installed = e.ID, e, path, true
			break
		}
	}
	if out.Entry == nil {
		if firstFit == nil {
			firstFit = automaticEntry(in.Catalog, in.Host)
		}
		if firstFit != nil {
			out.ID, out.Entry = firstFit.ID, firstFit
			out.Path = firstFit.Path(in.ModelsDir)
			out.Installed = installed(out.Path)
		}
	}
	if out.Entry != nil && out.Entry.Engine == NotesEngineLlamaCpp {
		switch {
		case incompatibleSaved != nil && incompatibleSaved.Engine == NotesEngineMLX:
			out.Fallback = NotesFallbackLegacyEngine
			if !notesEngineArchSupported(incompatibleSaved.Engine, incompatibleSaved.Arch, in.Host) {
				out.FallbackCause = NotesFallbackCauseUnsupportedArch
			}
		case notesPreferredEngine(in.Host) == NotesEngineMLX && notesAutomaticMLXTarget(in.Catalog, in.Host) != nil:
			out.Fallback = NotesFallbackLegacyEngine
		}
	}
	return out
}

// MissingText is the model_missing sentence for this resolution: the catalog
// names its own size; a custom file that is not there gets no download size.
func (r NotesResolution) MissingText() string {
	if r.Entry != nil {
		return fmt.Sprintf("The notes model is not downloaded yet (about %.1f GB).", float64(r.Entry.TotalBytes())/1e9)
	}
	return "The notes model file the notes engine is configured to use is not there."
}

// NotesMLXPython is the interpreter the MLX notes server runs on, inside the pack.
func (c *Config) NotesMLXPython() string {
	return filepath.Join(c.NotesMLXPackDir, "python", "bin", "python3")
}

// ModelsDir is <home>/models, where ox-say's downloads live.
func (c *Config) ModelsDir() string { return filepath.Join(c.Home, "models") }

// NotesEnvPath is the path OX_SAY_NOTES_MODEL (or --notes-model) names, or ""
// when the operator set nothing. A Config literal that points NotesModel at a
// file other than the built-in default counts as an env path — that is the
// value load itself stores.
func (c *Config) NotesEnvPath() string {
	switch {
	case c.NotesModelEnv:
		return c.NotesModel
	case c.NotesModel == "", c.NotesModel == filepath.Join(c.Home, "models", NotesModelFile):
		return ""
	default:
		return c.NotesModel
	}
}

// hostMacOSMajor is the running macOS's major version, 0 off macOS or when
// the system version cannot be read. It is a variable so tests can pin the
// host without needing a Darwin build.
var hostMacOSMajor = sync.OnceValue(func() int { major, _ := readHostMacOSVersion(); return major })

// hostMacOSMinor is the running macOS's minor version (26.2 → 2), 0 when unread.
var hostMacOSMinor = sync.OnceValue(func() int { _, minor := readHostMacOSVersion(); return minor })

func readHostMacOSVersion() (major, minor int) {
	if runtime.GOOS != "darwin" {
		return 0, 0
	}
	raw, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist")
	if err != nil {
		return 0, 0
	}
	const key = "<key>ProductVersion</key>"
	text := string(raw)
	i := strings.Index(text, key)
	if i < 0 {
		return 0, 0
	}
	rest := text[i+len(key):]
	start := strings.Index(rest, "<string>")
	if start < 0 {
		return 0, 0
	}
	rest = rest[start+len("<string>"):]
	end := strings.Index(rest, "</string>")
	if end < 0 {
		return 0, 0
	}
	majorText, tail, _ := strings.Cut(rest[:end], ".")
	n, err := strconv.Atoi(majorText)
	if err != nil {
		return 0, 0
	}
	minorText, _, _ := strings.Cut(tail, ".")
	m, _ := strconv.Atoi(minorText) // "15" alone (no minor) reads as 15.0
	return n, m
}

// NotesHost is the host view notes resolution uses: the memory load already
// gathered, the process architecture and macOS version, and the release's
// engine-transition state.
func (c *Config) NotesHost() NotesHost {
	arch := c.HostArch
	if arch == "" {
		arch = runtime.GOARCH
	}
	macOS, minor := c.HostMacOSMajor, c.HostMacOSMinor
	if macOS == 0 {
		macOS, minor = hostMacOSMajor(), hostMacOSMinor()
	}
	return NotesHost{
		HostMem:    c.HostMemoryBytes,
		Arch:       arch,
		MacOSMajor: macOS,
		MacOSMinor: minor,
		Transition: isRegularFile(c.NotesPackagedBin),
	}
}

// ResolveNotes resolves the notes model this daemon would load now, against
// the real catalog, this Mac and the stored choice the caller read.
func (c *Config) ResolveNotes(choice *NotesChoice, installed func(string) bool) NotesResolution {
	return ResolveNotesModel(NotesResolveInput{
		EnvPath:   c.NotesEnvPath(),
		Choice:    choice,
		ModelsDir: c.ModelsDir(),
		Host:      c.NotesHost(),
		Catalog:   NotesCatalog,
		Installed: installed,
	})
}

// NotesAutomaticDefault is the model an install with no id downloads and a
// missing-everything resolution reports: the first automatic entry this Mac
// can run.
func (c *Config) NotesAutomaticDefault() *NotesModelEntry {
	return automaticEntry(NotesCatalog, c.NotesHost())
}
