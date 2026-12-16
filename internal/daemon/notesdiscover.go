package daemon

// Before OxSay spawns its own notes model, it FINDS a model server that is already running on this Mac and uses
// it: a second model would not fit the memory beside one that is already loaded, and the daemon's own child must
// never fail on a port the user's server holds (oMLX on the default notes port is the case that started this).
//
// The resolution order, decided per notes call:
//  1. OX_SAY_NOTES_URL set (config): that loopback server, with OX_SAY_NOTES_MODEL_ID and the optional
//     OX_SAY_NOTES_KEY_FILE read per call.
//  2. Otherwise a running oMLX owned by this user is discovered: a process whose executable path names oMLX and
//     that listens on a loopback TCP port (notesdiscover_darwin.go reads the process table; every other build
//     finds nothing), whose settings.json port is one of its listening ports, and whose /api/status names a
//     model. The first LOADED model wins — asking a server for a model it has not loaded would evict the
//     user's; with none loaded, its default_model.
//  3. Nothing found: the daemon's own child, unchanged.
//
// A discovery is memoised for notesDiscoverTTL, found or not, so the process scan runs at most once per window
// however many notes calls or /status polls ask; a failed call against a discovered server forgets it, so the
// next call scans again.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

const (
	// notesDiscoverTTL is how long a discovery — found or not — stands before the next notes call scans again.
	notesDiscoverTTL = 30 * time.Second
	// notesHowConfig and notesHowDiscovered say how a notes call's server was found; the per-call INFO line and
	// /status report them.
	notesHowConfig      = "config"
	notesHowDiscovered  = "discovered"
	notesEngineExternal = "external"
	// notesEngineLocal is the reachability route's answer for a Mac with no external notes server: the app keeps
	// using /status for the local child; this route says nothing about it.
	notesEngineLocal = "local"
	// notesReachableTimeout bounds the pinned server's /v1/models probe.
	notesReachableTimeout = 2 * time.Second
	// notesChatConfirmTimeout bounds the one chat completion that confirms a model the pinned list did not name.
	notesChatConfirmTimeout = 6 * time.Second
	// The pinned probe's refusal reasons, in the words the app shows.
	notesReachableUnreachable    = "unreachable"
	notesReachableModelNotServed = "model_not_served"
	notesReachableKeyUnreadable  = "key_unreadable"
	// notesReachableNotDiscovered is the route's answer when its memo holds no discovery. The route never starts a
	// process scan (notesDiscover takes no context), so a cold memo reads as "not yet", not as "no server".
	notesReachableNotDiscovered = "not_discovered_yet"
)

// notesDiscoverProc is one candidate the process lister found: a process of this uid whose executable path names
// oMLX (case-insensitive) and that listens on a loopback TCP port, with its argv, the environment the kernel
// left in the process's KERN_PROCARGS2 blob, the file paths it keeps open, and those ports.
type notesDiscoverProc struct {
	PID       int
	Exe       string
	Argv      []string
	Env       []string
	OpenFiles []string
	Ports     []int
}

// notesDiscoverSettings is what oMLX's settings.json says: the port its server binds and the bearer it accepts.
// The key is never logged, nor its length.
type notesDiscoverSettings struct {
	Port   int
	APIKey string
}

var (
	// notesDiscoverList lists the candidate processes (notesdiscover_darwin.go on macOS, nothing elsewhere);
	// a test replaces it.
	notesDiscoverList = notesDiscoverProcesses
	// notesDiscoverReadSettings reads <base>/settings.json; a test replaces it to inject a fault.
	notesDiscoverReadSettings = notesDiscoverSettingsFile
	// notesDiscoverStatusTimeout bounds the /api/status read of one discovery pass. A var so a test can shorten it.
	notesDiscoverStatusTimeout = 2 * time.Second
	// notesRouteTimeout bounds the whole reachability route: the pinned list read and its chat confirm, or the live
	// status read of a discovered server. A var so a test can shorten it.
	notesRouteTimeout = 8 * time.Second
)

// notesExternal is a notes model server that is already running: a notes call goes to it and no child is spawned
// beside it.
type notesExternal struct {
	// Base is the loopback base URL, without a trailing slash; meeting.HTTPChat appends /v1/chat/completions.
	Base string
	// Model is the model id the call names: the pinned one, or the model the server's /api/status names now.
	Model string
	// How says how the server was found: notesHowConfig or notesHowDiscovered.
	How string
	// Port is the discovered server's loopback port; its /api/status is re-read per call. 0 for a pinned server.
	Port int
	// Key reads the bearer per call: the pinned key file (config) or the key the discovery read (discovered).
	Key func() (string, error)
}

// notesDiscoverCache is the memo of one discovery pass, found or not. scanning/scanDone make the scan singleflight:
// the mutex itself is never held across the process-table, settings-file or HTTP I/O.
type notesDiscoverCache struct {
	mu         sync.Mutex
	at         time.Time
	found      *notesExternal
	scanning   bool
	scanDone   chan struct{}
	generation uint64
}

// notesExternalHTTP is the client for the running model server. Redirects are answers, never followed: a 307/308
// would re-POST the meeting transcript to the redirect target.
var notesExternalHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// notesPinnedExternal is the server OX_SAY_NOTES_URL pins, or nil when the variable is unset.
func (d *Daemon) notesPinnedExternal() *notesExternal {
	if d.Cfg.NotesURL == "" {
		return nil
	}
	return &notesExternal{Base: d.Cfg.NotesURL, Model: d.Cfg.NotesModelID, How: notesHowConfig,
		Key: notesPinnedKey(d.Cfg.NotesKeyFile)}
}

// commandSeparate reports whether command turns have a model server of their own: OX_SAY_COMMAND_URL is set and is
// not the notes server itself. Only then are they free of the notes model's local holds and slot — a command model
// that is the notes model (unset, or the same URL) shares its memory and its one request slot.
func (d *Daemon) commandSeparate() bool {
	return d.Cfg.CommandURL != "" && d.Cfg.CommandURL != d.Cfg.NotesURL
}

// commandModels is OX_SAY_COMMAND_MODEL_ID as an ordered fallback list (comma-separated); blanks are dropped.
func (d *Daemon) commandModels() []string {
	var out []string
	for _, m := range strings.Split(d.Cfg.CommandModelID, ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// commandPinnedExternal is the server OX_SAY_COMMAND_URL pins with its idx-th model of the fallback list, or nil
// when command turns use the notes model.
func (d *Daemon) commandPinnedExternal(idx int) *notesExternal {
	models := d.commandModels()
	if !d.commandSeparate() || idx >= len(models) {
		return nil
	}
	return &notesExternal{Base: d.Cfg.CommandURL, Model: models[idx], How: notesHowConfig,
		Key: notesPinnedKey(d.Cfg.CommandKeyFile)}
}

// notesExternalServer is the notes model server a notes call goes to without spawning a child: the pinned
// OX_SAY_NOTES_URL, else a running oMLX discovered on this Mac, else nil — the daemon's own child. A memoised
// discovery is re-read through /api/status here: the memo covers the process scan, never the model choice, so a
// model the user evicted inside the window is not named again.
func (d *Daemon) notesExternalServer(ctx context.Context) *notesExternal {
	if ext := d.notesPinnedExternal(); ext != nil {
		return ext
	}
	ext, justScanned := d.notesDiscoverCached(ctx)
	if ext == nil || justScanned {
		return ext
	}
	return d.notesRefreshDiscovered(ext)
}

// notesReachable is the answer of GET /v1/meetings/notes-model/reachable: whether the notes model server the
// daemon would use actually answers. The key never rides in it.
type notesReachable struct {
	Engine    string `json:"engine"` // external | local
	Reachable bool   `json:"reachable"`
	Model     string `json:"model"`
	Reason    string `json:"reason"` // "" when reachable; else a fixed token (see notesReachable* and http_<code>)
}

// notesModelReachable answers whether the notes model server answers, from live reads made inside ctx. The pinned
// OX_SAY_NOTES_URL gets one /v1/models probe through notesExternalHTTP (redirects are answers, never followed). A
// discovered oMLX gets one /api/status read here and is reachable only when that read succeeds: the discovery memo
// supplies its port and key, never proof of life, because notes calls keep the memo through transport failures on
// purpose. The route never starts a process scan, so a Mac whose memo is cold or expired answers engine "local",
// reason "not_discovered_yet"; the next notes call or scan fills the memo.
func (d *Daemon) notesModelReachable(ctx context.Context) notesReachable {
	if ext := d.notesPinnedExternal(); ext != nil {
		reachable, reason := notesPinnedProbe(ctx, ext)
		return notesReachable{Engine: notesEngineExternal, Reachable: reachable, Model: ext.Model, Reason: reason}
	}
	ext := d.notesExternalKnown()
	if ext == nil {
		return notesReachable{Engine: notesEngineLocal, Reason: notesReachableNotDiscovered}
	}
	model, reason := notesDiscoveredProbe(ctx, ext)
	if reason != "" {
		return notesReachable{Engine: notesEngineExternal, Reachable: false, Model: ext.Model, Reason: reason}
	}
	return notesReachable{Engine: notesEngineExternal, Reachable: true, Model: model}
}

// notesDiscoveredProbe is the live read of a memoised oMLX: its /api/status, on the memo's port with the memo's key,
// bounded by ctx. It returns the model the server names now, or a fixed reason: "key_unreadable"; "unreachable" for
// a transport error, a timeout or an undecodable answer; "http_<code>" for a status other than 200;
// "model_not_served" when the answer names no model. The key never leaves this function.
func notesDiscoveredProbe(ctx context.Context, ext *notesExternal) (string, string) {
	key, err := ext.Key()
	if err != nil {
		return "", notesReachableKeyUnreadable
	}
	model, err := notesLoadedModelCtx(ctx, ext.Port, key)
	if err == nil {
		return model, ""
	}
	var statusErr *notesStatusHTTPError
	switch {
	case errors.As(err, &statusErr):
		return "", "http_" + strconv.Itoa(statusErr.code)
	case errors.Is(err, errNotesStatusNoModel):
		return "", notesReachableModelNotServed
	default:
		return "", notesReachableUnreachable
	}
}

// notesPinnedProbe is the pinned server's live check. The /v1/models list is read first: a non-200 answer is its
// reason, an undecodable list is model_not_served (unreachable when the deadline cut it), and a list naming ext.Model
// is reachable with no further request. A list that does not name the model is not final: a server may serve the
// model under an alias its list omits, so one minimal chat completion asks the server itself
// (notesPinnedChatConfirm). The reason is a fixed token, never the key or any value derived from it.
func notesPinnedProbe(ctx context.Context, ext *notesExternal) (bool, string) {
	key, err := ext.Key()
	if err != nil {
		return false, notesReachableKeyUnreadable
	}
	listed, reason := notesPinnedList(ctx, ext, key)
	if reason != "" {
		return false, reason
	}
	if listed {
		return true, ""
	}
	return notesPinnedChatConfirm(ctx, ext, key)
}

// notesPinnedList is the pinned server's one /v1/models GET. It returns listed=true when the list names ext.Model,
// listed=false with no reason when the list answers but does not name it, and a fixed reason when no usable list
// came back.
func notesPinnedList(ctx context.Context, ext *notesExternal, key string) (bool, string) {
	probeCtx, cancel := context.WithTimeout(ctx, notesReachableTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, ext.Base+"/v1/models", nil)
	if err != nil {
		return false, notesReachableUnreachable
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := notesExternalHTTP.Do(req)
	if err != nil {
		return false, notesReachableUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, "http_" + strconv.Itoa(resp.StatusCode)
	}
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&models); err != nil {
		if probeCtx.Err() != nil { // the deadline cut the body short: the model list was never obtained
			return false, notesReachableUnreachable
		}
		return false, notesReachableModelNotServed
	}
	for _, m := range models.Data {
		if m.ID == ext.Model {
			return true, ""
		}
	}
	return false, ""
}

// notesPinnedChatConfirm asks the pinned server to answer one minimal chat completion for ext.Model, the alias case:
// a server that serves the model under another id in /v1/chat/completions. 200 is reachable; 400 or 404 whose body
// names the model is model_not_served; any other status is http_<code>; a transport error or the route deadline is
// unreachable. The reply is never read or kept, and the key rides only in the Authorization header.
func notesPinnedChatConfirm(ctx context.Context, ext *notesExternal, key string) (bool, string) {
	chatCtx, cancel := context.WithTimeout(ctx, notesChatConfirmTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]any{
		"model":      ext.Model,
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
	})
	if err != nil {
		return false, notesReachableUnreachable
	}
	req, err := http.NewRequestWithContext(chatCtx, http.MethodPost, ext.Base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return false, notesReachableUnreachable
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := notesExternalHTTP.Do(req)
	if err != nil {
		return false, notesReachableUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		// oMLX commits 200 headers once a request runs past ~2 s and may then write an error object under them
		// (internal/meeting/chat.go): only a completed body with at least one choice proves the model answers.
		var reply struct {
			Choices []*struct {
				// The notes client's own shape (meeting.chatMessage): a content that is not a string fails the decode.
				// Content may be empty: a reasoning model spends the one-token ping on reasoning_content.
				Message *struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply); err != nil {
			if chatCtx.Err() != nil {
				return false, notesReachableUnreachable
			}
			return false, "http_200"
		}
		if len(reply.Choices) == 0 || reply.Choices[0] == nil || reply.Choices[0].Message == nil ||
			reply.Choices[0].Message.Role != "assistant" || (len(reply.Error) > 0 && string(reply.Error) != "null") {
			return false, "http_200"
		}
		return true, ""
	case http.StatusBadRequest, http.StatusNotFound:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if chatCtx.Err() != nil { // the deadline cut the body short: classify nothing from partial bytes
			return false, notesReachableUnreachable
		}
		if strings.Contains(strings.ToLower(string(msg)), "model") {
			return false, notesReachableModelNotServed
		}
	}
	return false, "http_" + strconv.Itoa(resp.StatusCode)
}

// handleNotesModelReachable answers GET /v1/meetings/notes-model/reachable for the app's Settings: one live probe of
// the external server under a route deadline, never a process scan and never a start of the daemon's own child, and
// the key never leaves the daemon.
func (d *Daemon) handleNotesModelReachable(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), notesRouteTimeout)
	defer cancel()
	writeJSON(w, http.StatusOK, d.notesModelReachable(ctx))
}

// notesExternalKnown is the external server /status may report without any I/O: the pinned one, or the discovery
// already in the memo. It never starts a scan; a Mac whose notes call has not looked yet reports its local engine.
func (d *Daemon) notesExternalKnown() *notesExternal {
	if ext := d.notesPinnedExternal(); ext != nil {
		return ext
	}
	d.notesDisc.mu.Lock()
	defer d.notesDisc.mu.Unlock()
	if !d.notesDisc.at.IsZero() && time.Since(d.notesDisc.at) < notesDiscoverTTL {
		return d.notesDisc.found
	}
	return nil
}

// notesRefreshDiscovered re-reads a memoised server's /api/status and returns a copy naming the model the server
// serves now. The memo is updated to the same answer. A transport failure or timeout keeps the memoised server —
// spawning the local child beside a server that is merely busy or briefly unreachable is the worse outcome. The
// memo is dropped only when the re-read proves the discovery unusable: the key is refused, or a good status names
// no model at all.
func (d *Daemon) notesRefreshDiscovered(ext *notesExternal) *notesExternal {
	key, err := ext.Key()
	if err != nil {
		d.notesDiscoverInvalidate(ext)
		return nil
	}
	model, statusErr := notesLoadedModel(ext.Port, key)
	if statusErr != nil {
		if notesStatusDropsDiscovery(statusErr) {
			d.notesDiscoverInvalidate(ext)
			return nil
		}
		return ext
	}
	refreshed := *ext
	refreshed.Model = model
	d.notesDisc.mu.Lock()
	if notesSameExternal(d.notesDisc.found, ext) {
		d.notesDisc.found = &refreshed
	}
	d.notesDisc.mu.Unlock()
	return &refreshed
}

// notesSameExternal reports whether two discoveries name the same server instance for cache replacement purposes.
func notesSameExternal(a, b *notesExternal) bool {
	return a != nil && b != nil && a.How == b.How && a.Base == b.Base && a.Port == b.Port
}

// notesDiscoverInvalidate drops ext's memo only when it is still the memo: a newer scan's answer is never lost to
// an older call's failure.
func (d *Daemon) notesDiscoverInvalidate(ext *notesExternal) {
	d.notesDisc.mu.Lock()
	if notesSameExternal(d.notesDisc.found, ext) {
		d.notesDisc.at = time.Time{}
		d.notesDisc.found = nil
	}
	d.notesDisc.mu.Unlock()
}

// notesDiscoverCached is notesDiscover behind the 30 s memo: the process scan runs at most once per window, a
// "nothing found" included. The scan is singleflight, and its process-table, settings-file and HTTP I/O run outside
// notesDisc.mu, so a forget or a status read never parks behind a slow candidate. The bool is true when the answer
// came from a scan that finished during this call (its /api/status read is already current). A waiter whose context
// ends does not take the scan's answer: the call it was for is already gone.
func (d *Daemon) notesDiscoverCached(ctx context.Context) (*notesExternal, bool) {
	d.notesDisc.mu.Lock()
	startGeneration := d.notesDisc.generation
	for {
		if !d.notesDisc.at.IsZero() && time.Since(d.notesDisc.at) < notesDiscoverTTL {
			found := d.notesDisc.found
			justScanned := d.notesDisc.generation != startGeneration
			d.notesDisc.mu.Unlock()
			return found, justScanned
		}
		if d.notesDisc.scanning {
			done := d.notesDisc.scanDone
			d.notesDisc.mu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return nil, false
			}
			d.notesDisc.mu.Lock()
			continue
		}
		return d.notesDiscoverSingleflightLocked()
	}
}

// notesDiscoverSingleflightLocked starts the scan with notesDisc.mu held. Its cleanup is a defer, so a panic in
// the scan can still poison the process but cannot leave every later caller parked behind scanning=true.
func (d *Daemon) notesDiscoverSingleflightLocked() (*notesExternal, bool) {
	d.notesDisc.scanning = true
	done := make(chan struct{})
	d.notesDisc.scanDone = done
	d.notesDisc.mu.Unlock()

	defer func() {
		d.notesDisc.mu.Lock()
		d.notesDisc.scanning = false
		d.notesDisc.scanDone = nil
		close(done)
		d.notesDisc.mu.Unlock()
	}()
	found := d.notesDiscover()

	d.notesDisc.mu.Lock()
	d.notesDisc.at, d.notesDisc.found = time.Now(), found
	d.notesDisc.generation++
	d.notesDisc.mu.Unlock()
	return found, true
}

// notesDiscoverForget drops the memo so the next notes call scans again: a call that failed against a discovered
// server must not keep asking the server that just died, and a server that starts afterwards must be found.
func (d *Daemon) notesDiscoverForget() {
	d.notesDisc.mu.Lock()
	d.notesDisc.at = time.Time{}
	d.notesDisc.found = nil
	d.notesDisc.mu.Unlock()
}

// notesDiscover walks the candidates and returns the first one that can serve a notes call, or nil. The lister's
// contract is the filter (this uid, an executable path naming oMLX, a loopback listening port); discovery adds
// what only the daemon knows — the pidfile of its own notes child, which is never a foreign server — and the
// settings and status checks that make a candidate one OxSay may use.
func (d *Daemon) notesDiscover() *notesExternal {
	procs, err := notesDiscoverList()
	if err != nil || len(procs) == 0 {
		return nil
	}
	own := d.notesOwnChildPID()
	for _, p := range procs {
		if p.PID <= 0 {
			d.notesDiscoverSkip(p, "invalid_pid")
			continue
		}
		if p.PID == own {
			d.notesDiscoverSkip(p, "own_child")
			continue
		}
		if len(p.Ports) == 0 {
			d.notesDiscoverSkip(p, "no_loopback_port")
			continue
		}
		// Every candidate base the process attests, not just the first: a base whose settings name a port this
		// process does not listen on is another server's (or stale) file, and a later open-file base may be the
		// one this process serves. The skip reason logged when none wins is the FIRST candidate's, read in the
		// same pass that tried the bases (#778).
		set, skip, ok := notesBaseServingPort(p, notesBaseCandidates(p))
		if !ok {
			d.notesDiscoverSkip(p, skip)
			continue
		}
		model, statusErr := notesLoadedModel(set.Port, set.APIKey)
		if statusErr != nil {
			d.notesDiscoverSkip(p, "status_without_model")
			continue
		}
		key := set.APIKey
		return &notesExternal{Base: "http://127.0.0.1:" + strconv.Itoa(set.Port), Model: model, How: notesHowDiscovered,
			Port: set.Port, Key: func() (string, error) { return key, nil }}
	}
	return nil
}

// notesDiscoverSkip logs one line for one skipped candidate. The reason is a fixed token, never settings.json's
// key or any value derived from it. Only own_child is routine (the daemon's own notes child, skipped by design):
// it logs at Debug. Every other reason is actionable — a 401 from a server started with --api-key, a stale or
// foreign settings.json — and production runs at Info, so those log at Info (#773).
func (d *Daemon) notesDiscoverSkip(p notesDiscoverProc, reason string) {
	level := slog.LevelInfo
	if reason == "own_child" {
		level = slog.LevelDebug
	}
	d.log.Log(context.Background(), level, "notes: skipping a running model server candidate",
		slog.Int("pid", p.PID), slog.String("reason", reason))
}

// notesOwnChildPID is the pid of the daemon's own notes child, from the engine's pidfile ("<pid> <token>
// <bin>" or a bare "<pid>"): discovery must not mistake it for a foreign server. 0 when no child lives.
func (d *Daemon) notesOwnChildPID() int {
	raw, err := os.ReadFile(filepath.Join(d.Cfg.RunDir(), "notes.pid"))
	if err != nil {
		return 0
	}
	f := strings.Fields(string(raw))
	if len(f) == 0 {
		return 0
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil {
		return 0
	}
	return pid
}

// notesBaseCandidates is every oMLX base path a candidate runs with, in order: the --base-path value in its
// argv, then OMLX_BASE_PATH in the environment the kernel left in its KERN_PROCARGS2 blob (oMLX reads that
// variable), then every base its open files name (oMLX keeps <base>/logs/… and its settings open), and only
// when that list is otherwise empty the ~/.omlx default (notesBaseFromArgv), oMLX's own last resort. The bases
// are deduplicated, order kept.
func notesBaseCandidates(p notesDiscoverProc) []string {
	var out []string
	add := func(base string) {
		if base != "" && !slices.Contains(out, base) {
			out = append(out, base)
		}
	}
	add(notesBaseFromArgvFlag(p.Argv))
	add(notesBaseFromEnv(p.Env))
	for _, base := range notesBasesFromOpenFiles(p.OpenFiles) {
		add(base)
	}
	if len(out) == 0 {
		add(notesBaseFromArgv(p.Argv)) // ~/.omlx, oMLX's own default: the last resort
	}
	return out
}

// notesBaseServingPort reads each candidate base's settings.json once per base and returns the first whose port
// is >= 1 and is one of the process's listening ports — the base the process serves. ok is false when no
// candidate wins, and skip is then why the FIRST candidate's read failed — settings_unreadable, or
// settings_port_missing when its port is < 1, or settings_port_mismatch otherwise — or settings_unreadable
// when there are no candidates, so the logged reason is always about the same pass that decided the outcome.
func notesBaseServingPort(p notesDiscoverProc, bases []string) (set notesDiscoverSettings, skip string, ok bool) {
	if len(bases) == 0 {
		return notesDiscoverSettings{}, "settings_unreadable", false
	}
	for i, base := range bases {
		set, err := notesDiscoverReadSettings(base)
		if i == 0 {
			switch {
			case err != nil:
				skip = "settings_unreadable"
			case set.Port < 1:
				skip = "settings_port_missing"
			default:
				skip = "settings_port_mismatch"
			}
		}
		if err == nil && set.Port >= 1 && slices.Contains(p.Ports, set.Port) {
			return set, "", true
		}
	}
	return notesDiscoverSettings{}, skip, false
}

// notesBaseFromArgv is the oMLX base path a process runs with: the value after --base-path in its argv, else
// ~/.omlx, oMLX's own default. oMLX rewrites its process title to "omlx-server", and the kernel keeps no argv
// for a rewritten title — notesBaseCandidates is what asks the environment and the open files in between.
func notesBaseFromArgv(argv []string) string {
	if base := notesBaseFromArgvFlag(argv); base != "" {
		return base
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".omlx")
	}
	return ""
}

// notesBaseFromArgvFlag is the --base-path value in a process's argv in either form ("--base-path X" or
// "--base-path=X"), or "" when the argv carries none — a rewritten process title carries no arguments at all.
func notesBaseFromArgvFlag(argv []string) string {
	for i, a := range argv {
		if a == "--base-path" && i+1 < len(argv) {
			return argv[i+1]
		}
		if base, ok := strings.CutPrefix(a, "--base-path="); ok && base != "" {
			return base
		}
	}
	return ""
}

// notesBaseFromEnv is the OMLX_BASE_PATH a process started with: oMLX reads the variable (settings.py and the
// mac app's AppConfig both honour it), and the kernel leaves the start's environment in the process's
// KERN_PROCARGS2 blob. The value is a directory path, never logged.
func notesBaseFromEnv(env []string) string {
	for _, e := range env {
		if base, ok := strings.CutPrefix(e, "OMLX_BASE_PATH="); ok {
			if base = strings.TrimSpace(base); base != "" {
				return base
			}
		}
	}
	return ""
}

// notesBasesFromOpenFiles is every base the process's open files name, in order and deduplicated: each open
// path that sits directly under a base in a known oMLX file (settings.json, usage.sqlite3, …) or under
// <base>/logs/, and whose <base>/settings.json exists. An open file alone does not name a base — only these
// oMLX files do — and a base without a settings.json is not one this discovery can read a port from, so the
// scan moves on. More than one base may qualify: the process can have files open under several bases, and only
// the settings' port says which one this process serves.
func notesBasesFromOpenFiles(paths []string) []string {
	var out []string
	for _, path := range paths {
		base, ok := notesBaseOfOpenFile(path)
		if !ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(base, "settings.json")); err != nil {
			continue
		}
		if !slices.Contains(out, base) {
			out = append(out, base)
		}
	}
	return out
}

// notesBaseOfOpenFile maps one open file path to the oMLX base it sits in: the files oMLX keeps directly under
// its base (settings.json and friends) name their directory, and the files under <base>/logs/ name the
// grandparent. Everything else — the app bundle, the python runtime, a stdout log in /tmp — names no base.
func notesBaseOfOpenFile(path string) (string, bool) {
	dir, name := filepath.Dir(path), filepath.Base(path)
	switch name {
	case "settings.json", "model_settings.json", "stats.json",
		"usage.sqlite3", "usage.sqlite3-wal", "usage.sqlite3-shm":
		return dir, true
	}
	if filepath.Base(dir) == "logs" {
		return filepath.Dir(dir), true
	}
	return "", false
}

// notesDiscoverSettingsFile reads oMLX's settings.json under base: server.port and auth.api_key. A missing or
// unreadable file is an error the caller skips the candidate on; the key never leaves this value.
func notesDiscoverSettingsFile(base string) (notesDiscoverSettings, error) {
	if base == "" {
		return notesDiscoverSettings{}, errors.New("no oMLX base path")
	}
	raw, err := os.ReadFile(filepath.Join(base, "settings.json"))
	if err != nil {
		return notesDiscoverSettings{}, err
	}
	var s struct {
		Server struct {
			Port int `json:"port"`
		} `json:"server"`
		Auth struct {
			APIKey string `json:"api_key"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return notesDiscoverSettings{}, err
	}
	return notesDiscoverSettings{Port: s.Server.Port, APIKey: strings.TrimSpace(s.Auth.APIKey)}, nil
}

// notesLoadedModel asks the server's /api/status which model to use: default_model when it is already loaded —
// the server's own preference costs no load — else the first LOADED one, because loading another would evict the
// user's model; with nothing loaded, default_model. The error classifies why no answer was usable: transport,
// HTTP status, undecodable body or a status naming no model at all.
func notesLoadedModel(port int, apiKey string) (string, error) {
	return notesLoadedModelCtx(context.Background(), port, apiKey)
}

// notesLoadedModelCtx is notesLoadedModel bounded by ctx as well as by notesDiscoverStatusTimeout.
func notesLoadedModelCtx(ctx context.Context, port int, apiKey string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, notesDiscoverStatusTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/status", port), nil)
	if err != nil {
		return "", err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := notesExternalHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", &notesStatusHTTPError{code: resp.StatusCode}
	}
	var st struct {
		Loaded  []json.RawMessage `json:"loaded_models"`
		Default json.RawMessage   `json:"default_model"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return "", err
	}
	loaded := notesModelIDs(st.Loaded)
	def := notesModelIDs([]json.RawMessage{st.Default})
	if len(loaded) > 0 {
		if len(def) > 0 && slices.Contains(loaded, def[0]) {
			return def[0], nil
		}
		return loaded[0], nil
	}
	if len(def) > 0 {
		return def[0], nil
	}
	return "", errNotesStatusNoModel
}

var errNotesStatusNoModel = errors.New("/api/status names no model")

type notesStatusHTTPError struct{ code int }

func (e *notesStatusHTTPError) Error() string { return fmt.Sprintf("/api/status answered %d", e.code) }

// notesStatusDropsDiscovery is whether a re-read error proves the memoised server cannot serve notes: its key is
// refused, or a good status names no model. Transport errors, timeouts and server errors say nothing about the
// server's model, so they keep the memo.
func notesStatusDropsDiscovery(err error) bool {
	if errors.Is(err, errNotesStatusNoModel) {
		return true
	}
	var statusErr *notesStatusHTTPError
	return errors.As(err, &statusErr) && (statusErr.code == http.StatusUnauthorized || statusErr.code == http.StatusForbidden)
}

// notesModelIDs is the model ids in a /api/status list, in order: an entry is a string, or an object naming its id.
func notesModelIDs(entries []json.RawMessage) []string {
	var out []string
	for _, e := range entries {
		if len(e) == 0 {
			continue
		}
		if e[0] == '"' {
			var s string
			if json.Unmarshal(e, &s) == nil && s != "" {
				out = append(out, s)
			}
			continue
		}
		var o struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Name  string `json:"name"`
		}
		if json.Unmarshal(e, &o) == nil {
			for _, id := range []string{o.ID, o.Model, o.Name} {
				if id != "" {
					out = append(out, id)
					break
				}
			}
		}
	}
	return out
}

// notesSplitProcArgs splits a KERN_PROCARGS2 blob: a little-endian int32 argc, the executable path, NUL padding
// to the word boundary, then exactly argc argv strings — never the environment that can follow, which the kernel
// leaves in the blob with the original argc still recorded.
func notesSplitProcArgs(raw []byte) (exe string, argv []string, err error) {
	exe, argv, _, err = notesSplitProcArgsEnv(raw)
	return exe, argv, err
}

// notesSplitProcArgsEnv is the same split with the environment: the KEY=VALUE chunks the kernel leaves in the
// blob after the argv (possibly behind the original argc and its argv). Discovery reads only OMLX_BASE_PATH out
// of it and never logs it; the argv never carries any of it.
func notesSplitProcArgsEnv(raw []byte) (exe string, argv, env []string, err error) {
	if len(raw) < 4 {
		return "", nil, nil, errors.New("short kern.procargs2 blob")
	}
	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	chunks := strings.Split(string(raw[4:]), "\x00")
	if chunks[0] == "" {
		return "", nil, nil, errors.New("kern.procargs2 blob carries no executable path")
	}
	exe = chunks[0]
	i := 1
	for ; i < len(chunks) && chunks[i] == ""; i++ { // the padding NULs before argv[0]
	}
	if argc < 0 {
		argc = 0
	}
	for ; i < len(chunks) && len(argv) < argc; i++ {
		argv = append(argv, chunks[i])
	}
	for ; i < len(chunks); i++ { // the padding NULs, the original argc's bytes and its argv, then the environment
		if c := chunks[i]; c != "" && strings.Contains(c, "=") {
			env = append(env, c)
		}
	}
	return exe, argv, env, nil
}

// notesPinnedKey reads OX_SAY_NOTES_KEY_FILE per call: the token is the file's at call time, so a rotation needs
// no daemon restart. An unset path is a server without auth; a set-but-unreadable or empty file is an error.
func notesPinnedKey(path string) func() (string, error) {
	if path == "" {
		return func() (string, error) { return "", nil }
	}
	return func() (string, error) {
		// A FIFO or device would block ReadFile until a writer appears: only a regular file is read.
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("the notes key file %s could not be read: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("the notes key file %s is not a regular file", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("the notes key file %s could not be read: %w", path, err)
		}
		key := strings.TrimSpace(string(raw))
		if key == "" {
			return "", fmt.Errorf("the notes key file %s is empty", path)
		}
		return key, nil
	}
}

// completeExternal sends one notes call to a model server that is already running (a pinned OX_SAY_NOTES_URL or
// a discovered oMLX): no engine turn, no stale-child check, no room-making and no spawn — the server is not
// ours to supervise. The call keeps the daemon's request slot (it serializes against an endpoint request in
// flight) and the call timeout.
func (c llmChat) completeExternal(ctx context.Context, r meeting.Request, ext *notesExternal) (string, error) {
	key, err := ext.Key()
	if err != nil {
		return "", err
	}
	if err := c.d.takeNotesSlot(ctx, true); err != nil {
		return "", err
	}
	c.d.log.Info("notes: a model server already running takes the call",
		slog.String("url", ext.Base), slog.String("model", ext.Model), slog.String("found", ext.How))
	callCtx, cancel := context.WithTimeout(ctx, notesCallTimeout)
	defer cancel()
	chat := meeting.HTTPChat{
		BaseURL: ext.Base,
		Model:   ext.Model,
		Client:  notesExternalHTTP,
		// The server is assumed oMLX-compatible: it honours the MLX backend's "no thinking" extras.
		Extra: mlxBackend{}.ThinkingOff(),
	}
	if key != "" {
		chat.Key = func() (string, error) { return key, nil }
	}
	out, err := chat.Complete(callCtx, r)
	c.d.notesReqSlot.release()
	if err != nil {
		if ext.How == notesHowDiscovered && notesFailureForgetsDiscovery(err) {
			// The next call scans again: this server may be gone, or another may have started.
			c.d.notesDiscoverForget()
		}
		return "", notesExternalCallError(ext, err)
	}
	return out, nil
}

// notesFailureForgetsDiscovery reports whether a failed call says the discovered server itself is no longer the
// one to memoise: a refused/reset/ended connection, a key refusal, or a server-side 5xx. A truncation, memory
// pressure or the caller's context says something about this request, never about the server, and a network
// timeout is not proof the server is gone.
func notesFailureForgetsDiscovery(err error) bool {
	if errors.Is(err, meeting.ErrMemoryPressure) || errors.Is(err, meeting.ErrTruncated) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var se *meeting.StatusError
	if errors.As(err, &se) {
		return se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden ||
			(se.Code >= http.StatusInternalServerError && se.Code <= 599)
	}
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(err.Error(), "connection refused")
}

// notesExternalCallError turns a failed call to a running model server into the notes failure the meeting
// records: memory pressure and the caller's context pass through unchanged (the Composer waits the first out and
// owns the second); a server that is not answering or is busy is retryable — the next chunk may find it well —
// while one that refuses the key never is. The text names the server's URL; the key never rides in it.
func notesExternalCallError(ext *notesExternal, err error) error {
	if errors.Is(err, meeting.ErrMemoryPressure) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var se *meeting.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable:
			return &meeting.EngineDownError{
				Err:       fmt.Errorf("the notes model server %s answered %d: %s", ext.Base, se.Code, se.Detail),
				Retryable: true,
				Reason:    meeting.FailNotesEngineStart,
			}
		case http.StatusUnauthorized, http.StatusForbidden:
			return &meeting.EngineDownError{
				Err:       fmt.Errorf("the notes model server %s refused the key: %s", ext.Base, se.Detail),
				Retryable: false,
				Reason:    meeting.FailNotesEngineStart,
			}
		}
		return err
	}
	var netErr net.Error
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &netErr) ||
		strings.Contains(err.Error(), "connection refused") {
		return &meeting.EngineDownError{
			Err:       fmt.Errorf("the notes model server %s is not answering: %w", ext.Base, err),
			Retryable: true,
			Reason:    meeting.FailNotesEngineStart,
		}
	}
	return err
}
