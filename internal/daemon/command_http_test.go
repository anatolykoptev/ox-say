package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// cmdModel is a fake notes model server: handle gets the 0-based request number.
type cmdModel struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies [][]byte
}

func newCmdModel(t *testing.T, handle func(n int, w http.ResponseWriter, r *http.Request)) *cmdModel {
	t.Helper()
	m := &cmdModel{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		n := len(m.bodies)
		m.bodies = append(m.bodies, body)
		m.mu.Unlock()
		handle(n, w, r)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *cmdModel) requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

// cmdDeltas writes content deltas as the model server's SSE frames, flushing each, then the terminal frame.
func cmdDeltas(w http.ResponseWriter, deltas ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl := w.(http.Flusher)
	for _, d := range deltas {
		enc, _ := json.Marshal(d)
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", enc)
		fl.Flush()
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	fl.Flush()
}

type cmdRig struct {
	d     *Daemon
	srv   *httptest.Server
	model *cmdModel
}

func newCmdRig(t *testing.T, enabled bool, handle func(n int, w http.ResponseWriter, r *http.Request)) *cmdRig {
	t.Helper()
	model := newCmdModel(t, handle)
	d, mux := meetingFixture(t, func(c *config.Config) {
		c.NotesURL = model.srv.URL
		c.NotesModelID = "synthetic-command-model"
		c.GPUMemory = config.GPUMemoryUnified
	})
	if enabled {
		err := d.Meet.Store.UpdateSettings(func(cur meeting.Settings, _ error) (meeting.Settings, error) {
			cur.CommandModeEnabled = true
			return cur, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &cmdRig{d: d, srv: srv, model: model}
}

type cmdEvent struct{ name, data string }

func (r *cmdRig) post(t *testing.T, ctx context.Context, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.srv.URL+"/v1/command/turn", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// nextEvent reads one SSE event.
func nextEvent(t *testing.T, rd *bufio.Reader) (cmdEvent, bool) {
	t.Helper()
	var ev cmdEvent
	for {
		line, err := rd.ReadString('\n')
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			ev.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			ev.data = strings.TrimPrefix(line, "data: ")
		case line == "" && ev.name != "":
			return ev, true
		}
		if err != nil {
			return ev, false
		}
	}
}

func readEvents(t *testing.T, resp *http.Response) []cmdEvent {
	t.Helper()
	rd := bufio.NewReader(resp.Body)
	var out []cmdEvent
	for {
		ev, ok := nextEvent(t, rd)
		if !ok {
			return out
		}
		out = append(out, ev)
	}
}

func wantEvents(t *testing.T, got []cmdEvent, want ...cmdEvent) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}
}

const cmdBody = `{"request":"open Notes","observation":"e1 button \"New\"","history":[],"state":[]}`

func TestCommandTurn_FlagOffIs403AndNoModelCall(t *testing.T) {
	rig := newCmdRig(t, false, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "open Notes\n") })
	resp := rig.post(t, context.Background(), cmdBody)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || strings.TrimSpace(string(body)) != `{"error":"command_mode_off"}` {
		t.Fatalf("got %d %s, want 403 command_mode_off", resp.StatusCode, body)
	}
	if n := rig.model.requests(); n != 0 {
		t.Fatalf("the model was called %d times with command mode off", n)
	}
}

func TestCommandTurn_HoldsWithoutModelCall(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		arm          func(d *Daemon)
	}{
		{"dictation", "dictation", func(d *Daemon) { d.inflight.Store(1) }},
		{"notes job", "notes", func(d *Daemon) { d.notesJobs.Store(1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "open Notes\n") })
			tc.arm(rig.d)
			got := readEvents(t, rig.post(t, context.Background(), cmdBody))
			wantEvents(t, got, cmdEvent{"held", `{"reason":"` + tc.reason + `"}`})
			if n := rig.model.requests(); n != 0 {
				t.Fatalf("the model was called %d times while held", n)
			}
		})
	}
}

func TestCommandTurn_StreamsLinesAcrossChunkBoundaries(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) {
		cmdDeltas(w, "open No", "tes\r\n\n  press \"4\"", " \nkey cmd+", "n\n\r\n", "done : ok")
	})
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got,
		cmdEvent{"line", "open Notes"},
		cmdEvent{"line", `press "4"`},
		cmdEvent{"line", "key cmd+n"},
		cmdEvent{"line", "done : ok"},
		cmdEvent{"done", `{"lines":4}`},
	)
}

func TestCommandTurn_RequestLayout(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "wait settle\n") })
	first := `{"request":"make a note","observation":"SCREEN ONE","history":[],"state":[]}`
	second := `{"request":"make a note","observation":"SCREEN TWO",` +
		`"history":[{"role":"user","content":"REQUEST: make a note"},{"role":"assistant","content":"open Notes"}],` +
		`"state":["refused: press e7: no such element","user took control"]}`
	for _, body := range []string{first, second} {
		readEvents(t, rig.post(t, context.Background(), body))
	}
	type chatReq struct {
		Messages  []struct{ Role, Content string } `json:"messages"`
		MaxTokens int                              `json:"max_tokens"`
		Stream    bool                             `json:"stream"`
		Template  map[string]any                   `json:"chat_template_kwargs"`
	}
	var reqs [2]chatReq
	for i := range reqs {
		if err := json.Unmarshal(rig.model.bodies[i], &reqs[i]); err != nil {
			t.Fatal(err)
		}
	}
	a, b := reqs[0], reqs[1]
	if a.Messages[0].Role != "system" || a.Messages[0] != b.Messages[0] || a.Messages[0].Content == "" {
		t.Fatal("the system prompt differs between turns")
	}
	if a.MaxTokens != 512 || !a.Stream || a.Template["enable_thinking"] != false {
		t.Fatalf("request = %+v, want 512 tokens, streaming, thinking off", a)
	}
	if len(a.Messages) != 2 || len(b.Messages) != 4 {
		t.Fatalf("message counts = %d and %d, want 2 and 4", len(a.Messages), len(b.Messages))
	}
	if b.Messages[1].Content != "REQUEST: make a note" || b.Messages[2].Role != "assistant" {
		t.Fatalf("history not forwarded in order: %+v", b.Messages)
	}
	wantLast := "refused: press e7: no such element\nuser took control\nOBSERVATION\nSCREEN TWO\nEND OBSERVATION\n\nREQUEST: make a note"
	if got := b.Messages[3]; got.Role != "user" || got.Content != wantLast {
		t.Fatalf("last message = %+v, want user %q", got, wantLast)
	}
}

func TestCommandTurn_ClientDisconnectCancelsUpstreamAndReleasesSlot(t *testing.T) {
	cancelled := make(chan struct{})
	rig := newCmdRig(t, true, func(n int, w http.ResponseWriter, r *http.Request) {
		if n > 0 {
			cmdDeltas(w, "wait settle\n")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"open Notes\\n\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(cancelled)
	})
	ctx, cancel := context.WithCancel(context.Background())
	resp := rig.post(t, ctx, cmdBody)
	ev, ok := nextEvent(t, bufio.NewReader(resp.Body))
	if !ok || ev != (cmdEvent{"line", "open Notes"}) {
		t.Fatalf("first event = %v", ev)
	}
	cancel() // the app went away mid-stream
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the upstream request was not cancelled after the client disconnected")
	}
	waitUntil(t, 5*time.Second, "the turn to end", func() bool { return rig.d.cmd.turns.Load() == 0 })
	// The decode slot is free again: a second turn runs at once instead of waiting out the slot timeout.
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "wait settle"}, cmdEvent{"done", `{"lines":1}`})
}

func fastBusy(d *Daemon) {
	d.cmd.busyWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}
	d.cmd.busyBudget = time.Second
}

func TestCommandTurn_RetriesBusyModelBeforeFirstLine(t *testing.T) {
	rig := newCmdRig(t, true, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n < 2 {
			http.Error(w, `{"error":{"message":"busy","type":"busy"}}`, http.StatusTooManyRequests)
			return
		}
		cmdDeltas(w, "open Notes\n")
	})
	fastBusy(rig.d)
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
	if n := rig.model.requests(); n != 3 {
		t.Fatalf("model requests = %d, want 3 (two 429s, then success)", n)
	}
}

func TestCommandTurn_BusyForeverIsHeldModelBusy(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"busy","type":"busy"}}`, http.StatusTooManyRequests)
	})
	fastBusy(rig.d)
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"held", `{"reason":"model_busy"}`})
	if n := rig.model.requests(); n != 5 {
		t.Fatalf("model requests = %d, want 5 (the first try and four retries)", n)
	}
}

func TestCommandTurn_NoRetryAfterALineWasStreamed(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"open Notes\\n\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"overloaded\",\"type\":\"server_error\"}}\n\n")
	})
	fastBusy(rig.d)
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"error", `{"error":"model_error"}`})
	if n := rig.model.requests(); n != 1 {
		t.Fatalf("model requests = %d, want 1: a turn that already streamed a line must not retry", n)
	}
}

func TestCommandBusyWait_HonoursRetryAfterWithinBudget(t *testing.T) {
	c := commandState{busyWaits: []time.Duration{time.Second, 2 * time.Second}, busyBudget: 5 * time.Second}
	se := &meeting.StatusError{Code: http.StatusTooManyRequests, RetryAfter: 3 * time.Second}
	if wait, ok := c.busyWait(se, 0, 0); !ok || wait != 3*time.Second {
		t.Fatalf("wait = %v %v, want 3s true (Retry-After beats the 1s backoff)", wait, ok)
	}
	if _, ok := c.busyWait(se, 1, 3*time.Second); ok {
		t.Fatal("a wait past the budget must give up")
	}
	if _, ok := c.busyWait(se, 2, 0); ok {
		t.Fatal("no retry past the last backoff step")
	}
}

func TestHTTPChat_StatusErrorCarriesRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3")
		http.Error(w, "{}", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	err := meeting.HTTPChat{BaseURL: srv.URL}.Stream(context.Background(), meeting.Request{System: "s", User: "u"}, func(string) {})
	var se *meeting.StatusError
	if !errors.As(err, &se) || se.Code != 429 || se.RetryAfter != 3*time.Second {
		t.Fatalf("err = %v, want a 429 StatusError with RetryAfter 3s", err)
	}
}

func TestCommandTurn_SecondTurnSupersedesTheFirst(t *testing.T) {
	started := make(chan struct{}, 1)
	rig := newCmdRig(t, true, func(n int, w http.ResponseWriter, r *http.Request) {
		if n > 0 {
			cmdDeltas(w, "key cmd+n\n")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"open Notes\\n\"}}]}\n\n")
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-r.Context().Done()
	})
	respA := rig.post(t, context.Background(), cmdBody)
	rdA := bufio.NewReader(respA.Body)
	if ev, _ := nextEvent(t, rdA); ev != (cmdEvent{"line", "open Notes"}) {
		t.Fatalf("turn A first event = %v", ev)
	}
	<-started
	gotB := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, gotB, cmdEvent{"line", "key cmd+n"}, cmdEvent{"done", `{"lines":1}`})
	ev, ok := nextEvent(t, rdA)
	if !ok || ev != (cmdEvent{"error", `{"error":"superseded"}`}) {
		t.Fatalf("turn A closing event = %v, want error superseded", ev)
	}
}

func TestCommandTurn_HintCallsHoldWhileATurnRuns(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		cmdDeltas(w, "wait settle\n")
	})
	hint := localHintProvider{d: rig.d}
	if err := hint.hold(); err != nil {
		t.Fatalf("hint hold before a turn = %v, want none", err)
	}
	resp := rig.post(t, context.Background(), cmdBody)
	<-started
	err := hint.Stream(context.Background(), "s", "u", func() {}, func(string) {})
	var held meeting.ErrHintHeld
	if !errors.As(err, &held) || held.Reason != "command" {
		t.Fatalf("hint call during a command turn = %v, want held: command", err)
	}
	close(release)
	readEvents(t, resp)
	waitUntil(t, 5*time.Second, "the turn to end", func() bool { return rig.d.cmd.turns.Load() == 0 })
	if err := hint.hold(); err != nil {
		t.Fatalf("hint hold after the turn = %v, want none", err)
	}
}

func TestCommandModeSetting_TurningOnIsOwnerOnly(t *testing.T) {
	d, mux := meetingFixture(t, nil)
	d.ownerToken = "owner-secret"
	put := func(body, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/v1/meetings/settings", strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := put(`{"command_mode_enabled":true}`, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("turning command mode on without the owner token = %d, want 401", rec.Code)
	}
	if d.Meet.Store.Settings().CommandModeEnabled {
		t.Fatal("the refused request changed the setting")
	}
	rec := put(`{"command_mode_enabled":true}`, "owner-secret")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"command_mode_enabled":true`) {
		t.Fatalf("owner PUT = %d %s", rec.Code, rec.Body)
	}
	if rec := put(`{"command_mode_enabled":false}`, ""); rec.Code != http.StatusOK || d.Meet.Store.Settings().CommandModeEnabled {
		t.Fatalf("turning it off needs no token: %d", rec.Code)
	}
}

// A voice command is spoken with the dictation pipeline, so its turn arrives right after the dictation ended (and
// the STT session may still be listed): the post-dictation quiet window and the open-session check are politeness
// for live hints and must not hold it. A dictation request still being processed holds both (shared local model).
func TestCommandTurn_NotHeldByDictationQuietWindowOrOpenSession(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "open Notes\n") })
	rig.d.beginInteractive()()                    // a dictation just ended: inside interactiveQuiet
	rig.d.noteSTTSession(strings.Repeat("a", 32)) // and its STT session is still listed
	live := localHintProvider{d: rig.d}.hold()
	var held meeting.ErrHintHeld
	if !errors.As(live, &held) || held.Reason != "dictation" {
		t.Fatalf("live hint hold = %v, want held dictation", live)
	}
	if err := (localHintProvider{d: rig.d, command: true}).hold(); err != nil {
		t.Fatalf("command hold = %v, want none", err)
	}
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
}

func TestCommandTurn_HeldByDictationInFlight(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "open Notes\n") })
	rig.d.inflight.Store(1)
	err := localHintProvider{d: rig.d, command: true}.hold()
	var held meeting.ErrHintHeld
	if !errors.As(err, &held) || held.Reason != "dictation" {
		t.Fatalf("command hold with a dictation in flight = %v, want held dictation", err)
	}
}
