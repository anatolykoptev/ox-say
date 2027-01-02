package daemon

// The speech language: which one the user chose, the model it needs (a TinyASR pack, or GigaAM for Russian), and that
// model's download and removal. A pack and the language identification model it runs with are one install. The
// download is the notes engine pack's (notesinstall.go): a resumable partial file, its pinned size and sha256 checked
// before anything gets a final name, then unpacked (a pack comes gzipped) and renamed into place.

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/speechpacks"
	"github.com/anatolykoptev/ox-say/internal/vproject"
	"github.com/anatolykoptev/ox-say/scripts"
)

// speechFileMaxUnpacked bounds what one model file may unpack to: the engine refuses a larger model too.
const speechFileMaxUnpacked = 512 << 20

// speechFile is one downloadable file of a pack install.
type speechFile struct {
	URL, SHA256 string
	Size        int64 // of the file as downloaded
	Dest        string
	Raw         bool // the download is the model itself, not gzipped
}

// gigaamPin is the pin of the GigaAM download; a var so tests can serve their own.
var gigaamPin = scripts.GigaAM

// speechDownloadFiles are the files pack id (or "gigaam") needs, from the embedded pins; a var so tests can serve
// their own.
var speechDownloadFiles = func(cfg *config.Config, id string) ([]speechFile, error) {
	if id == config.RecognizerGigaAM {
		p, err := gigaamPin()
		if err != nil {
			return nil, err
		}
		return []speechFile{{URL: p.URL, SHA256: p.SHA256, Size: p.Size, Dest: cfg.STTGigaAMModel, Raw: true}}, nil
	}
	cat, err := speechpacks.Load()
	if err != nil {
		return nil, err
	}
	for _, p := range cat.Packs {
		if p.ID != id {
			continue
		}
		files := []speechFile{{URL: cat.URL(p.File), SHA256: p.SHA256, Size: p.Size, Dest: cfg.SpeechPackPath(id)}}
		if config.PackNeedsLID(id) {
			files = append(files, speechFile{URL: cat.URL(cat.LID), SHA256: cat.LID.SHA256, Size: cat.LID.Size, Dest: cfg.SpeechLIDPath()})
		}
		return files, nil
	}
	return nil, fmt.Errorf("unknown speech pack %q", id)
}

// part is the partial download's name. The installer script's own is Dest+".part", and the two must not share one.
func (f speechFile) part() string {
	if f.Raw {
		return f.Dest + ".download.part"
	}
	return f.Dest + ".gz.part"
}

// diskNeed is the room the install takes: a gzipped file sits beside its unpacked one.
func (f speechFile) diskNeed() int64 {
	if f.Raw {
		return f.Size
	}
	return 3 * f.Size
}

// missingSpeechFiles are the files of pack id that are not installed yet.
func (d *Daemon) missingSpeechFiles(id string) ([]speechFile, error) {
	files, err := speechDownloadFiles(d.Cfg, id)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(files, func(f speechFile) bool {
		st, err := os.Stat(f.Dest)
		return err == nil && st.Mode().IsRegular()
	}), nil
}

// speechState is the one pack download in flight, how the last one failed, and the pack server's bookkeeping.
type speechState struct {
	mu      sync.Mutex // the download fields, and every write of the saved choice
	pack    string     // the pack downloading; "" while idle
	lang    string
	files   []speechFile
	done    int // files of the download already installed
	cancel  context.CancelFunc
	ended   chan struct{}
	stopped bool // Shutdown: no new download

	failedPack, failure, failureCode string

	spawnMu sync.Mutex
	spawned config.Recognizer // the pack server's last spawn

	warmCtx    context.Context
	warmCancel context.CancelFunc
	warm       sync.WaitGroup
}

// progress is the download's bytes so far and in all. The caller holds mu.
func (s *speechState) progress() (got, total int64) {
	for i, f := range s.files {
		total += f.Size
		switch {
		case i < s.done:
			got += f.Size
		default:
			if st, err := os.Stat(f.part()); err == nil {
				got += min(st.Size(), f.Size)
			}
		}
	}
	return got, total
}

// startSpeechDownload downloads pack id for lang in the background, replacing any other download. The caller holds
// modelMu.
func (d *Daemon) startSpeechDownload(id, lang string) error {
	files, err := d.missingSpeechFiles(id)
	if err != nil {
		return err
	}
	d.speech.mu.Lock()
	running := d.speech.pack
	if running == id {
		d.speech.lang = lang
		d.speech.mu.Unlock()
		return nil
	}
	d.speech.mu.Unlock()
	// The space is checked first: a download that does not fit must leave the running one alone.
	var need int64 = notesDiskMargin
	for _, f := range files {
		need += f.diskNeed()
	}
	if err := d.checkFreeBytes(d.Cfg.ModelsDir(), need); err != nil {
		return err
	}
	d.stopSpeechDownload(true)
	if err := os.MkdirAll(d.Cfg.ModelsDir(), 0o755); err != nil {
		return err
	}
	d.speech.mu.Lock()
	defer d.speech.mu.Unlock()
	if d.speech.stopped {
		return errors.New("the daemon is shutting down")
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	d.speech.pack, d.speech.lang, d.speech.files, d.speech.done = id, lang, files, 0
	d.speech.cancel, d.speech.ended = cancel, ended
	d.speech.failedPack, d.speech.failure, d.speech.failureCode = "", "", ""
	d.log.Info("speech pack download started", slog.String("pack", id))
	go func() {
		defer close(ended)
		defer cancel()
		err := d.fetchSpeechFiles(ctx, files)
		d.finishSpeechDownload(ctx, id, err)
	}()
	return nil
}

// fetchSpeechFiles installs each file: download (resuming a partial one), check the pinned size and sha256, unpack
// beside the final name and rename.
func (d *Daemon) fetchSpeechFiles(ctx context.Context, files []speechFile) error {
	for _, f := range files {
		if err := fetchSpeechFile(ctx, f); err != nil {
			return err
		}
		d.speech.mu.Lock()
		d.speech.done++
		d.speech.mu.Unlock()
	}
	return nil
}

func fetchSpeechFile(ctx context.Context, f speechFile) error {
	pin := config.NotesMLXPack{URL: f.URL, SHA256: f.SHA256, Bytes: f.Size}
	if err := fetchNotesPack(ctx, pin, f.part()); err != nil {
		return err
	}
	gzf, err := os.Open(f.part())
	if err != nil {
		return err
	}
	defer func() { _ = gzf.Close() }()
	if err := verifyPinned(ctx, gzf, pin, "the speech model"); err != nil {
		if errors.Is(err, ErrNotesPackChecksum) {
			_ = os.Remove(f.part())
		}
		return err
	}
	if f.Raw {
		if err := gzf.Sync(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Rename(f.part(), f.Dest)
	}
	if _, err := gzf.Seek(0, io.SeekStart); err != nil { // the verified bytes, not a reopen by path
		return err
	}
	staging := f.Dest + ".part"
	defer func() { _ = os.Remove(staging) }() // gone already once renamed
	if err := gunzipTo(ctx, gzf, staging); err != nil {
		return fmt.Errorf("unpacking the speech model: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(staging, f.Dest); err != nil {
		return err
	}
	_ = os.Remove(f.part())
	return nil
}

func gunzipTo(ctx context.Context, r io.Reader, dest string) error {
	gz, err := gzip.NewReader(ctxReader{ctx, r})
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(gz, speechFileMaxUnpacked+1))
	if err == nil && n > speechFileMaxUnpacked {
		err = errors.New("the model unpacks to more than its limit")
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// finishSpeechDownload commits the pending choice on success, or records why the download failed. A cancelled one
// says nothing.
func (d *Daemon) finishSpeechDownload(ctx context.Context, id string, err error) {
	d.speech.mu.Lock()
	defer d.speech.mu.Unlock()
	d.speech.pack = ""
	switch {
	case err == nil:
		if ch := d.Cfg.SavedSpeechChoice(); ch != nil && ch.Pending != nil {
			if want, ok := d.Cfg.SpeechAssetFor(ch.Language); ok && want == id {
				if werr := d.writeSpeechChoice(&config.SpeechChoice{Language: ch.Language}); werr != nil {
					d.speech.failedPack, d.speech.failure, d.speech.failureCode = id, "The choice could not be saved.", "other"
					d.log.Warn("speech pack: the choice could not be saved", slog.Any("error", werr))
					return
				}
			}
		}
		d.log.Info("speech pack installed", slog.String("pack", id))
	case ctx.Err() == nil:
		d.speech.failedPack, d.speech.failureCode = id, notesPackFailureCode(err)
		d.speech.failure = "The download failed: " + publicMessage(err, d.Cfg.Home)
		d.log.Warn("speech pack download failed", slog.String("pack", id), slog.String("code", d.speech.failureCode), slog.Any("error", err))
	}
}

// stopSpeechDownload cancels the download in flight and waits for it; discard drops its partial files (a user's
// cancel), else they stay for the next try (a shutdown).
func (d *Daemon) stopSpeechDownload(discard bool) (stopped bool) {
	d.speech.mu.Lock()
	running, cancel, ended, files := d.speech.pack, d.speech.cancel, d.speech.ended, d.speech.files
	d.speech.mu.Unlock()
	if running == "" {
		return false
	}
	cancel()
	<-ended
	if discard {
		for _, f := range files {
			_ = os.Remove(f.part())
		}
	}
	return true
}

// stopSpeech ends the download (partials kept) and the server warm-ups, for Shutdown.
func (d *Daemon) stopSpeech() {
	d.speech.mu.Lock()
	d.speech.stopped = true
	d.speech.mu.Unlock()
	d.stopSpeechDownload(false)
	d.speech.warmCancel()
	d.speech.warm.Wait()
}

// ResumeSpeechDownload restarts the download a previous daemon did not finish: the user chose that language.
func (d *Daemon) ResumeSpeechDownload() {
	ch := d.Cfg.SavedSpeechChoice()
	if ch == nil || ch.Pending == nil || d.Cfg.STTLanguagesSet {
		return
	}
	id, ok := d.Cfg.SpeechAssetFor(ch.Language)
	d.modelMu.Lock()
	defer d.modelMu.Unlock()
	if !ok || d.Cfg.SpeechAssetInstalled(id) { // nothing to fetch, or installed and not yet committed
		d.speech.mu.Lock()
		defer d.speech.mu.Unlock()
		if err := d.writeSpeechChoice(&config.SpeechChoice{Language: ch.Language}); err != nil {
			d.log.Warn("speech pack: the choice could not be saved", slog.Any("error", err))
		}
		return
	}
	if err := d.startSpeechDownload(id, ch.Language); err != nil {
		d.speech.mu.Lock()
		d.speech.failedPack, d.speech.failure, d.speech.failureCode = id, err.Error(), "other"
		d.speech.mu.Unlock()
		d.log.Warn("speech pack download not resumed", slog.String("pack", id), slog.Any("error", err))
	}
}

// writeSpeechChoice stores the choice atomically; nil removes it. The caller holds speech.mu.
func (d *Daemon) writeSpeechChoice(ch *config.SpeechChoice) error {
	if ch == nil {
		err := os.Remove(d.Cfg.SpeechChoicePath())
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	raw, err := json.Marshal(ch)
	if err != nil {
		return err
	}
	return vproject.WriteAtomic(d.Cfg.SpeechChoicePath(), append(raw, '\n'), 0o600)
}

// --- HTTP -------------------------------------------------------------------

// speechLanguageGet is the answer of the speech language routes.
type speechLanguageGet struct {
	Language string `json:"language"`
	Source   string `json:"source"` // env | saved | system
	Locked   bool   `json:"locked"` // OX_SAY_STT_LANGUAGES sets the language
	// Recognizer is what recognizes the user's own language right now, English what recognizes English speech.
	Recognizer string           `json:"recognizer"`
	English    string           `json:"english_recognizer"`
	Pack       *speechPackState `json:"pack,omitempty"` // absent when the language needs no pack
	Languages  []speechLanguage `json:"languages"`
}

// speechPackState is the selected language's pack.
type speechPackState struct {
	ID    string `json:"id"`
	State string `json:"state"` // installed | missing | downloading | failed
	// DoneBytes and TotalBytes are the download's progress; TotalBytes alone is what a missing pack would download.
	DoneBytes  int64  `json:"done_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	Error      string `json:"error,omitempty"`
	Code       string `json:"code,omitempty"` // checksum | disk_full | network | server | other
}

// speechLanguage is one selectable language.
type speechLanguage struct {
	Code        string `json:"code"`
	NativeName  string `json:"native_name"`
	EnglishName string `json:"english_name"`
	Recognizer  string `json:"recognizer"` // parakeet | gigaam | tinyasr
	Pack        string `json:"pack,omitempty"`
	// DownloadBytes is what choosing this language would download.
	DownloadBytes int64 `json:"download_bytes"`
	// Installed: the files of its recognizer are in place.
	Installed bool `json:"installed"`
}

func englishName(tag string) string {
	t, err := language.Parse(tag)
	if err != nil {
		return tag
	}
	if n := display.English.Tags().Name(t); n != "" {
		return n
	}
	return tag
}

func (d *Daemon) speechLanguages() []speechLanguage {
	exists := func(p string) bool { _, ok := fileSize(p); return ok }
	var out []speechLanguage
	for _, code := range config.ParakeetLanguages() {
		l := speechLanguage{Code: code, EnglishName: englishName(code), NativeName: display.Self.Name(language.Make(code)),
			Recognizer: config.RecognizerParakeet, Installed: exists(d.Cfg.STTModel)}
		if code == "ru" {
			l.Recognizer, l.Installed = config.RecognizerGigaAM, exists(d.Cfg.STTGigaAMModel)
			if id, ok := d.Cfg.SpeechAssetFor(code); ok {
				l.Pack, l.DownloadBytes = id, d.missingBytes(id)
			}
		}
		out = append(out, l)
	}
	cat, err := speechpacks.Load()
	if err != nil {
		d.log.Warn("speech pack catalog", slog.Any("error", err))
		return out
	}
	seen := map[string]bool{}
	for _, p := range cat.Packs {
		missing := d.missingBytes(p.ID)
		for _, l := range p.Languages {
			if _, _, ok := config.SpeechPackFor(l.Code); !ok || seen[l.Code] {
				continue // Parakeet's language, or listed by an earlier pack
			}
			seen[l.Code] = true
			out = append(out, speechLanguage{
				Code: l.Code, NativeName: l.Name, EnglishName: englishName(l.Tag),
				Recognizer: config.RecognizerTinyASR, Pack: p.ID,
				DownloadBytes: missing, Installed: d.Cfg.SpeechPackInstalled(p.ID),
			})
		}
	}
	slices.SortFunc(out, func(a, b speechLanguage) int { return strings.Compare(a.EnglishName, b.EnglishName) })
	return out
}

// missingBytes is what installing id would still download.
func (d *Daemon) missingBytes(id string) (n int64) {
	files, err := d.missingSpeechFiles(id)
	if err != nil {
		d.log.Warn("speech model pins", slog.Any("error", err))
		return 0
	}
	for _, f := range files {
		n += f.Size
	}
	return n
}

// speechPackState is the state of the pack the selected language needs.
func (d *Daemon) speechPackState(id string) *speechPackState {
	s := &speechPackState{ID: id, State: "installed"}
	d.speech.mu.Lock()
	defer d.speech.mu.Unlock()
	if d.speech.pack == id {
		s.State = "downloading"
		s.DoneBytes, s.TotalBytes = d.speech.progress()
		return s
	}
	if d.Cfg.SpeechAssetInstalled(id) {
		return s
	}
	s.State, s.TotalBytes = "missing", d.missingBytes(id)
	if d.speech.failedPack == id {
		s.State, s.Error, s.Code = "failed", d.speech.failure, d.speech.failureCode
	}
	return s
}

func (d *Daemon) speechLanguageStatus() speechLanguageGet {
	r := d.Cfg.Route()
	out := speechLanguageGet{
		Language: r.Language, Source: r.Source, Locked: r.Source == config.SpeechSourceEnv,
		Recognizer: r.Main.ID, English: r.Main.ID, Languages: d.speechLanguages(),
	}
	// GigaAM without its model: the backup is what answers.
	if r.Backup != nil && r.Main.ID == config.RecognizerGigaAM && !d.Cfg.SpeechAssetInstalled(config.RecognizerGigaAM) {
		out.Recognizer, out.English = r.Backup.ID, r.Backup.ID
	}
	if r.Pack != nil {
		out.Recognizer = r.Pack.ID
		if r.Pack.English {
			out.English = r.Pack.ID
		}
	}
	if id, ok := d.Cfg.SpeechAssetFor(r.Language); ok {
		out.Pack = d.speechPackState(id)
		if now := d.Cfg.Route(); out.Pack.State == "installed" && now.Effective != r.Effective {
			return d.speechLanguageStatus() // the download committed the choice between the two reads
		}
	}
	return out
}

func (d *Daemon) speechRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/speech/language", d.handleSpeechLanguageGet)
	mux.HandleFunc("PUT /v1/speech/language", d.handleSpeechLanguagePut)
	mux.HandleFunc("DELETE /v1/speech/language/download", d.handleSpeechDownloadCancel)
}

func (d *Daemon) handleSpeechLanguageGet(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, d.speechLanguageStatus())
}

// canonicalSpeechCode is the code as the catalog spells it, "" when no recognizer serves it.
func canonicalSpeechCode(code string) string {
	if _, l, ok := config.SpeechPackFor(code); ok {
		return l.Code
	}
	if config.SpeechLanguageKnown(code) {
		return strings.ToLower(code)
	}
	return ""
}

// handleSpeechLanguagePut saves the chosen language and starts the download of its pack when it is missing: 200 once
// the choice is in effect, 202 while the pack downloads (until then the previous recognizer keeps answering).
func (d *Daemon) handleSpeechLanguagePut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Language string `json:"language"`
	}
	if err := decodeStrict(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, `The request body must be a JSON object like {"language":"tr"}.`)
		return
	}
	code := canonicalSpeechCode(req.Language)
	if code == "" {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("No speech recognizer for the language %q.", req.Language))
		return
	}
	pending, err := d.chooseSpeechLanguage(code)
	var me *modelError
	switch {
	case errors.As(err, &me):
		writeErr(w, me.status, me.msg)
		return
	case errors.Is(err, ErrNotesInstall):
		writeErr(w, http.StatusInsufficientStorage, strings.TrimPrefix(err.Error(), ErrNotesInstall.Error()+": "))
		return
	case err != nil:
		d.log.Warn("speech language: cannot save the choice", slog.Any("error", err))
		writeErr(w, http.StatusInternalServerError, "The choice could not be saved. Details are in the ox-say log.")
		return
	}
	d.stopUnusedPackServer(r.Context())
	status := http.StatusOK
	if pending {
		status = http.StatusAccepted
	}
	writeJSON(w, status, d.speechLanguageStatus())
}

func (d *Daemon) chooseSpeechLanguage(code string) (pending bool, err error) {
	d.modelMu.Lock()
	defer d.modelMu.Unlock()
	route := d.Cfg.Route()
	asset, needs := d.Cfg.SpeechAssetFor(code)
	download := needs && !d.Cfg.SpeechAssetInstalled(asset)
	if route.Source == config.SpeechSourceEnv {
		// The setting names the language; its pack is still downloaded only on request, which this is.
		if !strings.EqualFold(canonicalSpeechCode(route.Language), code) {
			return false, &modelError{http.StatusConflict, "The speech language is set by OX_SAY_STT_LANGUAGES; change it there."}
		}
		if download {
			return true, d.startSpeechDownload(asset, code)
		}
		return false, nil
	}
	old := d.Cfg.SavedSpeechChoice()
	choice := &config.SpeechChoice{Language: code}
	if download {
		p := &config.SpeechPending{Effective: route.Effective}
		if route.Source == config.SpeechSourceSystem && route.Main.ID == config.RecognizerParakeet &&
			route.Effective == "ru" {
			p.Effective = "en" // a pinned model or another listed language: Parakeet alone answers
		}
		switch {
		case old != nil && old.Pending != nil:
			p.Saved = old.Pending.Saved
		case old != nil:
			p.Saved = old.Language
		}
		choice.Pending = p
		// The download starts first: a full disk must leave the old choice as it was.
		if err := d.startSpeechDownload(asset, code); err != nil {
			return false, err
		}
	} else {
		d.stopSpeechDownload(true)
	}
	d.speech.mu.Lock()
	defer d.speech.mu.Unlock()
	// The download may have ended, and found no pending choice, before this write.
	if download && d.Cfg.SpeechAssetInstalled(asset) {
		choice.Pending, download = nil, false
	}
	return download, d.writeSpeechChoice(choice)
}

// handleSpeechDownloadCancel cancels the pack download and restores the choice it was replacing.
func (d *Daemon) handleSpeechDownloadCancel(w http.ResponseWriter, _ *http.Request) {
	d.modelMu.Lock()
	defer d.modelMu.Unlock()
	stopped := d.stopSpeechDownload(true)
	d.speech.mu.Lock()
	d.speech.failedPack, d.speech.failure, d.speech.failureCode = "", "", ""
	var err error
	ch := d.Cfg.SavedSpeechChoice()
	if ch != nil && ch.Pending != nil {
		var restore *config.SpeechChoice
		if ch.Pending.Saved != "" {
			restore = &config.SpeechChoice{Language: ch.Pending.Saved}
		}
		err = d.writeSpeechChoice(restore)
	}
	d.speech.mu.Unlock()
	switch {
	case err != nil:
		d.log.Warn("speech language: cannot restore the choice", slog.Any("error", err))
		writeErr(w, http.StatusInternalServerError, "The choice could not be restored. Details are in the ox-say log.")
	case !stopped && (ch == nil || ch.Pending == nil):
		writeErr(w, http.StatusNotFound, "no speech pack download to cancel")
	default:
		writeJSON(w, http.StatusOK, d.speechLanguageStatus())
	}
}

// --- /v1/models rows ---------------------------------------------------------

// speechPackDefs are the rows of the packs that are installed, selected or downloading.
func (d *Daemon) speechPackDefs() []modelDef {
	cat, err := speechpacks.Load()
	if err != nil {
		return nil
	}
	route := d.Cfg.Route()
	selected, _, _ := config.SpeechPackFor(route.Language)
	d.speech.mu.Lock()
	downloading := d.speech.pack
	d.speech.mu.Unlock()
	var defs []modelDef
	for _, p := range cat.Packs {
		_, installed := fileSize(d.Cfg.SpeechPackPath(p.ID))
		if !installed && p.ID != selected.ID && p.ID != downloading {
			continue
		}
		defs = append(defs, modelDef{
			id:      "tinyasr-" + p.ID,
			entry:   func(d *Daemon) modelEntry { return d.speechPackEntry(p) },
			removal: d.speechPackRemoval(p.ID),
		})
	}
	return defs
}

func (d *Daemon) speechPackEntry(p speechpacks.Pack) modelEntry {
	names := make([]string, 0, len(p.Languages))
	for _, l := range p.Languages {
		if n := englishName(l.Tag); !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	size, ok := fileSize(d.Cfg.SpeechPackPath(p.ID))
	if !ok {
		size = p.Size
	}
	route := d.Cfg.Route()
	d.speech.mu.Lock()
	installing := d.speech.pack == p.ID
	d.speech.mu.Unlock()
	return modelEntry{
		ID: "tinyasr-" + p.ID, Kind: "transcribe", Name: "TinyASR " + strings.Join(names, ", "),
		Bytes: size, Installed: d.Cfg.SpeechPackInstalled(p.ID), Supported: true,
		Default: route.Pack != nil && route.Pack.Pack == p.ID, Installing: installing,
	}
}

func (d *Daemon) speechPackRemoval(id string) *modelRemoval {
	return &modelRemoval{
		file:   func(d *Daemon) string { return d.Cfg.SpeechPackPath(id) },
		pinned: "tinyasr-" + id + ".tzf",
		busy: func(d *Daemon) string {
			r := d.Cfg.Route()
			selected, _, _ := config.SpeechPackFor(r.Language)
			switch {
			case selected.ID == id || (r.Pack != nil && r.Pack.Pack == id):
				return "This pack serves the selected speech language. Choose another language first."
			case d.packSessions(id) > 0:
				return "A dictation is using this pack. Try again when it has ended."
			}
			return ""
		},
		engine: func(d *Daemon) *engine.Supervisor {
			if d.packSpawned().Pack == id {
				return d.PackSup
			}
			return nil
		},
		after: (*Daemon).removeUnusedLID,
	}
}

// removeUnusedLID drops the language identification model once no installed pack runs with it.
func (d *Daemon) removeUnusedLID() {
	cat, err := speechpacks.Load()
	if err != nil {
		return
	}
	for _, p := range cat.Packs {
		if _, ok := fileSize(d.Cfg.SpeechPackPath(p.ID)); ok && config.PackNeedsLID(p.ID) {
			return
		}
	}
	d.speech.mu.Lock()
	defer d.speech.mu.Unlock()
	if d.speech.pack != "" {
		return
	}
	if err := os.Remove(d.Cfg.SpeechLIDPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		d.log.Warn("cannot remove the language identification model", slog.Any("error", err))
	}
}
