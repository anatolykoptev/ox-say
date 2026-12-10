package daemon

// Tests of GET /v1/meetings/notes-model/reachable: whether the external notes model server the daemon would use
// actually answers. All servers are httptest stand-ins; no real oMLX runs.

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/anatolykoptev/ox-say/internal/config"
)

// reachableAnswer decodes the route's JSON answer.
type reachableAnswer struct {
	Engine    string `json:"engine"`
	Reachable bool   `json:"reachable"`
	Model     string `json:"model"`
	Reason    string `json:"reason"`
}

// reachableGet calls the route through the daemon's mux — the registered pattern, not just the handler.
func reachableGet(t *testing.T, d *Daemon) reachableAnswer {
	t.Helper()
	mux := http.NewServeMux()
	d.meetingRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/meetings/notes-model/reachable", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var got reachableAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("the answer is not JSON: %v: %s", err, rec.Body.String())
	}
	return got
}

// The pinned server answers 200 and its /v1/models names the pinned model: reachable.
// Mutation: drop the model-id match in the pinned probe (accept any 200) -> TestNotesReachablePinnedModelServed
// stays green but TestNotesReachablePinnedModelMissing goes RED.
func TestNotesReachablePinnedModelServed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("the probe asked %q, want /v1/models", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"other-model"},{"id":"pinned-model"}]}`))
	}))
	defer srv.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || !got.Reachable || got.Model != "pinned-model" || got.Reason != "" {
		t.Fatalf("answer = %+v, want external/true/pinned-model/\"\"", got)
	}
}

// The pinned server answers 200 but its /v1/models names no such model: not reachable, model_not_served.
// Mutation: drop the model-id match in the pinned probe (accept any 200) -> this test goes RED.
func TestNotesReachablePinnedModelMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"some-other-model"}]}`))
	}))
	defer srv.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || got.Reachable || got.Reason != "model_not_served" {
		t.Fatalf("answer = %+v, want external/false/model_not_served", got)
	}
}

// The pinned server refuses the key: not reachable, http_401 — the probe sends the bearer only when the key file
// carries one, and the answer never carries the key.
// Mutation: send no Authorization header in the pinned probe -> this test stays green (401 either way) but the
// no-key contract goes untested; drop the "http_"+code status mapping -> this test goes RED.
func TestNotesReachablePinnedHTTP401(t *testing.T) {
	var sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
		c.NotesKeyFile = "" // no key file: the server's refusal is its own, answered http_401
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || got.Reachable || got.Reason != "http_401" {
		t.Fatalf("answer = %+v, want external/false/http_401", got)
	}
	if sawAuth != "" {
		t.Fatalf("the probe sent %q without a key file, want no Authorization", sawAuth)
	}
}

// The pinned port has no listener: not reachable, "unreachable" — a transport error, not an HTTP answer.
// Mutation: map a transport error to "" or to "http_0" -> this test goes RED.
func TestNotesReachablePinnedClosedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + ln.Addr().String()
	_ = ln.Close() // nothing listens now
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = dead
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || got.Reachable || got.Reason != "unreachable" {
		t.Fatalf("answer = %+v, want external/false/unreachable", got)
	}
}

// The pinned server 307-redirects the probe: the redirect is the answer, never followed — reachable=false with
// http_307, and the redirect target sees nothing.
// Mutation: use http.DefaultClient (or drop CheckRedirect) in the pinned probe -> this test goes RED (the target
// would be reached and the probe could report reachable).
func TestNotesReachablePinnedRedirectNotFollowed(t *testing.T) {
	var targetCalls int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&targetCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"pinned-model"}]}`))
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = redirector.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || got.Reachable || got.Reason != "http_307" {
		t.Fatalf("answer = %+v, want external/false/http_307", got)
	}
	if n := atomic.LoadInt32(&targetCalls); n != 0 {
		t.Fatalf("the redirect target received %d calls, want none: the probe must not follow redirects", n)
	}
}

// No pinned URL and no running oMLX: engine "local", reachable=false, reason "local_engine" — the route says
// nothing about the daemon's own child.
// Mutation: answer external (or reachable=true) when notesExternalServer is nil -> this test goes RED.
func TestNotesReachableLocalEngine(t *testing.T) {
	d := newTestDaemonSTT(t, t.TempDir(), nil, nil, nil) // the fixture's lister finds no model server
	got := reachableGet(t, d)
	if got.Engine != "local" || got.Reachable || got.Model != "" || got.Reason != "local_engine" {
		t.Fatalf("answer = %+v, want local/false/\"\"/local_engine", got)
	}
}

// A discovered oMLX: notesExternalServer's own /api/status re-read already named the model, so the route answers
// reachable=true with it — no second probe. The fake server answers /api/status only; a probe to any other path
// is 404 and would flip the answer.
// Mutation: add a second probe for the discovered server (e.g. probe /v1/models there too) -> the 404 flips the
// answer and this test goes RED.
func TestNotesReachableDiscoveredAnswersFromStatus(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || !got.Reachable || got.Model != "qwen-loaded" || got.Reason != "" {
		t.Fatalf("answer = %+v, want external/true/qwen-loaded/\"\"", got)
	}
}
