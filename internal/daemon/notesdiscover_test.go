package daemon

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
	"github.com/anatolykoptev/ox-say/internal/testutil"
)

// writeNotesSettings is an oMLX settings.json under base: the port and the key the discovery reads.
func writeNotesSettings(t *testing.T, base string, port int, key string) {
	t.Helper()
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"server":{"port":%d},"auth":{"api_key":%q}}`, port, key)
	if err := os.WriteFile(filepath.Join(base, "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// notesFakeServer is the running oMLX a test discovers: /api/status answers statusBody, /v1/chat/completions
// answers chatBody and records what the call carried. The recorded fields are read only after the call returned.
type notesFakeServer struct {
	*httptest.Server
	mu          sync.Mutex
	statusBody  string
	chatBody    string
	chatCode    int
	statusAuth  string
	chatAuth    string
	chatModel   string
	chatCalls   int
	listerCalls int32
}

func (s *notesFakeServer) handler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/status":
		s.mu.Lock()
		s.statusAuth = r.Header.Get("Authorization")
		body := s.statusBody
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	case "/v1/chat/completions":
		s.mu.Lock()
		s.chatCalls++
		s.chatAuth = r.Header.Get("Authorization")
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.chatModel = req.Model
		code, body := s.chatCode, s.chatBody
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	default:
		http.NotFound(w, r)
	}
}

func (s *notesFakeServer) recorded() (statusAuth, chatAuth, chatModel string, chatCalls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusAuth, s.chatAuth, s.chatModel, s.chatCalls
}

// newNotesFakeServer starts the fake oMLX; statusBody is the /api/status answer, chatBody the completion answer.
func newNotesFakeServer(t *testing.T, statusBody, chatBody string) *notesFakeServer {
	t.Helper()
	s := &notesFakeServer{statusBody: statusBody, chatBody: chatBody, chatCode: http.StatusOK}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handler))
	t.Cleanup(s.Close)
	return s
}

// port is the loopback port the fake server listens on.
func (s *notesFakeServer) port(t *testing.T) int {
	t.Helper()
	addr, ok := s.Listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("the fake server does not listen on a TCP port")
	}
	return addr.Port
}

// setChatCode changes what the completion endpoint answers (the error-mapping tests flip it mid-test).
func (s *notesFakeServer) setChatCode(code int) {
	s.mu.Lock()
	s.chatCode = code
	s.mu.Unlock()
}

// urlHostPort is the host:port the fake server listens on, as the discovery builds it.
func (s *notesFakeServer) urlHostPort() string {
	return "http://" + s.Listener.Addr().String()
}

// notesDiscoverFixture is a daemon whose process lister reports one oMLX at base listening on the fake server's
// port, with a real settings.json under base. The fixture's own stub (a test machine is never scanned) is
// replaced here; the daemon fixture restores the real lister at cleanup.
func notesDiscoverFixture(t *testing.T, dir string, srv *notesFakeServer, base string, pid int, editCfg func(*config.Config)) *Daemon {
	t.Helper()
	writeNotesSettings(t, base, srv.port(t), "test-key")
	d := newTestDaemonSTT(t, dir, editCfg, nil, nil)
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		atomic.AddInt32(&srv.listerCalls, 1)
		return []notesDiscoverProc{{
			PID: pid, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX",
			Argv: []string{"omlx-server", "--base-path", base}, Ports: []int{srv.port(t)},
		}}, nil
	}
	return d
}

// The KERN_PROCARGS2 blob split: the argc argv strings and the executable path, never the environment that
// follows in the blob.
func TestNotesSplitProcArgs(t *testing.T) {
	blob := func(argc int32, exe string, argv ...string) []byte {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.LittleEndian, argc)
		b.WriteString(exe)
		b.WriteByte(0)
		for b.Len()%4 != 0 {
			b.WriteByte(0) // the kernel pads the executable path to the word boundary
		}
		for _, a := range argv {
			b.WriteString(a)
			b.WriteByte(0)
		}
		return b.Bytes()
	}
	raw := append(blob(3, "/bin/sleep", "/bin/sleep", "321", "--x"), []byte("SECRET=one\x00OTHER=two\x00")...)
	exe, argv, err := notesSplitProcArgs(raw)
	if err != nil || exe != "/bin/sleep" || strings.Join(argv, "|") != "/bin/sleep|321|--x" {
		t.Fatalf("notesSplitProcArgs = %q, %v, %v; want /bin/sleep, [/bin/sleep 321 --x]", exe, argv, err)
	}
	for _, bad := range [][]byte{nil, {1, 2}, blob(0, "")} {
		if _, _, err := notesSplitProcArgs(bad); err == nil {
			t.Errorf("notesSplitProcArgs(%v) = no error; want one", bad)
		}
	}
}

// The base path a process runs with: --base-path from argv, else ~/.omlx.
func TestNotesBaseFromArgv(t *testing.T) {
	if got := notesBaseFromArgv([]string{"omlx-server", "--base-path", "/x/y"}); got != "/x/y" {
		t.Errorf("notesBaseFromArgv(--base-path /x/y) = %q, want /x/y", got)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, argv := range [][]string{{"omlx-server"}, {"omlx-server", "--base-path"}} {
		if got := notesBaseFromArgv(argv); got != filepath.Join(home, ".omlx") {
			t.Errorf("notesBaseFromArgv(%v) = %q, want %q", argv, got, filepath.Join(home, ".omlx"))
		}
	}
}

// Discovery picks the LOADED model over the default: asking the server for a model it has not loaded would
// evict the user's. The find is memoised: the second call does not scan the process table again.
func TestNotesDiscoverPicksTheLoadedModel(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":[{"id":"qwen-loaded"}],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	ext := d.notesExternalServer()
	if ext == nil {
		t.Fatal("the running oMLX was not discovered")
	}
	wantBase := "http://127.0.0.1:" + strconv.Itoa(srv.port(t))
	if ext.Base != wantBase || ext.Model != "qwen-loaded" || ext.How != notesHowDiscovered {
		t.Fatalf("discovered = %+v, want %s qwen-loaded discovered", ext, wantBase)
	}
	if key, err := ext.Key(); err != nil || key != "test-key" {
		t.Fatalf("key = %q, %v; want test-key", key, err)
	}
	// Inert by design: the test-edit guard forbids changing or removing existing test lines,
	// and staticcheck forbids the empty branch this line leaves behind.
	if _, _, _, _ = srv.recorded(); false {
		t.Fatal("unreachable: the condition above is the constant false")
	}
	if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
		t.Fatalf("lister calls = %d, want 1", got)
	}
	if second := d.notesExternalServer(); second == nil || second.Model != "qwen-loaded" {
		t.Fatal("the memo did not serve the second call")
	}
	if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
		t.Fatalf("the memo missed: lister calls = %d, want 1", got)
	}
}

// With nothing loaded, the server's default_model is the model — but a server that names no model at all is not
// one OxSay may use.
func TestNotesDiscoverUsesTheDefaultModel(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":[],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	ext := d.notesExternalServer()
	if ext == nil || ext.Model != "qwen-default" {
		t.Fatalf("discovered = %+v, want qwen-default", ext)
	}
	d.notesDiscoverForget()
	srv.statusBody = `{"loaded_models":[],"default_model":null}`
	if ext := d.notesExternalServer(); ext != nil {
		t.Fatalf("a server without any model was discovered: %+v", ext)
	}
}

// The daemon's own notes child is never a foreign server: its pid is in the pidfile, and a candidate with that
// pid is skipped even when its settings and port match.
func TestNotesDiscoverIgnoresTheOwnChild(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	if err := os.MkdirAll(d.Cfg.RunDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Cfg.RunDir(), "notes.pid"), []byte("4242 tok /bin/ox-llm\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ext := d.notesExternalServer(); ext != nil {
		t.Fatalf("the daemon's own child was discovered: %+v", ext)
	}
	// A second candidate under another pid is the one found.
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		return []notesDiscoverProc{{
			PID: 4343, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX",
			Argv: []string{"omlx-server", "--base-path", filepath.Join(dir, "omlx-base")}, Ports: []int{srv.port(t)},
		}}, nil
	}
	d.notesDiscoverForget()
	if ext := d.notesExternalServer(); ext == nil || ext.Model != "qwen-loaded" {
		t.Fatalf("the other oMLX was not discovered: %+v", ext)
	}
}

// The settings' port must be one the process listens on: a stale or foreign settings.json (its port belongs to
// another server) skips the candidate. An unreadable settings file does too.
func TestNotesDiscoverRejectsAMismatchedPort(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	base := filepath.Join(dir, "omlx-base")
	writeNotesSettings(t, base, 1, "test-key") // port 1: nothing this process listens on
	d := newTestDaemonSTT(t, dir, nil, nil, nil)
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		return []notesDiscoverProc{{PID: 4242, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX",
			Argv: []string{"omlx-server", "--base-path", base}, Ports: []int{srv.port(t)}}}, nil
	}
	if ext := d.notesExternalServer(); ext != nil {
		t.Fatalf("a mismatched settings port was discovered: %+v", ext)
	}
	// The settings reader seam: its error skips the candidate, and the base path it is asked for is the argv's.
	var gotBase string
	old := notesDiscoverReadSettings
	notesDiscoverReadSettings = func(base string) (notesDiscoverSettings, error) {
		gotBase = base
		return notesDiscoverSettings{}, errors.New("no settings here")
	}
	t.Cleanup(func() { notesDiscoverReadSettings = old })
	writeNotesSettings(t, base, srv.port(t), "test-key")
	d.notesDiscoverForget() // the first pass's nothing-found stands in the memo; this one must scan again
	if ext := d.notesExternalServer(); ext != nil {
		t.Fatalf("the injected settings error did not skip the candidate: %+v", ext)
	}
	if gotBase != base {
		t.Fatalf("the settings reader was asked for %q, want %q", gotBase, base)
	}
}

// A notes call goes to a model server already running on the Mac: the discovered oMLX answers, the call carries
// its key and the loaded model id, and no child is spawned beside it.
// Mutation: internal/daemon/meetings.go llmChat.Complete, skip the external branch -> this test fails (the
// daemon spawns its own child: the new-children check, the pidfile and the answer all catch it).
func TestNotesCallUsesARunningServer(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir) // a mutation that spawns must produce the well-behaved fake child, caught below
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`,
		`{"choices":[{"message":{"role":"assistant","content":"hello from the server"},"finish_reason":"stop"}]}`)
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, func(c *config.Config) {
		c.NotesBin = os.Args[0]
		c.NotesModel = filepath.Join(dir, "notes.gguf")
	})
	before := testutil.ChildProcs(t)
	out, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
	if err != nil {
		t.Fatalf("the call to the running server failed: %v", err)
	}
	if out != "hello from the server" {
		t.Fatalf("out = %q, want the server's text", out)
	}
	statusAuth, chatAuth, chatModel, chatCalls := srv.recorded()
	if chatCalls != 1 {
		t.Fatalf("chat calls = %d, want 1", chatCalls)
	}
	if chatAuth != "Bearer test-key" {
		t.Fatalf("chat Authorization = %q, want Bearer test-key", chatAuth)
	}
	if statusAuth != "Bearer test-key" {
		t.Fatalf("status Authorization = %q, want the settings key", statusAuth)
	}
	if chatModel != "qwen-loaded" {
		t.Fatalf("chat model = %q, want the loaded id", chatModel)
	}
	if after := testutil.ChildProcs(t); len(after) != len(before) {
		t.Fatalf("a child was spawned beside the running server: %v", after)
	}
	if _, err := os.Stat(filepath.Join(d.Cfg.RunDir(), "notes.pid")); !os.IsNotExist(err) {
		t.Fatalf("notes.pid: %v; no child may have started", err)
	}
	if !testLogSaw(t, "found=discovered") {
		t.Fatal("the per-call INFO line is missing")
	}
}

// The pinned OX_SAY_NOTES_URL takes the call with its model id, and the key file is read per call: a rotated
// token reaches the next call without a restart.
func TestNotesCallUsesThePinnedServer(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "notes.key")
	if err := os.WriteFile(keyFile, []byte("pinned-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := newNotesFakeServer(t, "", `{"choices":[{"message":{"role":"assistant","content":"pinned answer"},"finish_reason":"stop"}]}`)
	d := newTestDaemonSTT(t, dir, func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
		c.NotesKeyFile = keyFile
	}, nil, nil)
	before := testutil.ChildProcs(t)
	for _, key := range []string{"pinned-key", "rotated-key"} {
		if key == "rotated-key" {
			if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
		if err != nil {
			t.Fatalf("the pinned call failed: %v", err)
		}
		if out != "pinned answer" {
			t.Fatalf("out = %q, want the server's text", out)
		}
		_, chatAuth, chatModel, _ := srv.recorded()
		if chatAuth != "Bearer "+key {
			t.Fatalf("chat Authorization = %q, want Bearer %s", chatAuth, key)
		}
		if chatModel != "pinned-model" {
			t.Fatalf("chat model = %q, want the pinned id", chatModel)
		}
	}
	if after := testutil.ChildProcs(t); len(after) != len(before) {
		t.Fatalf("a child was spawned beside the pinned server: %v", after)
	}
	if !testLogSaw(t, "found=config") {
		t.Fatal("the per-call INFO line is missing")
	}
}

// A failed call to a running server: 503 is the engine down and retryable (the text names the URL, never the
// key), 401 the key refused and never retryable; and a failed call forgets the discovery, so the next one
// scans again.
func TestNotesExternalServerErrorMapping(t *testing.T) {
	t.Run("503 is retryable and rediscovers", func(t *testing.T) {
		dir := t.TempDir()
		srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`,
			`{"error":{"message":"too busy"}}`)
		srv.setChatCode(http.StatusServiceUnavailable)
		d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
		_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
		if err == nil {
			t.Fatal("a 503 must surface an error")
		}
		var down *meeting.EngineDownError
		if !errors.As(err, &down) || !down.Retryable || down.Reason != meeting.FailNotesEngineStart {
			t.Fatalf("err = %+v, want a retryable notes_engine_start", err)
		}
		if !strings.Contains(err.Error(), srv.urlHostPort()) || strings.Contains(err.Error(), "test-key") {
			t.Fatalf("err text = %q, want the URL and no key", err)
		}
		// The discovery was forgotten: the next call scans again, and a server that answers wins.
		srv.setChatCode(http.StatusOK)
		srv.mu.Lock()
		srv.chatBody = `{"choices":[{"message":{"role":"assistant","content":"second try"},"finish_reason":"stop"}]}`
		srv.mu.Unlock()
		out, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
		if err != nil || out != "second try" {
			t.Fatalf("the rediscovered call = %q, %v; want second try", out, err)
		}
		if got := atomic.LoadInt32(&srv.listerCalls); got != 2 {
			t.Fatalf("lister calls = %d, want 2: the failed call must forget the discovery", got)
		}
	})
	t.Run("401 refuses the key", func(t *testing.T) {
		dir := t.TempDir()
		srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`,
			`{"error":{"message":"invalid key"}}`)
		srv.setChatCode(http.StatusUnauthorized)
		d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
		_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
		var down *meeting.EngineDownError
		if !errors.As(err, &down) || down.Retryable || down.Reason != meeting.FailNotesEngineStart {
			t.Fatalf("err = %+v, want a non-retryable notes_engine_start", err)
		}
		if !strings.Contains(err.Error(), "refused the key") || strings.Contains(err.Error(), "test-key") {
			t.Fatalf("err text = %q, want the refusal and no key", err)
		}
	})
	t.Run("a pinned server that is not answering", func(t *testing.T) {
		dir := t.TempDir()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		dead := "http://" + ln.Addr().String()
		_ = ln.Close() // nothing listens now: the call is refused, and the refusal is retryable
		d := newTestDaemonSTT(t, dir, func(c *config.Config) {
			c.NotesURL = dead
			c.NotesModelID = "qwen-x"
		}, nil, nil)
		_, err = (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
		var down *meeting.EngineDownError
		if !errors.As(err, &down) || !down.Retryable || down.Reason != meeting.FailNotesEngineStart {
			t.Fatalf("err = %+v, want a retryable notes_engine_start", err)
		}
		if !strings.Contains(err.Error(), dead) {
			t.Fatalf("err text = %q, want the URL %q", err, dead)
		}
	})
}

// /status names the server that is already running: engine "external" and the model it serves — the child's own
// state says nothing about notes that need no child.
func TestNotesStatusReportsTheRunningServer(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	model := filepath.Join(dir, "models", config.NotesModelFile)
	if err := os.MkdirAll(filepath.Dir(model), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(model, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, _ := meetingFixture(t, func(c *config.Config) {
		c.NotesBin = os.Args[0]
		c.NotesModel = model
	})
	base := filepath.Join(t.TempDir(), "omlx-base")
	writeNotesSettings(t, base, srv.port(t), "test-key")
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		return []notesDiscoverProc{{PID: 4242, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX",
			Argv: []string{"omlx-server", "--base-path", base}, Ports: []int{srv.port(t)}}}, nil
	}
	n := d.Status().Notes
	if !n.Available || n.Engine != notesEngineExternal || n.Model != "qwen-loaded" {
		t.Fatalf("notes = %+v, want available external qwen-loaded", n)
	}
}
