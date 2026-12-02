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

	"golang.org/x/sys/unix"

	"github.com/anatolykoptev/ox-say/internal/config"
)

// A model that is already on the Mac is neither downloaded nor stored twice. Before fetching an MLX catalog model, each
// manifest file is looked for in the places such a model usually lives; a candidate counts only with the manifest's exact
// size AND sha256, checked on an OPEN file that is then cloned (APFS fclonefileat) into an installer-owned staging
// directory: no extra disk, and OxSay's copy stays valid when the original is deleted. There is never a second physical
// copy: when the clone is impossible (another volume), a source directory that holds the WHOLE verified model is used in
// place through a link, and otherwise those files are downloaded. OX_SAY_MODELS_FROM is one more source directory.

// errNotesNoClone: the clone is impossible between these two paths (another volume, a volume without clone support).
var errNotesNoClone = errors.New("clone not possible here")

// notesCloneFD makes name inside dir a copy-on-write clone of the open file src (APFS fclonefileat: the clone is of the
// very file that was verified, not of whatever the path names now); a test replaces it.
var notesCloneFD = cloneFD

// notesHashFile is the sha256 of a file; a test replaces it to count the hashing a cache hit must skip.
var notesHashFile = func(ctx context.Context, f *os.File) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, ctxReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// notesReuse is one line of what the install took from, or left of, a local copy.
type notesReuse struct {
	Name string // the manifest file
	From string // where it came from, in words
	How  string // "cloned" or "already in place"
	Note string // a sentence that stands alone (in-place use, a copy that could not be used); Name/From/How are unused then
}

func (r notesReuse) String() string {
	if r.Note != "" {
		return r.Note
	}
	return fmt.Sprintf("%s: %s from %s", r.Name, r.How, r.From)
}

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

// notesHashCache remembers the sha256 of files this install verified, per real path AND the file's identity (device,
// inode, size, mtime, ctime): a restore or refresh that keeps size and mtime still changes the inode or the ctime, so
// the cached digest never speaks for other bytes. It lives in one small JSON file.
type notesHashCache struct{ mu sync.Mutex }

// notesSharedHashes is the one cache the installer and the pre-start verification of an in-place model share.
var notesSharedHashes notesHashCache

type notesFileID struct {
	Dev     uint64 `json:"dev"`
	Ino     uint64 `json:"ino"`
	Size    int64  `json:"size"`
	MTimeNS int64  `json:"mtime_ns"`
	CTimeNS int64  `json:"ctime_ns"`
}

type notesHashEntry struct {
	notesFileID
	SHA256 string `json:"sha256"`
}

const notesHashCacheMax = 512

func notesHashCachePath(cfg *config.Config) string {
	return filepath.Join(cfg.Home, "cache", "notes-source-hashes.json")
}

// notesIDOf is the identity of the open file.
func notesIDOf(f *os.File) (notesFileID, bool) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return notesFileID{}, false
	}
	return notesFileID{Dev: uint64(st.Dev), Ino: st.Ino, Size: st.Size,
		MTimeNS: int64(st.Mtim.Sec)*1e9 + int64(st.Mtim.Nsec), CTimeNS: int64(st.Ctim.Sec)*1e9 + int64(st.Ctim.Nsec)}, true
}

// sum returns the sha256 of the open file f (read from its start), from the cache when the path AND the identity match.
func (c *notesHashCache) sum(ctx context.Context, cachePath, real string, f *os.File, id notesFileID) (string, error) {
	c.mu.Lock()
	entries := map[string]notesHashEntry{}
	if raw, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(raw, &entries) // an unreadable cache is an empty one
	}
	if e, ok := entries[real]; ok && e.notesFileID == id && len(e.SHA256) == 64 {
		c.mu.Unlock()
		return e.SHA256, nil
	}
	c.mu.Unlock() // not held across a 17 GB read
	sum, err := notesHashFile(ctx, f)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries = map[string]notesHashEntry{}
	if raw, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(raw, &entries)
	}
	if len(entries) >= notesHashCacheMax {
		entries = map[string]notesHashEntry{}
	}
	entries[real] = notesHashEntry{notesFileID: id, SHA256: sum}
	if raw, err := json.Marshal(entries); err == nil {
		if os.MkdirAll(filepath.Dir(cachePath), 0o755) == nil {
			tmp := cachePath + ".tmp"
			if os.WriteFile(tmp, raw, 0o600) == nil {
				_ = os.Rename(tmp, cachePath)
			}
		}
	}
	return sum, nil
}

// notesOpenVerified opens a candidate path (links followed: a Hugging Face snapshot is symlinks to blobs) and returns the
// open file with its identity when it has the manifest's exact size and sha256. The caller places FROM THIS FILE, so the
// bytes that were verified are the bytes that are cloned.
func (d *Daemon) notesOpenVerified(ctx context.Context, cand string, f config.NotesFile) (*os.File, notesFileID, string, bool) {
	real, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return nil, notesFileID{}, "", false
	}
	// O_NONBLOCK: a FIFO or a device named like a manifest file must not hang the install; the descriptor's own regular-file
	// check (notesIDOf) then refuses it.
	fd, err := unix.Open(real, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, notesFileID{}, "", false
	}
	src := os.NewFile(uintptr(fd), real)
	id, ok := notesIDOf(src)
	if !ok || id.Size != f.Bytes {
		_ = src.Close()
		return nil, notesFileID{}, "", false
	}
	sum, err := notesSharedHashes.sum(ctx, notesHashCachePath(d.Cfg), real, src, id)
	if err != nil || sum != f.SHA256 {
		_ = src.Close()
		return nil, notesFileID{}, "", false
	}
	return src, id, real, true
}

// notesPlaceFile puts the verified open source into the staging directory (anchored by dir, an open descriptor of the
// installer's own, non-link staging directory) as an APFS clone of that very file. Nothing is unlinked that is the
// source itself. The source must still be what was verified afterwards (a file touched in between is not used).
func notesPlaceFile(dir *os.File, name string, src *os.File, id notesFileID) (string, error) {
	var dst unix.Stat_t
	switch err := unix.Fstatat(int(dir.Fd()), name, &dst, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		if uint64(dst.Dev) == id.Dev && dst.Ino == id.Ino {
			return "already in place", nil // the staged file IS the verified source: never unlink it
		}
		if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
			return "", err
		}
	case !errors.Is(err, unix.ENOENT):
		return "", err
	}
	if err := notesCloneFD(src, dir, name); err != nil {
		_ = unix.Unlinkat(int(dir.Fd()), name, 0)
		return "", err
	}
	if now, ok := notesIDOf(src); !ok || now != id {
		_ = unix.Unlinkat(int(dir.Fd()), name, 0)
		return "", errors.New("the source changed while it was being placed")
	}
	if err := unix.Fstatat(int(dir.Fd()), name, &dst, unix.AT_SYMLINK_NOFOLLOW); err != nil || dst.Mode&unix.S_IFMT != unix.S_IFREG || dst.Size != id.Size {
		_ = unix.Unlinkat(int(dir.Fd()), name, 0)
		return "", errors.New("the placed file is not the expected size")
	}
	return "cloned", nil
}

// notesSeed is what the staging step found.
type notesSeed struct {
	Reused []notesReuse
	// InPlace is the source directory that holds the WHOLE verified model on a volume this one cannot clone from: the
	// model is used there, through a link, instead of keeping a second physical copy. "" when none.
	InPlace string
	// InPlaceIDs is the identity of each file of InPlace when it was verified.
	InPlaceIDs map[string]notesFileID
}

// notesVolumeLabel names the drive a directory is on, for the sentence the person reads.
func notesVolumeLabel(dir string) string {
	if rest, ok := strings.CutPrefix(dir, "/Volumes/"); ok {
		if name, _, _ := strings.Cut(rest, "/"); name != "" {
			return "/Volumes/" + name
		}
	}
	return dir
}

// errNotesStagingNotOurs: <Dir>.part exists with files in it and no installer marker, so nothing is placed into it.
var errNotesStagingNotOurs = errors.New("the staging directory exists and was not created by ox-say")

// notesOpenStaging opens <dest>/<Dir>.part for placement: a real directory this installer created (it carries the
// installer's marker as a regular file), never a link (a link there would send placement and cleanup into another tree).
// A missing one is created with the marker; an empty one is adopted; one with files and no marker is somebody's and is
// left alone (errNotesStagingNotOurs).
func notesOpenStaging(dest string, e *config.NotesModelEntry) (*os.File, string, error) {
	staging := filepath.Join(dest, e.Dir+".part")
	if st, err := os.Lstat(staging); err == nil && (st.Mode()&os.ModeSymlink != 0 || !st.IsDir()) {
		return nil, "", fmt.Errorf("%s is a link or not a directory; remove it and install again", filepath.Base(staging))
	}
	if err := os.Mkdir(staging, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, "", err
	}
	fd, err := unix.Open(staging, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", fmt.Errorf("cannot open %s as a directory of its own: %w", filepath.Base(staging), err)
	}
	dir := os.NewFile(uintptr(fd), staging)
	var m unix.Stat_t
	switch err := unix.Fstatat(fd, notesInstallMarker, &m, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil && m.Mode&unix.S_IFMT == unix.S_IFREG:
		return dir, staging, nil // ours: an earlier install's staging
	case err == nil:
		_ = dir.Close()
		return nil, "", errNotesStagingNotOurs
	}
	if entries, err := dir.ReadDir(1); err == nil && len(entries) > 0 {
		_ = dir.Close()
		return nil, "", errNotesStagingNotOurs
	}
	mfd, err := unix.Openat(fd, notesInstallMarker, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		_ = dir.Close()
		return nil, "", err
	}
	_ = unix.Close(mfd)
	return dir, staging, nil
}

// notesTreeExtras lists what is in dir that is neither a manifest file nor the installer's marker (a subdirectory, a link,
// a file the user added): the things a recursive delete of the directory would take with it. fetch-models.sh refuses to
// replace such a directory for the same reason.
func notesTreeExtras(dir string, e *config.NotesModelEntry) []string {
	known := map[string]bool{notesInstallMarker: true}
	for _, f := range e.Files {
		known[f.Name] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var extras []string
	for _, en := range entries {
		if !known[en.Name()] || en.IsDir() || en.Type()&os.ModeSymlink != 0 {
			extras = append(extras, en.Name())
		}
	}
	return extras
}

// notesHasReuseCandidates is the cheap question the disk check asks before the install starts: does any source hold a
// file of the manifest at its exact size (nothing is read or hashed). True means the budget is settled after staging.
func (d *Daemon) notesHasReuseCandidates(e *config.NotesModelEntry) bool {
	for _, src := range d.notesSourcesFor(e) {
		for _, f := range e.Files {
			if real, err := filepath.EvalSymlinks(filepath.Join(src.dir, f.Name)); err == nil {
				if st, err := os.Stat(real); err == nil && st.Mode().IsRegular() && st.Size() == f.Bytes {
					return true
				}
			}
		}
	}
	return false
}

// seedNotesStaging fills <dest>/<Dir>.part with every manifest file that a verified local copy can supply by APFS clone,
// and says what it did. There is never a second physical copy: a file whose source is on another volume (no clone) is not
// copied. When ONE source directory holds the whole verified model and the clone is impossible, the model is used there
// in place (InPlace). Otherwise the files that could not be cloned are downloaded, and the sentence says why.
func (d *Daemon) seedNotesStaging(ctx context.Context, e *config.NotesModelEntry, dest string) (notesSeed, error) {
	sources := d.notesSourcesFor(e)
	if len(sources) == 0 || e.Dir == "" {
		return notesSeed{}, nil
	}
	dir, staging, err := notesOpenStaging(dest, e)
	if errors.Is(err, errNotesStagingNotOurs) {
		return notesSeed{Reused: []notesReuse{{Note: fmt.Sprintf("%s.part already exists and was not made by ox-say, so no local copy is placed into it", e.Dir)}}}, nil
	}
	if err != nil {
		return notesSeed{}, err
	}
	defer func() { _ = dir.Close() }()
	var seed notesSeed
	var crossOnly []string // verified somewhere, but only where this volume cannot clone from
	for _, f := range e.Files {
		if ctx.Err() != nil {
			return seed, ctx.Err()
		}
		if f.Name == "" || strings.ContainsAny(f.Name, `/\`) || f.Name == ".." {
			continue // a manifest names flat files; anything else is not placed
		}
		placed, sawCross := false, false
		for _, src := range sources {
			sf, id, _, ok := d.notesOpenVerified(ctx, filepath.Join(src.dir, f.Name), f)
			if !ok {
				continue
			}
			how, err := notesPlaceFile(dir, f.Name, sf, id)
			_ = sf.Close()
			if errors.Is(err, errNotesNoClone) {
				sawCross = true
				continue
			}
			if err != nil {
				d.log.Info("notes install: a local copy was not used", "file", f.Name, "error", err)
				continue
			}
			seed.Reused = append(seed.Reused, notesReuse{Name: f.Name, From: src.label, How: how})
			placed = true
			break
		}
		if !placed && sawCross {
			crossOnly = append(crossOnly, f.Name)
		}
	}
	if len(crossOnly) == 0 {
		return seed, nil
	}
	// Some files are only on another volume. If one source directory holds the whole model, use it there.
	for _, src := range sources {
		ids, ok := d.notesWholeModelIn(ctx, e, src.dir)
		if !ok {
			continue
		}
		if extras := notesTreeExtras(staging, e); len(extras) > 0 {
			return seed, fmt.Errorf("%s holds files that are not part of the model (%s); move them away and install again", filepath.Base(staging), strings.Join(extras, ", "))
		}
		_ = dir.Close()
		if err := os.RemoveAll(staging); err != nil { // our own staging: a real directory with our marker, only manifest files in it
			return seed, err
		}
		return notesSeed{InPlace: src.dir, InPlaceIDs: ids, Reused: []notesReuse{{Note: fmt.Sprintf(
			"using the copy on %s in place (no second copy is kept); keep that drive connected", notesVolumeLabel(src.dir))}}}, nil
	}
	// A verified file that only exists on another drive cannot be cloned, and downloading it would store a second physical
	// copy of what is already on this Mac: the install stops and says so.
	return seed, fmt.Errorf("%d file(s) of a local copy (%s) are on another drive and cannot be cloned, and that copy is not the whole model; "+
		"no second copy is made. Connect the drive with the complete model, or remove it from the notes model sources and install again",
		len(crossOnly), strings.Join(crossOnly, ", "))
}

// notesWholeModelIn reports whether dir holds every manifest file with the exact size and sha256, and the identity each
// file had when it was verified (the in-place record binds to them).
func (d *Daemon) notesWholeModelIn(ctx context.Context, e *config.NotesModelEntry, dir string) (map[string]notesFileID, bool) {
	ids := map[string]notesFileID{}
	for _, f := range e.Files {
		sf, id, _, ok := d.notesOpenVerified(ctx, filepath.Join(dir, f.Name), f)
		if !ok {
			return nil, false
		}
		_ = sf.Close()
		ids[f.Name] = id
	}
	return ids, len(e.Files) > 0
}

// notesInPlaceRec is what the daemon remembers of a model it uses in place: the directory it links to, and the identity
// of each file when it was verified, so a later change is noticed and re-verified before the model is loaded.
type notesInPlaceRec struct {
	Source string                 `json:"source"`
	Files  map[string]notesFileID `json:"files"`
}

func notesInPlaceFile(cfg *config.Config) string {
	return filepath.Join(cfg.Home, "cache", "notes-in-place.json")
}

func notesInPlaceRecords(cfg *config.Config) map[string]notesInPlaceRec {
	rec := map[string]notesInPlaceRec{}
	if raw, err := os.ReadFile(notesInPlaceFile(cfg)); err == nil {
		_ = json.Unmarshal(raw, &rec)
	}
	return rec
}

func notesInPlaceSave(cfg *config.Config, rec map[string]notesInPlaceRec) {
	if raw, err := json.Marshal(rec); err == nil && os.MkdirAll(filepath.Dir(notesInPlaceFile(cfg)), 0o755) == nil {
		tmp := notesInPlaceFile(cfg) + ".tmp"
		if os.WriteFile(tmp, raw, 0o600) == nil {
			_ = os.Rename(tmp, notesInPlaceFile(cfg))
		}
	}
}

// notesDropOwnInPlaceLink removes <dest>/<Dir> when it is a link this daemon made, still points at the recorded source,
// and the model there no longer satisfies the manifest (the drive is not connected, a file was replaced): the next
// install is then an ordinary one. Any other link, and any real directory, stays.
func (d *Daemon) notesDropOwnInPlaceLink(e *config.NotesModelEntry, dest string) {
	final := filepath.Join(dest, e.Dir)
	st, err := os.Lstat(final)
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		return
	}
	recs := notesInPlaceRecords(d.Cfg)
	rec, ours := recs[final]
	if !ours {
		return
	}
	if target, err := os.Readlink(final); err != nil || target != rec.Source {
		return // the link was changed since: not the one that was recorded
	}
	if notesManifestComplete(final, e) {
		return // the model there is complete: it is installed
	}
	if os.Remove(final) == nil {
		delete(recs, final)
		notesInPlaceSave(d.Cfg, recs)
	}
}

// notesLinkInPlace makes <dest>/<Dir> a link to src, so every part of the daemon that reads the catalog model at its
// usual path (status, the engine, the models list) finds it, with no second copy, and records the identities that were
// verified. An owned partial directory is replaced (unless it holds files that are not the model's); a directory that is
// not ours stays and is an error.
func (d *Daemon) notesLinkInPlace(e *config.NotesModelEntry, dest, src string, ids map[string]notesFileID) error {
	final := filepath.Join(dest, e.Dir)
	if st, err := os.Lstat(final); err == nil {
		switch {
		case st.Mode()&os.ModeSymlink != 0:
			if _, ours := notesInPlaceRecords(d.Cfg)[final]; !ours {
				return fmt.Errorf("%s is a link that ox-say did not make; it is not replaced", e.Dir)
			}
		case notesOwnedDir(final):
			if extras := notesTreeExtras(final, e); len(extras) > 0 {
				return fmt.Errorf("%s holds files that are not part of the model (%s); move them away and install again", e.Dir, strings.Join(extras, ", "))
			}
			if err := os.RemoveAll(final); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s exists and was not created by ox-say; it is not replaced", e.Dir)
		}
	}
	tmp := final + ".link"
	_ = os.Remove(tmp)
	if err := os.Symlink(src, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	recs := notesInPlaceRecords(d.Cfg)
	recs[final] = notesInPlaceRec{Source: src, Files: ids}
	notesInPlaceSave(d.Cfg, recs)
	return nil
}

// notesVerifyInPlace runs before the notes child is started on a model that is used in place (a link this daemon made):
// each file's identity is compared with the recorded one, and a file that changed is hashed again (the cache makes an
// unchanged one free) and must still match the catalog. The model is then loaded from bytes that were verified, not from
// whatever the path holds now. A model that is not an in-place link of ours is not this function's business.
func notesVerifyInPlace(ctx context.Context, cfg *config.Config, res config.NotesResolution) error {
	e := res.Entry
	if e == nil || e.Dir == "" || e.Engine != config.NotesEngineMLX {
		return nil
	}
	final := filepath.Join(cfg.ModelsDir(), e.Dir)
	if st, err := os.Lstat(final); err != nil || st.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	recs := notesInPlaceRecords(cfg)
	rec, ours := recs[final]
	if !ours {
		return nil
	}
	changed := false
	for _, f := range e.Files {
		path := filepath.Join(final, f.Name)
		sf, err := notesOpenNonblock(path)
		if err != nil {
			return fmt.Errorf("the notes model used in place is not readable (%s): connect its drive or install it again", f.Name)
		}
		id, ok := notesIDOf(sf)
		if ok && id == rec.Files[f.Name] {
			_ = sf.Close()
			continue
		}
		real, _ := filepath.EvalSymlinks(path)
		var sum string
		if ok && id.Size == f.Bytes {
			sum, err = notesSharedHashes.sum(ctx, notesHashCachePath(cfg), real, sf, id)
		}
		_ = sf.Close()
		if !ok || err != nil || sum != f.SHA256 {
			return fmt.Errorf("the notes model used in place changed and no longer matches the catalog (%s): install it again", f.Name)
		}
		rec.Files[f.Name] = id
		changed = true
	}
	if changed {
		recs[final] = rec
		notesInPlaceSave(cfg, recs)
	}
	return nil
}

// notesOpenNonblock opens a path for reading without ever blocking on it (a FIFO).
func notesOpenNonblock(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
