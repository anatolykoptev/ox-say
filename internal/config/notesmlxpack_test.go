package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The macos26 pack's wheels carry minos 26.2: 26.0 and 26.1 must get macos15, and the choice is derived from the
// catalog's own floors.
// Mutation: NotesMLXPackFor, compare only the major version (drop the minor floor) -> the 26.1 row goes RED.
func TestNotesMLXPackForPicksByTheMinorFloor(t *testing.T) {
	for _, tc := range []struct {
		name         string
		major, minor int
		want         string
	}{
		{"macOS 14", 14, 8, ""},
		{"unread", 0, 0, ""},
		{"macOS 15.0", 15, 0, "macos15"},
		{"macOS 15.7", 15, 7, "macos15"},
		{"macOS 26.0", 26, 0, "macos15"},
		{"macOS 26.1", 26, 1, "macos15"},
		{"macOS 26.2", 26, 2, "macos26"},
		{"macOS 26.4", 26, 4, "macos26"},
		{"macOS 27.0", 27, 0, "macos26"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NotesMLXPackFor(NotesHost{Arch: "arm64", MacOSMajor: tc.major, MacOSMinor: tc.minor})
			got := ""
			if p != nil {
				got = p.Variant
			}
			if got != tc.want {
				t.Fatalf("macOS %d.%d -> pack %q, want %q", tc.major, tc.minor, got, tc.want)
			}
		})
	}
}

// An MLX resolution needs the pack, never ox-llm: with ox-llm present and no pack the engine is missing, and with
// the pack present and no ox-llm it is not (the model may still be missing).
// Mutation: NotesBlock, check c.NotesBin for every engine again -> both halves go RED.
func TestNotesBlockChecksThePackForAnMLXResolution(t *testing.T) {
	dir := t.TempDir()
	llm := filepath.Join(dir, "ox-llm")
	if err := os.WriteFile(llm, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	entry := NotesModelEntry{
		ID: "mlx-test", Kind: NotesKindStandard, Name: "MLX test", Engine: NotesEngineMLX, Dir: "mlx-test",
		Files: []NotesFile{{Name: "model.safetensors", Bytes: 1_000_000_000}}, MinMemoryGB: 16, MinMacOS: 15, Arch: "arm64",
	}
	res := NotesResolution{
		Source: NotesSourceAutomatic, ID: entry.ID, Entry: &entry, Path: entry.Path("/models"),
		Host: NotesHost{HostMem: 32 << 30, Arch: "arm64", MacOSMajor: 26, MacOSMinor: 2}, Installed: true,
	}
	pack := filepath.Join(dir, "pack")
	c := &Config{NotesBin: llm, NotesPackagedBin: llm, NotesMLXPackDir: pack}

	// ox-llm is no engine for an MLX model: with no pack the answer is the download of the pack (a Mac the pack fits).
	if code, reason := c.NotesBlock(res); code != NotesReasonModelMissing || !strings.Contains(reason, "engine") {
		t.Fatalf("no pack, ox-llm present: %q %q, want model_missing naming the engine", code, reason)
	}
	py := c.NotesMLXPython()
	if err := os.MkdirAll(filepath.Dir(py), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(py, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(llm); err != nil {
		t.Fatal(err)
	}
	if code, reason := c.NotesBlock(res); code != "" {
		t.Fatalf("pack present, no ox-llm: NotesBlock = %q, %q; want available", code, reason)
	}
}

// A user's own MLX directory is admitted on any non-empty model_type, whatever families the catalog's rows declare:
// declaring Inkling's "inkling2_loop" must not refuse a custom folder the engine could load (review of #708).
// Mutation: NotesMLXModelTypeAllowed, match the declared catalog families again -> the "llama"/"other" rows go RED.
func TestNotesMLXModelTypeAllowedIgnoresTheCatalogFamilies(t *testing.T) {
	old := NotesCatalog
	t.Cleanup(func() { NotesCatalog = old })
	NotesCatalog = []NotesModelEntry{{ID: "m", Engine: NotesEngineMLX, ModelType: "qwen3_5"}, {ID: "g", Engine: NotesEngineLlamaCpp, ModelType: "llama"}}
	for modelType, want := range map[string]bool{"qwen3_5": true, "llama": true, "": false, "other": true} {
		if got := NotesMLXModelTypeAllowed(modelType); got != want {
			t.Errorf("model_type %q: allowed = %v, want %v", modelType, got, want)
		}
	}
	// And with the real catalog: a family no row declares is still admitted.
	NotesCatalog = old
	if !NotesMLXModelTypeAllowed("qwen3_5") {
		t.Error("the real catalog's one declared family must not refuse another")
	}
}
