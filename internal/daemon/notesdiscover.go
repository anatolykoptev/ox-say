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
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
)

// notesDiscoverProc is one candidate the process lister found: a process of this uid whose executable path names
// oMLX (case-insensitive) and that listens on a loopback TCP port, with its argv and those ports.
type notesDiscoverProc struct {
	PID   int
	Exe   string
	Argv  []string
	Ports []int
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
)

// notesExternal is a notes model server that is already running: a notes call goes to it and no child is spawned
// beside it.
type notesExternal struct {
	// Base is the loopback base URL, without a trailing slash; meeting.HTTPChat appends /v1/chat/completions.
	Base string
	// Model is the model id the call names: the pinned one, or the server's first loaded model.
	Model string
	// How says how the server was found: notesHowConfig or notesHowDiscovered.
	How string
	// Key reads the bearer per call: the pinned key file (config) or the key the discovery read (discovered).
	Key func() (string, error)
}

// notesDiscoverCache is the memo of one discovery pass, found or not.
type notesDiscoverCache struct {
	mu    sync.Mutex
	at    time.Time
	found *notesExternal
}

// notesExternalServer is the notes model server a notes call goes to without spawning a child: the pinned
// OX_SAY_NOTES_URL, else a running oMLX discovered on this Mac, else nil — the daemon's own child.
func (d *Daemon) notesExternalServer() *notesExternal {
	if d.Cfg.NotesURL != "" {
		return &notesExternal{Base: d.Cfg.NotesURL, Model: d.Cfg.NotesModelID, How: notesHowConfig,
			Key: notesPinnedKey(d.Cfg.NotesKeyFile)}
	}
	return d.notesDiscoverCached()
}

// notesDiscoverCached is notesDiscover behind the 30 s memo: the process scan (and the /api/status read) runs at
// most once per window, a "nothing found" included, so /status polls do not walk the process table.
func (d *Daemon) notesDiscoverCached() *notesExternal {
	d.notesDisc.mu.Lock()
	defer d.notesDisc.mu.Unlock()
	if !d.notesDisc.at.IsZero() && time.Since(d.notesDisc.at) < notesDiscoverTTL {
		return d.notesDisc.found
	}
	found := d.notesDiscover()
	d.notesDisc.at, d.notesDisc.found = time.Now(), found
	return found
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
		if p.PID <= 0 || p.PID == own || len(p.Ports) == 0 {
			continue
		}
		set, err := notesDiscoverReadSettings(notesBaseFromArgv(p.Argv))
		if err != nil || set.Port < 1 {
			continue
		}
		if !slices.Contains(p.Ports, set.Port) {
			// The settings name a port this process does not listen on: another server's settings (or a stale
			// file), not the one this process serves.
			continue
		}
		model, ok := notesLoadedModel(set.Port, set.APIKey)
		if !ok {
			continue
		}
		key := set.APIKey
		return &notesExternal{Base: "http://127.0.0.1:" + strconv.Itoa(set.Port), Model: model, How: notesHowDiscovered,
			Key: func() (string, error) { return key, nil }}
	}
	return nil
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

// notesBaseFromArgv is the oMLX base path a process runs with: the value after --base-path in its argv, else
// ~/.omlx, oMLX's own default.
func notesBaseFromArgv(argv []string) string {
	for i, a := range argv {
		if a == "--base-path" && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".omlx")
	}
	return ""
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

// notesLoadedModel asks the server's /api/status which model to use: the first LOADED one — loading another
// would evict the user's model — or, with nothing loaded, the server's default_model. ok is false when the
// server cannot be read or names no model at all: an server without a model cannot serve the notes.
func notesLoadedModel(port int, apiKey string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), notesDiscoverStatusTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/status", port), nil)
	if err != nil {
		return "", false
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var st struct {
		Loaded  []json.RawMessage `json:"loaded_models"`
		Default json.RawMessage   `json:"default_model"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return "", false
	}
	if m := notesModelID(st.Loaded); m != "" {
		return m, true
	}
	if m := notesModelID([]json.RawMessage{st.Default}); m != "" {
		return m, true
	}
	return "", false
}

// notesModelID is the first model id in a /api/status list: an entry is a string, or an object naming its id.
func notesModelID(entries []json.RawMessage) string {
	for _, e := range entries {
		if len(e) == 0 {
			continue
		}
		if e[0] == '"' {
			var s string
			if json.Unmarshal(e, &s) == nil && s != "" {
				return s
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
					return id
				}
			}
		}
	}
	return ""
}

// notesSplitProcArgs splits a KERN_PROCARGS2 blob: a little-endian int32 argc, the executable path, NUL padding
// to the word boundary, then exactly argc argv strings — never the environment that can follow, which the kernel
// leaves in the blob with the original argc still recorded.
func notesSplitProcArgs(raw []byte) (exe string, argv []string, err error) {
	if len(raw) < 4 {
		return "", nil, errors.New("short kern.procargs2 blob")
	}
	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	chunks := strings.Split(string(raw[4:]), "\x00")
	if chunks[0] == "" {
		return "", nil, errors.New("kern.procargs2 blob carries no executable path")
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
	return exe, argv, nil
}

// notesPinnedKey reads OX_SAY_NOTES_KEY_FILE per call: the token is the file's at call time, so a rotation needs
// no daemon restart. An unset path is a server without auth; a set-but-unreadable or empty file is an error.
func notesPinnedKey(path string) func() (string, error) {
	if path == "" {
		return func() (string, error) { return "", nil }
	}
	return func() (string, error) {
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
		// The server is assumed oMLX-compatible: it honours the MLX backend's "no thinking" extras.
		Extra: mlxBackend{}.ThinkingOff(),
	}
	if key != "" {
		chat.Key = func() (string, error) { return key, nil }
	}
	out, err := chat.Complete(callCtx, r)
	c.d.notesReqSlot.release()
	if err != nil {
		if ext.How == notesHowDiscovered {
			// The next call scans again: this server may be gone, or another may have started.
			c.d.notesDiscoverForget()
		}
		return "", notesExternalCallError(ext, err)
	}
	return out, nil
}

// notesExternalCallError turns a failed call to a running model server into the notes failure the meeting
// records: a server that is not answering or is busy (refused connection, 429, 5xx) is retryable — the next
// chunk may find it well — while one that refuses the key never is. The text names the server's URL; the key
// never rides in it.
func notesExternalCallError(ext *notesExternal, err error) error {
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
	if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(err.Error(), "connection refused") {
		return &meeting.EngineDownError{
			Err:       fmt.Errorf("the notes model server %s is not answering: %w", ext.Base, err),
			Retryable: true,
			Reason:    meeting.FailNotesEngineStart,
		}
	}
	return err
}
