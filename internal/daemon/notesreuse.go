package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/anatolykoptev/ox-say/internal/config"
)

// A model that is already on the Mac is neither downloaded nor stored twice. Before the fetch of an MLX catalog model,
// each manifest file is looked for in the places such a model usually lives; a candidate counts only with the
// manifest's exact size AND sha256 (hashed here, the verdict cached per path, size and mtime), and is put into the
// staging directory by an APFS clone: no extra disk, and OxSay's copy stays valid when the original is deleted. When
// the clone is impossible (another volume, a volume that cannot clone) a verified copy is made if that volume has room;
// otherwise the file is simply downloaded. This is the one mechanism for a local source: OX_SAY_MODELS_FROM is one more
// source directory, not a second code path.

// errNotesNoClone: the clone is impossible between these two paths (another volume, a volume without clone support).
var errNotesNoClone = errors.New("clone not possible here")

// notesCloneFile makes dst a copy-on-write clone of src (cloneFileOS: APFS clonefile); a test replaces it.
var notesCloneFile = cloneFileOS

// notesHashFile is the sha256 of a file; a test replaces it to count the hashing a cache hit must skip.
var notesHashFile = func(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, ctxReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// notesReuse is one manifest file satisfied by a local copy.
type notesReuse struct {
	Name string // the manifest file
	From string // where it came from, in words
	How  string // "cloned" or "copied"
}

func (r notesReuse) String() string { return fmt.Sprintf("%s: %s from %s", r.Name, r.How, r.From) }

// notesSource is one directory that may hold the model's files under the file names of the manifest.
type notesSource struct {
	dir   string
	label string
}

// notesRepoOf is the Hugging Face organisation, repository name and revision a catalog entry's pinned URL names.
func notesRepoOf(e *config.NotesModelEntry) (org, name, rev string, ok bool) {
	rest, found := strings.CutPrefix(e.URL, "https://huggingface.co/")
	if !found {
		return "", "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[2] != "resolve" || parts[0] == "" || parts[1] == "" || parts[3] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[3], true
}

// notesHFHub is the Hugging Face hub cache directory: HF_HUB_CACHE, else HF_HOME/hub, else ~/.cache/huggingface/hub.
func notesHFHub(home string) string {
	if v := os.Getenv("HF_HUB_CACHE"); v != "" {
		return v
	}
	if v := os.Getenv("HF_HOME"); v != "" {
		return filepath.Join(v, "hub")
	}
	return filepath.Join(home, ".cache", "huggingface", "hub")
}

// notesSourcesFor lists the places to look for e's files, in order: the Hugging Face cache snapshot at the pinned
// revision, LM Studio's model directory, then every user-listed directory (the meetings setting notes_model_sources and
// OX_SAY_MODELS_FROM) as <dir>/<repo name>/.
func (d *Daemon) notesSourcesFor(e *config.NotesModelEntry) []notesSource {
	org, name, rev, ok := notesRepoOf(e)
	if !ok {
		return nil
	}
	var out []notesSource
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = append(out,
			notesSource{filepath.Join(notesHFHub(home), "models--"+org+"--"+name, "snapshots", rev), "the Hugging Face cache"},
			notesSource{filepath.Join(home, ".lmstudio", "models", org, name), "LM Studio"})
	}
	var listed []string
	if d.Meet != nil && d.Meet.Store != nil {
		listed = append(listed, d.Meet.Store.Settings().NotesModelSources...)
	}
	if d.Cfg.NotesModelsFrom != "" {
		listed = append(listed, d.Cfg.NotesModelsFrom)
	}
	seen := map[string]bool{}
	for _, dir := range listed {
		if !filepath.IsAbs(dir) || seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, notesSource{filepath.Join(dir, name), filepath.Join(dir, name)})
	}
	return out
}

// notesHashCache remembers the sha256 of files this install verified, per real path, size and mtime: a second install
// of a 17 GB model must not hash it again, and a file that was touched is hashed again. It lives in one small JSON file.
type notesHashCache struct{ mu sync.Mutex }

type notesHashEntry struct {
	Size    int64  `json:"size"`
	MTimeNS int64  `json:"mtime_ns"`
	SHA256  string `json:"sha256"`
}

const notesHashCacheMax = 512

func (d *Daemon) notesHashCachePath() string {
	return filepath.Join(d.Cfg.Home, "cache", "notes-source-hashes.json")
}

// sum returns the sha256 of the regular file at real, from the cache when its size and mtime still match.
func (c *notesHashCache) sum(ctx context.Context, path, real string, size, mtimeNS int64) (string, error) {
	c.mu.Lock()
	entries := map[string]notesHashEntry{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &entries) // an unreadable cache is an empty one
	}
	if e, ok := entries[real]; ok && e.Size == size && e.MTimeNS == mtimeNS && len(e.SHA256) == 64 {
		c.mu.Unlock()
		return e.SHA256, nil
	}
	c.mu.Unlock() // not held across a 17 GB read
	sum, err := notesHashFile(ctx, real)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries = map[string]notesHashEntry{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &entries)
	}
	if len(entries) >= notesHashCacheMax {
		entries = map[string]notesHashEntry{}
	}
	entries[real] = notesHashEntry{Size: size, MTimeNS: mtimeNS, SHA256: sum}
	if raw, err := json.Marshal(entries); err == nil {
		if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
			tmp := path + ".tmp"
			if os.WriteFile(tmp, raw, 0o600) == nil {
				_ = os.Rename(tmp, path)
			}
		}
	}
	return sum, nil
}

// notesVerifiedLocal resolves a candidate path (links followed: a Hugging Face snapshot is symlinks to blobs) and
// returns the real regular file when it has the manifest's exact size and sha256.
func (d *Daemon) notesVerifiedLocal(ctx context.Context, cand string, f config.NotesFile) (real string, size, mtimeNS int64, ok bool) {
	real, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return "", 0, 0, false
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() || st.Size() != f.Bytes {
		return "", 0, 0, false
	}
	sum, err := d.notes.hashes.sum(ctx, d.notesHashCachePath(), real, st.Size(), st.ModTime().UnixNano())
	if err != nil || sum != f.SHA256 {
		return "", 0, 0, false
	}
	return real, st.Size(), st.ModTime().UnixNano(), true
}

// notesPlaceFile puts the verified source at dst: an APFS clone, else a verified copy when the staging volume has room.
// The source must still be what was verified when it is placed (a file touched in between is not used).
func (d *Daemon) notesPlaceFile(ctx context.Context, real, dst string, f config.NotesFile, mtimeNS int64) (string, error) {
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	how := "cloned"
	if err := notesCloneFile(real, dst); err != nil {
		_ = os.Remove(dst)
		free, ferr := freeBytes(filepath.Dir(dst))
		if ferr != nil || free < f.Bytes+notesDiskMargin {
			return "", fmt.Errorf("no clone and no room for a copy: %w", err)
		}
		if err := notesVerifiedCopy(ctx, real, dst, f); err != nil {
			_ = os.Remove(dst)
			return "", err
		}
		how = "copied"
	}
	if st, err := os.Stat(real); err != nil || st.Size() != f.Bytes || st.ModTime().UnixNano() != mtimeNS {
		_ = os.Remove(dst)
		return "", errors.New("the source changed while it was being placed")
	}
	if st, err := os.Lstat(dst); err != nil || !st.Mode().IsRegular() || st.Size() != f.Bytes {
		_ = os.Remove(dst)
		return "", errors.New("the placed file is not the expected size")
	}
	return how, nil
}

// notesVerifiedCopy copies src to dst, hashing as it goes; a copy that does not hash to the manifest's sha256 is removed.
func notesVerifiedCopy(ctx context.Context, src, dst string, f config.NotesFile) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, cerr := io.Copy(io.MultiWriter(out, h), ctxReader{ctx: ctx, r: in})
	if err := out.Close(); cerr == nil {
		cerr = err
	}
	if cerr != nil {
		return cerr
	}
	if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return errors.New("the copy does not match the manifest's sha256")
	}
	return nil
}

// seedNotesStaging fills <dest>/<Dir>.part with every manifest file that a verified local copy can supply, and returns
// what it placed (for /status) and the names the fetch script may skip hashing. Anything it cannot place is left for the
// download. Nothing it does can fail the install: a source that is missing, unreadable, wrong or without room is skipped.
func (d *Daemon) seedNotesStaging(ctx context.Context, e *config.NotesModelEntry, dest string) (reused []notesReuse, staged []string) {
	sources := d.notesSourcesFor(e)
	if len(sources) == 0 || e.Dir == "" {
		return nil, nil
	}
	staging := filepath.Join(dest, e.Dir+".part")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return nil, nil
	}
	for _, f := range e.Files {
		if ctx.Err() != nil {
			break
		}
		if f.Name == "" || strings.ContainsAny(f.Name, `/\`) || f.Name == ".." {
			continue // a manifest names flat files; anything else is not placed
		}
		for _, src := range sources {
			real, _, mtimeNS, ok := d.notesVerifiedLocal(ctx, filepath.Join(src.dir, f.Name), f)
			if !ok {
				continue
			}
			how, err := d.notesPlaceFile(ctx, real, filepath.Join(staging, f.Name), f, mtimeNS)
			if err != nil {
				d.log.Info("notes install: a local copy was not used", "file", f.Name, "error", err)
				continue
			}
			reused = append(reused, notesReuse{Name: f.Name, From: src.label, How: how})
			staged = append(staged, f.Name)
			break
		}
	}
	return reused, staged
}
