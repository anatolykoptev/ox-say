package daemon

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
	"github.com/anatolykoptev/ox-say/internal/testutil"
)

const reuseRev = "0123456789abcdef0123456789abcdef01234567"

// reuseEntry is a small MLX catalog entry (repo org/model at reuseRev) over the given file contents.
func reuseEntry(files map[string]string, order ...string) config.NotesModelEntry {
	e := config.NotesModelEntry{
		ID: "reuse-test", Kind: config.NotesKindStandard, Name: "reuse", Engine: config.NotesEngineMLX,
		Dir: "model", Revision: reuseRev, URL: "https://huggingface.co/org/model/resolve/" + reuseRev,
	}
	for _, name := range order {
		e.Files = append(e.Files, config.NotesFile{Name: name, Bytes: int64(len(files[name])), SHA256: sha256Hex([]byte(files[name]))})
	}
	return e
}

func reuseWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// reuseDaemon is a daemon with a private HOME (so no real Hugging Face or LM Studio folder is seen) and plenty of room.
func reuseDaemon(t *testing.T) (*Daemon, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HF_HUB_CACHE", "")
	t.Setenv("HF_HOME", "")
	d, _ := meetingFixture(t, nil)
	withFreeBytes(t, func(string) (int64, error) { return 1 << 40, nil })
	return d, home
}

var reuseFiles = map[string]string{"config.json": `{"model_type":"x"}`, "w.safetensors": strings.Repeat("weights-", 64), "tokenizer.json": "{}"}
var reuseOrder = []string{"config.json", "w.safetensors", "tokenizer.json"}

func stagedFile(dest, name string) string { return filepath.Join(dest, "model.part", name) }

// A Hugging Face cache snapshot at the pinned revision is symlinks to blobs: they resolve, verify and are cloned in.
// Mutation: notesSourcesFor, drop the Hugging Face snapshot source -> RED (nothing is reused).
func TestSeedReusesAHuggingFaceCacheSnapshotThroughItsSymlinks(t *testing.T) {
	skipWithoutClone(t)
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	repo := filepath.Join(home, ".cache", "huggingface", "hub", "models--org--model")
	for _, f := range e.Files {
		blob := filepath.Join(repo, "blobs", f.SHA256)
		reuseWrite(t, blob, reuseFiles[f.Name])
		link := filepath.Join(repo, "snapshots", reuseRev, f.Name)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "..", "blobs", f.SHA256), link); err != nil {
			t.Fatal(err)
		}
	}
	dest := t.TempDir()
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	if err != nil || len(seed.Reused) != 3 {
		t.Fatalf("seed %+v err %v, want all three files", seed, err)
	}
	for _, r := range seed.Reused {
		if r.From != "the Hugging Face cache" {
			t.Errorf("%s came from %q", r.Name, r.From)
		}
	}
	for _, f := range e.Files {
		got, err := os.ReadFile(stagedFile(dest, f.Name))
		if err != nil || string(got) != reuseFiles[f.Name] {
			t.Fatalf("%s staged wrongly: %q %v", f.Name, got, err)
		}
		if st, _ := os.Lstat(stagedFile(dest, f.Name)); !st.Mode().IsRegular() {
			t.Fatalf("%s staged as a link, want its own file", f.Name)
		}
	}
}

// A candidate with the manifest's size but other bytes is never used, in any source.
// Mutation: notesOpenVerified, drop the sha256 comparison -> RED.
func TestSeedIgnoresAWrongShaCandidateOfTheRightSize(t *testing.T) {
	skipWithoutClone(t)
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	lm := filepath.Join(home, ".lmstudio", "models", "org", "model")
	reuseWrite(t, filepath.Join(lm, "config.json"), reuseFiles["config.json"])
	reuseWrite(t, filepath.Join(lm, "w.safetensors"), strings.Repeat("WEIGHTS-", 64)) // same size, other bytes
	dest := t.TempDir()
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	if err != nil || len(seed.Reused) != 1 || seed.Reused[0].Name != "config.json" || seed.Reused[0].From != "LM Studio" {
		t.Fatalf("seed %+v err %v, want only config.json from LM Studio", seed, err)
	}
	if _, err := os.Stat(stagedFile(dest, "w.safetensors")); err == nil {
		t.Fatal("the wrong-content file was staged")
	}
}

// The source order is the Hugging Face cache, LM Studio, then the listed directories (setting, then OX_SAY_MODELS_FROM);
// a listed directory holds <dir>/<repo name>/.
// Mutation: notesSourcesFor, append the listed directories as <dir> without the repo name -> RED.
func TestSeedFindsListedDirectoriesAndOXSayModelsFrom(t *testing.T) {
	skipWithoutClone(t)
	d, _ := reuseDaemon(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	listed, fromEnv := t.TempDir(), t.TempDir()
	reuseWrite(t, filepath.Join(listed, "model", "config.json"), reuseFiles["config.json"])
	reuseWrite(t, filepath.Join(fromEnv, "model", "w.safetensors"), reuseFiles["w.safetensors"])
	reuseWrite(t, filepath.Join(fromEnv, "tokenizer.json"), reuseFiles["tokenizer.json"]) // not under <repo name>: not found
	if err := d.Meet.Store.UpdateSettings(func(cur meeting.Settings, _ error) (meeting.Settings, error) {
		cur.NotesModelSources = []string{listed}
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	d.Cfg.NotesModelsFrom = fromEnv
	seed, err := d.seedNotesStaging(context.Background(), &e, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range seed.Reused {
		got[r.Name] = r.From
	}
	if len(got) != 2 || got["config.json"] != filepath.Join(listed, "model") || got["w.safetensors"] != filepath.Join(fromEnv, "model") {
		t.Fatalf("reused %v, want config.json from the listed dir and w.safetensors from OX_SAY_MODELS_FROM", got)
	}
}

// The clone is a real APFS clone: it takes no extra disk and survives the original's deletion.
// Mutation: notesPlaceFile, copy instead of cloning -> RED (the free-space delta is the file's size).
func TestSeedClonesOnAPFSWithoutExtraDisk(t *testing.T) {
	skipWithoutClone(t)
	root := t.TempDir()
	d, home := reuseDaemon(t)
	big := strings.Repeat("0123456789abcdef", 16<<20) // 256 MB of pattern; the free space below is read for real
	e := reuseEntry(map[string]string{"w.safetensors": big}, "w.safetensors")
	src := filepath.Join(home, ".lmstudio", "models", "org", "model", "w.safetensors")
	reuseWrite(t, src, big)
	free := func() int64 {
		var s unix.Statfs_t
		if err := unix.Statfs(root, &s); err != nil {
			t.Fatal(err)
		}
		return int64(s.Bavail) * int64(s.Bsize)
	}
	dest := t.TempDir()
	before := free()
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	after := free()
	if err != nil || len(seed.Reused) != 1 || seed.Reused[0].How != "cloned" {
		t.Fatalf("seed %+v err %v, want one cloned file", seed, err)
	}
	if used := before - after; used > 64<<20 {
		t.Fatalf("the clone took %d MB of disk, want about none for a 256 MB file", used>>20)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(stagedFile(dest, "w.safetensors"))
	if err != nil || st.Size() != int64(len(big)) {
		t.Fatalf("the clone did not survive the original's deletion: %v", err)
	}
}

// noClone makes every clone fail the way a cross-volume one does.
func noClone(t *testing.T) {
	t.Helper()
	old := notesCloneFD
	notesCloneFD = func(_, _ *os.File, _ string) error { return errNotesNoClone }
	t.Cleanup(func() { notesCloneFD = old })
}

// Across volumes there is never a second physical copy: a source directory with the whole verified model is used in place
// (through a link at the usual path, with a sentence that says so); a partial set is downloaded, with the reason.
// Mutations: seedNotesStaging, copy the bytes when the clone fails -> the staged-file asserts RED; drop the whole-model
// check -> the partial test goes RED (it links an incomplete directory).
func TestSeedUsesAWholeModelInPlaceAndNeverCopiesAcrossVolumes(t *testing.T) {
	d, home := reuseDaemon(t)
	noClone(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	lm := filepath.Join(home, ".lmstudio", "models", "org", "model")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(lm, f.Name), reuseFiles[f.Name])
	}
	dest := t.TempDir()
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	if err != nil || seed.InPlace != lm {
		t.Fatalf("seed %+v err %v, want the whole model used in place from %s", seed, err, lm)
	}
	if len(seed.Reused) != 1 || !strings.Contains(seed.Reused[0].String(), "in place") || !strings.Contains(seed.Reused[0].String(), "keep that drive connected") {
		t.Fatalf("the progress sentence = %v", seed.Reused)
	}
	if _, err := os.Stat(filepath.Join(dest, "model.part")); err == nil {
		t.Fatal("a staging directory with a second copy was left")
	}
	if err := d.notesLinkInPlace(&e, dest, seed.InPlace, seed.InPlaceIDs); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dest, "model")
	if st, err := os.Lstat(final); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the model is not a link: %v", err)
	}
	if !notesInstalledEntry(dest, &e) {
		t.Fatal("the model used in place does not read as installed")
	}
	// The drive goes away: the link dangles, and the next install drops its own link and is an ordinary one.
	if err := os.RemoveAll(lm); err != nil {
		t.Fatal(err)
	}
	if notesInstalledEntry(dest, &e) {
		t.Fatal("a dangling link reads as installed")
	}
	d.notesDropOwnInPlaceLink(&e, dest)
	if _, err := os.Lstat(final); err == nil {
		t.Fatal("the dangling link of this daemon was kept")
	}
	// A link that is not ours is never touched.
	other := t.TempDir()
	if err := os.Symlink(filepath.Join(other, "gone"), final); err != nil {
		t.Fatal(err)
	}
	d.notesDropOwnInPlaceLink(&e, dest)
	if _, err := os.Lstat(final); err != nil {
		t.Fatal("a link the daemon did not make was removed")
	}
	if err := d.notesLinkInPlace(&e, dest, lm, nil); err == nil {
		t.Fatal("a foreign link was replaced")
	}
}

func TestSeedStopsWithAnExplanationWhenOnlyAPartIsOnAnotherVolume(t *testing.T) {
	d, home := reuseDaemon(t)
	noClone(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	reuseWrite(t, filepath.Join(home, ".lmstudio", "models", "org", "model", "config.json"), reuseFiles["config.json"])
	dest := t.TempDir()
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	if err == nil || seed.InPlace != "" || !strings.Contains(err.Error(), "no second copy") || !strings.Contains(err.Error(), "config.json") {
		t.Fatalf("seed %+v err %v, want a stop that names the file and says no second copy is made", seed, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dest, "model.part")); len(entries) > 1 { // the marker alone
		t.Fatalf("staging holds %v: a copy was made", entries)
	}
}

// The digest cache is bound to the file's identity, not to its size and mtime: content changed under the same size and a
// restored mtime is hashed again and refused.
// Mutation: notesHashCache.sum, key the cache on size and mtime only -> RED (the old digest approves new bytes).
func TestSeedRehashesAFileWhoseBytesChangedUnderTheSameSizeAndMtime(t *testing.T) {
	skipWithoutClone(t)
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, "w.safetensors")
	src := filepath.Join(home, ".lmstudio", "models", "org", "model", "w.safetensors")
	reuseWrite(t, src, reuseFiles["w.safetensors"])
	if seed, err := d.seedNotesStaging(context.Background(), &e, t.TempDir()); err != nil || len(seed.Reused) != 1 {
		t.Fatalf("setup: %+v %v", seed, err)
	}
	st, _ := os.Stat(src)
	if err := os.WriteFile(src, []byte(strings.Repeat("WEIGHTS-", 64)), 0o600); err != nil { // same size, other bytes
		t.Fatal(err)
	}
	if err := os.Chtimes(src, st.ModTime(), st.ModTime()); err != nil { // mtime put back
		t.Fatal(err)
	}
	seed, err := d.seedNotesStaging(context.Background(), &e, t.TempDir())
	if err != nil || len(seed.Reused) != 0 {
		t.Fatalf("seed %+v err %v, want the changed file refused", seed, err)
	}
}

// The cache still saves the second install from hashing 17 GB, and a replaced file is hashed again.
// Mutation: notesHashCache.sum, ignore the cache (always hash) -> RED.
func TestSeedHashCacheSkipsRehashingUnchangedFiles(t *testing.T) {
	skipWithoutClone(t)
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	lm := filepath.Join(home, ".lmstudio", "models", "org", "model")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(lm, f.Name), reuseFiles[f.Name])
	}
	hashed := 0
	old := notesHashFile
	notesHashFile = func(ctx context.Context, f *os.File) (string, error) { hashed++; return old(ctx, f) }
	t.Cleanup(func() { notesHashFile = old })
	if _, err := d.seedNotesStaging(context.Background(), &e, t.TempDir()); err != nil || hashed != 3 {
		t.Fatalf("first install hashed %d files (err %v), want 3", hashed, err)
	}
	hashed = 0
	if _, err := d.seedNotesStaging(context.Background(), &e, t.TempDir()); err != nil || hashed != 0 {
		t.Fatalf("second install hashed %d files (err %v), want 0 (cached)", hashed, err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(lm, "tokenizer.json"), later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := d.seedNotesStaging(context.Background(), &e, t.TempDir()); err != nil || hashed != 1 {
		t.Fatalf("after touching one file the install hashed %d files (err %v), want 1", hashed, err)
	}
}

// A source that changes between the check and the end of the placement is not used.
// Mutation: notesPlaceFile, drop the identity comparison after the clone -> RED.
func TestSeedDropsASourceThatChangedWhileItWasPlaced(t *testing.T) {
	skipWithoutClone(t)
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, "config.json")
	src := filepath.Join(home, ".lmstudio", "models", "org", "model", "config.json")
	reuseWrite(t, src, reuseFiles["config.json"])
	old := notesCloneFD
	notesCloneFD = func(s, dir *os.File, name string) error {
		if err := old(s, dir, name); err != nil {
			return err
		}
		later := time.Now().Add(time.Hour)
		return os.Chtimes(src, later, later) // the original is touched right after the clone
	}
	t.Cleanup(func() { notesCloneFD = old })
	dest := t.TempDir()
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	if err != nil || len(seed.Reused) != 0 {
		t.Fatalf("seed %+v err %v, want nothing from a source that changed", seed, err)
	}
	if _, err := os.Stat(stagedFile(dest, "config.json")); err == nil {
		t.Fatal("the placed file stayed")
	}
}

// A staging directory that is a link is refused before anything is placed or removed, and a staged file that IS the
// verified source (same inode, here through a link to the staging directory) is never unlinked.
// Mutations: notesOpenStaging, accept a link -> the first row goes RED (a file outside is overwritten); notesPlaceFile,
// drop the same-inode test -> the second row goes RED (the source is deleted).
func TestSeedPlacementIsAnchoredToTheStagingDirectory(t *testing.T) {
	skipWithoutClone(t)
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, "config.json")
	lm := filepath.Join(home, ".lmstudio", "models", "org", "model")
	reuseWrite(t, filepath.Join(lm, "config.json"), reuseFiles["config.json"])

	dest := t.TempDir()
	outside := t.TempDir()
	reuseWrite(t, filepath.Join(outside, "config.json"), "not ours")
	if err := os.Symlink(outside, filepath.Join(dest, "model.part")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.seedNotesStaging(context.Background(), &e, dest); err == nil {
		t.Fatal("a linked staging directory was accepted")
	}
	if got, _ := os.ReadFile(filepath.Join(outside, "config.json")); string(got) != "not ours" {
		t.Fatalf("a file outside staging was changed: %q", got)
	}

	dest2 := t.TempDir()
	staging := filepath.Join(dest2, "model.part")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	reuseWrite(t, filepath.Join(staging, notesInstallMarker), "") // the installer's own staging
	reuseWrite(t, filepath.Join(staging, "config.json"), reuseFiles["config.json"])
	listed := t.TempDir()
	if err := os.Symlink(staging, filepath.Join(listed, "model")); err != nil { // the listed source IS the staging directory
		t.Fatal(err)
	}
	d.Cfg.NotesModelsFrom = listed
	home2 := t.TempDir()
	t.Setenv("HOME", home2) // no other source: only the listed one, which is the staging directory itself
	seed, err := d.seedNotesStaging(context.Background(), &e, dest2)
	if err != nil || len(seed.Reused) != 1 || seed.Reused[0].How != "already in place" {
		t.Fatalf("seed %+v err %v, want the staged file kept as already in place", seed, err)
	}
	if got, _ := os.ReadFile(filepath.Join(staging, "config.json")); string(got) != reuseFiles["config.json"] {
		t.Fatalf("the verified source was removed or changed: %q", got)
	}
}

// With a local copy on the same volume and less free space than a second full copy, the install is accepted: the budget is
// the files still to download, settled after the clones (or after in-place use), not the whole model up front.
// Mutation: InstallNotesModel, budget the whole model before staging even when a candidate exists -> RED (disk refusal).
func TestInstallBudgetsOnlyWhatIsLeftToDownloadWhenALocalCopyExists(t *testing.T) {
	big := map[string]string{"config.json": reuseFiles["config.json"], "w.safetensors": strings.Repeat("0123456789abcdef", 1<<18)} // 4 MiB
	e := reuseEntry(big, "config.json", "w.safetensors")
	e.Engine, e.MinMacOS, e.Arch, e.MinMemoryGB = config.NotesEngineMLX, 15, "arm64", 16
	old := config.NotesCatalog
	config.NotesCatalog = append([]config.NotesModelEntry{e}, old...)
	t.Cleanup(func() { config.NotesCatalog = old })
	root := t.TempDir()
	d := installFixtureConfig(t, "#!/bin/sh\nexit 0\n", func(c *config.Config) {
		c.HostArch, c.HostMacOSMajor, c.HostMacOSMinor, c.HostMemoryBytes = "arm64", 26, 2, 64<<30
		c.NotesMLXPackDir = mlxPack(t, root)
	})
	t.Setenv("HOME", t.TempDir())
	lm := filepath.Join(os.Getenv("HOME"), ".lmstudio", "models", "org", "model")
	for name, content := range big {
		reuseWrite(t, filepath.Join(lm, name), content)
	}
	// Free space: the margin plus one MiB: below a second full copy (margin + 4 MiB + 0.1), above what is left to download.
	withFreeBytes(t, func(string) (int64, error) { return notesDiskMargin + 1<<20, nil })
	if err := d.InstallNotesModel("reuse-test"); err != nil {
		t.Fatalf("an install with a local copy was refused: %v", err)
	}
	testutil.WaitFor(t, 10*time.Second, func() bool { return d.notesInstalling() == 0 }, "the install to end")
	if st := d.notesStatus(); st.InstallErr != "" {
		t.Fatalf("the install failed: %s (%s)", st.InstallErr, st.InstallCode)
	}
	// And without a local copy (and nothing staged) the same free space is refused up front.
	t.Setenv("HOME", t.TempDir())
	// Off APFS the first install used the whole model in place (a link at the model path, which reads as installed): take
	// that, and the staging directory a clone leaves on macOS, away so the second install starts from nothing.
	if st, err := os.Lstat(filepath.Join(d.Cfg.ModelsDir(), "model")); err == nil && st.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(filepath.Join(d.Cfg.ModelsDir(), "model"))
	}
	staging := filepath.Join(d.Cfg.ModelsDir(), "model.part")
	entries, _ := os.ReadDir(staging)
	for _, en := range entries {
		_ = os.Remove(filepath.Join(staging, en.Name()))
	}
	_ = os.Remove(staging)
	if err := d.InstallNotesModel("reuse-test"); err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("without a local copy: err = %v, want the disk refusal", err)
	}
}

// The script verifies sha256 of every staged file at publication, reused ones included: a same-size wrong file in the
// staging directory is never published.
// Mutation: fetch-models.sh, skip hashing a staged file that has the right size -> RED.
func TestFetchScriptHashesEveryStagedFileAtPublication(t *testing.T) {
	t.Parallel()
	script, err := filepath.Abs("../../scripts/fetch-models.sh")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "curl.log")
	curl := "#!/bin/bash\necho \"$@\" >> '" + log + "'\nexit 22\n" // any download fails
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	e := reuseEntry(reuseFiles, reuseOrder...)
	run := func(dest string) (string, error) {
		cmd := exec.Command("bash", append([]string{script}, notesDirFetchArgs(&e, dest)...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "OX_SAY_RETRY_SLEEP_UNIT=0")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	good := filepath.Join(root, "good")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(good, "model.part", f.Name), reuseFiles[f.Name])
	}
	if out, err := run(good); err != nil || !strings.Contains(out, "ok      model.part/w.safetensors") {
		t.Fatalf("staged, correct files were not published: %v\n%s", err, out)
	}
	if !notesOwnedDir(filepath.Join(good, "model")) {
		t.Fatal("the model directory was not published with the marker")
	}
	bad := filepath.Join(root, "bad")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(bad, "model.part", f.Name), reuseFiles[f.Name])
	}
	reuseWrite(t, filepath.Join(bad, "model.part", "w.safetensors"), strings.Repeat("WEIGHTS-", 64)) // same size, wrong bytes
	if out, err := run(bad); err == nil {
		t.Fatalf("a same-size wrong staged file was published:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(bad, "model")); err == nil {
		t.Fatal("a model directory with a wrong file was published")
	}
}

// notes_model_sources is an owner-only setting that must be absolute and bounded.
func TestNotesModelSourcesSettingValidatesAndIsOwnerOnly(t *testing.T) {
	t.Parallel()
	list := func(p ...string) *meetingSettingsIn { return &meetingSettingsIn{NotesModelSources: &p} }
	if msg := list("/Users/x/models", "/Volumes/ssd/mlx").validate(); msg != "" {
		t.Fatalf("a good list was refused: %s", msg)
	}
	for _, bad := range [][]string{{"relative/dir"}, {"/"}, {""}, make([]string, 17)} {
		if bad[0] == "" && len(bad) == 17 {
			for i := range bad {
				bad[i] = "/d" + strings.Repeat("x", i+1)
			}
		}
		if msg := list(bad...).validate(); msg == "" {
			t.Errorf("%v was accepted", bad)
		}
	}
	cur := meeting.Settings{NotesModelSources: []string{"/a"}}
	if !list("/b").changesOwnerFields(cur) {
		t.Error("changing the list is not an owner change")
	}
	if list("/a/", "/a").changesOwnerFields(cur) {
		t.Error("an equal list (cleaned, deduplicated) must not need the owner")
	}
	if got := list("/a/./b", "/a/b").applyTo(meeting.Settings{}).NotesModelSources; len(got) != 1 || got[0] != "/a/b" {
		t.Errorf("stored list = %v, want the cleaned, deduplicated path", got)
	}
}

// ---- #712 hardening ----

// (1) Placement goes only into a staging directory the installer made (it carries the marker): an empty one is adopted, a
// marked one is reused, and one that holds files and no marker is somebody's and is left untouched.
// Mutation: notesOpenStaging, accept an unmarked non-empty directory -> RED (the user's file named like a manifest file
// is unlinked).
func TestSeedPlacesOnlyIntoAStagingDirectoryTheInstallerMade(t *testing.T) {
	skipWithoutClone(t)
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, "config.json")
	reuseWrite(t, filepath.Join(home, ".lmstudio", "models", "org", "model", "config.json"), reuseFiles["config.json"])

	foreign := t.TempDir()
	reuseWrite(t, stagedFile(foreign, "config.json"), "the user's own file")
	seed, err := d.seedNotesStaging(context.Background(), &e, foreign)
	if err != nil || len(seed.Reused) != 1 || !strings.Contains(seed.Reused[0].String(), "was not made by ox-say") {
		t.Fatalf("seed %+v err %v, want a note that nothing is placed into a directory that is not ours", seed, err)
	}
	if got, _ := os.ReadFile(stagedFile(foreign, "config.json")); string(got) != "the user's own file" {
		t.Fatalf("a file in a directory that is not ours was changed: %q", got)
	}

	empty := t.TempDir()
	if err := os.Mkdir(filepath.Join(empty, "model.part"), 0o755); err != nil {
		t.Fatal(err)
	}
	if seed, err := d.seedNotesStaging(context.Background(), &e, empty); err != nil || len(seed.Reused) != 1 {
		t.Fatalf("an empty directory was not adopted: %+v %v", seed, err)
	}
	if st, err := os.Lstat(filepath.Join(empty, "model.part", notesInstallMarker)); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("the adopted directory has no marker: %v", err)
	}
	// Our own staging (marker present) is reused on the next install.
	if seed, err := d.seedNotesStaging(context.Background(), &e, empty); err != nil || len(seed.Reused) != 1 || seed.Reused[0].How != "already in place" && seed.Reused[0].How != "cloned" {
		t.Fatalf("our staging was not reused: %+v %v", seed, err)
	}
}

// (3) Nothing the user added is taken by a recursive delete of the model directory: removal through the API, replacing an
// owned partial directory by the in-place link, and removing the staging directory all refuse when the tree holds files
// outside the manifest.
// Mutation: drop notesTreeExtras from checkRemovableDir -> RED (the DELETE answers 204 and removes the user's file).
func TestRecursiveDeletesRefuseAModelDirectoryWithUserFiles(t *testing.T) {
	// Serial: swaps config.NotesCatalog, a parallel test would race every reader of it.
	const rev = "0123456789abcdef0123456789abcdef01234567"
	e := reuseEntry(reuseFiles, reuseOrder...)
	e.ID = "mlx-test"
	e.Dir = "mlx-test-dir"
	e.URL = "https://huggingface.co/x/y/resolve/" + rev
	e.MinMemoryGB, e.MinMacOS, e.Arch = 16, 15, "arm64"
	old := config.NotesCatalog
	config.NotesCatalog = append([]config.NotesModelEntry{e}, old...)
	t.Cleanup(func() { config.NotesCatalog = old })
	d, base, models := modelsServer(t)
	dir := filepath.Join(models, e.Dir)
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(dir, f.Name), reuseFiles[f.Name])
	}
	reuseWrite(t, filepath.Join(dir, notesInstallMarker), "")
	reuseWrite(t, filepath.Join(dir, "my-notes.txt"), "mine")
	if code, body := doJSON(t, http.MethodDelete, base+"/v1/models/notes:mlx-test", ""); code != http.StatusBadRequest || !strings.Contains(body, "my-notes.txt") {
		t.Fatalf("DELETE = %d %s, want 400 naming the user's file", code, body)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "my-notes.txt")); string(got) != "mine" {
		t.Fatal("the user's file is gone")
	}
	// Replacing that owned directory by an in-place link is refused as well.
	if err := d.notesLinkInPlace(&e, models, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "my-notes.txt") {
		t.Fatalf("notesLinkInPlace over a directory with user files: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "my-notes.txt")); string(got) != "mine" {
		t.Fatal("the user's file is gone after the link attempt")
	}
}

// (4) A link the daemon recorded whose target no longer satisfies the manifest is dropped for the repair, once the link
// still points at the recorded source; a link that was changed, or one that is not recorded, stays.
// Mutation: notesDropOwnInPlaceLink, drop the manifest test (drop only dangling links) -> the repair row goes RED.
func TestRepairDropsARecordedInPlaceLinkThatNoLongerMatchesTheManifest(t *testing.T) {
	d, home := reuseDaemon(t)
	noClone(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	src := filepath.Join(home, ".lmstudio", "models", "org", "model")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(src, f.Name), reuseFiles[f.Name])
	}
	dest := t.TempDir()
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	if err != nil || seed.InPlace != src {
		t.Fatalf("setup: %+v %v", seed, err)
	}
	if err := d.notesLinkInPlace(&e, dest, seed.InPlace, seed.InPlaceIDs); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dest, "model")
	d.notesDropOwnInPlaceLink(&e, dest)
	if _, err := os.Lstat(final); err != nil {
		t.Fatal("a link whose model is complete was dropped")
	}
	reuseWrite(t, filepath.Join(src, "w.safetensors"), "short") // the target no longer satisfies the manifest
	other := t.TempDir()
	if err := os.Remove(final); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, final); err != nil { // the link was changed since it was recorded
		t.Fatal(err)
	}
	d.notesDropOwnInPlaceLink(&e, dest)
	if _, err := os.Lstat(final); err != nil {
		t.Fatal("a link that no longer points at the recorded source was dropped")
	}
	if err := os.Remove(final); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src, final); err != nil {
		t.Fatal(err)
	}
	d.notesDropOwnInPlaceLink(&e, dest)
	if _, err := os.Lstat(final); err == nil {
		t.Fatal("the stuck link was not dropped: repair cannot proceed")
	}
}

// (5) A FIFO at a manifest file name never hangs the install; it is just not a candidate.
// Mutation: notesOpenVerified, open with os.Open (blocking) -> the test times out (RED).
func TestSeedIgnoresAFifoNamedLikeAManifestFile(t *testing.T) {
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, "config.json")
	lm := filepath.Join(home, ".lmstudio", "models", "org", "model")
	if err := os.MkdirAll(lm, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(lm, "config.json"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	var seed notesSeed
	go func() {
		var err error
		seed, err = d.seedNotesStaging(context.Background(), &e, t.TempDir())
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil || len(seed.Reused) != 0 {
			t.Fatalf("seed %+v err %v, want nothing from a FIFO", seed, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the install hangs on a FIFO named like a manifest file")
	}
}

// (6) A model used in place is verified again, before it is loaded, when a file changed since the link was made: the
// recorded identity binds it. Changed bytes are refused; a touched but identical file passes and its record is updated.
// Mutation: notesVerifyInPlace, return nil -> RED (changed bytes would be loaded).
func TestInPlaceModelIsVerifiedAgainBeforeItIsLoadedWhenItChanged(t *testing.T) {
	d, home := reuseDaemon(t)
	noClone(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	old := config.NotesCatalog
	e.Engine = config.NotesEngineMLX
	config.NotesCatalog = append([]config.NotesModelEntry{e}, old...)
	t.Cleanup(func() { config.NotesCatalog = old })
	src := filepath.Join(home, ".lmstudio", "models", "org", "model")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(src, f.Name), reuseFiles[f.Name])
	}
	dest := d.Cfg.ModelsDir()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	seed, err := d.seedNotesStaging(context.Background(), &e, dest)
	if err != nil || seed.InPlace != src {
		t.Fatalf("setup: %+v %v", seed, err)
	}
	if err := d.notesLinkInPlace(&e, dest, seed.InPlace, seed.InPlaceIDs); err != nil {
		t.Fatal(err)
	}
	res := config.NotesResolution{Entry: &e, ID: e.ID, Path: filepath.Join(dest, "model"), Installed: true}
	ctx := context.Background()
	if err := notesVerifyInPlace(ctx, d.Cfg, res); err != nil {
		t.Fatalf("an unchanged model was refused: %v", err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(src, "config.json"), later, later); err != nil { // touched, same bytes
		t.Fatal(err)
	}
	if err := notesVerifyInPlace(ctx, d.Cfg, res); err != nil {
		t.Fatalf("a touched but identical file was refused: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "w.safetensors"), []byte(strings.Repeat("WEIGHTS-", 64)), 0o600); err != nil { // same size, other bytes
		t.Fatal(err)
	}
	if err := notesVerifyInPlace(ctx, d.Cfg, res); err == nil || !strings.Contains(err.Error(), "w.safetensors") {
		t.Fatalf("changed bytes were accepted for loading: %v", err)
	}
	// Not an in-place link of ours: not this function's business.
	if err := notesVerifyInPlace(ctx, d.Cfg, config.NotesResolution{Entry: &e, Path: "/elsewhere"}); err != nil && !strings.Contains(err.Error(), "w.safetensors") {
		t.Fatalf("unexpected: %v", err)
	}
}

// (8) fetch-models.sh publishes the bytes it hashed: a same-size replacement of a file after its hash passed (here the
// first file, replaced while the second is hashed) is caught by the identity re-check at publication.
// Mutation: drop the identity loop before the marker write -> RED (the replaced file is published).
func TestFetchScriptRefusesAFileReplacedAfterItsHash(t *testing.T) {
	t.Parallel()
	script, err := filepath.Abs("../../scripts/fetch-models.sh")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	dest := filepath.Join(root, "models")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	real, err := exec.LookPath("shasum")
	if err != nil {
		t.Skip("no shasum")
	}
	hashed := filepath.Join(dest, "model.part", "w.safetensors")
	victim := filepath.Join(dest, "model.part", "config.json")
	// A shasum that, while it hashes the weights (the second file), swaps the first file, already hashed, for other bytes
	// of the same size: only the identity re-check at publication can see it.
	wrapper := "#!/bin/bash\nout=$('" + real + "' \"$@\")\nrc=$?\nfor a in \"$@\"; do if [ \"$a\" = '" + hashed + "' ]; then printf '%s' '{\"model_type\":\"y\"}' > '" + victim + ".new'; mv '" + victim + ".new' '" + victim + "'; fi; done\nprintf '%s\\n' \"$out\"\nexit $rc\n"
	if err := os.WriteFile(filepath.Join(bin, "shasum"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"config.json": `{"model_type":"x"}`, "w.safetensors": "weights-weights-"}
	e := reuseEntry(files, "config.json", "w.safetensors")
	for name, c := range files {
		reuseWrite(t, filepath.Join(dest, "model.part", name), c)
	}
	cmd := exec.Command("bash", append([]string{script}, notesDirFetchArgs(&e, dest)...)...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "OX_SAY_RETRY_SLEEP_UNIT=0")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "changed") {
		t.Fatalf("a file replaced after its hash was published: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dest, "model")); err == nil {
		t.Fatal("a model directory with the replaced file was published")
	}
}
