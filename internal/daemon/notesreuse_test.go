package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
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
	reused, staged := d.seedNotesStaging(context.Background(), &e, dest)
	if len(reused) != 3 || len(staged) != 3 {
		t.Fatalf("reused %v staged %v, want all three files", reused, staged)
	}
	for _, r := range reused {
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
// Mutation: notesVerifiedLocal, drop the sha256 comparison -> RED.
func TestSeedIgnoresAWrongShaCandidateOfTheRightSize(t *testing.T) {
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	lm := filepath.Join(home, ".lmstudio", "models", "org", "model")
	reuseWrite(t, filepath.Join(lm, "config.json"), reuseFiles["config.json"])
	reuseWrite(t, filepath.Join(lm, "w.safetensors"), strings.Repeat("WEIGHTS-", 64)) // same size, other bytes
	dest := t.TempDir()
	reused, staged := d.seedNotesStaging(context.Background(), &e, dest)
	if len(reused) != 1 || reused[0].Name != "config.json" || reused[0].From != "LM Studio" || len(staged) != 1 {
		t.Fatalf("reused %v, want only config.json from LM Studio", reused)
	}
	if _, err := os.Stat(stagedFile(dest, "w.safetensors")); err == nil {
		t.Fatal("the wrong-content file was staged")
	}
}

// The source order is the Hugging Face cache, LM Studio, then the listed directories (setting, then OX_SAY_MODELS_FROM);
// a listed directory holds <dir>/<repo name>/.
// Mutation: notesSourcesFor, append the listed directories as <dir> without the repo name -> RED.
func TestSeedFindsListedDirectoriesAndOXSayModelsFrom(t *testing.T) {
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
	reused, _ := d.seedNotesStaging(context.Background(), &e, t.TempDir())
	got := map[string]string{}
	for _, r := range reused {
		got[r.Name] = r.From
	}
	if len(got) != 2 || got["config.json"] != filepath.Join(listed, "model") || got["w.safetensors"] != filepath.Join(fromEnv, "model") {
		t.Fatalf("reused %v, want config.json from the listed dir and w.safetensors from OX_SAY_MODELS_FROM", got)
	}
}

// The clone is a real APFS clone: it takes no extra disk and survives the original's deletion.
// Mutation: notesPlaceFile, copy instead of cloning -> RED (the free-space delta is the file's size).
func TestSeedClonesOnAPFSWithoutExtraDisk(t *testing.T) {
	root := t.TempDir()
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil {
		t.Skipf("statfs: %v", err)
	}
	if name := unix.ByteSliceToString(fs.Fstypename[:]); name != "apfs" {
		t.Skipf("the temp dir is on %q, not APFS", name)
	}
	d, home := reuseDaemon(t)
	withFreeBytes(t, func(string) (int64, error) { return 1 << 40, nil })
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
	reused, _ := d.seedNotesStaging(context.Background(), &e, dest)
	after := free()
	if len(reused) != 1 || reused[0].How != "cloned" {
		t.Fatalf("reused %v, want one cloned file", reused)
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

// Without a clone the file is copied (verified) when the volume has room, and downloaded when it has not.
// Mutation: notesPlaceFile, copy without the free-space test -> the "no room" row goes RED.
func TestSeedFallsBackToAVerifiedCopyOnlyWithRoom(t *testing.T) {
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, "w.safetensors")
	reuseWrite(t, filepath.Join(home, ".lmstudio", "models", "org", "model", "w.safetensors"), reuseFiles["w.safetensors"])
	old := notesCloneFile
	notesCloneFile = func(_, _ string) error { return errNotesNoClone }
	t.Cleanup(func() { notesCloneFile = old })

	dest := t.TempDir()
	reused, _ := d.seedNotesStaging(context.Background(), &e, dest)
	if len(reused) != 1 || reused[0].How != "copied" {
		t.Fatalf("with room: reused %v, want one copied file", reused)
	}
	if got, _ := os.ReadFile(stagedFile(dest, "w.safetensors")); string(got) != reuseFiles["w.safetensors"] {
		t.Fatal("the copy differs from the source")
	}

	withFreeBytes(t, func(string) (int64, error) { return 1 << 20, nil }) // less than the file plus the margin
	dest2 := t.TempDir()
	reused, staged := d.seedNotesStaging(context.Background(), &e, dest2)
	if len(reused) != 0 || len(staged) != 0 {
		t.Fatalf("with no room: reused %v, want the file left for the download", reused)
	}
	if _, err := os.Stat(stagedFile(dest2, "w.safetensors")); err == nil {
		t.Fatal("a file was copied onto a volume without room")
	}
}

// The verified hash is cached per path, size and mtime: a second install hashes nothing, a touched file is hashed again.
// Mutation: notesHashCache.sum, ignore the cache (always hash) -> RED; drop the mtime comparison -> the touch row RED.
func TestSeedHashCacheSkipsRehashingUntilTheFileIsTouched(t *testing.T) {
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, reuseOrder...)
	lm := filepath.Join(home, ".lmstudio", "models", "org", "model")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(lm, f.Name), reuseFiles[f.Name])
	}
	hashed := 0
	old := notesHashFile
	notesHashFile = func(ctx context.Context, p string) (string, error) { hashed++; return old(ctx, p) }
	t.Cleanup(func() { notesHashFile = old })

	d.seedNotesStaging(context.Background(), &e, t.TempDir())
	if hashed != 3 {
		t.Fatalf("first install hashed %d files, want 3", hashed)
	}
	hashed = 0
	d.seedNotesStaging(context.Background(), &e, t.TempDir())
	if hashed != 0 {
		t.Fatalf("second install hashed %d files, want 0 (cached)", hashed)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(lm, "tokenizer.json"), later, later); err != nil {
		t.Fatal(err)
	}
	d.seedNotesStaging(context.Background(), &e, t.TempDir())
	if hashed != 1 {
		t.Fatalf("after touching one file the install hashed %d files, want 1", hashed)
	}
}

// A source that changes between the check and the placement is not used.
func TestSeedDropsASourceThatChangedWhileItWasPlaced(t *testing.T) {
	d, home := reuseDaemon(t)
	e := reuseEntry(reuseFiles, "config.json")
	src := filepath.Join(home, ".lmstudio", "models", "org", "model", "config.json")
	reuseWrite(t, src, reuseFiles["config.json"])
	old := notesCloneFile
	notesCloneFile = func(a, b string) error {
		if err := old(a, b); err != nil {
			return err
		}
		later := time.Now().Add(time.Hour)
		return os.Chtimes(a, later, later) // the original is touched right after the clone
	}
	t.Cleanup(func() { notesCloneFile = old })
	dest := t.TempDir()
	reused, _ := d.seedNotesStaging(context.Background(), &e, dest)
	if len(reused) != 0 {
		t.Fatalf("reused %v, want nothing from a source that changed", reused)
	}
	if _, err := os.Stat(stagedFile(dest, "config.json")); err == nil {
		t.Fatal("the placed file stayed")
	}
}

// The script skips hashing a file the daemon staged and verified (--staged-verified), and still checks every size; a file
// that is staged but not listed is hashed as before.
// Mutation: fetch-models.sh, drop the --staged-verified branch -> the "reuse" line is missing (RED).
func TestFetchScriptSkipsStagedVerifiedFiles(t *testing.T) {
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
	curl := "#!/bin/bash\necho \"$@\" >> '" + log + "'\nexit 22\n" // any download is a failure
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	e := reuseEntry(reuseFiles, reuseOrder...)
	dest := filepath.Join(root, "models")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(dest, "model.part", f.Name), reuseFiles[f.Name])
	}
	args := notesDirFetchArgs(&e, dest, "config.json", "w.safetensors") // tokenizer.json is staged but not listed
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "OX_SAY_RETRY_SLEEP_UNIT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the install over staged files failed: %v\n%s", err, out)
	}
	s := string(out)
	if !strings.Contains(s, "reuse   model.part/config.json") || !strings.Contains(s, "reuse   model.part/w.safetensors") {
		t.Fatalf("the verified files were not reused:\n%s", s)
	}
	if !strings.Contains(s, "ok      model.part/tokenizer.json") {
		t.Fatalf("the unlisted staged file was not hashed as before:\n%s", s)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a download was started for a staged file")
	}
	if !notesOwnedDir(filepath.Join(dest, "model")) {
		t.Fatal("the model directory was not published with the marker")
	}
	// A listed file of the wrong size still fails the final size check.
	dest2 := filepath.Join(root, "models2")
	for _, f := range e.Files {
		reuseWrite(t, filepath.Join(dest2, "model.part", f.Name), reuseFiles[f.Name])
	}
	reuseWrite(t, filepath.Join(dest2, "model.part", "w.safetensors"), "short")
	cmd = exec.Command("bash", append([]string{script}, notesDirFetchArgs(&e, dest2, "config.json", "w.safetensors", "tokenizer.json")...)...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "OX_SAY_RETRY_SLEEP_UNIT=0")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "size mismatch") {
		t.Fatalf("a verified-listed file of the wrong size was accepted: %v\n%s", err, out)
	}
	_ = syscall.Getpid // keep syscall imported for build tags of other files
}

// notes_model_sources is an owner-only setting that must be absolute and bounded.
func TestNotesModelSourcesSettingValidatesAndIsOwnerOnly(t *testing.T) {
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
