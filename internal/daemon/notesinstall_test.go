package daemon

// Atomic, manifest-checked installs of the MLX notes models and the engine pack: a model directory counts as installed
// only when every file of its catalog manifest is there with its exact size; the MLX install never reaches the
// single-file GGUF fetch; the pack is fetched first, chosen by the macOS minor floor, verified, and unpacked into a
// staging directory that takes its final name by rename. The fetches run against fake servers and a recording script:
// no model or pack is downloaded.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/testutil"
)

// packTarGz is a pack tarball as engine/mlx/build.sh lays it out (bin, python, pack-info.txt); the interpreter's content
// names the variant so a test can tell which one was unpacked.
func packTarGz(t *testing.T, variant string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, mode int64, body string) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	add("bin/omlx", 0o755, "#!/bin/sh\n")
	add("python/bin/python3", 0o755, variant)
	add("pack-info.txt", 0o644, "variant "+variant+"\n")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

// packFixture serves the two pack variants and pins them in config.NotesMLXPacks (the real floors: macos15 from
// 15, macos26 from 26.2). hits lists the paths requested, in order.
type packFixture struct {
	blobs  map[string][]byte // variant -> tarball
	mu     sync.Mutex
	paths  []string
	ranges []string
	hold   chan struct{} // when set, the pack body stops halfway until it is closed
	// badRange makes a Range request answer 206 with a Content-Range that does not start where it was asked to;
	// oversize makes the body longer than the pinned size.
	badRange, oversize bool
}

// packUnpackedFactor is how much bigger the fixture's pins say a pack is once unpacked.
const packUnpackedFactor = 4

func (p *packFixture) hits() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.paths)
}

func startPackServer(t *testing.T, tamper map[string]bool) *packFixture {
	t.Helper()
	p := &packFixture{blobs: map[string][]byte{"macos15": packTarGz(t, "macos15"), "macos26": packTarGz(t, "macos26")}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.paths = append(p.paths, r.URL.Path)
		p.ranges = append(p.ranges, r.Header.Get("Range"))
		hold := p.hold
		p.mu.Unlock()
		for variant, blob := range p.blobs {
			if r.URL.Path == "/notes-mlx-"+variant+".tar.gz" {
				if tamper[variant] {
					blob = bytes.Clone(blob)
					blob[len(blob)/2] ^= 0xff // same length, wrong content
				}
				if p.badRange && r.Header.Get("Range") != "" {
					w.Header().Set("Content-Range", "bytes 0-"+strconv.Itoa(len(blob)-1)+"/"+strconv.Itoa(len(blob)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(bytes.Repeat([]byte("x"), len(blob)))
					return
				}
				if p.oversize {
					w.Header().Del("Content-Length")
					_, _ = w.Write(blob)
					_, _ = w.Write(bytes.Repeat([]byte("x"), 1<<20))
					return
				}
				if hold != nil && r.Header.Get("Range") == "" {
					w.Header().Set("Content-Length", strconv.Itoa(len(blob)))
					_, _ = w.Write(blob[:len(blob)/2])
					w.(http.Flusher).Flush()
					<-hold
					_, _ = w.Write(blob[len(blob)/2:])
					return
				}
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(blob))
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	old := config.NotesMLXPacks
	config.NotesMLXPacks = []config.NotesMLXPack{
		{Variant: "macos15", URL: srv.URL + "/notes-mlx-macos15.tar.gz", Bytes: int64(len(p.blobs["macos15"])), SHA256: sha256Hex(p.blobs["macos15"]), MinMacOS: 15, UnpackedBytes: packUnpackedFactor * int64(len(p.blobs["macos15"]))},
		{Variant: "macos26", URL: srv.URL + "/notes-mlx-macos26.tar.gz", Bytes: int64(len(p.blobs["macos26"])), SHA256: sha256Hex(p.blobs["macos26"]), MinMacOS: 26, MinMinor: 2, UnpackedBytes: packUnpackedFactor * int64(len(p.blobs["macos26"]))},
	}
	t.Cleanup(func() { config.NotesMLXPacks = old })
	return p
}

// argvScript is a stand-in fetch script: it records its argv (one argument per line) and whether the engine pack was
// already unpacked when it ran, and does nothing else.
func argvScript(logDir, packDir string) string {
	return "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + logDir + "/argv'\n" +
		"if [ -f '" + packDir + "/python/bin/python3' ]; then echo present > '" + logDir + "/pack-at-fetch'; else echo absent > '" + logDir + "/pack-at-fetch'; fi\n"
}

// mlxInstall is a daemon on an arm64 Mac (macOS 26.2 unless edited) whose catalog holds the two MLX test rows and
// whose fetch script is argvScript.
type mlxInstall struct {
	d      *Daemon
	logDir string
	pack   string
}

func startMLXInstall(t *testing.T, edit func(*config.Config)) *mlxInstall {
	t.Helper()
	withMLXCatalog(t)
	logDir := t.TempDir()
	pack := filepath.Join(t.TempDir(), "pack")
	d := installFixtureConfig(t, argvScript(logDir, pack), func(c *config.Config) {
		c.HostArch, c.HostMacOSMajor, c.HostMacOSMinor = "arm64", 26, 2
		c.HostMemoryBytes = 32 << 30
		c.GPUMemory = config.GPUMemoryUnified
		c.NotesMLXPackDir = pack
		if edit != nil {
			edit(c)
		}
	})
	withFreeBytes(t, func(string) (int64, error) { return 1 << 40, nil })
	return &mlxInstall{d: d, logDir: logDir, pack: pack}
}

func (m *mlxInstall) waitDone(t *testing.T) {
	t.Helper()
	testutil.WaitFor(t, 20*time.Second, func() bool { return m.d.notesInstalling() == 0 }, "the install to end")
}

func (m *mlxInstall) argv(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(m.logDir, "argv"))
	if err != nil {
		t.Fatalf("the fetch script was not run: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func (m *mlxInstall) placePack(t *testing.T) {
	t.Helper()
	py := filepath.Join(m.pack, "python", "bin", "python3")
	if err := os.MkdirAll(filepath.Dir(py), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(py, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// (1) A model directory is installed only when every file of its manifest is there with its exact size; until then the
// resolution says model_missing.
// Mutation: notesInstalledEntry, accept a directory that holds config.json (the interim rule) -> RED.
func TestNotesInstalledEntryNeedsTheWholeManifest(t *testing.T) {
	m := startMLXInstall(t, nil)
	m.placePack(t)
	d := m.d
	row := &mlxTestRows()[0]
	dir := row.Path(d.Cfg.ModelsDir())
	mlxModelDir(t, dir, "qwen3_5")
	if !notesInstalledEntry(d.Cfg.ModelsDir(), row) {
		t.Fatal("a directory with every manifest file at its exact size is not installed")
	}
	if code, reason := d.notesBlock(); code != "" {
		t.Fatalf("a complete model is blocked: %s %s", code, reason)
	}
	for name, damage := range map[string]func(){
		"a file is missing": func() { _ = os.Remove(filepath.Join(dir, "model.safetensors")) },
		"a file has the wrong size": func() {
			_ = os.WriteFile(filepath.Join(dir, "model.safetensors"), make([]byte, mlxWeightsSize-1), 0o600)
		},
	} {
		mlxModelDir(t, dir, "qwen3_5")
		damage()
		if notesInstalledEntry(d.Cfg.ModelsDir(), row) {
			t.Fatalf("%s: a partial directory counts as installed", name)
		}
		if code, _ := d.notesBlock(); code != config.NotesReasonModelMissing {
			t.Fatalf("%s: NotesBlock = %q, want model_missing", name, code)
		}
	}
}

// (3) The pack comes first and is chosen by the host's macOS minor: 26.2 gets macos26, 26.1 gets macos15. The model
// fetch runs after the pack is unpacked.
// Mutation: installNotesPack/choice, pick by the major version alone -> the 26.1 row goes RED; fetch the model before
// the pack -> pack-at-fetch is "absent".
func TestNotesInstallFetchesThePackFirstByTheMinorFloor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		minor      int
		wantAsset  string
		wantPython string
	}{
		{"macOS 26.2", 2, "/notes-mlx-macos26.tar.gz", "macos26"},
		{"macOS 26.1", 1, "/notes-mlx-macos15.tar.gz", "macos15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			packs := startPackServer(t, nil)
			m := startMLXInstall(t, func(c *config.Config) { c.HostMacOSMinor = tc.minor })
			if err := m.d.InstallNotesModel(""); err != nil {
				t.Fatal(err)
			}
			m.waitDone(t)
			if got := packs.hits(); !slices.Equal(got, []string{tc.wantAsset}) {
				t.Fatalf("pack requests = %v, want only %s", got, tc.wantAsset)
			}
			py, err := os.ReadFile(filepath.Join(m.pack, "python", "bin", "python3"))
			if err != nil || string(py) != tc.wantPython {
				t.Fatalf("unpacked interpreter = %q (%v), want the %s pack's", py, err, tc.wantPython)
			}
			if raw, _ := os.ReadFile(filepath.Join(m.logDir, "pack-at-fetch")); strings.TrimSpace(string(raw)) != "present" {
				t.Fatalf("the model fetch ran with the pack %q: the pack must come first", raw)
			}
			if running, _, _ := m.d.notes.state(); running {
				t.Fatal("the install is still running")
			}
		})
	}
}

// (3b) A pack whose sha256 does not match its pin is refused with the checksum code, leaves no pack directory (nor its
// staging directory), and the model is never fetched.
// Mutation: installNotesPack, skip the sha comparison -> RED (the tampered pack is unpacked).
func TestNotesInstallPackChecksumMismatchLeavesNoPack(t *testing.T) {
	startPackServer(t, map[string]bool{"macos26": true})
	m := startMLXInstall(t, nil)
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatal(err)
	}
	m.waitDone(t)
	st := m.d.notesStatus()
	if st.InstallCode != "checksum" {
		t.Fatalf("install_error_code = %q (%s), want checksum", st.InstallCode, st.InstallErr)
	}
	for _, p := range []string{m.pack, m.pack + ".part"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists after a checksum failure", p)
		}
	}
	if _, err := os.Stat(filepath.Join(m.logDir, "argv")); err == nil {
		t.Fatal("the model was fetched although its pack failed")
	}
}

// (4) The disk check covers the model, the pack's archive and its unpacked tree (both are on disk at the peak) and the
// 2 GB margin, on one volume.
// Mutation: checkMLXInstallDisk, leave the unpacked size or the pack out of the need -> RED.
func TestNotesInstallDiskCheckCoversModelAndPack(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := startMLXInstall(t, nil)
	row := mlxTestRows()[0]
	need := row.TotalBytes() + packBytes + packUnpackedFactor*packBytes + notesDiskMargin
	withFreeBytes(t, func(string) (int64, error) { return need - 1, nil })
	err := m.d.InstallNotesModel("")
	if err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("with one byte less than model+pack+unpacked+2GB free: %v, want the disk refusal", err)
	}
	withFreeBytes(t, func(string) (int64, error) { return need, nil })
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("with exactly model+pack+unpacked+2GB free: %v", err)
	}
	m.waitDone(t)
}

// (4b) Reusable partial downloads are credited against their own artifact only: a resumable archive partial and a
// verified staged model file shrink the need; nothing else does.
// Mutation: notesPackRemaining/notesModelRemaining, no credit -> RED; credit another artifact's bytes -> RED.
func TestNotesInstallDiskCheckCreditsReusablePartials(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := startMLXInstall(t, nil)
	row := mlxTestRows()[0]
	half := packs.blobs["macos26"][:packBytes/2]
	if err := os.MkdirAll(filepath.Dir(m.pack), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.pack+".tar.gz.part", half, 0o600); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(row.Path(m.d.Cfg.ModelsDir())+".part", "model.safetensors")
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, make([]byte, mlxWeightsSize), 0o600); err != nil { // verified: the manifest's size
		t.Fatal(err)
	}
	// A staged file of the wrong size is not a verified one: no credit.
	if err := os.WriteFile(staged+".x", make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	need := (row.TotalBytes() - mlxWeightsSize) + (packBytes - int64(len(half))) + packUnpackedFactor*packBytes + notesDiskMargin
	withFreeBytes(t, func(string) (int64, error) { return need - 1, nil })
	if err := m.d.InstallNotesModel(""); err == nil {
		t.Fatalf("one byte under the credited need was accepted")
	}
	withFreeBytes(t, func(string) (int64, error) { return need, nil })
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("exactly the credited need was refused: %v", err)
	}
	m.waitDone(t)
}

// (4c) The model and the pack are checked on their own volumes, each with its margin, when they are not on one.
// Mutation: checkMLXInstallDisk, check the model volume only -> the pack-volume row goes RED.
func TestNotesInstallDiskCheckIsPerVolume(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := startMLXInstall(t, nil)
	old := notesSameVolume
	notesSameVolume = func(string, string) bool { return false }
	t.Cleanup(func() { notesSameVolume = old })
	row := mlxTestRows()[0]
	modelNeed := row.TotalBytes() + notesDiskMargin
	packNeed := packBytes + packUnpackedFactor*packBytes + notesDiskMargin
	home := m.d.Cfg.Home
	free := func(model, pack int64) {
		withFreeBytes(t, func(dir string) (int64, error) {
			if strings.HasPrefix(dir, home) {
				return model, nil
			}
			return pack, nil
		})
	}
	free(modelNeed-1, packNeed*2)
	if err := m.d.InstallNotesModel(""); err == nil {
		t.Fatal("a model volume one byte short was accepted")
	}
	free(modelNeed*2, packNeed-1)
	if err := m.d.InstallNotesModel(""); err == nil {
		t.Fatal("a pack volume one byte short was accepted")
	}
	free(modelNeed, packNeed)
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("each volume with exactly its need was refused: %v", err)
	}
	m.waitDone(t)
}

// (5) The fetch argv is the catalog manifest: the directory name, the pinned URL and one name:sha256:bytes per file, in
// catalog order — typed here, not computed by the code under test.
// Mutation: the argv builder, drop a file or use another order -> RED.
func TestNotesInstallFetchArgvIsTheCatalogManifest(t *testing.T) {
	m := startMLXInstall(t, nil)
	m.placePack(t)
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatal(err)
	}
	m.waitDone(t)
	want := []string{
		"--notes-dir", "mlx-a-dir",
		"https://huggingface.co/example/mlx-a-dir/resolve/0123456789abcdef0123456789abcdef01234567",
		"model.safetensors:" + strings.Repeat("a", 64) + ":64",
		"config.json:" + strings.Repeat("b", 64) + ":24",
		"--install-marker", ".ox-say-install", // typed, not read from notesInstallMarker: the contract with the script
		m.d.Cfg.ModelsDir(),
	}
	if got := m.argv(t); !slices.Equal(got, want) {
		t.Fatalf("fetch argv\n got %q\nwant %q", got, want)
	}
}

// (7) A legacy GGUF that stands in for the MLX default does not make the MLX default "already installed": the install
// targets the MLX row and fetches it as a directory.
// Mutation: InstallNotesModel, refuse when res.Installed whatever the fallback -> RED.
func TestNotesInstallMovesALegacyGGUFInstallToTheMLXDefault(t *testing.T) {
	m := startMLXInstall(t, nil)
	m.placePack(t)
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
	res := m.d.notesResolve()
	if res.ID != "gguf-std" || res.Fallback != config.NotesFallbackLegacyEngine || !res.Installed {
		t.Fatalf("setup: resolution = %s fallback %q installed %v, want the installed legacy GGUF", res.ID, res.Fallback, res.Installed)
	}
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("the MLX default was refused as already installed: %v", err)
	}
	m.waitDone(t)
	if got := m.argv(t); len(got) < 2 || got[0] != "--notes-dir" || got[1] != "mlx-a-dir" {
		t.Fatalf("fetch argv %q, want the MLX default fetched as a directory", got)
	}
}

// tieredMLXInstallScript records every run in <logDir>/runs and its last argv in <logDir>/argv, then completes the
// model directory named by --notes-dir with the weights size the catalog manifest handed to the fetch script.
func tieredMLXInstallScript(logDir string) string {
	return "#!/bin/sh\n" +
		"echo run >> '" + logDir + "/runs'\n" +
		"printf '%s\\n' \"$@\" > '" + logDir + "/argv'\n" +
		"dir=\"$2\"\n" +
		"wbytes=\n" +
		"for spec in \"$@\"; do case \"$spec\" in model.safetensors:*:*) wbytes=${spec##*:} ;; esac; done\n" +
		"for a in \"$@\"; do dest=$a; done\n" +
		"mkdir -p \"$dest/$dir\"\n" +
		"head -c \"$wbytes\" /dev/zero > \"$dest/$dir/model.safetensors\"\n" +
		"printf '%s' '{\"model_type\":\"qwen3_5\"}' > \"$dest/$dir/config.json\"\n"
}

func (m *mlxInstall) fetchRuns(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(m.logDir, "runs"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return 0
	}
	return len(strings.Split(text, "\n"))
}

// startTieredDiskFallbackInstall is the post-install state of #722: the tiered MLX standard row did not fit the disk,
// so the automatic install fetched the compact row instead. The compact row is complete and serving.
func startTieredDiskFallbackInstall(t *testing.T) *mlxInstall {
	t.Helper()
	m := startMLXInstall(t, nil)
	m.placePack(t)
	// The two test rows otherwise share one memory floor and one tiny size. Make them the shape of the real tiers: the
	// standard row is the 32 GB row and is larger than the compact one, but still small enough for the fake fetch to write.
	config.NotesCatalog[0].MinMemoryGB = 32
	config.NotesCatalog[0].Files[0].Bytes = 1 << 20
	if err := os.WriteFile(filepath.Join(m.d.Cfg.Home, fetchModelsScript), []byte(tieredMLXInstallScript(m.logDir)), 0o755); err != nil {
		t.Fatal(err)
	}
	standardNeed := config.NotesCatalog[0].TotalBytes() + notesDiskMargin
	compactNeed := config.NotesCatalog[1].TotalBytes() + notesDiskMargin
	if compactNeed >= standardNeed {
		t.Fatalf("test arithmetic: compact need %d must be under standard need %d", compactNeed, standardNeed)
	}
	withFreeBytes(t, func(string) (int64, error) { return compactNeed, nil })
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("the initial compact install: %v", err)
	}
	m.waitDone(t)
	if got := m.fetchRuns(t); got != 1 {
		t.Fatalf("setup: the fetch ran %d times, want once", got)
	}
	if got := m.argv(t); len(got) < 2 || got[0] != "--notes-dir" || got[1] != "mlx-b-dir" {
		t.Fatalf("setup: fetch argv %q, want the compact row on the disk fallback", got)
	}
	if res := m.d.notesResolve(); res.ID != "mlx-b" || !res.Installed || res.Source != config.NotesSourceAutomatic {
		t.Fatalf("setup: resolution = %s installed %v source %q, want the installed automatic compact row", res.ID, res.Installed, res.Source)
	}
	return m
}

func plentyOfBytes(string) (int64, error) { return 1 << 40, nil }

// (#722-1) Once the disk has room again, an id-less install of an automatic resolution serving the compact disk
// fallback retries the preferred MLX tier. The compact row remains the resolution until the preferred row is complete;
// then the resolver's standard-before-compact order serves the preferred row.
// Mutation: internal/daemon/meetings.go InstallNotesModel, keep the res.Installed refusal ahead of the automatic-tier
// climb -> RED (the second install answers "already installed").
func TestNotesInstallClimbsFromTheDiskFallbackToThePreferredMLXRow(t *testing.T) {
	m := startTieredDiskFallbackInstall(t)
	withFreeBytes(t, plentyOfBytes)
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("the preferred-row install was refused: %v", err)
	}
	m.waitDone(t)
	if got := m.fetchRuns(t); got != 2 {
		t.Fatalf("the fetch ran %d times, want the initial fallback plus the preferred row", got)
	}
	if got := m.argv(t); len(got) < 2 || got[0] != "--notes-dir" || got[1] != "mlx-a-dir" {
		t.Fatalf("fetch argv %q, want the preferred MLX row", got)
	}
	if res := m.d.notesResolve(); res.ID != "mlx-a" || !res.Installed {
		t.Fatalf("after the download resolution = %s installed %v, want the complete preferred row", res.ID, res.Installed)
	}
}

// The compact MLX row is installed, its pack is missing, the preferred row is missing: the pack-only repair wins over
// the tier climb — no model fetch, the target is the installed compact row, and the status offer sizes the pack.
// Mutation: meetings.go notesAutomaticUpgradeTarget, delete the missing-pack return -> the install targets the preferred row -> RED.
func TestNotesPackRepairWinsOverTheTierClimb(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := startTieredDiskFallbackInstall(t)
	// A model restored without its pack: the pack directory is gone (a broken pack in place is a different case, #741).
	if err := os.RemoveAll(m.pack); err != nil {
		t.Fatal(err)
	}
	withFreeBytes(t, plentyOfBytes)
	if st := m.d.notesStatus(); st.InstallBytes != packBytes {
		t.Fatalf("the offer is %d bytes, want the pack's %d", st.InstallBytes, packBytes)
	}
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("the pack-only repair was refused: %v", err)
	}
	m.waitDone(t)
	if got := m.fetchRuns(t); got != 1 {
		t.Fatalf("the fetch ran %d times, want only the initial compact-row install", got)
	}
	if got := packs.hits(); !slices.Equal(got, []string{"/notes-mlx-macos26.tar.gz"}) {
		t.Fatalf("pack requests = %v, want only the pack fetched", got)
	}
	if _, err := os.Stat(filepath.Join(m.logDir, "argv")); err != nil {
		t.Fatalf("the model fetch ran for an installed compact row: %v", err)
	}
	if res := m.d.notesResolve(); res.ID != "mlx-b" || !res.Installed {
		t.Fatalf("resolution = %s installed %v, want the compact row still serving", res.ID, res.Installed)
	}
	// The repair itself completed: the pack's interpreter is back, not just requested.
	if !notesPackInstalled(m.d.Cfg) {
		t.Fatalf("the pack was not restored at %s (install error: %v)", m.d.Cfg.NotesMLXPython(), m.d.notesStatus().InstallErr)
	}
}

// The status offer names the same preferred row the id-less install will download; the app holds no catalog and cannot
// size it otherwise.
// Mutation: internal/daemon/meetings.go notesOfferBytes, leave the automatic-tier climb out of the offer -> RED.
func TestNotesStatusOffersTheAutomaticTierClimb(t *testing.T) {
	m := startTieredDiskFallbackInstall(t)
	if got, want := m.d.notesStatus().InstallBytes, config.NotesCatalog[0].TotalBytes(); got != want {
		t.Fatalf("the upgrade offer is %d bytes, want the preferred row's %d", got, want)
	}
}

// (#722-2) When the preferred row still cannot fit, the answer is the disk failure and the installed compact row is
// neither downloaded nor replaced.
// Mutation: internal/daemon/meetings.go InstallNotesModel's disk-fallback branch, take the installed compact row as the
// fallback target -> RED (the fetch runs a second time instead of the disk refusal).
func TestNotesInstallReportsTheDiskAndLeavesTheDiskFallbackAlone(t *testing.T) {
	m := startTieredDiskFallbackInstall(t)
	err := m.d.InstallNotesModel("")
	if err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("err = %v, want the preferred row's disk refusal", err)
	}
	if got := m.fetchRuns(t); got != 1 {
		t.Fatalf("the fetch ran %d times: the installed compact row was downloaded again", got)
	}
	if res := m.d.notesResolve(); res.ID != "mlx-b" || !res.Installed {
		t.Fatalf("after the refusal resolution = %s installed %v, want the compact row still serving", res.ID, res.Installed)
	}
}

// (#722-4) An explicit id is not the automatic climb: naming the installed compact row reports that row as installed,
// and naming the preferred row downloads exactly that row.
// Mutation: internal/daemon/meetings.go InstallNotesModel, apply the automatic-tier climb when id != "" -> RED (the
// compact-id row is overridden by the preferred row).
func TestNotesInstallWithAnExplicitIDIsNotTheAutomaticClimb(t *testing.T) {
	t.Run("the installed compact id reports already installed", func(t *testing.T) {
		m := startTieredDiskFallbackInstall(t)
		withFreeBytes(t, plentyOfBytes)
		err := m.d.InstallNotesModel("mlx-b")
		if err == nil || !strings.Contains(err.Error(), "already installed") {
			t.Fatalf("err = %v, want the explicit compact row's already-installed answer", err)
		}
		if got := m.fetchRuns(t); got != 1 {
			t.Fatalf("the fetch ran %d times, want no automatic climb for an explicit compact id", got)
		}
	})
	t.Run("the preferred id downloads exactly that row", func(t *testing.T) {
		m := startTieredDiskFallbackInstall(t)
		withFreeBytes(t, plentyOfBytes)
		if err := m.d.InstallNotesModel("mlx-a"); err != nil {
			t.Fatalf("the explicit preferred-row install: %v", err)
		}
		m.waitDone(t)
		if got := m.argv(t); len(got) < 2 || got[0] != "--notes-dir" || got[1] != "mlx-a-dir" {
			t.Fatalf("fetch argv %q, want exactly the explicit preferred row", got)
		}
	})
}

// (#701-4) An MLX target never reaches the single-file --notes fetch, whichever way the target was chosen: an id, an
// environment pin, the automatic default, or the disk fallback.
// Mutation: InstallNotesModel, run the legacy --notes command for every target -> RED on each row.
func TestNotesInstallNeverSendsAnMLXModelToTheSingleFileFetch(t *testing.T) {
	for name, tc := range map[string]struct {
		id     string
		edit   func(*config.Config)
		free   func() int64
		target string
	}{
		"an explicit id":     {id: "mlx-a", target: "mlx-a-dir"},
		"the automatic pick": {target: "mlx-a-dir"},
		"an environment pin": {edit: func(c *config.Config) {
			c.NotesModel, c.NotesModelEnv = filepath.Join(c.Home, "models", "mlx-b-dir"), true
		}, target: "mlx-b-dir"},
		"the disk fallback": {free: func() int64 { return 2<<30 + 100 }, target: "mlx-b-dir"},
	} {
		t.Run(name, func(t *testing.T) {
			m := startMLXInstall(t, tc.edit)
			m.placePack(t)
			if tc.free != nil {
				// The standard row is too big for the disk, the compact one fits: the install drops to it.
				config.NotesCatalog[0].Files[0].Bytes = 10 << 30
				withFreeBytes(t, func(string) (int64, error) { return tc.free(), nil })
			}
			if err := m.d.InstallNotesModel(tc.id); err != nil {
				t.Fatal(err)
			}
			m.waitDone(t)
			got := m.argv(t)
			if got[0] != "--notes-dir" || got[1] != tc.target {
				t.Fatalf("fetch argv %q, want --notes-dir %s", got, tc.target)
			}
			if slices.Contains(got, "--notes") {
				t.Fatalf("an MLX model reached the single-file fetch: %q", got)
			}
		})
	}
}

// (re-review 5) The progress of a pack-then-model install is one number over both steps: the finished pack's bytes plus
// the model's staging directory over their sum.
// Mutation: progress from the .part file of the model alone (the old stat) -> RED.
func TestNotesInstallProgressSpansThePackAndTheModel(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	logDir := t.TempDir()
	m := startMLXInstall(t, nil)
	// A script that stages 40 bytes of the model and waits.
	script := "#!/bin/sh\nfor a in \"$@\"; do dest=$a; done\nmkdir -p \"$dest/mlx-a-dir.part\"\nhead -c 40 /dev/zero > \"$dest/mlx-a-dir.part/model.safetensors.part\"\necho staged > '" + logDir + "/staged'\nsleep 30\n"
	if err := os.WriteFile(filepath.Join(m.d.Cfg.Home, fetchModelsScript), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatal(err)
	}
	testutil.WaitFor(t, 20*time.Second, func() bool { _, err := os.Stat(filepath.Join(logDir, "staged")); return err == nil }, "the model fetch to stage its bytes")
	total := packBytes + mlxTestRows()[0].TotalBytes()
	want := int(min(99, (packBytes+40)*100/total))
	if got := m.d.notesStatus().ProgressPct; got != want {
		t.Fatalf("progress = %d%%, want %d%% ((pack %d + 40) / (pack + model %d))", got, want, packBytes, total)
	}
}

// (6) The uncensored probe HEADs the manifest's first file, and an installed copy is never probed or marked gone.
func TestNotesUpstreamProbeUsesTheFirstManifestFile(t *testing.T) {
	withMLXCatalog(t)
	row := config.NotesModelEntry{
		ID: "mlx-unc", Kind: config.NotesKindUncensored, Name: "unc", Engine: config.NotesEngineMLX, Dir: "unc-dir",
		Files: []config.NotesFile{{Name: "first.safetensors", Bytes: 1}, {Name: "config.json", Bytes: 1}},
		URL:   "https://huggingface.co/example/unc/resolve/0123456789abcdef0123456789abcdef01234567",
	}
	var mu sync.Mutex
	var urls []string
	old := upstreamHEAD
	upstreamHEAD = func(_ context.Context, url string) (int, error) {
		mu.Lock()
		urls = append(urls, url)
		mu.Unlock()
		return http.StatusNotFound, nil
	}
	t.Cleanup(func() { upstreamHEAD = old })
	d := installFixtureConfig(t, "#!/bin/sh\n", nil)
	if got := d.notesUpstream(&row, true); got != "" {
		t.Fatalf("an installed copy reports upstream %q", got)
	}
	_ = d.notesUpstream(&row, false)
	testutil.WaitFor(t, 5*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(urls) > 0 }, "the upstream probe")
	mu.Lock()
	defer mu.Unlock()
	if want := row.URL + "/first.safetensors"; len(urls) != 1 || urls[0] != want {
		t.Fatalf("probed %v, want exactly %s", urls, want)
	}
}

// (#701-6) Custom-folder admission is not weaker than the install: a folder that is a catalog model must match its
// manifest, a dangling index link is an unusable index, and an index that lists no files validates nothing.
// Mutation: inspectMLXFolder, drop the manifest check / treat a dangling link as absent / skip an empty weight_map -> RED.
func TestNotesMLXFolderAdmissionIsNoWeakerThanTheInstall(t *testing.T) {
	// Serial: swaps config.NotesCatalog, a parallel test would race every reader of it.
	withMLXCatalog(t)
	root := t.TempDir()
	// A folder that is the catalog's own model (its directory name is the entry's) must match the manifest.
	catalog := filepath.Join(root, "x", "mlx-a-dir")
	mlxModelDir(t, catalog, "qwen3_5")
	if _, why := inspectMLXFolder(catalog); why != "" {
		t.Fatalf("a complete catalog model was refused: %s", why)
	}
	if err := os.WriteFile(filepath.Join(catalog, "model.safetensors"), make([]byte, mlxWeightsSize+5), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, why := inspectMLXFolder(catalog); why == "" {
		t.Fatal("a catalog model whose weights differ from the manifest was admitted")
	}
	for name, setup := range map[string]func(dir string){
		"a dangling index link": func(dir string) {
			if err := os.Symlink(filepath.Join(dir, "gone.json"), filepath.Join(dir, "model.safetensors.index.json")); err != nil {
				t.Fatal(err)
			}
		},
		"an empty weight_map": func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, "model.safetensors.index.json"), []byte(`{"weight_map":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"an index with no weight_map": func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, "model.safetensors.index.json"), []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		dir := filepath.Join(root, strings.ReplaceAll(name, " ", "-"))
		mlxModelDir(t, dir, "qwen3_5")
		setup(dir)
		if _, why := inspectMLXFolder(dir); why == "" {
			t.Fatalf("%s: the folder was admitted with its shard validation skipped", name)
		}
	}
}

// (#701-7) The FIFO fixture must really be a FIFO: its setup errors fail the test instead of letting it pass without
// exercising the swap.
func TestMLXFixtureFIFOIsCreated(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !mkfifoOver(t, path) {
		return
	}
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("mkfifoOver left %v (%v), want a named pipe", st, err)
	}
}

// mkfifoOver replaces the file at path with a FIFO and says whether it did. It may run off the test goroutine (a seam
// hook), so a failure is reported with t.Errorf, never swallowed.
func mkfifoOver(t *testing.T, path string) bool {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Errorf("the FIFO fixture could not remove %s: %v", filepath.Base(path), err)
		return false
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Errorf("the FIFO fixture could not create the FIFO: %v", err)
		return false
	}
	return true
}

// The pack's final directory appears only by rename: when the unpacking is done and the daemon is about to rename, the
// pack is complete in its staging directory and nothing exists at the final path; afterwards the pack is there and the
// staging directory and tarball are gone.
// Mutation: installNotesPack, unpack straight into the final path -> RED (the final path exists before the rename).
func TestNotesPackAppearsOnlyByRename(t *testing.T) {
	startPackServer(t, nil)
	m := startMLXInstall(t, nil)
	var finalAtRename, stagedAtRename bool
	notesPackBeforeRename = func(staging string) {
		_, ferr := os.Stat(m.pack)
		finalAtRename = ferr == nil
		_, serr := os.Stat(filepath.Join(staging, "python", "bin", "python3"))
		stagedAtRename = serr == nil
	}
	t.Cleanup(func() { notesPackBeforeRename = nil })
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatal(err)
	}
	m.waitDone(t)
	if finalAtRename || !stagedAtRename {
		t.Fatalf("at the rename: final path exists %v, staging holds the pack %v; want false and true", finalAtRename, stagedAtRename)
	}
	if _, err := os.Stat(filepath.Join(m.pack, "python", "bin", "python3")); err != nil {
		t.Fatalf("no pack after the install: %v", err)
	}
	for _, p := range []string{m.pack + ".part", m.pack + ".tar.gz.part"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("leftover %s after a complete install", p)
		}
	}
}

// An interrupted pack download resumes: the next install asks for the rest with a Range request and completes.
// Mutation: downloadNotesPack, never send Range -> RED.
func TestNotesPackDownloadResumes(t *testing.T) {
	packs := startPackServer(t, nil)
	m := startMLXInstall(t, nil)
	blob := packs.blobs["macos26"]
	if err := os.MkdirAll(filepath.Dir(m.pack), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.pack+".tar.gz.part", blob[:len(blob)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatal(err)
	}
	m.waitDone(t)
	wantRange := "bytes=" + strconv.Itoa(len(blob)/2) + "-"
	if got := packs.ranges; len(got) != 1 || got[0] != wantRange {
		t.Fatalf("pack requests carried ranges %q, want one %q", got, wantRange)
	}
	if _, err := os.Stat(filepath.Join(m.pack, "python", "bin", "python3")); err != nil {
		t.Fatalf("the resumed pack was not installed: %v", err)
	}
}

// A pack that names a path outside itself, or links out, is refused whole and writes nothing outside.
// Mutation: extractNotesPack, drop the path/link containment checks -> RED.
func TestNotesPackExtractionStaysInsideItsDirectory(t *testing.T) {
	t.Parallel()
	build := func(h *tar.Header, body string) *bytes.Reader {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		h.Size = int64(len(body))
		if h.Typeflag == tar.TypeSymlink {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = tw.Write([]byte(body))
		}
		_ = tw.Close()
		_ = gz.Close()
		return bytes.NewReader(buf.Bytes())
	}
	for name, h := range map[string]*tar.Header{
		"a parent path":          {Name: "../escaped", Typeflag: tar.TypeReg, Mode: 0o644},
		"an absolute path":       {Name: "/tmp/escaped-by-pack", Typeflag: tar.TypeReg, Mode: 0o644},
		"a link out of the pack": {Name: "bin/out", Linkname: "../../outside", Typeflag: tar.TypeSymlink},
		"a hard link":            {Name: "bin/hard", Linkname: "bin/omlx", Typeflag: tar.TypeLink},
	} {
		root := t.TempDir()
		dest := filepath.Join(root, "pack")
		if err := extractNotesPack(context.Background(), build(h, "evil"), dest); err == nil {
			t.Fatalf("%s: the pack was accepted", name)
		}
		if _, err := os.Lstat(filepath.Join(root, "escaped")); err == nil {
			t.Fatalf("%s: a file was written outside the pack", name)
		}
	}
}

// An MLX model on a Mac that no pack fits is refused before any disk or network is spent, with no engine pack to fetch
// and none installed.
// Mutation: notesPackToFetch, treat "no pack fits" as "nothing to fetch" -> RED (the model is fetched for an engine
// that cannot run).
func TestNotesInstallRefusesAnMLXModelWhenNoPackFitsThisMac(t *testing.T) {
	m := startMLXInstall(t, nil)
	old := config.NotesMLXPacks
	config.NotesMLXPacks = nil
	t.Cleanup(func() { config.NotesMLXPacks = old })
	err := m.d.InstallNotesModel("mlx-a")
	if err == nil || !errors.Is(err, ErrNotesInstall) || !strings.Contains(err.Error(), "no notes engine") {
		t.Fatalf("InstallNotesModel = %v, want a refusal that no engine pack fits this Mac", err)
	}
	if _, serr := os.Stat(filepath.Join(m.logDir, "argv")); serr == nil {
		t.Fatal("the model was fetched although no engine can run it")
	}
}

// ---- review round 1 ----

// (1) A complete MLX model whose engine pack is missing runs a pack-only install — for an explicit id and for the
// automatic route alike — and never answers "already installed"; the model fetch does not run.
// Mutation: InstallNotesModel/planNotesInstall, refuse whenever the model is installed -> RED.
func TestNotesInstallFetchesOnlyThePackForACompleteModel(t *testing.T) {
	for name, id := range map[string]string{"an explicit id": "mlx-a", "the automatic route": ""} {
		t.Run(name, func(t *testing.T) {
			packs := startPackServer(t, nil)
			m := startMLXInstall(t, nil)
			mlxModelDir(t, mlxTestRows()[0].Path(m.d.Cfg.ModelsDir()), "qwen3_5")
			if err := m.d.InstallNotesModel(id); err != nil {
				t.Fatalf("a complete model with no pack was refused: %v", err)
			}
			m.waitDone(t)
			if got := packs.hits(); !slices.Equal(got, []string{"/notes-mlx-macos26.tar.gz"}) {
				t.Fatalf("pack requests = %v, want the pack fetched", got)
			}
			if _, err := os.Stat(filepath.Join(m.logDir, "argv")); err == nil {
				t.Fatal("the model fetch ran for a model that is already complete")
			}
			if _, err := os.Stat(filepath.Join(m.pack, "python", "bin", "python3")); err != nil {
				t.Fatalf("no pack after a pack-only install: %v", err)
			}
			if err := m.d.InstallNotesModel(id); err == nil || !strings.Contains(err.Error(), "already installed") {
				t.Fatalf("with model and pack both there: %v, want already installed", err)
			}
		})
	}
}

// (3) Hashing and extraction end on a cancelled context, and a cancelled install never publishes: the unpacked staging
// directory goes, the archive stays for the next try.
// Mutation: verifyNotesPack/extractNotesPack, ignore ctx -> the unit rows RED; installNotesPack, no check before the
// publication -> the install row RED.
func TestNotesPackWorkStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	big := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(big, make([]byte, 8<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(big)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := verifyNotesPack(ctx, f, config.NotesMLXPack{Bytes: 8 << 20, SHA256: strings.Repeat("0", 64)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("verify on a cancelled context = %v, want context.Canceled", err)
	}
	if err := extractNotesPack(ctx, bytes.NewReader(packTarGz(t, "x")), filepath.Join(t.TempDir(), "p")); !errors.Is(err, context.Canceled) {
		t.Fatalf("extract on a cancelled context = %v, want context.Canceled", err)
	}
	// An install cancelled after the unpacking, right before the rename.
	startPackServer(t, nil)
	m := startMLXInstall(t, nil)
	ictx, icancel := context.WithCancel(context.Background())
	notesPackBeforeRename = func(string) { icancel() }
	t.Cleanup(func() { notesPackBeforeRename = nil })
	err = m.d.installNotesPack(ictx, config.NotesMLXPacks[1])
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled install = %v, want context.Canceled", err)
	}
	for _, p := range []string{m.pack, m.pack + ".part"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s exists after a cancelled install", p)
		}
	}
	if st, err := os.Stat(m.pack + ".tar.gz.part"); err != nil || st.Size() != config.NotesMLXPacks[1].Bytes {
		t.Fatalf("the resumable archive was not kept: %v", err)
	}
}

// (4) A 206 must answer the range asked for; otherwise the partial is discarded and the file fetched whole. An
// oversized body stops at the pinned size with an error.
// Mutation: downloadNotesPack, append whatever a 206 sends -> the range row RED (checksum failure); write past the
// pin -> the oversize row RED.
func TestNotesPackDownloadValidatesTheRangeAndCapsTheBody(t *testing.T) {
	t.Run("a 206 that starts elsewhere", func(t *testing.T) {
		packs := startPackServer(t, nil)
		packs.badRange = true
		m := startMLXInstall(t, nil)
		blob := packs.blobs["macos26"]
		if err := os.MkdirAll(filepath.Dir(m.pack), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.pack+".tar.gz.part", blob[:len(blob)/2], 0o600); err != nil {
			t.Fatal(err)
		}
		if err := m.d.InstallNotesModel(""); err != nil {
			t.Fatal(err)
		}
		m.waitDone(t)
		if st := m.d.notesStatus(); st.InstallErr != "" {
			t.Fatalf("install failed: %s (%s)", st.InstallErr, st.InstallCode)
		}
		if got := packs.ranges; len(got) != 2 || got[0] == "" || got[1] != "" {
			t.Fatalf("requests carried ranges %q, want a Range then a plain restart", got)
		}
	})
	t.Run("an oversized body", func(t *testing.T) {
		packs := startPackServer(t, nil)
		packs.oversize = true
		m := startMLXInstall(t, nil)
		err := fetchNotesPack(context.Background(), config.NotesMLXPacks[1], m.pack+".tar.gz.part")
		if !errors.Is(err, errNotesPackOversize) {
			t.Fatalf("an oversized body = %v, want errNotesPackOversize", err)
		}
		if st, serr := os.Stat(m.pack + ".tar.gz.part"); serr != nil || st.Size() > config.NotesMLXPacks[1].Bytes {
			t.Fatalf("the oversized body filled the disk past the pin: %v %v", st, serr)
		}
	})
}

// (5) A directory at the final path that the installer did not create is never replaced; one that is ours is swapped by
// rename, restored when that fails, and its old copy removed only after success.
// Mutation: notesPublishDir, os.RemoveAll the existing directory -> the foreign row RED; no restore -> the restore row RED.
func TestNotesPublishDirNeverReplacesAForeignDirectory(t *testing.T) {
	root := t.TempDir()
	mk := func(name string, marker bool, files ...string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(f), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if marker {
			if err := os.WriteFile(filepath.Join(dir, notesInstallMarker), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	// foreign: a user's files, no marker
	foreign := mk("foreign", false, "mine.txt")
	if err := notesPublishDir(context.Background(), foreign, mk("foreign.part", true, "new.txt")); err == nil || !strings.Contains(err.Error(), "not created by ox-say") {
		t.Fatalf("publishing over a foreign directory = %v, want a refusal", err)
	}
	if _, err := os.Stat(filepath.Join(foreign, "mine.txt")); err != nil {
		t.Fatalf("the user's file is gone: %v", err)
	}
	// ours: replaced, old copy gone
	ours := mk("ours", true, "old.txt")
	if err := notesPublishDir(context.Background(), ours, mk("ours.part", true, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ours, "new.txt")); err != nil {
		t.Fatalf("the new directory is not in place: %v", err)
	}
	if _, err := os.Stat(ours + ".old"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the old copy was not removed after success")
	}
	// ours, but the rename in fails: the old one comes back
	again := mk("again", true, "old.txt")
	keep := notesRename
	calls := 0
	notesRename = func(a, b string) error {
		calls++
		if calls == 2 { // the staging directory's rename into place
			return errors.New("injected")
		}
		return keep(a, b)
	}
	t.Cleanup(func() { notesRename = keep })
	if err := notesPublishDir(context.Background(), again, mk("again.part", true, "new.txt")); err == nil {
		t.Fatal("a failed rename was reported as success")
	}
	if _, err := os.Stat(filepath.Join(again, "old.txt")); err != nil {
		t.Fatalf("the old directory was not restored: %v", err)
	}
}

// (6) Extraction goes through a root handle: a link created earlier in the archive cannot carry a later directory or
// file outside the pack, and the verified bytes are the ones unpacked (the archive is not reopened by path).
// Mutation: extractNotesPack, path-based MkdirAll for directories -> the chain row RED; installNotesPack, reopen the
// archive by path -> the swap row RED.
func TestNotesPackExtractionIsRootConfined(t *testing.T) {
	t.Run("a link chain", func(t *testing.T) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, h := range []*tar.Header{
			{Name: "a", Linkname: ".", Typeflag: tar.TypeSymlink},
			{Name: "a/up", Linkname: "..", Typeflag: tar.TypeSymlink}, // inside a link that points at the root: lexically fine
			{Name: "a/up/evildir", Typeflag: tar.TypeDir, Mode: 0o755},
		} {
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
		}
		_ = tw.Close()
		_ = gz.Close()
		parent := t.TempDir()
		if err := extractNotesPack(context.Background(), bytes.NewReader(buf.Bytes()), filepath.Join(parent, "pack")); err == nil {
			t.Fatal("a link chain through the pack was accepted")
		}
		if _, err := os.Lstat(filepath.Join(parent, "evildir")); err == nil {
			t.Fatal("a directory was created outside the pack through a link chain")
		}
	})
	t.Run("the archive is not reopened", func(t *testing.T) {
		packs := startPackServer(t, nil)
		m := startMLXInstall(t, nil)
		evil := packTarGz(t, "evil")
		notesPackAfterVerify = func(archive string) { // a later writer replaces the archive by path
			tmp := archive + ".swap"
			if err := os.WriteFile(tmp, evil, 0o600); err != nil {
				t.Errorf("swap: %v", err)
				return
			}
			if err := os.Rename(tmp, archive); err != nil {
				t.Errorf("swap: %v", err)
			}
		}
		t.Cleanup(func() { notesPackAfterVerify = nil })
		if err := m.d.installNotesPack(context.Background(), config.NotesMLXPacks[1]); err != nil {
			t.Fatal(err)
		}
		py, err := os.ReadFile(filepath.Join(m.pack, "python", "bin", "python3"))
		if err != nil || string(py) != "macos26" {
			t.Fatalf("unpacked interpreter = %q (%v), want the verified archive's %q", py, err, "macos26")
		}
		_ = packs
	})
	t.Run("an interpreter that leaves the pack", func(t *testing.T) {
		staging := t.TempDir()
		outside := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.WriteFile(outside, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(staging, "python", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(staging, "python", "bin", "python3")); err != nil {
			t.Fatal(err)
		}
		if err := notesPackInterpreterInside(staging); err == nil {
			t.Fatal("an interpreter resolving outside the pack was accepted")
		}
	})
}

// ---- follow-ups of the #703 review (#704) ----

// (1) A pack-only repair writes the pack volume alone, so it is that volume's free space that admits it — not the
// model's, which may be an external disk.
// Mutation: checkMLXInstallDisk, check dest for a pack-only install -> RED either way round.
func TestNotesInstallPackOnlyChecksThePackVolume(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := startMLXInstall(t, nil)
	mlxModelDir(t, mlxTestRows()[0].Path(m.d.Cfg.ModelsDir()), "qwen3_5") // complete: nothing to fetch for it
	old := notesSameVolume
	notesSameVolume = func(string, string) bool { return false }
	t.Cleanup(func() { notesSameVolume = old })
	packNeed := packBytes + packUnpackedFactor*packBytes + notesDiskMargin
	home := m.d.Cfg.Home
	free := func(model, pack int64) {
		withFreeBytes(t, func(dir string) (int64, error) {
			if strings.HasPrefix(dir, home) {
				return model, nil
			}
			return pack, nil
		})
	}
	free(0, packNeed-1) // the model volume is full, the pack volume one byte short
	if err := m.d.InstallNotesModel(""); err == nil {
		t.Fatal("a pack volume one byte short was accepted")
	}
	free(0, packNeed) // the model volume is full but the pack goes elsewhere
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("a pack-only install was refused for the model volume's space: %v", err)
	}
	m.waitDone(t)
}

// (2) A cancellation that arrives after the old pack was moved aside puts it back and publishes nothing.
// Mutation: notesPublishDir, no check after the aside move -> RED (the new pack is published after the cancel).
func TestNotesPublishDirRestoresTheOldCopyWhenCancelled(t *testing.T) {
	root := t.TempDir()
	mk := func(name string, files ...string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range append(files, notesInstallMarker) {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	final, staging := mk("pack", "old.txt"), mk("pack.part", "new.txt")
	ctx, cancel := context.WithCancel(context.Background())
	keep := notesRename
	notesRename = func(a, b string) error {
		err := keep(a, b)
		if b == final+".old" {
			cancel() // the user quits right after the old copy was moved aside
		}
		return err
	}
	t.Cleanup(func() { notesRename = keep })
	if err := notesPublishDir(ctx, final, staging); !errors.Is(err, context.Canceled) {
		t.Fatalf("notesPublishDir = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Join(final, "old.txt")); err != nil {
		t.Fatalf("the old pack was not restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(final, "new.txt")); err == nil {
		t.Fatal("the new pack was published after the cancellation")
	}
}

// A cancellation before the rename, when no directory exists at the final path: the staging directory stays where it is.
// Mutation: notesPublishDir, delete the ctx.Err() check in the missing-destination branch -> RED (the pack is published after the cancel).
func TestNotesPublishDirDoesNotPublishAfterCancelWhenFinalIsMissing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mk := func(name string, files ...string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range append(files, notesInstallMarker) {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	staging := mk("pack.part", "new.txt")
	final := filepath.Join(root, "pack")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := notesPublishDir(ctx, final, staging); !errors.Is(err, context.Canceled) {
		t.Fatalf("notesPublishDir = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(final); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("final exists after a cancelled publish: %v", err)
	}
	if _, err := os.Stat(filepath.Join(staging, "new.txt")); err != nil {
		t.Fatalf("the staging directory was not left where it was: %v", err)
	}
}

// (5) One ownership rule, the one fetch-models.sh applies: a real directory that holds the marker as a regular file, or
// is empty. A marker that is a directory or a link, a directory of anybody's files and a link to a directory are not ours.
// Mutation: notesOwnedDir, accept any marker entry (Lstat only) -> the marker-directory and marker-link rows RED.
func TestNotesOwnedDirIsTheScriptsRule(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mkdir := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	withMarker := mkdir("with-marker")
	_ = os.WriteFile(filepath.Join(withMarker, notesInstallMarker), nil, 0o600)
	markerDir := mkdir("marker-dir")
	_ = os.MkdirAll(filepath.Join(markerDir, notesInstallMarker), 0o755)
	markerLink := mkdir("marker-link")
	_ = os.Symlink("/etc/hosts", filepath.Join(markerLink, notesInstallMarker))
	empty := mkdir("empty")
	users := mkdir("users")
	_ = os.WriteFile(filepath.Join(users, "mine.txt"), []byte("x"), 0o600)
	link := filepath.Join(root, "link")
	_ = os.Symlink(withMarker, link)
	for name, want := range map[string]bool{withMarker: true, markerDir: false, markerLink: false, empty: true, users: false, link: false} {
		if got := notesOwnedDir(name); got != want {
			t.Errorf("notesOwnedDir(%s) = %v, want %v", filepath.Base(name), got, want)
		}
	}
}

// (5b) The marker has one definition: the daemon hands its name to the script. A directory the daemon's rule calls ours
// is replaced by the real script run with the daemon's own argument list, and a user's directory is refused — so a
// script that grew a marker name of its own, or a daemon that renamed it, fails here.
// Mutation: notesDirFetchArgs, pass another marker name -> RED (the script sees the daemon's marked directory as foreign).
func TestFetchScriptSharesTheDaemonsOwnershipContract(t *testing.T) {
	t.Parallel()
	script, err := filepath.Abs("../../scripts/fetch-models.sh")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	served := filepath.Join(root, "served")
	bin := filepath.Join(root, "bin")
	for _, d := range []string{served, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{"model.safetensors": "weights-bytes", "config.json": mlxConfigJSON("qwen3_5")}
	entry := config.NotesModelEntry{Dir: "mdl", URL: "https://huggingface.co/example/m/resolve/0123456789abcdef0123456789abcdef01234567"}
	for _, name := range []string{"model.safetensors", "config.json"} {
		if err := os.WriteFile(filepath.Join(served, name), []byte(files[name]), 0o600); err != nil {
			t.Fatal(err)
		}
		entry.Files = append(entry.Files, config.NotesFile{Name: name, Bytes: int64(len(files[name])), SHA256: sha256Hex([]byte(files[name]))})
	}
	curl := "#!/bin/bash\nout=; prev=; url=\nfor a in \"$@\"; do [ \"$prev\" = -o ] && out=$a; prev=$a; url=$a; done\n" +
		"cp '" + served + "/'\"${url##*/}\" \"$out\"\n[ \"$prev\" != -w ] && :\nprintf 200\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(dest string) (string, error) {
		cmd := exec.Command("bash", append([]string{script}, notesDirFetchArgs(&entry, dest)...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "OX_SAY_RETRY_SLEEP_UNIT=0")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// a directory the daemon's own rule calls ours (marker by the Go constant, the manifest's files, stale content)
	ours := filepath.Join(root, "ours")
	if err := os.MkdirAll(filepath.Join(ours, "mdl"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{notesInstallMarker, "config.json"} {
		if err := os.WriteFile(filepath.Join(ours, "mdl", f), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !notesOwnedDir(filepath.Join(ours, "mdl")) {
		t.Fatal("setup: the daemon does not call its own marked directory ours")
	}
	if out, err := run(ours); err != nil {
		t.Fatalf("the script refused a directory the daemon calls ours: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join(ours, "mdl", "config.json")); string(got) != files["config.json"] {
		t.Fatalf("the directory was not replaced: config.json = %q", got)
	}
	// a user's directory: refused by both
	foreign := filepath.Join(root, "foreign")
	if err := os.MkdirAll(filepath.Join(foreign, "mdl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "mdl", "mine.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if notesOwnedDir(filepath.Join(foreign, "mdl")) {
		t.Fatal("setup: the daemon calls a user's directory ours")
	}
	if out, err := run(foreign); err == nil || !strings.Contains(out, "not created by ox-say") {
		t.Fatalf("the script replaced a directory the daemon calls foreign: %v\n%s", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join(foreign, "mdl", "mine.txt")); string(got) != "mine" {
		t.Fatal("the user's file is gone")
	}
}
