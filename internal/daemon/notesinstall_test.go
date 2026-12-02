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
}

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
		{Variant: "macos15", URL: srv.URL + "/notes-mlx-macos15.tar.gz", Bytes: int64(len(p.blobs["macos15"])), SHA256: sha256Hex(p.blobs["macos15"]), MinMacOS: 15},
		{Variant: "macos26", URL: srv.URL + "/notes-mlx-macos26.tar.gz", Bytes: int64(len(p.blobs["macos26"])), SHA256: sha256Hex(p.blobs["macos26"]), MinMacOS: 26, MinMinor: 2},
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

// (4) The disk check covers the model, the pack and the 2 GB margin.
// Mutation: InstallNotesModel, leave the pack out of the disk need -> the model-plus-pack-minus-one row passes -> RED.
func TestNotesInstallDiskCheckCoversModelAndPack(t *testing.T) {
	packs := startPackServer(t, nil)
	packBytes := int64(len(packs.blobs["macos26"]))
	m := startMLXInstall(t, nil)
	row := mlxTestRows()[0]
	need := row.TotalBytes() + packBytes + notesDiskMargin
	withFreeBytes(t, func(string) (int64, error) { return need - 1, nil })
	err := m.d.InstallNotesModel("")
	if err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("with one byte less than model+pack+2GB free: %v, want the disk refusal", err)
	}
	withFreeBytes(t, func(string) (int64, error) { return need, nil })
	if err := m.d.InstallNotesModel(""); err != nil {
		t.Fatalf("with exactly model+pack+2GB free: %v", err)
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
		if err := extractNotesPack(build(h, "evil"), dest); err == nil {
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
