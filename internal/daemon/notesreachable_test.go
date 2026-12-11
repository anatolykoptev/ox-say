package daemon

// Tests of GET /v1/meetings/notes-model/reachable: whether the external notes model server the daemon would use
// actually answers. All servers are httptest stand-ins; no real oMLX runs.

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
)

// reachableAnswer decodes the route's JSON answer.
type reachableAnswer struct {
	Engine    string `json:"engine"`
	Reachable bool   `json:"reachable"`
	Model     string `json:"model"`
	Reason    string `json:"reason"`
}

// reachableGetRaw calls the route through the daemon's mux — the registered pattern, not just the handler — and
// returns the decoded answer with the raw body, so a test can look for a value the body must never carry.
func reachableGetRaw(t *testing.T, d *Daemon) (reachableAnswer, string) {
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
	return got, rec.Body.String()
}

// reachableGet calls the route through the daemon's mux and returns the decoded answer.
func reachableGet(t *testing.T, d *Daemon) reachableAnswer {
	t.Helper()
	got, _ := reachableGetRaw(t, d)
	return got
}

// warmDiscovery runs one notes-side discovery so the memo holds the fixture's server, as a notes call would.
func warmDiscovery(t *testing.T, d *Daemon) {
	t.Helper()
	if ext, _ := d.notesDiscoverCached(context.Background()); ext == nil {
		t.Fatal("the fixture's discovery found no server to warm the memo with")
	}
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

// The pinned server answers 200 but its /v1/models names no such model, and its chat confirm refuses the model by
// name: not reachable, model_not_served.
// Mutation: drop the model-id match in the pinned probe (accept any 200) -> this test goes RED.
func TestNotesReachablePinnedModelMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" { // the confirming ping is refused too: the model is not served
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"model not found"}}`))
			return
		}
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

// The pinned server answers 200 with a body that is not a model list, and the deadline has not ended: the list was
// answered, but names no model — model_not_served.
// Mutation: answer unreachable for every decode failure -> this test goes RED.
func TestNotesReachablePinnedUndecodableBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`<html>not a model list</html>`))
	}))
	defer srv.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Reachable || got.Reason != "model_not_served" {
		t.Fatalf("answer = %+v, want external/false/model_not_served", got)
	}
}

// The pinned server flushes 200 headers and a partial body, then stalls; the route's deadline ends the read. The
// model list was never obtained, so the answer is unreachable, not model_not_served.
// Mutation: answer model_not_served on every decode failure (no probeCtx.Err() check) -> this test goes RED.
func TestNotesReachablePinnedBodyCutByDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	oldDeadline := notesRouteTimeout
	notesRouteTimeout = 200 * time.Millisecond
	t.Cleanup(func() { notesRouteTimeout = oldDeadline })
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Reachable || got.Reason != "unreachable" {
		t.Fatalf("answer = %+v, want external/false/unreachable: the deadline cut the list short", got)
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

// The pinned server accepts only the bearer in a synthetic key file: reachable through the mux, and the raw answer
// omits the key. The key file is 0600 in a temp dir and the key is never printed.
// Mutation: remove the Authorization header line in notesPinnedProbe -> the server answers 401, this test goes RED
// (http_401 instead of reachable).
func TestNotesReachablePinnedKeyThroughTheMux(t *testing.T) {
	const key = "synthetic-notes-key-7f3a91"
	keyPath := filepath.Join(t.TempDir(), "notes.key")
	if err := os.WriteFile(keyPath, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"pinned-model"}]}`))
	}))
	defer srv.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
		c.NotesKeyFile = keyPath
	}, nil, nil)
	got, raw := reachableGetRaw(t, d)
	if got.Engine != notesEngineExternal || !got.Reachable || got.Reason != "" {
		t.Fatalf("answer = %+v, want external/true/\"\": the keyed probe was refused", got)
	}
	if strings.Contains(raw, key) {
		t.Fatal("the route's raw answer carries the notes key")
	}
}

// A key file that is a FIFO has no writer, so os.ReadFile would block the handler until one appears. The route
// answers key_unreadable at once, and the probe never reaches the server.
// Mutation: drop the os.Stat / IsRegular check in notesPinnedKey -> ReadFile blocks, the route does not answer in
// time, and this test goes RED (the t.Fatal below, not a build error).
func TestNotesReachablePinnedKeyFIFOUnreadable(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "notes.key")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("the probe reached the server; an unreadable key must stop it before the request")
	}))
	defer srv.Close()
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
		c.NotesKeyFile = fifo
	}, nil, nil)
	mux := http.NewServeMux()
	d.meetingRoutes(mux)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/meetings/notes-model/reachable", nil))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		// Release the stuck read so the handler goroutine ends, then fail.
		go func() {
			if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
				_ = w.Close()
			}
		}()
		t.Fatal("the route blocked on the FIFO key file; an unreadable key must answer at once")
	}
	var got reachableAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("the answer is not JSON: %v: %s", err, rec.Body.String())
	}
	if got.Reachable || got.Reason != "key_unreadable" {
		t.Fatalf("answer = %+v, want external/false/key_unreadable", got)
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

// No pinned URL and no memo: the route answers engine "local", reason "not_discovered_yet", and starts no process
// scan of its own — notesDiscover takes no context, so a scan from the route could outlive the route's deadline.
// Mutation: answer through notesExternalServer(ctx) (a cold scan from the route) -> the lister runs and this test
// goes RED.
func TestNotesReachableColdRouteNeverScans(t *testing.T) {
	d := newTestDaemonSTT(t, t.TempDir(), nil, nil, nil)
	var scans int32
	oldList := notesDiscoverList
	notesDiscoverList = func() ([]notesDiscoverProc, error) {
		atomic.AddInt32(&scans, 1)
		return nil, nil
	}
	t.Cleanup(func() { notesDiscoverList = oldList })
	got := reachableGet(t, d)
	if got.Engine != "local" || got.Reachable || got.Model != "" || got.Reason != "not_discovered_yet" {
		t.Fatalf("answer = %+v, want local/false/\"\"/not_discovered_yet", got)
	}
	if n := atomic.LoadInt32(&scans); n != 0 {
		t.Fatalf("the route ran %d process scans, want none", n)
	}
}

// A discovered oMLX with a warm memo: the route's own /api/status read names the model, so the answer is
// reachable=true with it. The fake server answers /api/status only; a probe to any other path is 404 and would
// flip the answer.
// Mutation: answer reachable=true from the memo without the live read (the pre-fix route) -> see
// TestNotesReachableDiscoveredMemoNotTrustedAfterFailure; add a second probe for the discovered server (e.g.
// /v1/models there too) -> the 404 flips the answer and this test goes RED.
func TestNotesReachableDiscoveredAnswersFromStatus(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"],"default_model":"qwen-default"}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	warmDiscovery(t, d)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || !got.Reachable || got.Model != "qwen-loaded" || got.Reason != "" {
		t.Fatalf("answer = %+v, want external/true/qwen-loaded/\"\"", got)
	}
}

// A discovered oMLX whose memo is warm but whose /api/status now fails: the route reports reachable=false with the
// live reason, and the memo is kept — the notes calls keep their discovery through a transport failure on purpose.
// Mutation: answer reachable=true from the memo (no live read in the route) -> both subtests go RED.
func TestNotesReachableDiscoveredMemoNotTrustedAfterFailure(t *testing.T) {
	t.Run("status_500", func(t *testing.T) {
		dir := t.TempDir()
		srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"]}`, "")
		d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
		warmDiscovery(t, d)
		srv.setStatusCode(http.StatusInternalServerError)
		got := reachableGet(t, d)
		if got.Engine != notesEngineExternal || got.Reachable || got.Reason != "http_500" {
			t.Fatalf("answer = %+v, want external/false/http_500", got)
		}
		if d.notesExternalKnown() == nil {
			t.Fatal("the route dropped the memo; only notes calls may forget a discovery on a server error")
		}
	})
	t.Run("server_gone", func(t *testing.T) {
		dir := t.TempDir()
		srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"]}`, "")
		d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
		warmDiscovery(t, d)
		srv.Close()
		got := reachableGet(t, d)
		if got.Engine != notesEngineExternal || got.Reachable || got.Reason != "unreachable" {
			t.Fatalf("answer = %+v, want external/false/unreachable", got)
		}
		if d.notesExternalKnown() == nil {
			t.Fatal("the route dropped the memo; a transport failure keeps the discovery for notes calls")
		}
	})
}

// A discovered oMLX whose /api/status stalls: the route's own deadline (shortened here to 200 ms) bounds the live
// read, so the route answers at once with reachable=false, "unreachable".
// Mutation: drop the context.WithTimeout in handleNotesModelReachable -> the read runs to the status timeout (2 s)
// and the elapsed check goes RED.
func TestNotesReachableRouteDeadlineBoundsStall(t *testing.T) {
	dir := t.TempDir()
	srv := newNotesFakeServer(t, `{"loaded_models":["qwen-loaded"]}`, "")
	d := notesDiscoverFixture(t, dir, srv, filepath.Join(dir, "omlx-base"), 4242, nil)
	warmDiscovery(t, d)
	wait := make(chan struct{})
	t.Cleanup(func() { close(wait) }) // registered after the server's own cleanup, so it runs first
	srv.setStatusWait(wait)
	oldDeadline := notesRouteTimeout
	notesRouteTimeout = 200 * time.Millisecond
	t.Cleanup(func() { notesRouteTimeout = oldDeadline })
	start := time.Now()
	got := reachableGet(t, d)
	elapsed := time.Since(start)
	if got.Reachable || got.Reason != "unreachable" {
		t.Fatalf("answer = %+v, want external/false/unreachable", got)
	}
	if elapsed > time.Second {
		t.Fatalf("the route took %v; its 200ms deadline must bound the status read", elapsed)
	}
}

// chatRecord is what the fake pinned server saw on /v1/chat/completions.
type chatRecord struct {
	mu        sync.Mutex
	calls     int
	model     string
	maxTokens int
	auth      string
}

func (c *chatRecord) snapshot() (int, string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, c.model, c.maxTokens
}

// newAliasServer serves listBody on /v1/models and chatCode/chatBody on /v1/chat/completions, recording the chat.
func newAliasServer(t *testing.T, listBody string, chatCode int, chatBody string, rec *chatRecord) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(listBody))
		case "/v1/chat/completions":
			var req struct {
				Model     string `json:"model"`
				MaxTokens int    `json:"max_tokens"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			rec.mu.Lock()
			rec.calls++
			rec.model, rec.maxTokens = req.Model, req.MaxTokens
			rec.auth = r.Header.Get("Authorization")
			rec.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(chatCode)
			_, _ = w.Write([]byte(chatBody))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A pinned server that serves the model under an alias its /v1/models list omits: the list does not name the model,
// one minimal chat completion for it answers 200, and the route is reachable with the configured model.
// Mutation: drop the chat confirm (answer model_not_served on an unlisted model) -> this test goes RED.
func TestNotesReachablePinnedAliasServed(t *testing.T) {
	const key = "synthetic-alias-key-41c2"
	keyPath := filepath.Join(t.TempDir(), "notes.key")
	if err := os.WriteFile(keyPath, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var rec chatRecord
	srv := newAliasServer(t, `{"data":[{"id":"other-model"}]}`, http.StatusOK, aliasReplyOK, &rec)
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
		c.NotesKeyFile = keyPath
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Engine != notesEngineExternal || !got.Reachable || got.Model != "pinned-model" || got.Reason != "" {
		t.Fatalf("answer = %+v, want external/true/pinned-model/\"\"", got)
	}
	calls, model, maxTokens := rec.snapshot()
	if calls != 1 || model != "pinned-model" || maxTokens != 1 {
		t.Fatalf("chat confirm: calls=%d model=%q max_tokens=%d, want one ping for pinned-model with max_tokens 1", calls, model, maxTokens)
	}
	rec.mu.Lock()
	auth := rec.auth
	rec.mu.Unlock()
	if auth != "Bearer "+key {
		t.Fatal("the chat confirm did not carry the key file's bearer")
	}
}

// aliasReplyOK is a one-token completion cut by max_tokens, as a real server answers the ping.
// It mirrors the local reasoning server: the one token went to reasoning_content, so content is empty.
const aliasReplyOK = `{"choices":[{"index":0,"message":{"role":"assistant","content":"","reasoning_content":"p"},"finish_reason":"length"}]}`

// A 200 whose body is an error object (oMLX commits 200 headers on a long request, then writes the refusal) or has
// no choice is not proof the model answers: http_200, not reachable.
// Mutation: answer reachable on the 200 status alone (skip the body check) -> this test goes RED.
func TestNotesReachablePinnedAliasErrorUnder200(t *testing.T) {
	for name, body := range map[string]string{
		"error object":   `{"error":{"message":"Prefill aborted: memory pressure","type":"server_error"}}`,
		"no choice":      `{"choices":[]}`,
		"null choice":    `{"choices":[null]}`,
		"empty choice":   `{"choices":[{}]}`,
		"number content": `{"choices":[{"message":{"role":"assistant","content":7}}]}`,
		"not json":       `<html>busy</html>`,
	} {
		t.Run(name, func(t *testing.T) {
			var rec chatRecord
			srv := newAliasServer(t, `{"data":[{"id":"other-model"}]}`, http.StatusOK, body, &rec)
			d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
				c.NotesURL = srv.URL
				c.NotesModelID = "pinned-model"
			}, nil, nil)
			got := reachableGet(t, d)
			if got.Reachable || got.Reason != "http_200" {
				t.Fatalf("answer = %+v, want external/false/http_200", got)
			}
		})
	}
}

// A 404 whose headers arrive and whose body then stalls past the deadline: the partial bytes name the model, but the
// probe never got the whole answer, so it is unreachable, not model_not_served.
// Mutation: drop the chatCtx.Err() check after the error-body read -> model_not_served, this test goes RED.
func TestNotesReachablePinnedAliasStalledErrorBody(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"other-model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"model`))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	oldDeadline := notesRouteTimeout
	notesRouteTimeout = 300 * time.Millisecond
	t.Cleanup(func() { notesRouteTimeout = oldDeadline })
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Reachable || got.Reason != "unreachable" {
		t.Fatalf("answer = %+v, want external/false/unreachable", got)
	}
}

// The chat confirm is refused for the model by name: model_not_served, not reachable.
// Mutation: answer reachable on any chat answer (ignore the status) -> this test goes RED.
func TestNotesReachablePinnedAliasRejected(t *testing.T) {
	var rec chatRecord
	srv := newAliasServer(t, `{"data":[{"id":"other-model"}]}`, http.StatusNotFound,
		`{"error":{"message":"model 'pinned-model' not found"}}`, &rec)
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Reachable || got.Reason != "model_not_served" {
		t.Fatalf("answer = %+v, want external/false/model_not_served", got)
	}
	if calls, _, _ := rec.snapshot(); calls != 1 {
		t.Fatalf("the route sent %d chat completions, want the one confirm that the server refused", calls)
	}
}

// The chat confirm answers another status: the answer names it, http_<code>, and the model is not claimed.
// Mutation: map every non-200 chat answer to model_not_served -> this test goes RED.
func TestNotesReachablePinnedAliasOtherStatus(t *testing.T) {
	var rec chatRecord
	srv := newAliasServer(t, `{"data":[{"id":"other-model"}]}`, http.StatusServiceUnavailable, `busy`, &rec)
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if got.Reachable || got.Reason != "http_503" {
		t.Fatalf("answer = %+v, want external/false/http_503", got)
	}
}

// A listed model is reachable on the list alone: no chat completion is sent.
// Mutation: always confirm with a chat completion, listed or not -> the call count goes RED.
func TestNotesReachablePinnedListedNoChat(t *testing.T) {
	var rec chatRecord
	srv := newAliasServer(t, `{"data":[{"id":"pinned-model"}]}`, http.StatusOK, aliasReplyOK, &rec)
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.NotesURL = srv.URL
		c.NotesModelID = "pinned-model"
	}, nil, nil)
	got := reachableGet(t, d)
	if !got.Reachable || got.Reason != "" {
		t.Fatalf("answer = %+v, want external/true", got)
	}
	if calls, _, _ := rec.snapshot(); calls != 0 {
		t.Fatalf("the route sent %d chat completions for a listed model, want none", calls)
	}
}
