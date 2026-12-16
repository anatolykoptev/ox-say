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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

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
	statusCode  int
	statusWait  chan struct{}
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
		body, code, wait := s.statusBody, s.statusCode, s.statusWait
		s.mu.Unlock()
		if wait != nil {
			<-wait
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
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
	s := &notesFakeServer{statusBody: statusBody, statusCode: http.StatusOK, chatBody: chatBody, chatCode: http.StatusOK}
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

// setChatBody changes the completion endpoint's body under the same mutex the handler reads it with.
func (s *notesFakeServer) setChatBody(body string) {
	s.mu.Lock()
	s.chatBody = body
	s.mu.Unlock()
}

// setStatusBody changes the /api/status answer under the same mutex the handler reads it with.
func (s *notesFakeServer) setStatusBody(body string) {
	s.mu.Lock()
	s.statusBody = body
	s.mu.Unlock()
}

// setStatusCode changes the /api/status response code under the same mutex the handler reads it with.
func (s *notesFakeServer) setStatusCode(code int) {
	s.mu.Lock()
	s.statusCode = code
	s.mu.Unlock()
}

// setStatusWait makes /api/status block on wait before answering; nil restores the immediate answer.
func (s *notesFakeServer) setStatusWait(wait chan struct{}) {
	s.mu.Lock()
	s.statusWait = wait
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
	for _, argv := range [][]string{{"omlx-server", "--base-path", "/x/y"}, {"omlx-server", "--base-path=/x/y"}} {
		if got := notesBaseFromArgv(argv); got != "/x/y" {
			t.Errorf("notesBaseFromArgv(%v) = %q, want /x/y", argv, got)
		}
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
	ext := d.notesExternalServer(context.Background())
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
	if _, _, _, chatCalls := srv.recorded(); chatCalls != 0 {
		t.Fatalf("discovery made %d completion calls, want none", chatCalls)
	}
	if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
		t.Fatalf("lister calls = %d, want 1", got)
	}
	if second := d.notesExternalServer(context.Background()); second == nil || second.Model != "qwen-loaded" {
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
	ext := d.notesExternalServer(context.Background())
	if ext == nil || ext.Model != "qwen-default" {
		t.Fatalf("discovered = %+v, want qwen-default", ext)
	}
	d.notesDiscoverForget()
	srv.setStatusBody(`{"loaded_models":[],"default_model":null}`)
	if ext := d.notesExternalServer(context.Background()); ext != nil {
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
	if ext := d.notesExternalServer(context.Background()); ext != nil {
		t.Fatalf("the daemon's own child was discovered: %+v", ext)
	}
	if !testLogSaw(t, "reason=own_child") {
		t.Fatal("the skipped candidate's reason is missing from the log")
	}
	// own_child is the only routine skip: Debug, not Info (#773).
	if !testLogSawLevel(t, "own_child", "DEBUG") {
		t.Fatal("the own_child skip did not log at Debug")
	}
	// A second candidate under another pid is the one found.
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		return []notesDiscoverProc{{
			PID: 4343, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX",
			Argv: []string{"omlx-server", "--base-path", filepath.Join(dir, "omlx-base")}, Ports: []int{srv.port(t)},
		}}, nil
	}
	d.notesDiscoverForget()
	if ext := d.notesExternalServer(context.Background()); ext == nil || ext.Model != "qwen-loaded" {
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
	if ext := d.notesExternalServer(context.Background()); ext != nil {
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
	if ext := d.notesExternalServer(context.Background()); ext != nil {
		t.Fatalf("the injected settings error did not skip the candidate: %+v", ext)
	}
	if gotBase != base {
		t.Fatalf("the settings reader was asked for %q, want %q", gotBase, base)
	}
	// Actionable skips log at Info: production runs at Info, and a 401 from a server started with
	// --api-key would otherwise be invisible (#773).
	if !testLogSawLevel(t, "settings_port_mismatch", "INFO") {
		t.Fatal("the mismatched-port skip did not log at Info")
	}
	if !testLogSawLevel(t, "settings_unreadable", "INFO") {
		t.Fatal("the unreadable-settings skip did not log at Info")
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

// A running model server makes notes available even when this Mac has no local notes model: NotesReady does not
// park the meeting, the call is served externally, and /status reports the external engine instead of the local
// model's block.
// Mutations: internal/daemon/meetings.go NotesReady, use the local notesBlock verdict directly -> RED at NotesReady;
// internal/daemon/meetings.go notesStatus, let the local block return early beside an external server -> RED at /status.
func TestNotesExternalServerUnblocksNotesWithoutALocalModel(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`,
		`{"choices":[{"message":{"role":"assistant","content":"notes from the running server"},"finish_reason":"stop"}]}`)
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, func(c *config.Config) {
		c.NotesBin = os.Args[0]
		c.NotesModel = filepath.Join(dir, "missing-notes.gguf")
	})
	if got := d.Meet.NotesReady(); got != "" {
		t.Fatalf("NotesReady = %q, want none: the running server needs no local model", got)
	}
	out, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
	if err != nil || out != "notes from the running server" {
		t.Fatalf("Complete = %q, %v; want the running server's notes", out, err)
	}
	n := d.Status().Notes
	if !n.Available || n.Engine != notesEngineExternal || n.Model != "qwen-loaded" || n.ReasonCode != "" {
		t.Fatalf("notes = %+v, want available external qwen-loaded with no local block", n)
	}
}

// The endpoint spawns only the daemon's own child, so a running external server must not lift the local admission
// block for it. The same daemon's meeting gate is unblocked: meeting notes can use the external server.
// Mutation: internal/daemon/notesmodel.go notesBlock, let an external server bypass the local verdict -> RED
// (llmAdmit admits the request and a child spawn is stamped).
func TestLLMAdmitKeepsTheLocalBlockBesideARunningServer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OXSAY_FAKE_LLM", "1")
	t.Setenv("OXSAY_FAKE_DIR", dir)
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, func(c *config.Config) {
		c.NotesBin = os.Args[0]
		c.NotesModel = filepath.Join(dir, "missing-notes.gguf")
	})
	if got := d.Meet.NotesReady(); got != "" {
		t.Fatalf("NotesReady = %q, want none: the running server needs no local model", got)
	}
	base, release, err := d.llmAdmit(t.Context())
	if release != nil {
		release()
	}
	var unavailable *llmUnavailableError
	if !errors.As(err, &unavailable) || unavailable.code != config.NotesReasonModelMissing {
		t.Fatalf("llmAdmit = base %q, err %v; want the local %s refusal", base, err, config.NotesReasonModelMissing)
	}
	if n := len(spawnStamps(t, dir)); n != 0 {
		t.Fatalf("%d notes child spawned for an endpoint request refused for a missing local model", n)
	}
}

// A memory-pressure refusal unwraps to a StatusError (503), but it is still memory pressure: the external error
// mapping must not turn it into an engine-down error before Composer.summarise's outwaitMemory path can see it.
// Mutation: internal/daemon/notesdiscover.go notesExternalCallError, drop the ErrMemoryPressure check -> RED.
func TestNotesExternalMemoryPressureStaysMemoryPressure(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`,
		`{"error":{"message":"Request aborted before scheduling because process memory pressure requested this model to unload. Retry with a shorter context or after memory pressure drops.","type":"server_error"}}`)
	srv.setChatCode(http.StatusServiceUnavailable)
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
	var down *meeting.EngineDownError
	if errors.As(err, &down) {
		t.Fatalf("err = %+v, want memory pressure, not EngineDownError", err)
	}
	if !errors.Is(err, meeting.ErrMemoryPressure) {
		t.Fatalf("err = %+v, want errors.Is ErrMemoryPressure", err)
	}
	// Memory pressure says nothing about the server being gone: the discovery stays memoised.
	srv.setChatCode(http.StatusOK)
	srv.setChatBody(`{"choices":[{"message":{"role":"assistant","content":"after the wait"},"finish_reason":"stop"}]}`)
	out, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
	if err != nil || out != "after the wait" {
		t.Fatalf("the next call = %q, %v; want after the wait", out, err)
	}
	if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
		t.Fatalf("lister calls = %d, want 1: memory pressure must not forget the discovery", got)
	}
}

// /status never runs the process scan: it reports the pinned server, or a discovery a notes call has already
// cached, and otherwise the local engine's own state.
// Mutation: internal/daemon/meetings.go notesStatus, call the scanning notesExternalServer -> RED on the first count.
func TestNotesStatusReadsOnlyTheCachedDiscovery(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	_ = d.Status().Notes
	if got := atomic.LoadInt32(&srv.listerCalls); got != 0 {
		t.Fatalf("/status scanned the process table: lister calls = %d, want 0", got)
	}
	if ext := d.notesExternalServer(context.Background()); ext == nil {
		t.Fatal("the running oMLX was not discovered")
	}
	n := d.Status().Notes
	if n.Engine != notesEngineExternal || n.Model != "qwen-loaded" {
		t.Fatalf("notes = %+v, want the cached external server", n)
	}
	if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
		t.Fatalf("/status scanned again: lister calls = %d, want 1", got)
	}
}

// The process scan is I/O; the cache mutex is not held across it. A forget during a slow scan takes the lock at
// once instead of parking behind the process table and the status reads.
// Mutation: internal/daemon/notesdiscover.go notesDiscoverCached, hold notesDisc.mu across notesDiscover -> RED.
func TestNotesDiscoverScanDoesNotHoldTheCacheLock(t *testing.T) {
	dir := t.TempDir()
	d := newTestDaemonSTT(t, dir, nil, nil, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	releaseScan := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseScan()
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		startOnce.Do(func() { close(started) })
		<-release
		return nil, nil
	}
	scanDone := make(chan struct{})
	go func() {
		_ = d.notesExternalServer(context.Background())
		close(scanDone)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the discovery scan did not start")
	}
	forgot := make(chan struct{})
	go func() {
		d.notesDiscoverForget()
		close(forgot)
	}()
	select {
	case <-forgot:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("notesDiscoverForget parked behind the scan: the cache lock is held across I/O")
	}
	releaseScan()
	select {
	case <-scanDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the discovery scan did not finish")
	}
}

// A caller whose context ends while another caller's scan is in flight does not wait for the scan: the answer
// would be for a call that is already gone.
// Mutation: internal/daemon/notesdiscover.go notesDiscoverCached, wait on done without selecting ctx.Done -> RED.
func TestNotesDiscoverWaiterHonoursCancellation(t *testing.T) {
	dir := t.TempDir()
	d := newTestDaemonSTT(t, dir, nil, nil, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	releaseScan := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseScan()
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		startOnce.Do(func() { close(started) })
		<-release
		return nil, nil
	}
	scanDone := make(chan struct{})
	go func() {
		_, _ = d.notesDiscoverCached(context.Background())
		close(scanDone)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the discovery scan did not start")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	type waitResult struct {
		ext         *notesExternal
		justScanned bool
	}
	waiter := make(chan waitResult, 1)
	go func() {
		ext, justScanned := d.notesDiscoverCached(ctx)
		waiter <- waitResult{ext: ext, justScanned: justScanned}
	}()
	select {
	case got := <-waiter:
		if got.ext != nil || got.justScanned {
			t.Fatalf("cancelled waiter = %+v, want no discovery", got)
		}
	case <-time.After(time.Second):
		t.Fatal("a cancelled waiter parked behind the scan")
	}
	releaseScan()
	select {
	case <-scanDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the discovery scan did not finish")
	}
}

// The server default is preferred when it is already loaded; otherwise the first loaded id wins, because loading
// another model would evict the user's. With nothing loaded, the default is the only choice.
// Mutation: notesLoadedModel, return the first loaded id before checking default_model -> RED.
func TestNotesDiscoverPrefersTheDefaultWhenItIsLoaded(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-first","qwen-default"],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	ext := d.notesExternalServer(context.Background())
	if ext == nil || ext.Model != "qwen-default" {
		t.Fatalf("discovered = %+v, want the loaded default qwen-default", ext)
	}
}

// A memoised discovery is not a memoised model: every notes call re-reads the local /api/status so a model the
// user evicted inside the 30 s window is never named again. The process scan itself still runs only once.
// Mutation: internal/daemon/notesdiscover.go notesExternalServer, return the memoised model without the re-read -> RED.
func TestNotesCallRereadsStatusOnAMemoHit(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-first"],"default_model":"qwen-default"}`,
		`{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`)
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	if _, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"}); err != nil {
		t.Fatalf("first call: %v", err)
	}
	srv.setStatusBody(`{"loaded_models":["qwen-second"],"default_model":"qwen-default"}`)
	if _, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"}); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if _, _, chatModel, _ := srv.recorded(); chatModel != "qwen-second" {
		t.Fatalf("chat model = %q, want the re-read qwen-second", chatModel)
	}
	if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
		t.Fatalf("lister calls = %d, want 1: the memo still covers the process scan", got)
	}
}

// A transport failure on the per-call status re-read says nothing about which model the server can serve now:
// the memo stays, and the caller does not fall through to spawning the local child beside it.
// Mutation: internal/daemon/notesdiscover.go notesRefreshDiscovered, invalidate on a transport error -> RED.
func TestNotesMemoSurvivesAStatusReadTransportFailure(t *testing.T) {
	t.Run("connection refused", func(t *testing.T) {
		dir := t.TempDir()
		srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
		d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
		first := d.notesExternalServer(context.Background())
		if first == nil {
			t.Fatal("the running oMLX was not discovered")
		}
		srv.Close()
		second := d.notesExternalServer(context.Background())
		if second == nil || second.Model != first.Model {
			t.Fatalf("after a refused status re-read, external = %+v, want the memoised %q", second, first.Model)
		}
		if memo := d.notesExternalKnown(); memo == nil {
			t.Fatal("a refused status re-read dropped the discovery memo")
		}
		if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
			t.Fatalf("lister calls = %d, want 1: a transport error must not drop the memo and rescan", got)
		}
	})
	t.Run("status timeout", func(t *testing.T) {
		oldTimeout := notesDiscoverStatusTimeout
		notesDiscoverStatusTimeout = 25 * time.Millisecond
		t.Cleanup(func() { notesDiscoverStatusTimeout = oldTimeout })
		dir := t.TempDir()
		srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
		d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
		first := d.notesExternalServer(context.Background())
		if first == nil {
			t.Fatal("the running oMLX was not discovered")
		}
		block := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(block) })
		defer unblock()
		srv.setStatusWait(block)
		second := d.notesExternalServer(context.Background())
		unblock()
		if second == nil || second.Model != first.Model {
			t.Fatalf("after a status timeout, external = %+v, want the memoised %q", second, first.Model)
		}
		if memo := d.notesExternalKnown(); memo == nil {
			t.Fatal("a status timeout dropped the discovery memo")
		}
		if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
			t.Fatalf("lister calls = %d, want 1: a timeout must not drop the memo and rescan", got)
		}
	})
}

// The memo is dropped only when the re-read proves the server unusable as discovered: the key is refused, or a
// good status names no model at all. Other status failures keep the memo rather than spawning beside the server.
// Mutation: internal/daemon/notesdiscover.go notesRefreshDiscovered, invalidate on every non-200 -> RED on the 500 row.
func TestNotesMemoDropRulesOnAStatusReread(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		wantDrop bool
	}{
		{"unauthorized", http.StatusUnauthorized, "", true},
		{"forbidden", http.StatusForbidden, "", true},
		{"no model named", http.StatusOK, `{"loaded_models":[],"default_model":null}`, true},
		{"server error", http.StatusInternalServerError, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
			d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
			if ext := d.notesExternalServer(context.Background()); ext == nil {
				t.Fatal("the running oMLX was not discovered")
			}
			srv.setStatusCode(tc.code)
			if tc.body != "" {
				srv.setStatusBody(tc.body)
			}
			got := d.notesExternalServer(context.Background())
			if tc.wantDrop {
				if got != nil {
					t.Fatalf("external = %+v, want the memo dropped", got)
				}
				if memo := d.notesExternalKnown(); memo != nil {
					t.Fatalf("memo = %+v, want it dropped", memo)
				}
				return
			}
			if got == nil || got.Model != "qwen-loaded" {
				t.Fatalf("external = %+v, want the memoised qwen-loaded", got)
			}
			if memo := d.notesExternalKnown(); memo == nil {
				t.Fatal("a recoverable status failure dropped the discovery memo")
			}
		})
	}
}

// A cut-off answer is about the prompt, not about the server being gone: it neither forgets the discovery nor
// sends the next call through the process scan again.
// Mutation: internal/daemon/notesdiscover.go completeExternal, forget on every error -> RED.
func TestNotesTruncatedAnswerDoesNotForgetTheDiscovery(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`,
		`{"choices":[{"message":{"role":"assistant","content":"cut off"},"finish_reason":"length"}]}`)
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
	if !errors.Is(err, meeting.ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
	srv.setChatBody(`{"choices":[{"message":{"role":"assistant","content":"whole"},"finish_reason":"stop"}]}`)
	out, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
	if err != nil || out != "whole" {
		t.Fatalf("the next call = %q, %v; want whole", out, err)
	}
	if got := atomic.LoadInt32(&srv.listerCalls); got != 1 {
		t.Fatalf("lister calls = %d, want 1: ErrTruncated must not forget the discovery", got)
	}
}

// Transport endings from the external call are engine-down and retryable: the server died or the connection was
// cut, so the chunk may succeed on retry. Context failure stays the caller's own cancellation, never engine-down.
// Mutation: notesExternalCallError, return io.EOF unchanged -> RED on its row.
func TestNotesExternalCallErrorTreatsBrokenTransportAsRetryable(t *testing.T) {
	ext := &notesExternal{Base: "http://127.0.0.1:1"}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"EOF", io.EOF},
		{"unexpected EOF", io.ErrUnexpectedEOF},
		{"connection reset", syscall.ECONNRESET},
		{"network timeout", &net.DNSError{Err: "timeout", IsTimeout: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := notesExternalCallError(ext, tc.err)
			var down *meeting.EngineDownError
			if !errors.As(err, &down) || !down.Retryable || down.Reason != meeting.FailNotesEngineStart {
				t.Fatalf("err = %+v, want a retryable notes_engine_start", err)
			}
		})
	}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		got := notesExternalCallError(ext, err)
		var down *meeting.EngineDownError
		if errors.As(got, &down) || !errors.Is(got, err) {
			t.Fatalf("notesExternalCallError(%v) = %+v, want the context error unchanged", err, got)
		}
	}
}

// The external client never follows a redirect: a 307 would re-POST the meeting transcript to the target.
// Mutation: completeExternal, use http.DefaultClient -> RED (the target sees the transcript).
func TestNotesExternalCallDoesNotFollowRedirects(t *testing.T) {
	var targetCalls, redirectorCalls int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&targetCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"redirected"},"finish_reason":"stop"}]}`)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&redirectorCalls, 1)
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = redirector.URL
		c.NotesModelID = "qwen-x"
	}, nil, nil)
	_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "secret transcript"})
	if err == nil {
		t.Fatal("the redirect answer completed the notes call, want a refusal")
	}
	if got := atomic.LoadInt32(&redirectorCalls); got != 1 {
		t.Fatalf("the redirector received %d calls, want 1", got)
	}
	if got := atomic.LoadInt32(&targetCalls); got != 0 {
		t.Fatalf("the redirect target received %d calls, want none", got)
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
		srv.setChatBody(`{"choices":[{"message":{"role":"assistant","content":"second try"},"finish_reason":"stop"}]}`)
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
		dead := refusedURL(t) // nothing listens: the call is refused, and the refusal is retryable
		d := newTestDaemonSTT(t, dir, func(c *config.Config) {
			c.NotesURL = dead
			c.NotesModelID = "qwen-x"
		}, nil, nil)
		_, err := (llmChat{d: d}).Complete(context.Background(), meeting.Request{System: "s", User: "u"})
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
	if ext := d.notesExternalServer(context.Background()); ext == nil {
		t.Fatal("the running oMLX was not discovered")
	}
	n := d.Status().Notes
	if !n.Available || n.Engine != notesEngineExternal || n.Model != "qwen-loaded" {
		t.Fatalf("notes = %+v, want available external qwen-loaded", n)
	}
}

// The same blob split with the environment: the KEY=VALUE chunks after the argv come back as env, and the argv
// still never carries them.
// Mutation: notesSplitProcArgsEnv, drop the post-argv scan -> RED on the env assertion.
func TestNotesSplitProcArgsEnv(t *testing.T) {
	blob := func(argc int32, exe string, argv ...string) []byte {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.LittleEndian, argc)
		b.WriteString(exe)
		b.WriteByte(0)
		for b.Len()%4 != 0 {
			b.WriteByte(0)
		}
		for _, a := range argv {
			b.WriteString(a)
			b.WriteByte(0)
		}
		return b.Bytes()
	}
	raw := append(blob(1, "/Applications/oMLX.app/Contents/MacOS/oMLX", "omlx-server"),
		[]byte("OMLX_BASE_PATH=/Volumes/data/omlx\x00HOME=/h\x00")...)
	exe, argv, env, err := notesSplitProcArgsEnv(raw)
	if err != nil || exe != "/Applications/oMLX.app/Contents/MacOS/oMLX" || strings.Join(argv, "|") != "omlx-server" {
		t.Fatalf("notesSplitProcArgsEnv = %q, %v, %v; want the exe and the argv only", exe, argv, err)
	}
	if strings.Join(env, "|") != "OMLX_BASE_PATH=/Volumes/data/omlx|HOME=/h" {
		t.Fatalf("notesSplitProcArgsEnv env = %v, want [OMLX_BASE_PATH=/Volumes/data/omlx HOME=/h]", env)
	}
}

// OMLX_BASE_PATH in the environment the kernel left in the blob: oMLX reads that variable, and discovery takes
// its value. Empty values and other variables never name a base.
// Mutation: notesBaseFromEnv, always return "" -> RED on the first assertion.
func TestNotesBaseFromEnv(t *testing.T) {
	if got := notesBaseFromEnv([]string{"PATH=/bin", "OMLX_BASE_PATH=/Volumes/data/omlx", "HOME=/h"}); got != "/Volumes/data/omlx" {
		t.Fatalf("notesBaseFromEnv = %q, want /Volumes/data/omlx", got)
	}
	for _, env := range [][]string{nil, {}, {"OMLX_BASE_PATH="}, {"OMLX_BASE_PATH=  "}, {"PATH=/bin"}} {
		if got := notesBaseFromEnv(env); got != "" {
			t.Errorf("notesBaseFromEnv(%v) = %q, want \"\"", env, got)
		}
	}
}

// The bases the open files name: every open path under a base in a known oMLX file (<base>/settings.json,
// <base>/usage.sqlite3, <base>/logs/…) whose settings.json exists, in order and deduplicated. The app bundle,
// the python runtime and a stdout log in /tmp name no base; a base without settings.json is not readable and
// the scan moves on.
// Mutation: notesBasesFromOpenFiles, always return nil -> RED on every non-empty row.
func TestNotesBaseFromOpenFiles(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "omlx-home")
	if err := os.MkdirAll(filepath.Join(base, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other-home")
	if err := os.MkdirAll(filepath.Join(other, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		files []string
		want  []string
	}{
		{"logs name the base", []string{"/Applications/oMLX.app/x.metallib", base + "/logs/server.log"}, []string{base}},
		{"settings.json names its directory", []string{base + "/settings.json"}, []string{base}},
		{"usage.sqlite3 names its directory", []string{base + "/usage.sqlite3"}, []string{base}},
		{"the first base with settings.json wins", []string{other + "/logs/crash.log", base + "/logs/server.log"}, []string{base}},
		{"no known file, no base", []string{"/tmp/omlx-8098.log", "/Applications/oMLX.app/Contents/MacOS/oMLX"}, nil},
		{"a base without settings.json names nothing", []string{other + "/logs/server.log"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := notesBasesFromOpenFiles(tc.files); !slices.Equal(got, tc.want) {
				t.Fatalf("notesBasesFromOpenFiles(%v) = %q, want %q", tc.files, got, tc.want)
			}
		})
	}
}

// The candidate order, pinned: argv --base-path, then OMLX_BASE_PATH, then the open files, and only then
// ~/.omlx. Every step outranks the ones after it; the home default is the last resort, never a middle guess.
// Mutation: notesBaseCandidates, reorder or drop a step -> RED on that row.
func TestNotesBaseCandidatesOrder(t *testing.T) {
	dir := t.TempDir()
	base := func(name string) string { return filepath.Join(dir, name) }
	argvBase, envBase, openBase := base("argv"), base("env"), base("open")
	if err := os.MkdirAll(filepath.Join(openBase, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(openBase, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := []string{openBase + "/logs/server.log"}
	env := []string{"OMLX_BASE_PATH=" + envBase}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		proc notesDiscoverProc
		want []string
	}{
		{"argv outranks everything", notesDiscoverProc{
			Argv: []string{"omlx-server", "--base-path", argvBase}, Env: env, OpenFiles: files}, []string{argvBase, envBase, openBase}},
		{"env outranks the open files", notesDiscoverProc{Argv: []string{"omlx-server"}, Env: env, OpenFiles: files}, []string{envBase, openBase}},
		{"the open files outrank the home default", notesDiscoverProc{Argv: []string{"omlx-server"}, OpenFiles: files}, []string{openBase}},
		{"~/.omlx is the last resort", notesDiscoverProc{Argv: []string{"omlx-server"}}, []string{filepath.Join(home, ".omlx")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := notesBaseCandidates(tc.proc); !slices.Equal(got, tc.want) {
				t.Fatalf("notesBaseCandidates = %q, want %q", got, tc.want)
			}
		})
	}
}

// The skip reason notesBaseServingPort returns with ok=false is the FIRST candidate's read reason — the reason
// notesDiscover logs — decided in the same pass that tried the bases (#778), so a settings.json that changes
// between two reads can never make the logged reason disagree with what was tried. With no candidates at all,
// the reason is settings_unreadable, as the empty base's failed read was before.
// Mutation: notesBaseServingPort, return a constant "settings_unreadable" -> RED on the port_missing and
// port_mismatch rows. Call site: notesDiscover, pass a constant instead of skip to notesDiscoverSkip ->
// TestNotesDiscoverRejectsAMismatchedPort (both reasons log at Info) goes RED.
func TestNotesBaseServingPortSkipReason(t *testing.T) {
	dir := t.TempDir()
	baseA := filepath.Join(dir, "base-a")
	baseB := filepath.Join(dir, "base-b")
	for _, b := range []string{baseA, baseB} {
		if err := os.MkdirAll(b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	proc := notesDiscoverProc{PID: 4242, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX", Ports: []int{7000}}
	for _, tc := range []struct {
		name  string
		bases []string
		setup func()
		skip  string
		want  bool // a candidate wins
		port  int  // the winning base's settings port
	}{
		{"no candidates", nil, nil, "settings_unreadable", false, 0},
		{"the first base has no settings.json", []string{baseA, baseB}, func() {
			writeNotesSettings(t, baseB, 1, "k") // both fail: baseA unreadable, baseB mismatches
		}, "settings_unreadable", false, 0},
		{"the first base's port is missing", []string{baseA, baseB}, func() {
			writeNotesSettings(t, baseA, 0, "k")
			writeNotesSettings(t, baseB, 1, "k")
		}, "settings_port_missing", false, 0},
		{"the first base's port mismatches", []string{baseA, baseB}, func() {
			writeNotesSettings(t, baseA, 5000, "k")
			writeNotesSettings(t, baseB, 1, "k")
		}, "settings_port_mismatch", false, 0},
		{"the second base matches", []string{baseA, baseB}, func() {
			writeNotesSettings(t, baseA, 5000, "k")
			writeNotesSettings(t, baseB, 7000, "k")
		}, "", true, 7000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup()
			}
			set, skip, ok := notesBaseServingPort(proc, tc.bases)
			if ok != tc.want {
				t.Fatalf("ok = %v, want %v (skip %q)", ok, tc.want, skip)
			}
			if !ok {
				if skip != tc.skip {
					t.Fatalf("skip = %q, want %q", skip, tc.skip)
				}
				return
			}
			if set.Port != tc.port {
				t.Fatalf("set.Port = %d, want %d: the second base's settings must win", set.Port, tc.port)
			}
		})
	}
}

// The bug this fix is for: oMLX rewrites its process title to "omlx-server", so the candidate's argv carries no
// --base-path. Discovery still finds the base — from OMLX_BASE_PATH in the start's environment, or from the
// base's own open files — reads that base's settings.json, and discovers the server on its listening port.
// The ~/.omlx fallback is the wrong server's (another port), so with neither lookup the candidate is skipped.
// Mutation: notesBaseCandidates, drop the env step -> RED on the env row; drop the open-files step -> RED on the
// open-files row.
func TestNotesDiscoverFindsTheBaseWithoutArgv(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proc  notesDiscoverProc
		files []string // extra open files beyond the base's logs, for the negative rows
		want  bool
	}{
		{"env names the base", notesDiscoverProc{Argv: []string{"omlx-server"}}, nil, true},
		{"open files name the base", notesDiscoverProc{Argv: []string{"omlx-server"}}, nil, true},
		{"nothing names the base", notesDiscoverProc{Argv: []string{"omlx-server"}}, []string{"/tmp/omlx-8098.log"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
			base := filepath.Join(dir, "omlx-base")
			writeNotesSettings(t, base, srv.port(t), "test-key")
			proc := tc.proc
			if tc.name == "env names the base" {
				proc.Env = []string{"OMLX_BASE_PATH=" + base}
			}
			if tc.name == "open files name the base" {
				if err := os.MkdirAll(filepath.Join(base, "logs"), 0o755); err != nil {
					t.Fatal(err)
				}
				proc.OpenFiles = append([]string{base + "/logs/server.log", "/tmp/omlx-8098.log"}, tc.files...)
			}
			proc.PID, proc.Exe, proc.Ports = 4242, "/Applications/oMLX.app/Contents/MacOS/oMLX", []int{srv.port(t)}
			d := newTestDaemonSTT(t, dir, nil, nil, nil)
			notesDiscoverList = func() ([]notesDiscoverProc, error) {
				return []notesDiscoverProc{proc}, nil
			}
			ext := d.notesExternalServer(context.Background())
			if tc.want {
				if ext == nil || ext.Model != "qwen-loaded" {
					t.Fatalf("discovered = %+v, want qwen-loaded: the base is %s and the port matches", ext, base)
				}
			} else if ext != nil {
				t.Fatalf("a candidate with no base in argv, env or open files was discovered: %+v", ext)
			}
		})
	}
}

// The settings' port gate is unchanged without argv: a base whose settings.json names a port the process does
// not listen on is still another server's file, and the candidate is skipped — never accepted on the strength of
// the env or the open files alone.
// Mutation: notesDiscover, accept a candidate without the port check -> RED.
func TestNotesDiscoverPortGateWithoutArgv(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	base := filepath.Join(dir, "omlx-base")
	writeNotesSettings(t, base, 1, "test-key") // port 1: nothing this process listens on
	d := newTestDaemonSTT(t, dir, nil, nil, nil)
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		return []notesDiscoverProc{{PID: 4242, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX",
			Argv: []string{"omlx-server"}, Env: []string{"OMLX_BASE_PATH=" + base},
			OpenFiles: []string{base + "/logs/server.log"}, Ports: []int{srv.port(t)}}}, nil
	}
	if ext := d.notesExternalServer(context.Background()); ext != nil {
		t.Fatalf("a mismatched settings port was discovered without argv: %+v", ext)
	}
}

// The open files name more than one base: a process can keep files open under several bases, and the first one
// whose settings.json names a port this process does not listen on is another server's (or stale) file — the
// scan must try EVERY candidate base and take the first whose port matches, not skip the candidate whole.
// The ~/.omlx default can never leak in: HOME is a fresh temp dir.
// Mutation: notesBaseCandidates, keep only its first element -> RED on the first row.
func TestNotesDiscoverTriesEveryOpenFileBase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	base := func(dir, name string) string { return filepath.Join(dir, name) }
	for _, tc := range []struct {
		name  string
		portB int // the second base's settings port; srv.port(t) matches, 1 never does
		want  bool
	}{
		{"the second base's port matches", srv.port(t), true},
		{"no base's port matches", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			baseA, baseB := base(dir, "base-a"), base(dir, "base-b")
			writeNotesSettings(t, baseA, 1, "test-key") // port 1: nothing this process listens on
			writeNotesSettings(t, baseB, tc.portB, "test-key")
			for _, b := range []string{baseA, baseB} {
				if err := os.MkdirAll(filepath.Join(b, "logs"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			d := newTestDaemonSTT(t, dir, nil, nil, nil)
			notesDiscoverList = func() ([]notesDiscoverProc, error) {
				return []notesDiscoverProc{{PID: 4242, Exe: "/Applications/oMLX.app/Contents/MacOS/oMLX",
					Argv:      []string{"omlx-server"},
					OpenFiles: []string{baseA + "/logs/server.log", baseB + "/logs/server.log"},
					Ports:     []int{srv.port(t)}}}, nil
			}
			ext := d.notesExternalServer(context.Background())
			if tc.want {
				if ext == nil || ext.Model != "qwen-loaded" {
					t.Fatalf("discovered = %+v, want qwen-loaded: baseB (%s) names the matching port", ext, baseB)
				}
			} else if ext != nil {
				t.Fatalf("a candidate whose every base mismatches was discovered: %+v", ext)
			}
		})
	}
}

// refusedURL is the base URL of a port nothing can listen on, so a dial to it is always refused. A port freed by
// Listen+Close is not: a parallel test's server can bind it again, accept the dial and never answer, and a call
// made with context.Background() then hangs until the package timeout. Port 1 needs a privileged bind (the CI
// runners and dev machines run unprivileged); the guard turns a host where that is not true into a loud failure
// instead of a hang.
func refusedURL(t *testing.T) string {
	t.Helper()
	const addr = "127.0.0.1:1"
	if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
		_ = c.Close()
		t.Fatalf("something listens on %s: the dead-server tests need a refused port", addr)
	}
	return "http://" + addr
}
