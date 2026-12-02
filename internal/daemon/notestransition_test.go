package daemon

// The arm64 transition as /status shows it: an installed legacy GGUF keeps notes running and says the upgrade to the MLX
// default exists and how big it is; an MLX install, a Mac that never had the choice, and macOS 14 report nothing of the
// kind; and none of it downloads anything unasked.

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/anatolykoptev/ox-say/internal/config"
)

// legacyTransition is an arm64 macOS 26.2 daemon whose only installed notes model is a GGUF row, with the two MLX test
// rows in the catalog (the standard one is the automatic default).
func legacyTransition(t *testing.T, edit func(*config.Config)) *mlxInstall {
	t.Helper()
	m := startMLXInstall(t, edit)
	gguf := config.NotesModelEntry{
		ID: "gguf-std", Kind: config.NotesKindStandard, Name: "gguf-std", Engine: config.NotesEngineLlamaCpp,
		Files:       []config.NotesFile{{Name: "gguf-std.gguf", Bytes: 1, SHA256: strings.Repeat("c", 64)}},
		URL:         "https://huggingface.co/example/gguf/resolve/0123456789abcdef0123456789abcdef01234567",
		MinMemoryGB: 16,
	}
	config.NotesCatalog = append(config.NotesCatalog, gguf) // withMLXCatalog restores the catalog
	if err := os.MkdirAll(m.d.Cfg.ModelsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.d.Cfg.ModelsDir(), "gguf-std.gguf"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

// An installed legacy GGUF keeps notes available, is marked legacy_engine, and /status reports what the upgrade would
// download: the MLX default's files, plus the engine pack while it is not installed.
// Mutation: notesStatus, drop InstallBytes -> RED; count the model only when the pack is missing -> the first row RED.
func TestNotesStatusOffersTheUpgradeWithItsSize(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := legacyTransition(t, nil)
	modelBytes := mlxTestRows()[0].TotalBytes()
	st := m.d.notesStatus()
	if !st.Available || st.Fallback != config.NotesFallbackLegacyEngine || st.Engine != config.NotesEngineLlamaCpp {
		t.Fatalf("status available=%v fallback=%q engine=%q, want the GGUF running with legacy_engine", st.Available, st.Fallback, st.Engine)
	}
	if st.InstallBytes != modelBytes+packBytes {
		t.Fatalf("install_bytes = %d, want model %d + pack %d", st.InstallBytes, modelBytes, packBytes)
	}
	m.placePack(t) // with the pack there, the model alone is the upgrade
	if got := m.d.notesStatus().InstallBytes; got != modelBytes {
		t.Fatalf("install_bytes with the pack installed = %d, want the model's %d", got, modelBytes)
	}
	if m.d.notesInstalling() != 0 {
		t.Fatal("a status read started a download")
	}
	if _, err := os.Stat(filepath.Join(m.logDir, "argv")); err == nil {
		t.Fatal("the fetch script ran without anybody asking")
	}
}

// Once the MLX default is installed there is no upgrade to offer.
func TestNotesStatusOffersNoUpgradeOnceMLXIsInstalled(t *testing.T) {
	m := legacyTransition(t, nil)
	m.placePack(t)
	mlxModelDir(t, mlxTestRows()[0].Path(m.d.Cfg.ModelsDir()), "qwen3_5")
	st := m.d.notesStatus()
	if st.Fallback != "" || st.InstallBytes != 0 || st.Engine != config.NotesEngineMLX {
		t.Fatalf("status fallback=%q install_bytes=%d engine=%q, want the MLX row with nothing to upgrade", st.Fallback, st.InstallBytes, st.Engine)
	}
}

// Apple Silicon on macOS 14 has no notes engine even with the transition open and a GGUF installed: unsupported_os, and
// no upgrade offer a Mac like that cannot take.
// Mutation: config.notesMinMacOSFor, no arm64 floor for GGUF rows -> RED.
func TestNotesStatusOnMacOS14IsUnsupportedOS(t *testing.T) {
	m := legacyTransition(t, func(c *config.Config) { c.HostMacOSMajor, c.HostMacOSMinor = 14, 0 })
	st := m.d.notesStatus()
	if st.Available || st.ReasonCode != config.NotesReasonUnsupportedOS || st.InstallBytes != 0 {
		t.Fatalf("status available=%v reason=%q install_bytes=%d, want unsupported_os and no upgrade offer", st.Available, st.ReasonCode, st.InstallBytes)
	}
}

// With the engine there and only the model missing the Download is the model alone: model_missing, no fallback (nothing
// is being upgraded) and the model's own size.
// Mutation: notesOfferBytes, add the pack although it is installed -> RED.
func TestNotesStatusSizesTheDownloadWhenOnlyTheModelIsMissing(t *testing.T) {
	m := startMLXInstall(t, nil)
	m.placePack(t) // the engine is there: what is missing is the model
	st := m.d.notesStatus()
	if st.ReasonCode != config.NotesReasonModelMissing || st.Fallback != "" || st.InstallBytes != mlxTestRows()[0].TotalBytes() {
		t.Fatalf("status reason=%q fallback=%q install_bytes=%d, want model_missing, no fallback and the model's %d bytes", st.ReasonCode, st.Fallback, st.InstallBytes, mlxTestRows()[0].TotalBytes())
	}
}

// A fresh Apple Silicon install has neither the model nor the engine pack, and one install fetches both: /status says
// "download" (model_missing, which the app turns into the Download row) with the size of both; only a Mac that no pack
// fits has no engine at all.
// Mutation: config.NotesBlock, engine_missing for any missing pack -> RED; notesOfferBytes, no size for model_missing -> RED.
func TestNotesStatusOffersTheDownloadWhenBothArtifactsAreMissing(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := startMLXInstall(t, nil)
	st := m.d.notesStatus()
	if st.Available || st.ReasonCode != config.NotesReasonModelMissing {
		t.Fatalf("status available=%v reason=%q, want model_missing: the installer fetches the pack and the model", st.Available, st.ReasonCode)
	}
	if want := mlxTestRows()[0].TotalBytes() + packBytes; st.InstallBytes != want {
		t.Fatalf("install_bytes = %d, want model + pack %d", st.InstallBytes, want)
	}
	config.NotesMLXPacks = nil // restored by startPackServer's cleanup
	st = m.d.notesStatus()
	if st.ReasonCode != config.NotesReasonEngineMissing || st.InstallBytes != 0 {
		t.Fatalf("no pack fits this Mac: reason=%q install_bytes=%d, want engine_missing and no offer", st.ReasonCode, st.InstallBytes)
	}
}

// A custom MLX folder with no engine pack is neither offered a Download nor admitted: the installer fetches catalog
// models, and the folder's own verdict says why.
// Mutation: config.NotesBlock, model_missing for a custom folder -> the status row RED; notesMLXDirVerdict, no engine_missing refusal -> the PUT row RED.
func TestACustomMLXFolderWithoutAPackIsNotOfferedADownload(t *testing.T) {
	d, mux, dir := startMLXFake(t, true, func(c *config.Config) { c.NotesMLXPackDir = filepath.Join(c.Home, "no-pack") })
	folder := filepath.Join(dir, "own", "m")
	mlxModelDir(t, folder, "qwen3_5")
	if rec := call(t, mux, http.MethodPut, "/v1/meetings/notes-model", `{"path":`+strconv.Quote(folder)+`}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "engine") {
		t.Fatalf("PUT of a custom folder with no pack -> %d %s, want 400 naming the engine", rec.Code, rec.Body)
	}
	// A folder already chosen (before the pack went missing) is not a Download either.
	saveNotesCustomChoice(t, d.Cfg.Home, folder)
	st := d.notesStatus()
	if st.ReasonCode != config.NotesReasonEngineMissing || st.InstallBytes != 0 {
		t.Fatalf("status reason=%q install_bytes=%d, want engine_missing and no offer", st.ReasonCode, st.InstallBytes)
	}
}

func saveNotesCustomChoice(t *testing.T, home, path string) {
	t.Helper()
	if err := writeNotesChoice(home, config.NotesChoice{Path: path}); err != nil {
		t.Fatal(err)
	}
}

// One evaluation of NotesBlock serves a status response: availability, reason and the offered size all come from it.
// Mutation: notesStatus, evaluate NotesBlock a second time for the reason -> RED.
func TestNotesStatusEvaluatesTheBlockOnce(t *testing.T) {
	m := startMLXInstall(t, nil)
	calls := 0
	old := notesBlockOf
	notesBlockOf = func(cfg *config.Config, res config.NotesResolution) (string, string) {
		calls++
		return old(cfg, res)
	}
	t.Cleanup(func() { notesBlockOf = old })
	_ = m.d.notesStatus()
	if calls != 1 {
		t.Fatalf("notesStatus evaluated NotesBlock %d times, want 1", calls)
	}
}
