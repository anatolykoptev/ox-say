package daemon

// The MLX notes install: a model directory fetched file by file into <dir>.part and renamed into place, and the engine
// pack that serves it — downloaded, checked against its pinned size and sha256, unpacked into a staging directory and
// renamed. Neither final path is ever a partial copy. The GGUF install (one file, --notes) is meetings.go's and is
// not reached by an MLX target.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
)

// notesPackMaxUnpacked bounds what a pack tarball may unpack to: far above the real pack, far below a decompression bomb.
const notesPackMaxUnpacked = 4 << 30

// notesPackStall is how long a pack download may go without a byte before it is given up on; a var so a test can
// shorten it.
var notesPackStall = 60 * time.Second

// ErrNotesPackChecksum: the downloaded pack is not the pinned one.
var ErrNotesPackChecksum = errors.New("checksum mismatch")

// notesPackHTTPError is a pack server's non-success answer.
type notesPackHTTPError struct{ status int }

func (e *notesPackHTTPError) Error() string {
	return "the pack server answered " + strconv.Itoa(e.status)
}

// notesPackFailureCode sorts a pack install failure into the codes /status reports for a model download: checksum,
// disk_full, network, server or other.
func notesPackFailureCode(err error) string {
	var he *notesPackHTTPError
	var ne net.Error
	switch {
	case errors.Is(err, ErrNotesPackChecksum):
		return "checksum"
	case errors.Is(err, syscall.ENOSPC):
		return "disk_full"
	case errors.As(err, &he):
		return "server"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne):
		return "network"
	}
	return "other"
}

// notesPackInstalled reports whether the engine pack's interpreter is in place.
func notesPackInstalled(cfg *config.Config) bool {
	st, err := os.Stat(cfg.NotesMLXPython())
	return err == nil && st.Mode().IsRegular()
}

// notesPackToFetch is the pack variant an MLX install must fetch first: nil when the pack is already installed, an
// error when no pack fits this Mac (macOS older than every floor).
func (d *Daemon) notesPackToFetch() (*config.NotesMLXPack, error) {
	if notesPackInstalled(d.Cfg) {
		return nil, nil
	}
	p := config.NotesMLXPackFor(d.Cfg.NotesHost())
	if p == nil {
		return nil, fmt.Errorf("%w: there is no notes engine for this version of macOS", ErrNotesInstall)
	}
	return p, nil
}

// notesDirFetchArgs is the fetch script's --notes-dir argument list for an MLX catalog entry: derived from its manifest,
// never typed twice.
func notesDirFetchArgs(e *config.NotesModelEntry, dest string) []string {
	args := []string{"--notes-dir", e.Dir, e.URL}
	for _, f := range e.Files {
		args = append(args, f.Name+":"+f.SHA256+":"+strconv.FormatInt(f.Bytes, 10))
	}
	// The ownership marker is defined here and nowhere else: the script takes its name from this argument.
	return append(args, "--install-marker", notesInstallMarker, dest)
}

// notesPartBytes is the size of a download's staging area: a file's size, or the sum of every file under a directory
// (the model's <dir>.part with the file in flight inside it).
func notesPartBytes(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	if !st.IsDir() {
		return st.Size()
	}
	var total int64
	_ = filepath.WalkDir(p, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if info, err := e.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// startMLXInstall runs the install of an MLX model in the background: the engine pack first when it is missing, then
// the model directory through the fetch script. The caller holds d.notes.mu and the .part lock; both steps belong to
// the daemon (Shutdown cancels them). The progress /status reports spans the two.
func (d *Daemon) startMLXInstall(target *config.NotesModelEntry, file, dest, fallback, script string, pack *config.NotesMLXPack, fetchModel bool, lock *os.File) {
	var total int64
	if fetchModel {
		total = target.TotalBytes()
	}
	var packDone atomic.Bool
	packPart := filepath.Clean(d.Cfg.NotesMLXPackDir) + ".tar.gz.part"
	if pack != nil {
		total += pack.Bytes
	}
	d.notes.running, d.notes.err, d.notes.code = true, "", ""
	d.notes.reused = nil
	d.notes.file, d.notes.bytes, d.notes.fallback = file, total, fallback
	d.notes.progressFn = func() int64 {
		var got int64
		if pack != nil {
			if packDone.Load() {
				got = pack.Bytes
			} else {
				got = min(notesPartBytes(packPart), pack.Bytes)
			}
		}
		if !fetchModel {
			return got
		}
		return got + notesPartBytes(file+".part")
	}
	ctx := d.notes.ctx
	freeFn := freeBytes // captured with the trigger, like the upstream probe's HEAD function was
	d.notes.wg.Add(1)
	go func() {
		defer d.notes.wg.Done()
		err, code := error(nil), ""
		if pack != nil {
			if err = d.installNotesPack(ctx, *pack); err == nil {
				packDone.Store(true)
			} else {
				code = notesPackFailureCode(err)
			}
		}
		var tail strings.Builder
		inPlace := false
		if err == nil && fetchModel {
			// A local copy first: clones into the staging directory (no extra disk), the whole model in place when the
			// clone is impossible, else nothing. The disk is budgeted on what is still to download, after this.
			d.notesDropOwnInPlaceLink(target, dest)
			seed, serr := d.seedNotesStaging(ctx, target, dest)
			d.notes.mu.Lock()
			d.notes.reused = seed.Reused
			d.notes.mu.Unlock()
			switch {
			case serr != nil:
				err = serr
			case seed.InPlace != "":
				err = d.notesLinkInPlace(target, dest, seed.InPlace, seed.InPlaceIDs)
				inPlace = true
			default:
				if derr := d.checkFreeBytesWith(freeFn, dest, notesModelRemaining(file, target)+notesDiskMargin); derr != nil {
					err, code = derr, "disk_full"
				}
			}
		}
		if err == nil && fetchModel && !inPlace {
			cmd := exec.CommandContext(ctx, script, notesDirFetchArgs(target, dest)...)
			cmd.Stderr = &tailWriter{b: &tail}
			// The fetch gets the lock as fd 3 and its own process group, so killing it takes curl with it.
			cmd.ExtraFiles = []*os.File{lock}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
			if err = cmd.Run(); err != nil {
				code = ""
			}
		}
		_ = lock.Close() // before the finish: removing the lock file needs the lock itself
		d.finishMLXInstall(ctx, err, code, tail.String())
	}()
}

// tailWriter collects a fetch's stderr for its failure words.
type tailWriter struct{ b *strings.Builder }

func (w *tailWriter) Write(p []byte) (int, error) { return w.b.Write(p) }

// finishMLXInstall records how the install ended: a failure keeps its words and code for /status; a cancelled one (the
// daemon is shutting down) says nothing.
func (d *Daemon) finishMLXInstall(ctx context.Context, err error, code, stderr string) {
	if err != nil && ctx.Err() == nil {
		msg := installTail(stderr)
		if msg == "" {
			msg = err.Error()
		}
		if code == "" {
			code = d.installFailure(msg)
		}
		d.notes.mu.Lock()
		d.notes.err, d.notes.code = "The download failed: "+msg, code
		d.log.Warn("notes model download failed", "error", err, "stderr", publicMessage(errors.New(msg), d.Cfg.Home))
		d.notes.mu.Unlock()
	}
	d.notes.mu.Lock()
	defer d.notes.mu.Unlock()
	removePartLock(d.notes.file + ".part.lock")
	d.notes.running = false
	d.notes.progressFn = nil
}

// notesInstallMarker is the one definition of the ownership marker: the regular file an installer-made directory
// carries. A directory at a final path that has neither it nor is empty is the user's, and is never replaced or deleted;
// an owned one is swapped by rename, the old copy deleted only after the new one is in place. The fetch script has no
// copy of the name: notesDirFetchArgs hands it over, and the script applies the same rule (see fetch-models.sh).
const notesInstallMarker = ".ox-say-install"

// notesRename is os.Rename; a test replaces it to fail a publication.
var notesRename = os.Rename

// notesHasMarker is the one test for the ownership marker: a regular file (never a link or a folder) named
// notesInstallMarker inside dir. Installing (notesOwnedDir) and removing (checkRemovableDir) both ask it.
func notesHasMarker(dir string) bool {
	m, err := os.Lstat(filepath.Join(dir, notesInstallMarker))
	return err == nil && m.Mode().IsRegular()
}

// notesOwnedDir reports whether dir is a real directory the installer may replace: it carries the marker as a regular
// file, or it is empty (nothing of anybody's to lose). The fetch script applies the same rule.
func notesOwnedDir(dir string) bool {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return false
	}
	if _, err := os.Lstat(filepath.Join(dir, notesInstallMarker)); err == nil {
		return notesHasMarker(dir)
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}

// notesPublishDir gives the staging directory its final name. Nothing at the final path: one rename. A directory there
// that is not ours: refused, untouched. One that is ours: moved aside, the new one renamed in (the old one restored if
// that fails) and the old one deleted only afterwards. A cancellation seen after the old copy was moved aside puts it
// back and publishes nothing.
func notesPublishDir(ctx context.Context, final, staging string) error {
	_, err := os.Lstat(final)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := ctx.Err(); err != nil {
			return err
		}
		return notesRename(staging, final)
	case err != nil:
		return err
	}
	if !notesOwnedDir(final) {
		return fmt.Errorf("%s exists and was not created by ox-say; it is not replaced", filepath.Base(final))
	}
	aside := final + ".old"
	if _, err := os.Lstat(aside); err == nil {
		if !notesOwnedDir(aside) {
			return fmt.Errorf("%s exists and was not created by ox-say; it is not replaced", filepath.Base(aside))
		}
		if err := os.RemoveAll(aside); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := notesRename(final, aside); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil { // cancelled after the move: the old copy comes back, nothing is published
		_ = notesRename(aside, final)
		return err
	}
	if err := notesRename(staging, final); err != nil {
		_ = notesRename(aside, final) // the old copy comes back
		return err
	}
	_ = os.RemoveAll(aside) // ours: it carried the marker
	return nil
}

// notesPackBeforeRename is a test seam: called with the staging directory once the pack is unpacked and checked, right
// before the cancellation check and the publication. notesPackAfterVerify is called after the archive passed its
// checksum and before it is unpacked, with the archive's path.
var (
	notesPackBeforeRename func(staging string)
	notesPackAfterVerify  func(archive string)
)

// installNotesPack fetches the pinned engine pack, verifies its size and sha256 over one open file, unpacks that same
// file into <packdir>.part and publishes the directory (notesPublishDir). A pack that does not match its pin is removed
// and leaves no pack directory; an interrupted or cancelled run removes the unpacked staging directory and keeps the
// archive, which the next install resumes or reuses.
func (d *Daemon) installNotesPack(ctx context.Context, p config.NotesMLXPack) error {
	packDir := filepath.Clean(d.Cfg.NotesMLXPackDir)
	if err := os.MkdirAll(filepath.Dir(packDir), 0o755); err != nil {
		return err
	}
	tarball := packDir + ".tar.gz.part"
	if err := fetchNotesPack(ctx, p, tarball); err != nil {
		return err
	}
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := verifyNotesPack(ctx, f, p); err != nil {
		if errors.Is(err, ErrNotesPackChecksum) {
			_ = os.Remove(tarball)
		}
		return err
	}
	if notesPackAfterVerify != nil {
		notesPackAfterVerify(tarball)
	}
	staging := packDir + ".part"
	_ = os.RemoveAll(staging) // the installer's own staging name
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(staging)
		}
	}()
	if _, err := f.Seek(0, io.SeekStart); err != nil { // the verified bytes, not a reopen by path
		return err
	}
	if err := extractNotesPack(ctx, f, staging); err != nil {
		return fmt.Errorf("unpacking the engine pack: %w", err)
	}
	if err := notesPackInterpreterInside(staging); err != nil {
		return fmt.Errorf("unpacking the engine pack: %w", err)
	}
	if err := os.WriteFile(filepath.Join(staging, notesInstallMarker), nil, 0o644); err != nil {
		return err
	}
	if notesPackBeforeRename != nil {
		notesPackBeforeRename(staging)
	}
	if err := ctx.Err(); err != nil { // cancelled: never publish
		return err
	}
	if err := notesPublishDir(ctx, packDir, staging); err != nil {
		return err
	}
	published = true
	_ = os.Remove(tarball)
	return nil
}

// notesPackInterpreterInside checks that the unpacked interpreter, every link resolved, is a regular file inside the
// pack: a link chain that leaves the pack would make the engine run somebody else's binary.
func notesPackInterpreterInside(staging string) error {
	root, err := filepath.EvalSymlinks(staging)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(staging, "python", "bin", "python3"))
	if err != nil {
		return errors.New("the pack holds no python interpreter")
	}
	if !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return errors.New("the pack's interpreter resolves outside the pack")
	}
	if st, err := os.Stat(real); err != nil || !st.Mode().IsRegular() {
		return errors.New("the pack holds no python interpreter")
	}
	return nil
}

// notesPackClient follows redirects (GitHub release assets redirect to their storage) over https only, with a header
// timeout so a dead server ends.
func notesPackClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "https" && !notesLoopbackHost(req.URL.Hostname()) {
			return errors.New("the pack redirected to a non-https address")
		}
		return nil
	}}
}

func notesLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// fetchNotesPack brings the archive at part to the pinned size, resuming a partial one. The checksum is verifyNotesPack's.
func fetchNotesPack(ctx context.Context, p config.NotesMLXPack, part string) error {
	u, err := url.Parse(p.URL)
	if err != nil || (u.Scheme != "https" && (u.Scheme != "http" || !notesLoopbackHost(u.Hostname()))) {
		return fmt.Errorf("the pack URL %q is not an https address", p.URL)
	}
	have := int64(0)
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	if have > p.Bytes {
		_ = os.Remove(part)
		have = 0
	}
	if have == p.Bytes {
		return nil
	}
	return downloadNotesPack(ctx, p, part, have, true)
}

// ctxReader fails a read once its context is done, so a long copy or hash ends within one chunk of a cancellation.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// verifyNotesPack checks the open archive against its pin: size, then sha256 over the file's own bytes, in chunks that
// notice a cancellation. A mismatch is ErrNotesPackChecksum; the caller removes the file.
func verifyNotesPack(ctx context.Context, f *os.File, p config.NotesMLXPack) error {
	return verifyPinned(ctx, f, p, "the engine pack")
}

// verifyPinned is verifyNotesPack for any pinned download, what naming it in the error.
func verifyPinned(ctx context.Context, f *os.File, p config.NotesMLXPack, what string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != p.Bytes {
		return fmt.Errorf("%w for %s: got %d bytes, want %d", ErrNotesPackChecksum, what, st.Size(), p.Bytes)
	}
	h := sha256.New()
	if _, err := io.Copy(h, ctxReader{ctx, f}); err != nil {
		return err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != p.SHA256 {
		return fmt.Errorf("%w for %s: sha256 %s", ErrNotesPackChecksum, what, sum)
	}
	return nil
}

// notesContentRange parses "bytes start-end/total".
func notesContentRange(v string) (start, end, total int64, ok bool) {
	rest, found := strings.CutPrefix(v, "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	span, tot, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	a, b, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err1, err2, err3 error
	start, err1 = strconv.ParseInt(a, 10, 64)
	end, err2 = strconv.ParseInt(b, 10, 64)
	total, err3 = strconv.ParseInt(tot, 10, 64)
	return start, end, total, err1 == nil && err2 == nil && err3 == nil
}

// errNotesPackOversize: the server sent more than the pinned size; nothing past the pin is written.
var errNotesPackOversize = errors.New("the pack server sent more than the pinned size")

// downloadNotesPack appends the pack's bytes from offset have to part. A 206 must answer the range asked for (start at
// have, total the pinned size), or the partial is discarded and the file fetched from the start once; a server that
// ignores the Range restarts the file; a 416 restarts it once; a stall ends the transfer with a network error. Writes
// stop at the pinned size: an oversized body is an error before it fills the disk.
func downloadNotesPack(ctx context.Context, p config.NotesMLXPack, part string, have int64, mayRestart bool) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := notesPackClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	restart := func() error {
		_ = os.Remove(part)
		if have > 0 && mayRestart {
			return downloadNotesPack(ctx, p, part, 0, false)
		}
		return &notesPackHTTPError{resp.StatusCode}
	}
	flags := os.O_CREATE | os.O_WRONLY
	remaining := p.Bytes
	switch resp.StatusCode {
	case http.StatusOK:
		if resp.ContentLength >= 0 && resp.ContentLength != p.Bytes {
			return fmt.Errorf("%w: the server announced %d bytes, want %d", errNotesPackOversize, resp.ContentLength, p.Bytes)
		}
		flags |= os.O_TRUNC // the whole file, whatever was asked
	case http.StatusPartialContent:
		start, end, total, ok := notesContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != have || total != p.Bytes || end != p.Bytes-1 {
			return restart() // not the range asked for: what is on disk is not trusted
		}
		flags |= os.O_APPEND
		remaining = p.Bytes - have
	case http.StatusRequestedRangeNotSatisfiable:
		return restart()
	default:
		return &notesPackHTTPError{resp.StatusCode}
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	stall := time.AfterFunc(notesPackStall, func() { cancel(context.DeadlineExceeded) })
	defer stall.Stop()
	buf := make([]byte, 256<<10)
	var written int64
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(notesPackStall)
			if written+int64(n) > remaining {
				_, _ = f.Write(buf[:remaining-written])
				return errNotesPackOversize
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
		}
		if rerr == io.EOF {
			if written != remaining {
				return io.ErrUnexpectedEOF // short: the partial stays for the next try
			}
			return f.Sync()
		}
		if rerr != nil {
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return rerr
		}
	}
}

// extractNotesPack unpacks the pack tarball into dest through a root-confined handle (os.Root): every entry's path is
// resolved inside dest, a link that would lead out is refused whichever step meets it, and an existing link cannot be
// walked through. Anything but regular files, directories and in-pack symlinks refuses the whole pack. A cancelled
// context ends it within one entry or one chunk.
func extractNotesPack(ctx context.Context, r io.Reader, dest string) error {
	gz, err := gzip.NewReader(ctxReader{ctx, r})
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(gz)
	var budget int64 = notesPackMaxUnpacked
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(hdr.Name)
		if name == "." {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("the pack names a path outside itself: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			if hdr.Size > budget {
				return errors.New("the pack unpacks to more than its limit")
			}
			budget -= hdr.Size
			err = writePackFile(ctx, root, name, tr, hdr.FileInfo().Mode().Perm())
		case tar.TypeSymlink:
			if path.IsAbs(hdr.Linkname) || strings.HasPrefix(path.Clean(path.Join(path.Dir(name), hdr.Linkname)), "../") || path.Clean(path.Join(path.Dir(name), hdr.Linkname)) == ".." {
				return fmt.Errorf("the pack links outside itself: %q", hdr.Name)
			}
			if dir := path.Dir(name); dir != "." {
				err = root.MkdirAll(dir, 0o755)
			}
			if err == nil {
				err = root.Symlink(hdr.Linkname, name)
			}
		default:
			return fmt.Errorf("the pack holds an entry of an unsupported kind: %q", hdr.Name)
		}
		if err != nil {
			return err
		}
	}
}

// writePackFile writes one regular file through the pack's root handle.
func writePackFile(ctx context.Context, root *os.Root, name string, r io.Reader, perm fs.FileMode) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm|0o200)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, ctxReader{ctx, r})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// notesSameVolume reports whether two paths live on one filesystem (their nearest existing ancestors share a device); a
// var so a test can put them on different volumes.
var notesSameVolume = func(a, b string) bool {
	da, oka := notesDevice(a)
	db, okb := notesDevice(b)
	return oka && okb && da == db
}

func notesDevice(p string) (uint64, bool) {
	for p != "" && p != string(filepath.Separator) {
		if st, err := os.Stat(p); err == nil {
			if sys, ok := st.Sys().(*syscall.Stat_t); ok {
				return uint64(sys.Dev), true //nolint:gosec // a device number, compared for equality only
			}
			return 0, false
		}
		p = filepath.Dir(p)
	}
	return 0, false
}

// notesExistingDir is the nearest existing directory at or above p: where free space is read for a path not made yet.
func notesExistingDir(p string) string {
	for p != "" && p != string(filepath.Separator) {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
		p = filepath.Dir(p)
	}
	return string(filepath.Separator)
}

// notesModelRemaining is what the manifest model still has to fetch: its files' bytes, less the staged files that
// already match their manifest entry (a verified file in <dir>.part) and the partial of the one in flight
// (<name>.part, credited only while it is shorter than the file).
func notesModelRemaining(file string, e *config.NotesModelEntry) int64 {
	if e.Dir == "" {
		return max(e.TotalBytes()-min(notesPartBytes(file+".part"), e.TotalBytes()), 0)
	}
	var remaining int64
	for _, f := range e.Files {
		staged := filepath.Join(file+".part", f.Name)
		credit := int64(0)
		if st, err := os.Stat(staged); err == nil && st.Mode().IsRegular() && st.Size() == f.Bytes {
			credit = f.Bytes
		} else if st, err := os.Stat(staged + ".part"); err == nil && st.Mode().IsRegular() && st.Size() < f.Bytes {
			credit = st.Size()
		}
		remaining += f.Bytes - credit
	}
	return remaining
}

// notesPackRemaining is the pack's peak additional space: the archive's bytes still to download (a matching resumable
// partial is credited) plus the unpacked tree that is written while the archive is still on disk.
func (d *Daemon) notesPackRemaining(p config.NotesMLXPack) int64 {
	partial := int64(0)
	if st, err := os.Stat(filepath.Clean(d.Cfg.NotesMLXPackDir) + ".tar.gz.part"); err == nil && st.Mode().IsRegular() && st.Size() <= p.Bytes {
		partial = st.Size()
	}
	return p.Bytes - partial + p.UnpackedBytes
}

// checkMLXInstallDisk refuses an MLX install the disk cannot hold, volume by volume: the model's remaining bytes on the
// models directory's volume, the pack's peak on the pack directory's, each with the 2 GB margin — one budget when both
// are the same volume. Space already taken by reusable partial downloads counts only for the artifact it belongs to.
func (d *Daemon) checkMLXInstallDisk(dest, file string, target *config.NotesModelEntry, pack *config.NotesMLXPack, fetchModel bool) error {
	var modelNeed, packNeed int64
	if fetchModel {
		modelNeed = notesModelRemaining(file, target)
	}
	if pack != nil {
		packNeed = d.notesPackRemaining(*pack)
	}
	packVol := filepath.Dir(filepath.Clean(d.Cfg.NotesMLXPackDir))
	switch {
	case !fetchModel: // a pack-only repair writes the pack volume alone
		return d.checkFreeBytes(notesExistingDir(packVol), packNeed+notesDiskMargin)
	case pack == nil || notesSameVolume(dest, packVol):
		return d.checkFreeBytes(dest, modelNeed+packNeed+notesDiskMargin)
	}
	if err := d.checkFreeBytes(dest, modelNeed+notesDiskMargin); err != nil {
		return err
	}
	return d.checkFreeBytes(notesExistingDir(packVol), packNeed+notesDiskMargin)
}

// checkFreeBytes refuses when dir's volume has less than need free; an unreadable free space does not block (the fetch
// itself fails loudly on a full disk), but is logged.
func (d *Daemon) checkFreeBytes(dir string, need int64) error {
	return d.checkFreeBytesWith(freeBytes, dir, need)
}

// checkFreeBytesWith is checkFreeBytes over a free-space function taken by the caller: the install goroutine uses the one
// captured when the install started, so it never reads the package variable a test swaps (and restores) later.
func (d *Daemon) checkFreeBytesWith(freeFn func(string) (int64, error), dir string, need int64) error {
	free, err := freeFn(notesExistingDir(dir))
	if err != nil {
		d.log.Warn("notes install: cannot read the free disk space, installing without the check", "error", err)
		return nil
	}
	if free < need {
		return fmt.Errorf("%w: not enough free disk space: %d GB needed, %d GB free", ErrNotesInstall, need>>30+1, free>>30)
	}
	return nil
}
