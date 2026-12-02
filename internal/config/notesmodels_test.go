package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func notesHave(files ...string) func(string) bool {
	set := map[string]bool{}
	for _, f := range files {
		set[f] = true
	}
	return func(p string) bool { return set[p] }
}

func notesHost(memGB int, arch string, macOS int, transition bool) NotesHost {
	return NotesHost{
		HostMem:    uint64(memGB) << 30,
		Arch:       arch,
		MacOSMajor: macOS,
		Transition: transition,
	}
}

// notesMigrationCatalog is the two-engine shape the migration adds: one GGUF
// row and one MLX row of the same kind. The GGUF row deliberately comes first
// so the resolver must prefer the host's engine, not the catalog's order.
func notesMigrationCatalog() []NotesModelEntry {
	const (
		rev  = "0123456789abcdef0123456789abcdef01234567"
		sha1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		sha2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		sha3 = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	)
	return []NotesModelEntry{
		{
			ID: "gguf-standard", Kind: NotesKindStandard, Name: "GGUF standard",
			Engine: NotesEngineLlamaCpp,
			Files: []NotesFile{
				{Name: "standard.gguf", Bytes: 5_000_000_000, SHA256: sha1},
			},
			URL:         "https://huggingface.co/example/gguf/resolve/0123456789abcdef0123456789abcdef01234567",
			MinMemoryGB: 16,
		},
		{
			ID: "mlx-standard", Kind: NotesKindStandard, Name: "MLX standard",
			Engine: NotesEngineMLX, Dir: "standard-mlx", Revision: rev,
			Files: []NotesFile{
				{Name: "model.safetensors", Bytes: 4_000_000_000, SHA256: sha2},
				{Name: "config.json", Bytes: 100_000_000, SHA256: sha3},
			},
			MinMemoryGB: 16,
			MinMacOS:    15,
			Arch:        "arm64",
		},
	}
}

// The notes model resolver: env pin, saved choice, then the automatic pick —
// an installed fitting catalog model first, the catalog default next. These
// are table tests over ResolveNotesModel; the journeys each falsification
// guards are named on their rows.
func TestResolveNotesModel(t *testing.T) {
	dir := "/models"
	host := func(memGB int) NotesHost { return notesHost(memGB, "arm64", 15, true) }
	for _, tc := range []struct {
		name                       string
		in                         NotesResolveInput
		wantID, wantSrc, wantPath  string
		wantInstalled, wantCatalog bool
	}{
		{
			// The upgrade journey (F1): a Mac that downloaded the 4B and never
			// chose anything keeps notes — the installed fitting model wins
			// over the newer default. Mutation: delete the installed branch of
			// the automatic loop -> the 9B is answered -> RED.
			name:          "the installed 4B keeps notes after the update",
			in:            NotesResolveInput{ModelsDir: dir, Host: host(16), Catalog: NotesCatalog, Installed: notesHave(filepath.Join(dir, "Qwen3.5-4B-Q4_K_M.gguf"))},
			wantID:        "qwen3.5-4b",
			wantSrc:       NotesSourceAutomatic,
			wantPath:      filepath.Join(dir, "Qwen3.5-4B-Q4_K_M.gguf"),
			wantInstalled: true, wantCatalog: true,
		},
		{
			name:          "nothing installed on an Intel 24 GB Mac: the automatic pick is the 9B GGUF, not installed",
			in:            NotesResolveInput{ModelsDir: dir, Host: notesHost(24, "x86_64", 15, false), Catalog: NotesCatalog, Installed: notesHave()},
			wantID:        "qwen3.5-9b",
			wantSrc:       NotesSourceAutomatic,
			wantPath:      filepath.Join(dir, "Qwen3.5-9B-Q4_K_M.gguf"),
			wantInstalled: false, wantCatalog: true,
		},
		{
			// The env pin is the installer's: it outranks a saved choice (F2).
			// Mutation: swap the env/saved order in ResolveNotesModel -> the
			// saved 4B is answered -> RED.
			name: "an env pin wins over a saved choice",
			in: NotesResolveInput{
				EnvPath:   filepath.Join(dir, "Qwen3.5-9B-Q4_K_M.gguf"),
				Choice:    &NotesChoice{ID: "qwen3.5-4b"},
				ModelsDir: dir, Host: host(16), Catalog: NotesCatalog,
				Installed: notesHave(filepath.Join(dir, "Qwen3.5-9B-Q4_K_M.gguf"), filepath.Join(dir, "Qwen3.5-4B-Q4_K_M.gguf")),
			},
			wantID:        "qwen3.5-9b",
			wantSrc:       NotesSourceEnv,
			wantPath:      filepath.Join(dir, "Qwen3.5-9B-Q4_K_M.gguf"),
			wantInstalled: true, wantCatalog: true,
		},
		{
			name: "a saved catalog id resolves to its file in the models dir",
			in: NotesResolveInput{
				Choice:    &NotesChoice{ID: "qwen3.5-4b"},
				ModelsDir: dir, Host: host(16), Catalog: NotesCatalog,
				Installed: notesHave(filepath.Join(dir, "Qwen3.5-4B-Q4_K_M.gguf")),
			},
			wantID:        "qwen3.5-4b",
			wantSrc:       NotesSourceSaved,
			wantPath:      filepath.Join(dir, "Qwen3.5-4B-Q4_K_M.gguf"),
			wantInstalled: true, wantCatalog: true,
		},
		{
			name: "a saved custom path is the user's own file, catalog nil",
			in: NotesResolveInput{
				Choice:    &NotesChoice{Path: "/home/u/mine.gguf"},
				ModelsDir: dir, Host: host(16), Catalog: NotesCatalog,
				Installed: notesHave("/home/u/mine.gguf"),
			},
			wantID:        NotesCustomID,
			wantSrc:       NotesSourceSaved,
			wantPath:      "/home/u/mine.gguf",
			wantInstalled: true, wantCatalog: false,
		},
		{
			name: "an env path the catalog does not know is a custom file",
			in: NotesResolveInput{
				EnvPath:   "/elsewhere/own.gguf",
				ModelsDir: dir, Host: host(16), Catalog: NotesCatalog, Installed: notesHave("/elsewhere/own.gguf"),
			},
			wantID:        NotesCustomID,
			wantSrc:       NotesSourceEnv,
			wantPath:      "/elsewhere/own.gguf",
			wantInstalled: true, wantCatalog: false,
		},
		{
			name: "a saved choice for a not-yet-downloaded model resolves to it uninstalled",
			in: NotesResolveInput{
				Choice:    &NotesChoice{ID: "qwen3.5-9b"},
				ModelsDir: dir, Host: host(16), Catalog: NotesCatalog, Installed: notesHave(),
			},
			wantID:        "qwen3.5-9b",
			wantSrc:       NotesSourceSaved,
			wantPath:      filepath.Join(dir, "Qwen3.5-9B-Q4_K_M.gguf"),
			wantInstalled: false, wantCatalog: true,
		},
		{
			name: "the uncensored model is never picked automatically",
			in: NotesResolveInput{
				ModelsDir: dir, Host: host(48), Catalog: NotesCatalog,
				Installed: notesHave(filepath.Join(dir, "Huihui-Qwen3.8-27B-abliterated-UD-Q5_K_XL.gguf")),
			},
			// Only the 27B is on disk; automatic still names the default (the
			// MLX Inkling row on a 48 GB Apple Silicon Mac) — the uncensored
			// file is used only when it is the saved pick.
			wantID:        "inkling-2-mini-oq4e",
			wantSrc:       NotesSourceAutomatic,
			wantPath:      filepath.Join(dir, "Inkling-2-Mini-oQ4e-mtp"),
			wantInstalled: false, wantCatalog: true,
		},
		{
			name: "a saved pick of the uncensored model resolves to it",
			in: NotesResolveInput{
				Choice:    &NotesChoice{ID: "qwen3.8-27b-uncensored"},
				ModelsDir: dir, Host: host(48), Catalog: NotesCatalog,
				Installed: notesHave(filepath.Join(dir, "Huihui-Qwen3.8-27B-abliterated-UD-Q5_K_XL.gguf")),
			},
			wantID:        "qwen3.8-27b-uncensored",
			wantSrc:       NotesSourceSaved,
			wantPath:      filepath.Join(dir, "Huihui-Qwen3.8-27B-abliterated-UD-Q5_K_XL.gguf"),
			wantInstalled: true, wantCatalog: true,
		},
		{
			// Mutation: internal/config/notesmodels.go qwen3.5-9b MinMemoryGB
			// 24 -> 16 -> RED (the 16 GB Mac is answered the 9B).
			name:          "the 9B on an Intel 16 GB Mac is not automatic: memory keeps the 4B",
			in:            NotesResolveInput{ModelsDir: dir, Host: notesHost(16, "x86_64", 15, false), Catalog: NotesCatalog, Installed: notesHave()},
			wantID:        "qwen3.5-4b", // the 9B needs 24 GB: a 16 GB Mac keeps room for the call
			wantSrc:       NotesSourceAutomatic,
			wantPath:      filepath.Join(dir, "Qwen3.5-4B-Q4_K_M.gguf"),
			wantInstalled: false, wantCatalog: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveNotesModel(tc.in)
			if got.ID != tc.wantID || got.Source != tc.wantSrc || got.Path != tc.wantPath || got.Installed != tc.wantInstalled {
				t.Fatalf("resolved = %+v, want id %q source %q path %q installed %v", got, tc.wantID, tc.wantSrc, tc.wantPath, tc.wantInstalled)
			}
			if (got.Entry != nil) != tc.wantCatalog {
				t.Fatalf("Entry = %v, want a catalog row: %v", got.Entry, tc.wantCatalog)
			}
		})
	}
}

// The engine migration table: (a) MLX is preferred on a new Apple Silicon
// Mac, (b) an old macOS is refused with the OS floor, (c) an unusable saved
// engine never silently becomes another one, (d) an installed GGUF carries
// the transition until MLX lands, and (e) an operator's GGUF pin is refused
// after the transition.
func TestResolveNotesModelEngineMigration(t *testing.T) {
	dir := "/models"
	catalog := notesMigrationCatalog()
	gguf, mlx := catalog[0], catalog[1]
	ggufPath, mlxPath := gguf.Path(dir), mlx.Path(dir)

	t.Run("(a) a new Apple Silicon Mac chooses the MLX row", func(t *testing.T) {
		got := ResolveNotesModel(NotesResolveInput{
			ModelsDir: dir, Host: notesHost(32, "arm64", 26, false), Catalog: catalog,
			Installed: notesHave(),
		})
		if got.ID != mlx.ID || got.Entry == nil || got.Entry.Engine != NotesEngineMLX || got.Path != mlxPath || got.Fallback != "" {
			t.Fatalf("resolved = %+v, want the MLX row at %q with no fallback", got, mlxPath)
		}
	})

	t.Run("(b) macOS 14 is unsupported_os and names the macOS 15 floor", func(t *testing.T) {
		got := ResolveNotesModel(NotesResolveInput{
			ModelsDir: dir, Host: notesHost(32, "arm64", 14, false), Catalog: catalog,
			Installed: notesHave(),
		})
		if got.Entry == nil || got.Entry.Engine != NotesEngineMLX {
			t.Fatalf("resolved = %+v, want the blocked MLX row so its OS floor can be named", got)
		}
		code, reason := (&Config{}).NotesBlock(got)
		if code != NotesReasonUnsupportedOS || !strings.Contains(reason, "macOS 15") {
			t.Fatalf("NotesBlock = %q, %q; want %q naming macOS 15", code, reason, NotesReasonUnsupportedOS)
		}
	})

	t.Run("(c) Intel falls back from a saved MLX id and says so", func(t *testing.T) {
		got := ResolveNotesModel(NotesResolveInput{
			Choice:    &NotesChoice{ID: mlx.ID},
			ModelsDir: dir, Host: notesHost(32, "x86_64", 15, false), Catalog: catalog,
			Installed: notesHave(),
		})
		if got.ID != gguf.ID || got.Source != NotesSourceAutomatic || got.Path != ggufPath {
			t.Fatalf("resolved = %+v, want the automatic Intel row", got)
		}
		if got.Fallback != NotesFallbackLegacyEngine {
			t.Fatalf("fallback = %q, want %q: an engine substitution is never silent", got.Fallback, NotesFallbackLegacyEngine)
		}
		if got.FallbackCause != NotesFallbackCauseUnsupportedArch {
			t.Fatalf("fallback cause = %q, want %q: the Intel substitution must keep why MLX was refused", got.FallbackCause, NotesFallbackCauseUnsupportedArch)
		}
	})

	t.Run("(d) the transition keeps an installed GGUF until MLX is installed", func(t *testing.T) {
		host := notesHost(32, "arm64", 26, true)
		got := ResolveNotesModel(NotesResolveInput{
			ModelsDir: dir, Host: host, Catalog: catalog,
			Installed: notesHave(ggufPath),
		})
		if got.ID != gguf.ID || !got.Installed || got.Fallback != NotesFallbackLegacyEngine {
			t.Fatalf("GGUF-only resolved = %+v, want it installed with %q", got, NotesFallbackLegacyEngine)
		}
		got = ResolveNotesModel(NotesResolveInput{
			ModelsDir: dir, Host: host, Catalog: catalog,
			Installed: notesHave(ggufPath, mlxPath),
		})
		if got.ID != mlx.ID || !got.Installed || got.Fallback != "" {
			t.Fatalf("both installed resolved = %+v, want the MLX row with no fallback", got)
		}
	})

	t.Run("(e) an env GGUF after the transition is unsupported_engine", func(t *testing.T) {
		got := ResolveNotesModel(NotesResolveInput{
			EnvPath:   filepath.Join(dir, "own.gguf"),
			ModelsDir: dir, Host: notesHost(32, "arm64", 15, false), Catalog: catalog,
			Installed: notesHave(filepath.Join(dir, "own.gguf")),
		})
		if got.ID != NotesCustomID || NotesEngineOf(got) != NotesEngineLlamaCpp {
			t.Fatalf("resolved = %+v, engine %q; want the custom GGUF on llama.cpp", got, NotesEngineOf(got))
		}
		code, reason := (&Config{}).NotesBlock(got)
		if code != NotesReasonUnsupportedEngine || reason == "" {
			t.Fatalf("NotesBlock = %q, %q; want %q", code, reason, NotesReasonUnsupportedEngine)
		}
	})
}

// NotesOffered is the host gate every automatic choice shares: architecture,
// the transition rule, the OS floor and memory.
func TestNotesCatalogOffered(t *testing.T) {
	catalog := notesMigrationCatalog()
	gguf, mlx := &catalog[0], &catalog[1]
	for _, tc := range []struct {
		name  string
		entry *NotesModelEntry
		host  NotesHost
		want  bool
	}{
		{"MLX on arm64 macOS 15", mlx, notesHost(32, "arm64", 15, false), true},
		{"MLX on macOS 14", mlx, notesHost(32, "arm64", 14, false), false},
		{"MLX on Intel", mlx, notesHost(32, "x86_64", 15, false), false},
		{"GGUF on Intel", gguf, notesHost(32, "amd64", 15, false), true},
		{"GGUF on arm64 during the transition", gguf, notesHost(32, "arm64", 15, true), true},
		{"GGUF on arm64 after the transition", gguf, notesHost(32, "arm64", 15, false), false},
		{"a model above the memory floor", gguf, notesHost(8, "amd64", 15, false), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NotesOffered(tc.entry, tc.host); got != tc.want {
				t.Fatalf("NotesOffered = %v, want %v", got, tc.want)
			}
		})
	}
}

// NotesEntryForPath is the one path lookup: a GGUF names its file, an MLX
// model its directory or any file inside it. NotesEngineOf applies the custom
// .gguf/directory rule.
func TestNotesCatalogEntryForPathAndEngineOf(t *testing.T) {
	catalog := notesMigrationCatalog()
	gguf, mlx := catalog[0], catalog[1]
	for path, want := range map[string]string{
		"/models/standard.gguf":                     gguf.ID,
		"/models/standard-mlx":                      mlx.ID,
		"/models/standard-mlx/model.safetensors":    mlx.ID,
		"/elsewhere/standard-mlx/model.safetensors": mlx.ID,
		"/elsewhere/own.gguf":                       "",
	} {
		got := NotesEntryForPath(catalog, path)
		gotID := ""
		if got != nil {
			gotID = got.ID
		}
		if gotID != want {
			t.Fatalf("NotesEntryForPath(%q) = %q, want %q", path, gotID, want)
		}
	}
	if got := NotesEngineOf(NotesResolution{Entry: &mlx}); got != NotesEngineMLX {
		t.Fatalf("catalog engine = %q", got)
	}
	if got := NotesEngineOf(NotesResolution{Path: "/models/own.gguf"}); got != NotesEngineLlamaCpp {
		t.Fatalf("custom .gguf engine = %q", got)
	}
	if got := NotesEngineOf(NotesResolution{Path: "/models/own-mlx"}); got != NotesEngineMLX {
		t.Fatalf("custom directory engine = %q", got)
	}
}

// A custom model is classified by what is on disk, not by a suffix alone:
// ox-llm can load a GGUF whose file is called model.bin (or has no suffix at
// all), while a directory is the MLX shape. Mutation: NotesEngineOf, drop the
// filesystem stat and return MLX for every non-.gguf path -> RED.
func TestNotesEngineOfClassifiesACustomPathByFilesystem(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "ox-llm")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	host := notesHost(32, "x86_64", 14, false)
	for _, name := range []string{"model.bin", "model"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("gguf"), 0o600); err != nil {
				t.Fatal(err)
			}
			res := ResolveNotesModel(NotesResolveInput{
				EnvPath: path, ModelsDir: dir, Host: host, Catalog: NotesCatalog,
				Installed: notesHave(path),
			})
			if got := NotesEngineOf(res); got != NotesEngineLlamaCpp {
				t.Fatalf("regular-file custom model engine = %q, want %q", got, NotesEngineLlamaCpp)
			}
			if code, reason := (&Config{NotesBin: bin}).NotesBlock(res); code != "" {
				t.Fatalf("NotesBlock = %q, %q; the file llama.cpp can load must not be refused as MLX", code, reason)
			}
		})
	}
	mlxDir := filepath.Join(dir, "model-mlx")
	if err := os.Mkdir(mlxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	res := ResolveNotesModel(NotesResolveInput{
		EnvPath: mlxDir, ModelsDir: dir, Host: host, Catalog: NotesCatalog,
		Installed: func(string) bool { return true },
	})
	if got := NotesEngineOf(res); got != NotesEngineMLX {
		t.Fatalf("directory custom model engine = %q, want %q", got, NotesEngineMLX)
	}
}

// The download size is the manifest sum everywhere the resolution reports
// it; a multi-file MLX row is not silently reduced to its first file.
func TestNotesBlockMissingTextSumsTheManifest(t *testing.T) {
	entry := NotesModelEntry{
		ID: "two-files", Kind: NotesKindStandard, Name: "two files",
		Engine: NotesEngineMLX, Dir: "two-files", MinMacOS: 15, Arch: "arm64",
		Files: []NotesFile{
			{Name: "weights", Bytes: 2_000_000_000},
			{Name: "config", Bytes: 400_000_000},
		},
	}
	if got := entry.TotalBytes(); got != 2_400_000_000 {
		t.Fatalf("TotalBytes = %d, want 2400000000", got)
	}
	res := NotesResolution{
		Source: NotesSourceAutomatic, ID: entry.ID, Entry: &entry,
		Path: entry.Path("/models"), Host: notesHost(32, "arm64", 15, false),
	}
	if got := res.MissingText(); !strings.Contains(got, "about 2.4 GB") {
		t.Fatalf("MissingText = %q, want the summed 2.4 GB", got)
	}
	// An MLX resolution runs from the pack (never ox-llm), so the pack is what must be there.
	c := &Config{NotesMLXPackDir: filepath.Join(t.TempDir(), "pack")}
	if err := os.MkdirAll(filepath.Dir(c.NotesMLXPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.NotesMLXPython(), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, msg := c.NotesBlock(res)
	if code != NotesReasonModelMissing || !strings.Contains(msg, "about 2.4 GB") {
		t.Fatalf("NotesBlock = %q, %q; want model_missing with the summed 2.4 GB", code, msg)
	}
}

// The memory floor decides the automatic pick on a host too small for the
// standard model (F5): with a test catalog whose 9B needs 24 GB a 16 GB Mac
// gets the 4B. Mutation: ignore MinMemoryGB in the resolver (notesFits
// returns true always) -> the 9B is answered -> RED.
func TestResolveNotesModelHonoursTheMemoryFloor(t *testing.T) {
	dir := "/models"
	file := func(name string) []NotesFile {
		return []NotesFile{{Name: name, Bytes: 1, SHA256: strings.Repeat("0", 64)}}
	}
	catalog := []NotesModelEntry{
		{ID: "big", Kind: NotesKindStandard, Engine: NotesEngineLlamaCpp, Files: file("big.gguf"), MinMemoryGB: 24},
		{ID: "small", Kind: NotesKindCompact, Engine: NotesEngineLlamaCpp, Files: file("small.gguf"), MinMemoryGB: 16},
	}
	host := notesHost(16, "arm64", 15, true)
	in := NotesResolveInput{
		ModelsDir: dir, Host: host, Catalog: catalog,
		Installed: func(string) bool { return false },
	}
	got := ResolveNotesModel(in)
	if got.ID != "small" || got.Entry == nil || got.Path != filepath.Join(dir, "small.gguf") {
		t.Fatalf("16 GB Mac resolved to %+v, want the compact model", got)
	}
	// And nothing fits at all -> the compact entry anyway: the lightest file
	// for a sensible -m and size line.
	in.Host.HostMem = 8 << 30
	got = ResolveNotesModel(in)
	if got.ID != "small" {
		t.Fatalf("8 GB Mac resolved to %q, want the compact fallback", got.ID)
	}
	// Unknown memory (0 = cannot tell) counts as the smallest Mac: never the 24 GB model.
	in.Host.HostMem = 0
	got = ResolveNotesModel(in)
	if got.ID != "small" {
		t.Fatalf("unknown memory resolved to %q, want the compact model (the lowest tier)", got.ID)
	}
}

// The saved choice that the loader would never pass (an unknown id) falls
// through to automatic rather than resolving to nothing.
func TestResolveNotesModelDropsAnUnknownSavedID(t *testing.T) {
	got := ResolveNotesModel(NotesResolveInput{
		Choice:    &NotesChoice{ID: "no-such-model"},
		ModelsDir: "/m", Host: notesHost(0, "arm64", 15, true), Catalog: NotesCatalog,
		Installed: func(string) bool { return false },
	})
	if got.Source != NotesSourceAutomatic || got.ID != "qwen3.5-4b-mlx" {
		t.Fatalf("an unknown saved id resolved to %+v, want the automatic pick of an unknown-memory Apple Silicon Mac (the MLX 4B)", got)
	}
}

// An Intel host resolves the llama.cpp rows it always did. An Apple Silicon host that still runs a GGUF under the
// engine transition keeps it while it is installed (the installed fitting row wins), and is then told it is a
// legacy-engine stand-in because its tier has an MLX target; with nothing installed it is answered that MLX target.
// Mutation: ResolveNotesModel, drop the installed-first branch -> the arm64 "installed GGUF" rows go RED.
func TestResolveNotesModelKeepsTodaysHostsOnTheSameRows(t *testing.T) {
	dir := "/models"
	for _, arch := range []string{"arm64", "x86_64"} {
		t.Run(arch, func(t *testing.T) {
			host := notesHost(32, arch, 15, true)
			wantEmpty, wantFallback := "qwen3.5-9b", ""
			if arch == "arm64" {
				wantEmpty, wantFallback = "inkling-2-mini-oq3e", "" // the 32 GB tier's MLX row, not a stand-in
			}
			got := ResolveNotesModel(NotesResolveInput{
				ModelsDir: dir, Host: host, Catalog: NotesCatalog, Installed: notesHave(),
			})
			if got.ID != wantEmpty || got.Entry == nil || got.Fallback != wantFallback {
				t.Fatalf("nothing installed resolved to %+v, want %s with fallback %q", got, wantEmpty, wantFallback)
			}
			for i := range NotesCatalog {
				row := &NotesCatalog[i]
				if row.Engine == NotesEngineMLX {
					continue
				}
				installed := row.Path(dir)
				got = ResolveNotesModel(NotesResolveInput{
					ModelsDir: dir, Host: host, Catalog: NotesCatalog, Installed: notesHave(installed),
				})
				want, wantFallback := row.ID, ""
				if row.Kind == NotesKindUncensored {
					want = wantEmpty // opt-in rows are never automatic
				}
				if arch == "arm64" && want == row.ID {
					wantFallback = NotesFallbackLegacyEngine
				}
				if got.ID != want || got.Entry == nil || got.Fallback != wantFallback {
					t.Fatalf("only %s installed resolved to %+v, want %q with fallback %q", row.ID, got, want, wantFallback)
				}
			}
		})
	}
}

// NotesEnvPath: the default path and an empty value are "no operator pin";
// anything else is one — including the flag's NotesModelEnv marker for the
// case where the pin happens to name the default file.
func TestNotesEnvPath(t *testing.T) {
	home := t.TempDir()
	def := filepath.Join(home, "models", NotesModelFile)
	for _, tc := range []struct {
		name string
		c    Config
		want string
	}{
		{"unset", Config{Home: home, NotesModel: def}, ""},
		{"empty", Config{Home: home}, ""},
		{"a foreign file", Config{Home: home, NotesModel: "/m/own.gguf"}, "/m/own.gguf"},
		{"the env flag names even the default file", Config{Home: home, NotesModel: def, NotesModelEnv: true}, def},
		{"the 9B path", Config{Home: home, NotesModel: filepath.Join(home, "models", "Qwen3.5-9B-Q4_K_M.gguf")}, filepath.Join(home, "models", "Qwen3.5-9B-Q4_K_M.gguf")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.c.NotesEnvPath(); got != tc.want {
				t.Fatalf("NotesEnvPath = %q, want %q", got, tc.want)
			}
		})
	}
}

// The llama.cpp transition is a fact of the package, not a compile-time
// constant and not of the runtime override: a package whose ox-llm is at the
// packaged path still serves GGUFs on Apple Silicon; one without it does not,
// whatever OX_SAY_NOTES_BIN points at. Mutations: NotesHost, return the
// constant true -> the absent half goes RED; NotesHost, read c.NotesBin
// instead of c.NotesPackagedBin -> the override halves go RED.
func TestNotesHostTransitionFollowsTheOxLLMBinary(t *testing.T) {
	dir := t.TempDir()
	packaged := filepath.Join(dir, "engine", "ox-llm")
	override := filepath.Join(dir, "elsewhere", "ox-llm")
	c := &Config{NotesBin: packaged, NotesPackagedBin: packaged}
	if got := c.NotesHost().Transition; got {
		t.Fatalf("Transition = %v with no ox-llm at %q, want false", got, packaged)
	}
	writeFakeExe(t, override)
	c.NotesBin = override
	if got := c.NotesHost().Transition; got {
		t.Fatalf("Transition = %v with only the override %q present, want false (the packaged %q is gone)", got, override, packaged)
	}
	writeFakeExe(t, packaged)
	if got := c.NotesHost().Transition; !got {
		t.Fatalf("Transition = %v with the packaged ox-llm present at %q, want true", got, packaged)
	}
	if err := os.Remove(override); err != nil {
		t.Fatal(err)
	}
	if got := c.NotesHost().Transition; !got {
		t.Fatalf("Transition = %v with the override %q absent but the packaged ox-llm present, want true", got, override)
	}
}

// The packaged path is resolved from the engine dir and never follows the
// runtime override. Mutation: loadNotes, assign NotesPackagedBin from the
// resolved NotesBin -> RED.
func TestNotesPackagedBinIgnoresTheOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OX_SAY_HOME", home)
	t.Setenv("OX_SAY_NOTES_BIN", filepath.Join(home, "custom", "ox-llm"))
	c, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "engine", "ox-llm")
	if c.NotesPackagedBin != want || c.NotesBin == want {
		t.Fatalf("NotesPackagedBin = %q, NotesBin = %q; want the packaged %q and the override on NotesBin", c.NotesPackagedBin, c.NotesBin, want)
	}
}

func notesOneFile(t *testing.T, e NotesModelEntry) NotesFile {
	t.Helper()
	if len(e.Files) != 1 {
		t.Fatalf("%s has %d files, want the one llama.cpp file", e.ID, len(e.Files))
	}
	return e.Files[0]
}

// The catalog pins: the 9B is the automatic default, the 4B its compact
// fallback with the unchanged pin, the 27B is opt-in only. A regressed pin is
// what this table is for: the fetch downloads what these rows name.
func TestNotesCatalogPins(t *testing.T) {
	bin := writeFakeExe(t, filepath.Join(t.TempDir(), "ox-llm"))
	cfg := &Config{NotesBin: bin, NotesPackagedBin: bin, HostArch: "x86_64", HostMacOSMajor: 15, HostMemoryBytes: 32 << 30}
	if got := cfg.NotesAutomaticDefault(); got == nil || got.ID != "qwen3.5-9b" {
		t.Fatalf("automatic default = %v, want the 9B", got)
	}
	byID := map[string]NotesModelEntry{}
	for _, e := range NotesCatalog {
		byID[e.ID] = e
	}
	four := byID["qwen3.5-4b"]
	fourFile := notesOneFile(t, four)
	if four.Engine != NotesEngineLlamaCpp || four.Arch != "" ||
		fourFile.Name != NotesModelFile || fourFile.Bytes != NotesModelBytes ||
		fourFile.SHA256 != "00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4" ||
		four.URL != "https://huggingface.co/unsloth/Qwen3.5-4B-GGUF/resolve/e87f176479d0855a907a41277aca2f8ee7a09523" {
		t.Fatalf("the 4B pin changed: %+v", four)
	}
	if four.TotalBytes() != NotesModelBytes {
		t.Fatalf("4B TotalBytes = %d, want NotesModelBytes %d", four.TotalBytes(), NotesModelBytes)
	}
	nine := byID["qwen3.5-9b"]
	nineFile := notesOneFile(t, nine)
	if nine.Kind != NotesKindStandard || nineFile.Name != "Qwen3.5-9B-Q4_K_M.gguf" || nineFile.Bytes != 5680522464 {
		t.Fatalf("the 9B row: %+v", nine)
	}
	unc := byID["qwen3.8-27b-uncensored"]
	uncFile := notesOneFile(t, unc)
	if unc.Kind != NotesKindUncensored || unc.MinMemoryGB != 32 || uncFile.Bytes != 20673612704 {
		t.Fatalf("the uncensored row: %+v", unc)
	}
}

// Every catalog row names a known engine and at least one file. Rows without
// a manifest would either vanish from the resolver or be installed as zero
// bytes — both silently wrong.
func TestNotesCatalogRowsHaveKnownEngineAndFiles(t *testing.T) {
	for i := range NotesCatalog {
		e := &NotesCatalog[i]
		if e.Engine != NotesEngineLlamaCpp && e.Engine != NotesEngineMLX {
			t.Errorf("%s: engine %q", e.ID, e.Engine)
		}
		if len(e.Files) == 0 {
			t.Errorf("%s: no files", e.ID)
			continue
		}
		for _, f := range e.Files {
			if f.Name == "" || f.Bytes <= 0 || len(f.SHA256) != 64 {
				t.Errorf("%s: bad file manifest entry %+v", e.ID, f)
			}
		}
		if e.TotalBytes() <= 0 {
			t.Errorf("%s: TotalBytes = %d", e.ID, e.TotalBytes())
		}
	}
}

func notesLowerHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return s != ""
}

// mlx4BRowID is the one MLX row exempted from the resident + 17 GB overhead rule: the Qwen3.5-4B row sits at the
// catalog's lowest tier (NotesMinMemoryGB) and its floor comment explains why the overhead does not scale down to it.
const mlx4BRowID = "qwen3.5-4b-mlx"

// notesF2FloorGB is the plan's F2 bound, the one place it is computed: ceil(TotalBytes/GiB x 1.2) + 12, in integers
// (TotalBytes x 12 / (10 x GiB), rounded up).
func notesF2FloorGB(totalBytes int64) int {
	return int((totalBytes*12+10*bytesPerGB-1)/(10*bytesPerGB) + 12)
}

func notesMLXRowProblems(catalog []NotesModelEntry) []string {
	var out []string
	for i := range catalog {
		e := &catalog[i]
		if e.Engine != NotesEngineMLX || e.Arch != "arm64" {
			continue
		}
		if e.Dir == "" {
			out = append(out, fmt.Sprintf("%s: an MLX row has no model directory", e.ID))
		}
		if len(e.Revision) != 40 || !notesLowerHex(e.Revision) {
			out = append(out, fmt.Sprintf("%s: revision %q is not a 40-hex pin", e.ID, e.Revision))
		}
		// One source for the commit: the URL the installer fetches from names exactly the pinned Revision.
		if !strings.HasPrefix(e.URL, "https://huggingface.co/") || !strings.HasSuffix(e.URL, "/resolve/"+e.Revision) {
			out = append(out, fmt.Sprintf("%s: URL %q does not end in /resolve/<Revision %s>", e.ID, e.URL, e.Revision))
		}
		if e.MinMacOS < 15 {
			out = append(out, fmt.Sprintf("%s: MinMacOS = %d, want at least 15", e.ID, e.MinMacOS))
		}
		if e.ResidentBytes <= 0 {
			out = append(out, fmt.Sprintf("%s: ResidentBytes = %d, want the model's resident memory", e.ID, e.ResidentBytes))
		} else if need := e.ResidentBytes + 17*bytesPerGB; e.ID != mlx4BRowID && int64(e.MinMemoryGB)*bytesPerGB < need {
			// The 4B row is bound by the F2 bound alone: see the floor comment of the
			// Qwen3.5-4B MLX row for why the 17 GB overhead does not scale down to it.
			out = append(out, fmt.Sprintf("%s: MinMemoryGB = %d, want at least %.1f GB resident + 17 GB overhead", e.ID, e.MinMemoryGB, float64(e.ResidentBytes)/bytesPerGB))
		}
		if bound := notesF2FloorGB(e.TotalBytes()); e.MinMemoryGB < bound {
			out = append(out, fmt.Sprintf("%s: MinMemoryGB = %d, want at least ceil(TotalBytes %d / GiB x 1.2) + 12 = %d (F2)", e.ID, e.MinMemoryGB, e.TotalBytes(), bound))
		}
	}
	return out
}

// The MLX directory rows are pinned the way the GGUF files are: a directory
// name, a 40-hex revision and the macOS floor travel with every row. There
// are no production MLX rows yet, so this loop is vacuous now and binding as
// soon as the first row lands.
func TestNotesCatalogMLXRowsArePinned(t *testing.T) {
	for _, problem := range notesMLXRowProblems(NotesCatalog) {
		t.Error(problem)
	}
}

// The memory floor uses the model's resident bytes, never TotalBytes: the
// test row downloads only 1 GiB but holds 7 GiB resident, so the 9B row's
// precedent (7 GiB resident + 17 GiB of KV-cache, caller and macOS headroom)
// demands a 24 GB floor. Mutation: notesMLXRowProblems, drop the resident
// memory comparison -> RED (the 23 GB row passes).
func TestNotesCatalogMLXMemoryFloorUsesResidentBytes(t *testing.T) {
	row := NotesModelEntry{
		ID: "mlx-resident", Kind: NotesKindStandard, Name: "MLX resident",
		Engine: NotesEngineMLX, Dir: "mlx-resident", Revision: strings.Repeat("a", 40), URL: "https://huggingface.co/x/y/resolve/" + strings.Repeat("a", 40),
		Files: []NotesFile{
			{Name: "weights.safetensors", Bytes: 1<<30 - 100, SHA256: strings.Repeat("b", 64)},
			{Name: "config.json", Bytes: 100, SHA256: strings.Repeat("c", 64)},
		},
		ResidentBytes: 7 << 30,
		MinMemoryGB:   23,
		MinMacOS:      15,
		Arch:          "arm64",
	}
	problems := notesMLXRowProblems([]NotesModelEntry{row})
	if len(problems) == 0 || !strings.Contains(strings.Join(problems, "\n"), "MinMemoryGB") {
		t.Fatalf("23 GB floor problems = %v, want a MinMemoryGB failure for 7 GiB resident + 17 GiB overhead", problems)
	}
	row.MinMemoryGB = 24
	if problems := notesMLXRowProblems([]NotesModelEntry{row}); len(problems) != 0 {
		t.Fatalf("24 GB floor problems = %v, want none", problems)
	}
}

// A repin that updates only one of Revision and URL leaves both well-formed but pointing at different commits, and the
// installer follows the URL. Mutation: change the revision in the URL of a row -> RED.
func TestNotesCatalogMLXURLNamesTheRevision(t *testing.T) {
	var ink NotesModelEntry
	for _, e := range NotesCatalog {
		if e.ID == "inkling-2-mini-oq4e" {
			ink = e
		}
	}
	if ink.ID == "" {
		t.Fatal("the catalog has no Inkling-2-Mini oQ4e row")
	}
	if problems := notesMLXRowProblems([]NotesModelEntry{ink}); len(problems) != 0 {
		t.Fatalf("the shipped row has problems: %v", problems)
	}
	drift := ink
	drift.URL = strings.Replace(ink.URL, ink.Revision, strings.Repeat("0", 40), 1)
	if problems := strings.Join(notesMLXRowProblems([]NotesModelEntry{drift}), "\n"); !strings.Contains(problems, "does not end in /resolve/") {
		t.Fatalf("a URL at another commit than Revision: problems = %q, want the URL/Revision mismatch", problems)
	}
}

// The F2 floor of the real MLX row is bound twice, because either bound alone lets a typo through: the resident rule
// (floor >= ResidentBytes + 17 GB, the 9B precedent: ~7 GB resident needs 24 GB) and the plan's F2 download bound
// (floor >= ceil(TotalBytes/GiB x 1.2) + 12). The Inkling row is 36 GB; its 31 typo (the F2 bound alone) and a 9B-sized
// 24 -> 19 typo must both fail. Mutation: notesMLXRowProblems, drop either comparison -> the matching case goes RED.
func TestNotesCatalogMLXFloorIsBoundByBothRules(t *testing.T) {
	var ink NotesModelEntry
	for _, e := range NotesCatalog {
		if e.ID == "inkling-2-mini-oq4e" {
			ink = e
		}
	}
	if ink.ID == "" {
		t.Fatal("the catalog has no Inkling-2-Mini oQ4e row")
	}
	nine := NotesModelEntry{
		ID: "mlx-9b-shaped", Kind: NotesKindStandard, Name: "MLX 9B shaped",
		Engine: NotesEngineMLX, Dir: "nine", Revision: strings.Repeat("a", 40), URL: "https://huggingface.co/x/y/resolve/" + strings.Repeat("a", 40),
		Files:         []NotesFile{{Name: "w.safetensors", Bytes: 5_680_522_464, SHA256: strings.Repeat("b", 64)}},
		ResidentBytes: 7 << 30, MinMemoryGB: 24, MinMacOS: 15, Arch: "arm64",
	}
	// Small resident, big download: only the F2 download bound can fail it (20 GiB x 1.2 = 24, + 12 = 36).
	big := NotesModelEntry{
		ID: "mlx-big-download", Kind: NotesKindStandard, Name: "MLX big download",
		Engine: NotesEngineMLX, Dir: "big", Revision: strings.Repeat("a", 40), URL: "https://huggingface.co/x/y/resolve/" + strings.Repeat("a", 40),
		Files:         []NotesFile{{Name: "w.safetensors", Bytes: 20 << 30, SHA256: strings.Repeat("b", 64)}},
		ResidentBytes: 1 << 30, MinMemoryGB: 36, MinMacOS: 15, Arch: "arm64",
	}
	four := *NotesModelByID(NotesCatalog, "qwen3.5-4b-mlx")
	for _, tc := range []struct {
		name  string
		row   NotesModelEntry
		floor int
		want  string // "" = no problem
	}{
		{"the real Inkling floor", ink, ink.MinMemoryGB, ""},
		// The lowest tier is bound by F2 alone (the 4B row's floor comment): 16 passes, 15 fails F2.
		{"the real 4B MLX floor", four, four.MinMemoryGB, ""},
		{"4B MLX 16 -> 15 (F2 bound)", four, NotesMinMemoryGB - 1, "F2"},
		{"Inkling 36 -> 31 (resident rule)", ink, 31, "MinMemoryGB = 31"},
		{"9B-shaped 24", nine, 24, ""},
		{"9B-shaped 24 -> 19 (resident rule)", nine, 19, "MinMemoryGB = 19"},
		// A non-4B row at the lowest-tier floor is NOT exempted: the resident rule must still fire (the F2 bound also fires).
		{"9B-shaped at 16 (resident rule fires)", nine, NotesMinMemoryGB, "GB resident + 17 GB overhead"},
		{"20 GiB download at 36", big, 36, ""},
		{"20 GiB download 36 -> 35 (F2 download bound)", big, 35, "F2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := tc.row
			row.MinMemoryGB = tc.floor
			got := strings.Join(notesMLXRowProblems([]NotesModelEntry{row}), "\n")
			switch {
			case tc.want == "" && got != "":
				t.Fatalf("problems = %q, want none", got)
			case tc.want != "" && !strings.Contains(got, tc.want):
				t.Fatalf("problems = %q, want one containing %q", got, tc.want)
			}
		})
	}
	// The F2 bound is what the Inkling row would be allowed down to by the download alone; the 36 above it is the
	// resident rule's. Both are checked on the row as shipped.
	if bound := notesF2FloorGB(ink.TotalBytes()); bound != 31 {
		t.Fatalf("F2 bound for the Inkling row = %d, want 31 (the plan's oQ4e figure)", bound)
	}
}

// notesArm64Tiers is the owner's tier table for the automatic choice on Apple Silicon (T8b, ADDENDUM12): the row each
// memory tier is answered, with the tier's lowest Mac size. It is the one oracle the tier tests share; the catalog's
// MinMemoryGB values are checked against it, not the other way round. Lowest tier first.
var notesArm64Tiers = []struct {
	floorGB int
	id      string
}{
	{NotesMinMemoryGB, "qwen3.5-4b-mlx"},
	{24, "qwen3.5-9b-mlx"},
	{32, "inkling-2-mini-oq3e"},
	{36, "inkling-2-mini-oq4e"},
}

// The catalog as it ships, per Apple Silicon memory tier: every Mac size from 16 GB up is answered the tier's MLX row,
// at the tier's own floor and one GB below it, with the engine transition open (an arm64 Mac with ox-llm, where the
// small Qwen GGUF rows are still eligible and must lose to the MLX rows). Nothing installed, so the answer is the
// download target. Mutations: the arm64 preference reverted (notesPreferredEngine -> llama.cpp, or the Qwen MLX rows
// dropped from the catalog) -> the 16 and 24 GB tiers answer the GGUF rows and go RED; a row's MinMemoryGB moved off
// its tier -> its boundary rows go RED.
func TestNotesCatalogArm64Tiers(t *testing.T) {
	answer := func(memGB int) NotesResolution {
		return ResolveNotesModel(NotesResolveInput{ModelsDir: "/models", Host: notesHost(memGB, "arm64", 15, true), Catalog: NotesCatalog, Installed: notesHave()})
	}
	for i, tier := range notesArm64Tiers {
		row := NotesModelByID(NotesCatalog, tier.id)
		if row == nil {
			t.Fatalf("the catalog has no %s row", tier.id)
		}
		if row.MinMemoryGB != tier.floorGB || row.Engine != NotesEngineMLX || row.Arch != "arm64" {
			t.Errorf("%s: floor %d engine %s arch %q, want floor %d on mlx arm64", tier.id, row.MinMemoryGB, row.Engine, row.Arch, tier.floorGB)
		}
		top := 64 // the last tier is answered every Mac above its floor
		if i+1 < len(notesArm64Tiers) {
			top = notesArm64Tiers[i+1].floorGB - 1
		}
		for _, mem := range []int{tier.floorGB, (tier.floorGB + top) / 2, top} {
			if got := answer(mem); got.ID != tier.id || got.Installed || got.Fallback != "" {
				t.Errorf("arm64 %d GB resolved %+v, want %s (not installed, no fallback)", mem, got, tier.id)
			}
		}
	}
}

// The optional Inkling oQ2.5e row is a choice, never the automatic answer, at any Mac size; a user who picks it gets it
// from 32 GB and is refused below.
func TestNotesCatalogInklingOQ25IsSelectableNeverAutomatic(t *testing.T) {
	const id = "inkling-2-mini-oq2.5e"
	row := NotesModelByID(NotesCatalog, id)
	if row == nil || row.Kind != NotesKindOptional {
		t.Fatalf("the %s row = %+v, want an optional-kind row", id, row)
	}
	for mem := 8; mem <= 128; mem++ {
		host := notesHost(mem, "arm64", 15, true)
		if got := ResolveNotesModel(NotesResolveInput{ModelsDir: "/models", Host: host, Catalog: NotesCatalog, Installed: notesHave()}); got.ID == id {
			t.Fatalf("arm64 %d GB: the automatic choice is the optional row", mem)
		}
		// Installed, it still does not outrank the tier's own row.
		if got := ResolveNotesModel(NotesResolveInput{ModelsDir: "/models", Host: host, Catalog: NotesCatalog, Installed: notesHave(row.Path("/models"))}); got.ID == id {
			t.Fatalf("arm64 %d GB: an installed optional row became the automatic choice", mem)
		}
		if want := mem >= row.MinMemoryGB; NotesOffered(row, host) != want {
			t.Errorf("arm64 %d GB: NotesOffered(%s) = %v, want %v (floor %d)", mem, id, !want, want, row.MinMemoryGB)
		}
	}
	got := ResolveNotesModel(NotesResolveInput{
		Choice: &NotesChoice{ID: id}, ModelsDir: "/models", Host: notesHost(32, "arm64", 15, true), Catalog: NotesCatalog, Installed: notesHave(),
	})
	if got.ID != id || got.Source != NotesSourceSaved {
		t.Fatalf("a saved pick of %s resolved %+v, want it", id, got)
	}
}

// Intel keeps the llama.cpp rows at every memory size: no MLX row is ever offered or answered there.
func TestNotesCatalogIntelKeepsGGUF(t *testing.T) {
	for _, tc := range []struct {
		memGB int
		id    string
	}{{16, "qwen3.5-4b"}, {23, "qwen3.5-4b"}, {24, "qwen3.5-9b"}, {36, "qwen3.5-9b"}, {48, "qwen3.5-9b"}, {96, "qwen3.5-9b"}} {
		got := ResolveNotesModel(NotesResolveInput{ModelsDir: "/models", Host: notesHost(tc.memGB, "x86_64", 15, false), Catalog: NotesCatalog, Installed: notesHave()})
		if got.ID != tc.id || got.Entry == nil || got.Entry.Engine != NotesEngineLlamaCpp {
			t.Errorf("Intel %d GB resolved %+v, want the GGUF row %s", tc.memGB, got, tc.id)
		}
	}
	for i := range NotesCatalog {
		if e := &NotesCatalog[i]; e.Engine == NotesEngineMLX && NotesOffered(e, notesHost(96, "x86_64", 15, false)) {
			t.Errorf("%s is offered on an Intel Mac", e.ID)
		}
	}
}

// The catalog as it ships, per host, through NotesBlock: the engine pack in place, every Apple Silicon tier is a missing
// download (model_missing), macOS 14 on Apple Silicon has no notes engine, and a Mac below the lowest tier is refused.
func TestNotesCatalogPerHost(t *testing.T) {
	pack := filepath.Join(t.TempDir(), "pack")
	bin := filepath.Join(t.TempDir(), "ox-llm")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{NotesBin: bin, NotesMLXPackDir: pack}
	if err := os.MkdirAll(filepath.Dir(cfg.NotesMLXPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.NotesMLXPython(), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	hosts := []struct {
		name   string
		host   NotesHost
		wantID string // "" = no catalog row offered
		code   string
	}{
		{"arm64 macOS 14", notesHost(48, "arm64", 14, true), "", NotesReasonUnsupportedOS},
		{"arm64 15 GB", notesHost(NotesMinMemoryGB-1, "arm64", 15, true), "", NotesReasonUnsupported},
		{"x86 16 GB", notesHost(16, "x86_64", 15, false), "qwen3.5-4b", NotesReasonModelMissing},
		{"x86 24 GB", notesHost(24, "x86_64", 15, false), "qwen3.5-9b", NotesReasonModelMissing},
		{"x86 48 GB", notesHost(48, "x86_64", 15, false), "qwen3.5-9b", NotesReasonModelMissing},
	}
	for _, tier := range notesArm64Tiers {
		hosts = append(hosts, struct {
			name   string
			host   NotesHost
			wantID string
			code   string
		}{fmt.Sprintf("arm64 %d GB", tier.floorGB), notesHost(tier.floorGB, "arm64", 15, true), tier.id, NotesReasonModelMissing})
	}
	for _, tc := range hosts {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveNotesModel(NotesResolveInput{ModelsDir: "/models", Host: tc.host, Catalog: NotesCatalog, Installed: notesHave()})
			if tc.wantID != "" && got.ID != tc.wantID {
				t.Fatalf("resolved %s (%+v), want %s", got.ID, got, tc.wantID)
			}
			if code, reason := cfg.NotesBlock(got); code != tc.code {
				t.Fatalf("NotesBlock = %q (%s), want %q", code, reason, tc.code)
			}
		})
	}
}

// A Mac whose memory could not be read is treated as the smallest one the catalog serves: it must never be handed the
// 36 GB Inkling row (a 16 GB Mac would get a 17 GB model) nor the 24 GB 9B. The block reason must not claim a fit either:
// it stays the model_missing of the low-tier row.
// Mutation: notesFits, return true for hostMem == 0 again -> RED (arm64 resolves to the Inkling row).
func TestNotesUnknownMemoryNeverPicksALargeModel(t *testing.T) {
	cfg := &Config{NotesBin: writeFakeExe(t, filepath.Join(t.TempDir(), "ox-llm")), NotesMLXPackDir: filepath.Join(t.TempDir(), "pack")}
	if err := os.MkdirAll(filepath.Dir(cfg.NotesMLXPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.NotesMLXPython(), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"arm64", "x86_64"} {
		t.Run(arch, func(t *testing.T) {
			got := ResolveNotesModel(NotesResolveInput{ModelsDir: "/models", Host: notesHost(0, arch, 15, arch == "arm64"), Catalog: NotesCatalog, Installed: notesHave()})
			if want := map[string]string{"arm64": "qwen3.5-4b-mlx", "x86_64": "qwen3.5-4b"}[arch]; got.ID != want || got.Entry == nil || got.Entry.MinMemoryGB > NotesMinMemoryGB {
				t.Fatalf("unknown memory on %s resolved to %s, want the 16 GB row %s", arch, got.ID, want)
			}
			if code, reason := cfg.NotesBlock(got); code != NotesReasonModelMissing || strings.Contains(reason, "Inkling") {
				t.Fatalf("NotesBlock = %q (%s), want model_missing for the low-tier row", code, reason)
			}
		})
	}
}

// Unknown memory blocks DOWNLOADS, never an installed model. Install admission (NotesInstallMemoryBlock, the same
// notesFits as automatic selection) refuses a not-yet-installed row above the lowest tier in words that say the memory
// could not be read; a complete installed Inkling or 9B keeps resolving and NotesBlock does not call it unsupported.
// Mutations: NotesInstallMemoryBlock, return "" -> the refusal rows go RED; ResolveNotesModel, drop the
// `|| in.Host.HostMem == 0` on the installed check -> the installed rows resolve to the 4B and go RED; NotesBlock,
// put an unknown-memory refusal back -> the installed rows go RED (unsupported).
func TestUnknownMemoryBlocksDownloadsNotInstalledModels(t *testing.T) {
	cfg := &Config{NotesBin: writeFakeExe(t, filepath.Join(t.TempDir(), "ox-llm")), NotesMLXPackDir: filepath.Join(t.TempDir(), "pack")}
	if err := os.MkdirAll(filepath.Dir(cfg.NotesMLXPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.NotesMLXPython(), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	byID := map[string]*NotesModelEntry{}
	for i := range NotesCatalog {
		byID[NotesCatalog[i].ID] = &NotesCatalog[i]
	}
	dir := "/models"
	for _, tc := range []struct {
		name   string
		arch   string
		id     string
		wantID string
	}{
		{"installed Inkling on arm64", "arm64", "inkling-2-mini-oq4e", "inkling-2-mini-oq4e"},
		{"installed 9B on arm64", "arm64", "qwen3.5-9b", "qwen3.5-9b"},
		{"installed 9B on Intel", "x86_64", "qwen3.5-9b", "qwen3.5-9b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := notesHost(0, tc.arch, 15, tc.arch == "arm64")
			e := byID[tc.id]
			got := ResolveNotesModel(NotesResolveInput{ModelsDir: dir, Host: host, Catalog: NotesCatalog, Installed: notesHave(e.Path(dir))})
			if got.ID != tc.wantID || !got.Installed {
				t.Fatalf("resolved %s installed=%v, want the installed %s to keep serving", got.ID, got.Installed, tc.wantID)
			}
			if code, reason := cfg.NotesBlock(got); code == NotesReasonUnsupported {
				t.Fatalf("NotesBlock = %q (%s): an installed model must keep serving on unreadable memory", code, reason)
			}
		})
	}
	for _, tc := range []struct {
		id      string
		refused bool
	}{{"inkling-2-mini-oq4e", true}, {"qwen3.5-9b", true}, {"qwen3.5-4b", false}} {
		code, reason := NotesInstallMemoryBlock(byID[tc.id], 0)
		if tc.refused && (code != NotesReasonUnsupported || !strings.Contains(reason, "memory could not be read")) {
			t.Errorf("install admission of %s with unknown memory = %q (%s), want the unreadable-memory refusal", tc.id, code, reason)
		}
		if !tc.refused && code != "" {
			t.Errorf("install admission of %s (the lowest tier) = %q, want none", tc.id, code)
		}
	}
	if code, _ := NotesInstallMemoryBlock(byID["inkling-2-mini-oq4e"], 48<<30); code != "" {
		t.Errorf("known memory is NotesBlock's business, got %q from install admission", code)
	}
}

// An arm64 host that is not macOS (a Linux CI runner, a container) has no MLX: no row is offered, preferred or named as
// the blocked target, so notes there answer engine_missing like any host without an engine, never unsupported_os for a
// row that can never run (#708 CI).
// Mutation: notesEngineArchSupported, drop `&& !h.NoMLX` -> RED (the Inkling row resolves and is blocked by the OS).
func TestNotesNonMacOSHostHasNoMLX(t *testing.T) {
	host := notesHost(64, "arm64", 0, false)
	host.NoMLX = true
	got := ResolveNotesModel(NotesResolveInput{ModelsDir: "/models", Host: host, Catalog: NotesCatalog, Installed: notesHave()})
	if got.Entry != nil && got.Entry.Engine == NotesEngineMLX {
		t.Fatalf("a non-macOS arm64 host resolved the MLX row %s", got.ID)
	}
	if e := NotesAutomaticEntry(NotesCatalog, host); e != nil && e.Engine == NotesEngineMLX {
		t.Fatalf("the automatic entry of a non-macOS host is the MLX row %s", e.ID)
	}
	if notesPreferredEngine(host) == NotesEngineMLX {
		t.Fatal("a non-macOS host prefers MLX")
	}
	cfg := &Config{NotesBin: filepath.Join(t.TempDir(), "missing")}
	if code, _ := cfg.NotesBlock(got); code == NotesReasonUnsupportedOS {
		t.Fatalf("NotesBlock = %q for a host with no MLX, want an engine verdict", code)
	}
	// The same host with macOS 15 and no flag is Apple Silicon again.
	host.NoMLX = false
	host.MacOSMajor = 15
	if e := NotesAutomaticEntry(NotesCatalog, host); e == nil || e.Engine != NotesEngineMLX {
		t.Fatalf("an arm64 Mac on macOS 15 lost its MLX row: %+v", e)
	}
}

// The #708 CI failure end to end: a Linux arm64 runner (no macOS version, no ox-llm) must answer engine_missing from
// NotesBlock for the real catalog, as a daemon without an engine does, not unsupported_os for the Inkling row.
func TestNotesLinuxArm64RunnerReportsNoEngineNotUnsupportedOS(t *testing.T) {
	old := notesGOOS
	notesGOOS = "linux"
	t.Cleanup(func() { notesGOOS = old })
	cfg := &Config{HostArch: "arm64", HostMemoryBytes: 64 << 30, NotesBin: filepath.Join(t.TempDir(), "missing-ox-llm")}
	res := cfg.ResolveNotes(nil, func(string) bool { return false })
	if res.Entry != nil && res.Entry.Engine == NotesEngineMLX {
		t.Fatalf("a Linux arm64 runner resolved %s", res.ID)
	}
	if code, reason := cfg.NotesBlock(res); code != NotesReasonEngineMissing {
		t.Fatalf("NotesBlock = %q (%s), want engine_missing", code, reason)
	}
}

// pinsEnvValue reads one KEY=value line of engine/pins.env.
func pinsEnvValue(t *testing.T, key string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "engine", "pins.env"))
	if err != nil {
		t.Fatalf("read pins.env: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return strings.TrimSpace(v)
		}
	}
	t.Fatalf("pins.env has no %s", key)
	return ""
}

// The pack pin is a pointer into an immutable release: both variants, each
// under the release tag of the pinned oMLX version, with a digest and a size
// the installer can verify, under the size gate engine/mlx/check.sh enforces.
func TestNotesMLXPacksPinInvariants(t *testing.T) {
	const gate = 400 * 1024 * 1024
	prefix := "https://github.com/anatolykoptev/ox-say/releases/download/notes-mlx-omlx-" +
		pinsEnvValue(t, "OMLX_VERSION") + "-r"
	wantFloor := map[string]int{"macos15": 15, "macos26": 26}
	if len(NotesMLXPacks) != len(wantFloor) {
		t.Fatalf("NotesMLXPacks has %d rows, want %d", len(NotesMLXPacks), len(wantFloor))
	}
	seen := map[string]bool{}
	for _, p := range NotesMLXPacks {
		floor, ok := wantFloor[p.Variant]
		if !ok || seen[p.Variant] {
			t.Errorf("variant %q is unknown or repeated", p.Variant)
			continue
		}
		seen[p.Variant] = true
		rest, ok := strings.CutPrefix(p.URL, prefix)
		rev, file, found := strings.Cut(rest, "/")
		if !ok || !found || rev == "" || strings.Trim(rev, "0123456789") != "" ||
			file != "notes-mlx-"+p.Variant+".tar.gz" {
			t.Errorf("%s: URL %q is not <repo release>/notes-mlx-omlx-<pinned oMLX>-r<N>/notes-mlx-%s.tar.gz", p.Variant, p.URL, p.Variant)
		}
		if len(p.SHA256) != 64 || strings.Trim(p.SHA256, "0123456789abcdef") != "" {
			t.Errorf("%s: SHA256 %q is not 64 lowercase hex", p.Variant, p.SHA256)
		}
		if p.Bytes <= 0 || p.Bytes > gate {
			t.Errorf("%s: Bytes = %d, want 1..%d", p.Variant, p.Bytes, gate)
		}
		if p.MinMacOS != floor {
			t.Errorf("%s: MinMacOS = %d, want %d", p.Variant, p.MinMacOS, floor)
		}
	}
}

// Apple Silicon on macOS 14 has no notes engine: with the transition open an installed GGUF must not keep notes
// running on a Mac whose OS floor says no (ox-llm is not the engine any more on arm64 below macOS 15). Intel on macOS 14
// is untouched, and a macOS version that could not be read blocks nothing on its own.
// Mutation: notesMinMacOSFor, drop the arm64 floor for non-MLX rows -> the GGUF rows go RED.
func TestNotesTransitionOnMacOS14IsUnsupportedOS(t *testing.T) {
	dir := "/models"
	catalog := notesMigrationCatalog()
	gguf := catalog[0]
	ggufPath := gguf.Path(dir)
	for _, tc := range []struct {
		name string
		host NotesHost
		env  string
		want string
	}{
		{"an installed catalog GGUF on arm64 macOS 14, transition open", notesHost(32, "arm64", 14, true), "", NotesReasonUnsupportedOS},
		{"a custom GGUF pin on arm64 macOS 14, transition open", notesHost(32, "arm64", 14, true), "/own/model.gguf", NotesReasonUnsupportedOS},
		{"the same GGUF on arm64 macOS 15", notesHost(32, "arm64", 15, true), "", ""},
		{"the same GGUF on Intel macOS 14", notesHost(32, "x86_64", 14, false), "", ""},
		{"an unreadable macOS version blocks nothing by itself", notesHost(32, "arm64", 0, true), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "ox-llm")
			if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
			installed := notesHave(ggufPath, "/own/model.gguf")
			got := ResolveNotesModel(NotesResolveInput{EnvPath: tc.env, ModelsDir: dir, Host: tc.host, Catalog: catalog, Installed: installed})
			code, reason := (&Config{NotesBin: bin}).NotesBlock(got)
			if code != tc.want {
				t.Fatalf("NotesBlock = %q (%s) for %+v, want %q", code, reason, got, tc.want)
			}
			if tc.want == NotesReasonUnsupportedOS && !strings.Contains(reason, "macOS 15") {
				t.Fatalf("the sentence %q does not name macOS 15", reason)
			}
		})
	}
}

// The ranking on arm64 while the transition is open: an installed MLX row, else an installed legacy GGUF (marked
// legacy_engine so the app can offer the upgrade), else the MLX default reported as missing. Nothing in the resolution
// downloads anything.
func TestNotesTransitionRanking(t *testing.T) {
	dir := "/models"
	catalog := notesMigrationCatalog()
	gguf, mlx := catalog[0], catalog[1]
	host := notesHost(32, "arm64", 26, true)
	bin := filepath.Join(t.TempDir(), "ox-llm")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	pack := filepath.Join(t.TempDir(), "pack")
	cfg := &Config{NotesBin: bin, NotesMLXPackDir: pack}
	if err := os.MkdirAll(filepath.Dir(cfg.NotesMLXPython()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.NotesMLXPython(), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		have         []string
		wantID, code string
		fallback     string
		installed    bool
	}{
		{"both installed: the MLX row", []string{gguf.Path(dir), mlx.Path(dir)}, mlx.ID, "", "", true},
		{"only the legacy GGUF: it keeps notes running, marked for the upgrade", []string{gguf.Path(dir)}, gguf.ID, "", NotesFallbackLegacyEngine, true},
		{"nothing installed: the MLX default, model_missing", nil, mlx.ID, NotesReasonModelMissing, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveNotesModel(NotesResolveInput{ModelsDir: dir, Host: host, Catalog: catalog, Installed: notesHave(tc.have...)})
			if got.ID != tc.wantID || got.Fallback != tc.fallback || got.Installed != tc.installed {
				t.Fatalf("resolved %s fallback %q installed %v; want %s %q %v", got.ID, got.Fallback, got.Installed, tc.wantID, tc.fallback, tc.installed)
			}
			if code, _ := cfg.NotesBlock(got); code != tc.code {
				t.Fatalf("NotesBlock = %q, want %q", code, tc.code)
			}
		})
	}
}

// notesMixedKindCatalog is the Release N shape: a standard GGUF and a compact MLX row (kinds differ across engines).
func notesMixedKindCatalog() (gguf, mlxCompact NotesModelEntry, catalog []NotesModelEntry) {
	c := notesMigrationCatalog()
	gguf, mlxStandard := c[0], c[1]
	mlxCompact = mlxStandard
	mlxCompact.ID, mlxCompact.Name, mlxCompact.Kind, mlxCompact.Dir = "mlx-compact", "MLX compact", NotesKindCompact, "compact-mlx"
	return gguf, mlxCompact, []NotesModelEntry{gguf, mlxCompact}
}

// On a supported Apple Silicon Mac the preferred engine ranks first and the kind only within an engine: an installed
// compact MLX row beats an installed standard GGUF, with nothing installed the download target is the MLX row, and an
// installed GGUF is a legacy_engine stand-in for an MLX target of another kind. Intel keeps its GGUF.
// Mutation: notesAutomaticCandidates, sort by kind before engine -> the first two rows and the third's fallback RED.
func TestNotesTransitionRankingAcrossKinds(t *testing.T) {
	dir := "/models"
	gguf, mlxCompact, catalog := notesMixedKindCatalog()
	arm := notesHost(32, "arm64", 26, true)
	for _, tc := range []struct {
		name     string
		host     NotesHost
		have     []string
		wantID   string
		fallback string
		wantInst bool
	}{
		{"installed compact MLX beats installed standard GGUF", arm, []string{gguf.Path(dir), mlxCompact.Path(dir)}, mlxCompact.ID, "", true},
		{"nothing installed: the download target is the MLX row", arm, nil, mlxCompact.ID, "", false},
		{"only the standard GGUF: it runs, marked for the upgrade to the MLX target of another kind", arm, []string{gguf.Path(dir)}, gguf.ID, NotesFallbackLegacyEngine, true},
		{"Intel keeps its GGUF", notesHost(32, "x86_64", 15, false), nil, gguf.ID, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveNotesModel(NotesResolveInput{ModelsDir: dir, Host: tc.host, Catalog: catalog, Installed: notesHave(tc.have...)})
			if got.ID != tc.wantID || got.Fallback != tc.fallback || got.Installed != tc.wantInst {
				t.Fatalf("resolved %s fallback %q installed %v; want %s %q %v", got.ID, got.Fallback, got.Installed, tc.wantID, tc.fallback, tc.wantInst)
			}
		})
	}
	if e := NotesAutomaticEntry(catalog, arm); e == nil || e.ID != mlxCompact.ID {
		t.Fatalf("the automatic target on arm64 = %+v, want the MLX row", e)
	}
}

// A fresh Apple Silicon install has neither the model nor the engine pack, and the installer fetches both in one go: the
// verdict is "download" (model_missing), not engine_missing. A Mac that no pack fits stays engine_missing, and so does
// nothing else. A complete model whose pack is missing is a download too (the pack alone).
// Mutation: NotesBlock, return engine_missing for a missing pack whatever fits -> the first two rows RED.
func TestNotesBlockOffersTheDownloadWhenThePackIsInstallable(t *testing.T) {
	entry := NotesModelEntry{
		ID: "mlx-test", Kind: NotesKindStandard, Name: "MLX test", Engine: NotesEngineMLX, Dir: "mlx-test",
		Files: []NotesFile{{Name: "model.safetensors", Bytes: 2_000_000_000}}, MinMemoryGB: 16, MinMacOS: 15, Arch: "arm64",
	}
	host := NotesHost{HostMem: 32 << 30, Arch: "arm64", MacOSMajor: 26, MacOSMinor: 2}
	c := &Config{NotesMLXPackDir: filepath.Join(t.TempDir(), "pack")}
	res := NotesResolution{Source: NotesSourceAutomatic, ID: entry.ID, Entry: &entry, Path: entry.Path("/models"), Host: host}
	if code, reason := c.NotesBlock(res); code != NotesReasonModelMissing || !strings.Contains(reason, "engine") {
		t.Fatalf("both missing: %q %q, want model_missing mentioning the engine", code, reason)
	}
	res.Installed = true
	if code, reason := c.NotesBlock(res); code != NotesReasonModelMissing || !strings.Contains(reason, "engine") {
		t.Fatalf("complete model, pack missing: %q %q, want model_missing (a download) mentioning the engine", code, reason)
	}
	old := NotesMLXPacks
	NotesMLXPacks = nil
	t.Cleanup(func() { NotesMLXPacks = old })
	if code, _ := c.NotesBlock(res); code != NotesReasonEngineMissing {
		t.Fatalf("no pack fits this Mac: %q, want engine_missing", code)
	}
}

// One floor: a catalog GGUF and a custom GGUF get the same verdict, sentence included, on every arm64/macOS combination.
// Mutation: config.go NotesBlock, a floor of its own for custom models that drifts from notesMinMacOSFor -> RED.
func TestNotesBlockAppliesOneFloorToCatalogAndCustomGGUF(t *testing.T) {
	_, _, catalog := notesMixedKindCatalog()
	gguf := catalog[0]
	bin := filepath.Join(t.TempDir(), "ox-llm")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Config{NotesBin: bin}
	for _, host := range []NotesHost{
		notesHost(32, "arm64", 14, true), notesHost(32, "arm64", 15, true), notesHost(32, "arm64", 0, true), notesHost(32, "x86_64", 14, false),
	} {
		cat := NotesResolution{Source: NotesSourceAutomatic, ID: gguf.ID, Entry: &gguf, Path: gguf.Path("/models"), Host: host, Installed: true}
		own := NotesResolution{Source: NotesSourceEnv, ID: NotesCustomID, Path: "/own/model.gguf", Host: host, Installed: true}
		cc, cr := c.NotesBlock(cat)
		oc, or := c.NotesBlock(own)
		if cc != oc || cr != or {
			t.Errorf("host %+v: catalog GGUF %q (%s) vs custom GGUF %q (%s)", host, cc, cr, oc, or)
		}
	}
}

// The Download offer is for catalog models, which the installer can fetch. A user's own MLX folder has no catalog entry to
// install, so with no engine pack its verdict stays engine_missing — never a Download that the installer would refuse.
// Mutation: NotesBlock, offer model_missing for a resolution with no entry -> RED.
func TestNotesBlockKeepsEngineMissingForACustomMLXFolder(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "own")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	host := NotesHost{HostMem: 32 << 30, Arch: "arm64", MacOSMajor: 26, MacOSMinor: 2}
	res := NotesResolution{Source: NotesSourceSaved, ID: NotesCustomID, Path: folder, Host: host, Installed: true}
	if NotesEngineOf(res) != NotesEngineMLX {
		t.Fatal("setup: a directory is an MLX model")
	}
	c := &Config{NotesMLXPackDir: filepath.Join(dir, "pack")}
	code, reason := c.NotesBlock(res)
	if code != NotesReasonEngineMissing || reason == "" {
		t.Fatalf("custom MLX folder, no pack: %q %q, want engine_missing with a reason", code, reason)
	}
}

// A row's file names (config.json, tokenizer.json) are shared by every MLX directory, so a path inside one MLX row's
// folder belongs to that row, never to an earlier row that happens to list the same file name. Mutation: restore the
// file-name match for rows with a Dir -> the Qwen paths below resolve to the first MLX row and go RED.
func TestNotesEntryForPathNamesAnMLXRowByItsDirectory(t *testing.T) {
	for i := range NotesCatalog {
		e := &NotesCatalog[i]
		if e.Dir == "" {
			continue
		}
		for _, f := range e.Files {
			if got := NotesEntryForPath(NotesCatalog, filepath.Join("/models", e.Dir, f.Name)); got == nil || got.ID != e.ID {
				t.Errorf("%s/%s resolved to %v, want %s", e.Dir, f.Name, got, e.ID)
			}
		}
	}
}
