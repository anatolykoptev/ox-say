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

// notesPackBeforeRename is a test seam: called with the staging directory once the pack is unpacked, right before it
// takes its final name.
var notesPackBeforeRename func(staging string)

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
	return append(args, dest)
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
func (d *Daemon) startMLXInstall(target *config.NotesModelEntry, file, dest, fallback, script string, pack *config.NotesMLXPack, lock *os.File) {
	total := target.TotalBytes()
	var packDone atomic.Bool
	packPart := filepath.Clean(d.Cfg.NotesMLXPackDir) + ".tar.gz.part"
	if pack != nil {
		total += pack.Bytes
	}
	d.notes.running, d.notes.err, d.notes.code = true, "", ""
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
		return got + notesPartBytes(file+".part")
	}
	ctx := d.notes.ctx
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
		if err == nil {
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

// installNotesPack fetches the pinned engine pack, verifies its size and sha256, and unpacks it into <packdir>.part,
// which takes the pack's final name by rename. A pack that does not match its pin is removed and leaves no pack
// directory; an interrupted download resumes from its .tar.gz.part.
func (d *Daemon) installNotesPack(ctx context.Context, p config.NotesMLXPack) error {
	packDir := filepath.Clean(d.Cfg.NotesMLXPackDir)
	if err := os.MkdirAll(filepath.Dir(packDir), 0o755); err != nil {
		return err
	}
	tarball := packDir + ".tar.gz.part"
	if err := fetchNotesPack(ctx, p, tarball); err != nil {
		return err
	}
	staging := packDir + ".part"
	_ = os.RemoveAll(staging)
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	err = extractNotesPack(f, staging)
	_ = f.Close()
	if err == nil {
		if st, serr := os.Stat(filepath.Join(staging, "python", "bin", "python3")); serr != nil || !st.Mode().IsRegular() {
			err = errors.New("the pack holds no python interpreter")
		}
	}
	if err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("unpacking the engine pack: %w", err)
	}
	if notesPackBeforeRename != nil {
		notesPackBeforeRename(staging)
	}
	// An older, broken pack at the final path (its interpreter is missing) is replaced.
	if err := os.RemoveAll(packDir); err != nil {
		return err
	}
	if err := os.Rename(staging, packDir); err != nil {
		return err
	}
	_ = os.Remove(tarball)
	return nil
}

// notesPackClient never follows a redirect off the pinned host chain silently: GitHub release assets do redirect to
// their storage, so redirects are followed (https only), with a header timeout so a dead server ends.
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

// fetchNotesPack downloads the pack to part (resuming a partial one), then checks its size and sha256. A mismatch
// removes the file and returns ErrNotesPackChecksum.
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
	if have < p.Bytes {
		if err := downloadNotesPack(ctx, p, part, have); err != nil {
			return err
		}
	}
	got, sum, err := hashFile(part)
	if err != nil {
		return err
	}
	if got != p.Bytes || sum != p.SHA256 {
		_ = os.Remove(part)
		return fmt.Errorf("%w for the engine pack: got %d bytes, sha256 %s", ErrNotesPackChecksum, got, sum)
	}
	return nil
}

func hashFile(p string) (int64, string, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}

// downloadNotesPack appends the pack's bytes from offset have to part. A server that ignores the Range request restarts
// the file; one that cannot satisfy it (416) restarts it once; a stall ends the transfer with a network error.
func downloadNotesPack(ctx context.Context, p config.NotesMLXPack, part string, have int64) error {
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
	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusOK:
		flags |= os.O_TRUNC // the whole file, whatever was asked
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusRequestedRangeNotSatisfiable:
		_ = os.Remove(part)
		if have > 0 {
			return downloadNotesPack(ctx, p, part, 0)
		}
		return &notesPackHTTPError{resp.StatusCode}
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
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(notesPackStall)
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr == io.EOF {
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

// extractNotesPack unpacks the pack tarball into dest: regular files, directories and symlinks that stay inside dest;
// anything else (a hard link, a device, a path or link target that leaves dest) refuses the whole pack.
func extractNotesPack(r io.Reader, dest string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root := filepath.Clean(dest)
	inside := func(p string) bool { return p == root || strings.HasPrefix(p, root+string(filepath.Separator)) }
	tr := tar.NewReader(gz)
	var budget int64 = notesPackMaxUnpacked
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(hdr.Name)
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("the pack names a path outside itself: %q", hdr.Name)
		}
		target := filepath.Join(root, filepath.FromSlash(name))
		if !inside(target) {
			return fmt.Errorf("the pack names a path outside itself: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			if hdr.Size > budget {
				return errors.New("the pack unpacks to more than its limit")
			}
			budget -= hdr.Size
			err = writePackFile(tr, root, target, hdr.FileInfo().Mode().Perm(), inside)
		case tar.TypeSymlink:
			link := hdr.Linkname
			if filepath.IsAbs(link) || !inside(filepath.Join(filepath.Dir(target), link)) {
				return fmt.Errorf("the pack links outside itself: %q", hdr.Name)
			}
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				err = os.Symlink(link, target)
			}
		default:
			return fmt.Errorf("the pack holds an entry of an unsupported kind: %q", hdr.Name)
		}
		if err != nil {
			return err
		}
	}
}

// writePackFile writes one regular file; its parent directory, with every link resolved, must still be inside the pack
// root.
func writePackFile(r io.Reader, root, target string, perm fs.FileMode, inside func(string) bool) error {
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(parent); err != nil || !inside(realRoot(root, real)) {
		return fmt.Errorf("the pack writes outside itself: %q", filepath.Base(target))
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm|0o200)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// realRoot expresses a resolved parent path in the root's own spelling: the root may itself sit under a symlinked
// directory (macOS's /var), which EvalSymlinks resolves.
func realRoot(root, real string) string {
	rr, err := filepath.EvalSymlinks(root)
	if err != nil {
		return real
	}
	if real == rr || strings.HasPrefix(real, rr+string(filepath.Separator)) {
		return root + strings.TrimPrefix(real, rr)
	}
	return real
}
