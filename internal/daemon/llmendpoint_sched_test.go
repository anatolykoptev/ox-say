package daemon

// Scheduling of the OpenAI-compatible endpoint against meeting notes and
// against its own clients (issue #537, review round 1): notes first, bounded
// queue, per-request maximum, slow readers, and what gets logged.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/go-mcpserver"

	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

func waitUntil(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %v", what, limit)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func slotBusy(s *reqSlot) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy
}

// A notes call that queues behind waiting endpoint requests is served first.
func TestReqSlotNotesCallJumpsTheEndpointQueue(t *testing.T) {
	s := newReqSlot()
	if err := s.take(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	order := make(chan string, 2)
	endpointUp := make(chan struct{})
	go func() {
		close(endpointUp)
		if err := s.take(t.Context(), false); err == nil {
			order <- "endpoint"
			s.release()
		}
	}()
	<-endpointUp
	time.Sleep(100 * time.Millisecond) // the endpoint request is queued first
	go func() {
		if err := s.take(t.Context(), true); err == nil {
			order <- "notes"
			s.release()
		}
	}()
	time.Sleep(100 * time.Millisecond)
	s.release()
	if first := <-order; first != "notes" {
		t.Fatalf("%s was served before the notes call", first)
	}
	if second := <-order; second != "endpoint" {
		t.Fatalf("second = %s", second)
	}
}

// takeNotesSlot never succeeds after its deadline, free slot or not.
func TestReqSlotNeverSucceedsAfterTheDeadline(t *testing.T) {
	s := newReqSlot()
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for i := 0; i < 200; i++ { // a select between a ready channel and a dead context is a coin flip
		if err := s.take(ctx, i%2 == 0); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("take #%d after the deadline = %v, want DeadlineExceeded", i, err)
		}
	}
	if slotBusy(s) {
		t.Fatal("a refused take left the slot busy")
	}
}

// While a meeting's notes job is queued or running, a new endpoint request is
// refused at admission (503 + Retry-After) before its body is read; a request
// already streaming is not killed.
// Mutation: llmendpoint.go handleLLMChat, delete the `d.notesJobs.Load() > 0`
// refusal block -> RED (the request is admitted and answered 200).
func TestLLMEndpointRefusedWhileANotesJobIsQueued(t *testing.T) {
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	d.notesJobs.Add(1)
	body := &readCounter{r: strings.NewReader(`{"model":"notes","messages":[]}`)}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer "+d.currentLLMKey())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("during a notes job -> %d (Retry-After %q), want 503 + Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}
	if body.n.Load() != 0 {
		t.Fatal("the refused request's body was read")
	}
	d.notesJobs.Add(-1)
	if rec := llmReq(mux, http.MethodPost, "/v1/chat/completions", d.currentLLMKey(), `{"model":"notes","messages":[]}`); rec.Code != http.StatusOK {
		t.Fatalf("after the notes job ended -> %d, want 200", rec.Code)
	}
}

// readCounter counts the Read calls a body receives.
type readCounter struct {
	r io.Reader
	n atomic.Int64
}

func (c *readCounter) Read(p []byte) (int, error) { c.n.Add(1); return c.r.Read(p) }

// The notes job's own counter spans the whole job (queued included) and is
// released on every way out.
func TestNotesJobTurnCountsTheWholeJob(t *testing.T) {
	d, _, _ := llmEndpointFixture(t, nil)
	if n := d.notesJobs.Load(); n != 0 {
		t.Fatalf("notesJobs at rest = %d", n)
	}
	leave, err := d.notesJobTurn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n := d.notesJobs.Load(); n != 1 {
		t.Fatalf("notesJobs during a job = %d, want 1", n)
	}
	leave()
	leave() // idempotent
	if n := d.notesJobs.Load(); n != 0 {
		t.Fatalf("notesJobs after the job = %d, want 0", n)
	}
}

// A notes call that waits behind an agent stream does not burn its own timer
// while it waits: the 20-minute (here 400 ms) clock starts at the slot.
// Mutation: meetings.go llmChat.Complete, move `callCtx, cancel :=
// context.WithTimeout(ctx, notesCallTimeout)` back above takeNotesSlot ->
// RED (the call times out having never started).
func TestANotesCallQueuedBehindAnAgentDoesNotTimeOutEarly(t *testing.T) {
	d, _, _ := llmEndpointFixture(t, nil)
	keep := notesCallTimeout
	notesCallTimeout = 400 * time.Millisecond
	t.Cleanup(func() { notesCallTimeout = keep })
	if err := d.notesReqSlot.take(t.Context(), false); err != nil { // an agent stream holds the slot
		t.Fatal(err)
	}
	go func() {
		time.Sleep(900 * time.Millisecond) // longer than the call's whole timeout
		d.notesReqSlot.release()
	}()
	out, err := (llmChat{d: d}).Complete(t.Context(), meeting.Request{System: "s", User: "u"})
	if err != nil {
		t.Fatalf("the queued notes call failed: %v", err)
	}
	if out != "the canned notes" {
		t.Fatalf("out = %q", out)
	}
}

// More than one running and llmMaxWaiters queued is refused BEFORE a body is
// read, so the bodies in memory stay bounded.
func TestLLMEndpointRefusesBeyondTheQueueBeforeReadingTheBody(t *testing.T) {
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	for i := 0; i < 1+llmMaxWaiters; i++ {
		d.llmGate <- struct{}{}
	}
	body := &readCounter{r: strings.NewReader(strings.Repeat("x", 1<<20))}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Authorization", "Bearer "+d.currentLLMKey())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("with the queue full -> %d, want 503 + Retry-After", rec.Code)
	}
	if body.n.Load() != 0 {
		t.Fatal("a request refused for the full queue still had its body read")
	}
	// The tokens come back: after they are released the next request is served.
	for i := 0; i < 1+llmMaxWaiters; i++ {
		<-d.llmGate
	}
	if rec := llmReq(mux, http.MethodPost, "/v1/chat/completions", d.currentLLMKey(), `{"model":"notes","messages":[]}`); rec.Code != http.StatusOK {
		t.Fatalf("after the queue drained -> %d", rec.Code)
	}
}

// A queued request waits for the slot up to its slot budget: served when the
// holder finishes inside it, refused with Retry-After when not.
func TestLLMEndpointQueuedRequestWaitsForTheSlotThenGivesUp(t *testing.T) {
	keep, keepSlot := llmWaitBudget, llmSlotBudget
	llmWaitBudget, llmSlotBudget = 5*time.Second, 600*time.Millisecond
	t.Cleanup(func() { llmWaitBudget, llmSlotBudget = keep, keepSlot })
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	if err := d.notesReqSlot.take(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	// Released inside the budget: served.
	go func() { time.Sleep(200 * time.Millisecond); d.notesReqSlot.release() }()
	start := time.Now()
	if rec := llmReq(mux, http.MethodPost, "/v1/chat/completions", d.currentLLMKey(), `{"model":"notes","messages":[]}`); rec.Code != http.StatusOK {
		t.Fatalf("queued behind a short holder -> %d %s", rec.Code, rec.Body)
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Fatal("the request did not wait for the slot")
	}
	// Held past the budget: refused.
	if err := d.notesReqSlot.take(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	defer d.notesReqSlot.release()
	start = time.Now()
	rec := llmReq(mux, http.MethodPost, "/v1/chat/completions", d.currentLLMKey(), `{"model":"notes","messages":[]}`)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("behind a long holder -> %d, want 503 + Retry-After", rec.Code)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the refusal took %v, the slot budget is 600ms", took)
	}
}

// A client that stops reading is cut after the per-write deadline and the slot
// comes back — it cannot hold the model for the upstream's whole timeout.
// Mutation: llmendpoint.go streamLLM, delete the rc.SetWriteDeadline call
// -> RED (the slot is still busy long after the deadline).
func TestLLMEndpointSlowReaderReleasesTheSlot(t *testing.T) {
	keep := llmWriteDeadline
	llmWriteDeadline = 400 * time.Millisecond
	t.Cleanup(func() { llmWriteDeadline = keep })
	t.Setenv("OXSAY_FAKE_LLM_WORD_KB", "8192") // 3 x 8 MiB: far past any socket buffer
	t.Setenv("OXSAY_FAKE_LLM_CHUNK_MS", "5")
	reqlog := filepath.Join(t.TempDir(), "req.log")
	t.Setenv("OXSAY_FAKE_LLM_REQLOG", reqlog)
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetReadBuffer(4096) // a reader that takes almost nothing
	}
	payload := `{"model":"notes","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	_, _ = io.WriteString(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: "+srv.Listener.Addr().String()+
		"\r\nAuthorization: Bearer "+d.currentLLMKey()+"\r\nContent-Type: application/json\r\nContent-Length: "+
		strconv.Itoa(len(payload))+"\r\n\r\n"+payload)
	// The stream starts: the slot is taken. Then the client never reads another byte.
	waitUntil(t, 10*time.Second, "the stream to take the slot", func() bool { return slotBusy(d.notesReqSlot) })
	waitUntil(t, 10*time.Second, "the slot to come back after the client stopped reading", func() bool { return !slotBusy(d.notesReqSlot) })
	waitUntil(t, 5*time.Second, "the upstream to be cancelled", func() bool {
		raw, _ := os.ReadFile(reqlog)
		return strings.Contains(string(raw), "chat-cancelled")
	})
}

// One request runs at most llm_endpoint_max_s: an endless stream is ended
// cleanly (the client sees EOF, not an error), the upstream is cancelled and
// the slot is free again.
func TestLLMEndpointMaxDurationEndsAStreamCleanly(t *testing.T) {
	t.Setenv("OXSAY_FAKE_LLM_ENDLESS", "1")
	t.Setenv("OXSAY_FAKE_LLM_CHUNK_MS", "50")
	reqlog := filepath.Join(t.TempDir(), "req.log")
	t.Setenv("OXSAY_FAKE_LLM_REQLOG", reqlog)
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	// Below the route's own floor on purpose: a test cannot wait ten seconds.
	err := d.Meet.Store.UpdateSettings(func(cur meeting.Settings, _ error) (meeting.Settings, error) {
		cur.LLMEndpointMaxS = 1
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"notes","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+d.currentLLMKey())
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(bufio.NewReader(resp.Body))
	if err != nil {
		t.Fatalf("the stream did not end cleanly: %v (read %d bytes)", err, len(raw))
	}
	took := time.Since(start)
	if took < 900*time.Millisecond || took > 6*time.Second {
		t.Fatalf("the stream ended after %v, want about the 1 s maximum", took)
	}
	if !bytes.Contains(raw, []byte(`"more `)) {
		t.Fatalf("no chunk arrived before the cap: %q", raw)
	}
	waitUntil(t, 5*time.Second, "the slot to be free", func() bool { return !slotBusy(d.notesReqSlot) })
	waitUntil(t, 5*time.Second, "the upstream to be cancelled", func() bool {
		b, _ := os.ReadFile(reqlog)
		return strings.Contains(string(b), "chat-cancelled")
	})
}

// A non-EOF upstream read error and a downstream write failure are logged —
// error text only, never a header or a payload — instead of vanishing.
func TestLLMEndpointLogsStreamFailures(t *testing.T) {
	var buf bytes.Buffer
	d, _, _ := llmEndpointFixture(t, nil)
	d.log = slog.New(slog.NewTextHandler(&buf, nil))
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	upErr, downErr := streamLLM(httptest.NewRecorder(), io.MultiReader(strings.NewReader("secret-prompt-text"), failingReader{}))
	if upErr == nil || downErr != nil {
		t.Fatalf("upstream failure not reported: up=%v down=%v", upErr, downErr)
	}
	d.logLLMStream(r, r.Context(), upErr, downErr)
	_, downErr = streamLLM(failingWriter{httptest.NewRecorder()}, strings.NewReader("secret-prompt-text"))
	if downErr == nil {
		t.Fatal("a failing write was not reported")
	}
	d.logLLMStream(r, r.Context(), nil, downErr)
	out := buf.String()
	if !strings.Contains(out, "the notes engine's stream failed") || !strings.Contains(out, "the client stopped reading") {
		t.Fatalf("stream failures not logged: %q", out)
	}
	if strings.Contains(out, "secret-prompt-text") {
		t.Fatalf("a payload reached the log: %q", out)
	}
	// An encode failure on a new route is logged and answers 500, not an empty 200.
	buf.Reset()
	rec := httptest.NewRecorder()
	d.writeLLMJSON(rec, http.StatusOK, map[string]any{"bad": make(chan int)})
	if rec.Code != http.StatusInternalServerError || !strings.Contains(buf.String(), "could not be encoded") {
		t.Fatalf("encode failure: %d, log %q", rec.Code, buf.String())
	}
}

// A capped stream must end with a final SSE error event and [DONE], never a
// silent EOF.
// Mutation: llmendpoint.go llmProxy, delete the error-event write -> this test fails.
func TestLLMEndpointMaxDurationEndsWithErrorEvent(t *testing.T) {
	t.Setenv("OXSAY_FAKE_LLM_ENDLESS", "1")
	t.Setenv("OXSAY_FAKE_LLM_CHUNK_MS", "50")
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	err := d.Meet.Store.UpdateSettings(func(cur meeting.Settings, _ error) (meeting.Settings, error) {
		cur.LLMEndpointMaxS = 1
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"notes","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+d.currentLLMKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(bufio.NewReader(resp.Body))
	if err != nil {
		t.Fatalf("the stream did not end cleanly: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"stream_cut"`)) || !bytes.Contains(raw, []byte("data: [DONE]")) {
		t.Fatalf("the stream did not end with the error event and [DONE]: %q", raw)
	}
}

// An SSE stream cut while one event is only partly forwarded drops that
// partial event: the terminal error event starts on its own line, so the client
// can parse the cut instead of receiving one malformed data line.
// Mutation: llmendpoint.go streamLLM, write every read through without buffering
// complete SSE events -> RED (the partial prefix reaches the client).
func TestLLMEndpointSSEStreamCutDropsPartialEvent(t *testing.T) {
	d, _, _ := llmEndpointFixture(t, nil)
	if err := os.MkdirAll(d.Cfg.RunDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Cfg.RunDir(), notesKeyFile), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	partial := `data: {"partial":`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(partial))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer upstream.Close()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.llmProxy(w, r, upstream.URL, []byte(`{"model":"notes","stream":true}`))
	}))
	defer front.Close()
	resp, err := http.Post(front.URL, "application/json", nil)
	if err != nil {
		t.Fatalf("the client could not reach the endpoint: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("a cut SSE stream must still end cleanly after its terminal events: %v", err)
	}
	if bytes.Contains(raw, []byte(partial)) {
		t.Fatalf("the incomplete upstream event reached the client: %q", raw)
	}
	if !bytes.Contains(raw, []byte(`"stream_cut"`)) || !bytes.Contains(raw, []byte("data: [DONE]\n\n")) {
		t.Fatalf("the stream did not end with parseable terminal events: %q", raw)
	}
}

// SSE forwarding waits for event boundaries even when upstream reads split an
// event: split complete events reach the client byte for byte, while an event
// left incomplete at EOF is reported as an upstream cut and is not forwarded.
func TestStreamLLMSSEForwardsCompleteEventsAcrossReadBoundaries(t *testing.T) {
	w := newWriteDeadlineWriter()
	w.Header().Set("Content-Type", "text/event-stream")
	src := &stringChunksReader{chunks: []string{
		"data: one",
		"\n",
		"\ndata: two\n\n",
		"data: partial",
	}}
	upErr, downErr := streamLLM(w, src)
	if !errors.Is(upErr, io.ErrUnexpectedEOF) || downErr != nil {
		t.Fatalf("an incomplete final event: up=%v down=%v, want unexpected EOF upstream", upErr, downErr)
	}
	if got, want := w.body.String(), "data: one\n\ndata: two\n\n"; got != want {
		t.Fatalf("forwarded SSE %q, want only the complete events %q", got, want)
	}
}

// A terminal stream-cut write starts a new bounded deadline instead of
// inheriting one left over from the last chunk; the per-chunk deadline is
// cleared once that chunk has flushed.
// Mutation: llmendpoint.go streamLLM, delete the deadline clear after Flush ->
// RED (the deadline remains armed); writeStreamCut, delete its fresh deadline ->
// RED (the terminal write hits the expired deadline).
func TestStreamCutTerminalWriteGetsAFreshDeadline(t *testing.T) {
	keep := llmWriteDeadline
	llmWriteDeadline = 40 * time.Millisecond
	t.Cleanup(func() { llmWriteDeadline = keep })
	w := newWriteDeadlineWriter()
	w.Header().Set("Content-Type", "text/event-stream")
	upErr, downErr := streamLLM(w, io.MultiReader(strings.NewReader("data: one\n\n"), failingReader{}))
	if upErr == nil || downErr != nil {
		t.Fatalf("upstream failure not reported: up=%v down=%v", upErr, downErr)
	}
	if !w.deadline.IsZero() {
		t.Errorf("the per-chunk write deadline stayed armed after a successful flush")
	}
	time.Sleep(2 * llmWriteDeadline)
	d, _, _ := llmEndpointFixture(t, nil)
	w.writeDeadlines = nil
	before := time.Now()
	d.writeStreamCut(w, context.Background())
	if len(w.writeDeadlines) == 0 || w.writeDeadlines[0].IsZero() {
		t.Fatalf("the terminal write had no fresh deadline: %v", w.writeDeadlines)
	}
	if deadline := w.writeDeadlines[0]; deadline.Before(before.Add(llmWriteDeadline)) || deadline.After(time.Now().Add(llmWriteDeadline)) {
		t.Fatalf("the terminal deadline %v is not the bounded fresh one armed at the write", deadline)
	}
	if !w.deadline.IsZero() {
		t.Errorf("the terminal write deadline stayed armed after a successful flush")
	}
	raw := w.body.String()
	if !strings.Contains(raw, `"stream_cut"`) || !strings.Contains(raw, "data: [DONE]\n\n") {
		t.Fatalf("the terminal events did not write past the expired chunk deadline (expired=%v): %q", w.expired, raw)
	}
}

// A failure writing or flushing the terminal stream-cut events is logged rather
// than discarded: this is the client's only error signal, and silence reads as
// a clean EOF in exactly the failure path that needs diagnosis.
// Mutation: llmendpoint.go writeStreamCut, discard the Flush error -> RED (no log).
func TestStreamCutTerminalWriteFailureIsLogged(t *testing.T) {
	w := newWriteDeadlineWriter()
	w.Header().Set("Content-Type", "text/event-stream")
	w.flushErr = errors.New("broken pipe")
	var buf bytes.Buffer
	d, _, _ := llmEndpointFixture(t, nil)
	d.log = slog.New(slog.NewTextHandler(&buf, nil))
	d.writeStreamCut(w, context.Background())
	if !strings.Contains(buf.String(), "could not write the stream-cut events") {
		t.Fatalf("the terminal flush failure was not logged: %q", buf.String())
	}
}

// A non-SSE body cut mid-way is aborted (transport error, never a short body), also behind the server's
// Recovery middleware, which turns a panic into a 500 text appended to the body.
// Mutation: llmendpoint.go writeStreamCut, replace abortResponse(w) with panic(http.ErrAbortHandler) -> this test fails.
func TestLLMEndpointNonSSEStreamCutAbortsConnection(t *testing.T) {
	d, _, _ := llmEndpointFixture(t, nil)
	srv := httptest.NewServer(mcpserver.Recovery(slog.New(slog.NewTextHandler(io.Discard, nil)))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[`))
		d.writeStreamCut(w, r.Context())
	})))
	defer srv.Close()
	resp, err := http.Post(srv.URL, "application/json", nil)
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("the client saw a clean response from a cut non-SSE body")
	}
}

// Mutation: llmendpoint.go llmProxy, delete the `d.writeStreamCut(w, uctx)` call -> the client sees a clean short body -> this test fails.
func TestLLMEndpointProxyAbortsAJSONAnswerCutByTheUpstream(t *testing.T) {
	d, _, _ := llmEndpointFixture(t, nil)
	if err := os.MkdirAll(d.Cfg.RunDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Cfg.RunDir(), notesKeyFile), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer upstream.Close()
	front := httptest.NewServer(mcpserver.Recovery(slog.New(slog.NewTextHandler(io.Discard, nil)))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.llmProxy(w, r, upstream.URL, []byte(`{"model":"notes"}`))
	})))
	defer front.Close()
	resp, err := http.Post(front.URL, "application/json", nil)
	if err != nil {
		t.Fatalf("the client could not reach the endpoint: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Fatal("the client saw a clean response from a JSON answer cut by the upstream")
	}
	if !bytes.HasPrefix(raw, []byte(`{"choices":[`)) {
		t.Fatalf("the prefix %q did not reach the client: %q", `{"choices":[`, raw)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("upstream reset") }

// stringChunksReader returns at most one configured chunk per Read, making
// upstream read boundaries deterministic rather than depending on strings.Reader's
// capacity to fill the proxy buffer at once.
type stringChunksReader struct{ chunks []string }

func (r *stringChunksReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[0])
	r.chunks[0] = r.chunks[0][n:]
	if r.chunks[0] == "" {
		r.chunks = r.chunks[1:]
	}
	return n, nil
}

type failingWriter struct{ http.ResponseWriter }

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// writeDeadlineWriter is a response writer whose deadline behaviour matches a
// network connection closely enough for the proxy: a write after a non-zero
// expired deadline fails, and ResponseController can both arm and clear it.
type writeDeadlineWriter struct {
	header         http.Header
	body           bytes.Buffer
	deadline       time.Time
	writeDeadlines []time.Time
	expired        bool
	flushErr       error
}

func newWriteDeadlineWriter() *writeDeadlineWriter {
	return &writeDeadlineWriter{header: make(http.Header)}
}

func (w *writeDeadlineWriter) Header() http.Header { return w.header }
func (w *writeDeadlineWriter) WriteHeader(int)     {}
func (w *writeDeadlineWriter) FlushError() error   { return w.flushErr }
func (w *writeDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}
func (w *writeDeadlineWriter) Write(p []byte) (int, error) {
	w.writeDeadlines = append(w.writeDeadlines, w.deadline)
	if !w.deadline.IsZero() && !time.Now().Before(w.deadline) {
		w.expired = true
		return 0, errors.New("write deadline exceeded")
	}
	return w.body.Write(p)
}

// Dictation runs on the resident STT server, which is no part of the large
// engines' turns: a running endpoint request holds the notes model's turn and
// guard, and neither stops a dictation request from getting its server — while
// another large engine (the fast voice) does wait behind that turn.
func TestDictationIsNotBlockedByAnEndpointRequestsTurn(t *testing.T) {
	d, _, _ := llmEndpointFixture(t, nil)
	if d.STTSup == nil {
		t.Fatal("the fixture has no STT supervisor: the test would prove nothing")
	}
	other := &engine.Supervisor{} // stands in for the fast voice
	d.mem = &residency{
		change:  make(chan struct{}),
		engines: []*engine.Supervisor{d.LLMSup, other},
		log:     d.log,
		stop:    func(context.Context, *engine.Supervisor) error { return nil },
	}
	leave, err := d.llmEndpointTurn(t.Context()) // the endpoint request's turn, held for its stream
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	g := d.LLMSup.Acquire() // and its guard
	defer g.Release()
	for _, e := range d.largeEngineSups() {
		if e == d.STTSup {
			t.Fatal("the STT server is among the engines that take turns")
		}
	}
	// The contrast: a managed large engine does wait.
	wctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := d.mem.enter(wctx, other, 0); err == nil {
		t.Fatal("the control engine entered while the notes turn was held: the test would prove nothing")
	}
	// Dictation: its server comes up at once.
	sctx, scancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer scancel()
	start := time.Now()
	base, release, err := d.sttServer(sctx)
	if err != nil {
		t.Fatalf("dictation's server could not start while the notes turn was held: %v", err)
	}
	release()
	if base == "" || time.Since(start) > 8*time.Second {
		t.Fatalf("dictation's server took %v", time.Since(start))
	}
}

// A request that was already queued when a notes job began must not slip into
// the slot between two of that job's calls: with the slot in hand it re-checks
// the job counter and is refused, instead of holding the model for
// llm_endpoint_max_s while notes wait.
// Mutation: llmendpoint.go llmAdmit, replace the `d.notesJobs.Load() > 0`
// condition after takeNotesSlot with `false` -> RED (the queued request is
// answered 200).
func TestLLMEndpointWaiterIsRefusedWhenANotesJobBeganBehindIt(t *testing.T) {
	keep, keepSlot := llmWaitBudget, llmSlotBudget
	llmWaitBudget, llmSlotBudget = 10*time.Second, 5*time.Second
	t.Cleanup(func() { llmWaitBudget, llmSlotBudget = keep, keepSlot })
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on"}`)
	if err := d.notesReqSlot.take(t.Context(), false); err != nil { // an earlier request holds the slot
		t.Fatal(err)
	}
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		got <- llmReq(mux, http.MethodPost, "/v1/chat/completions", d.currentLLMKey(), `{"model":"notes","messages":[]}`)
	}()
	waitUntil(t, 5*time.Second, "the request to queue for the slot", func() bool { return len(d.llmGate) == 1 })
	time.Sleep(300 * time.Millisecond) // past admission, parked in the slot wait
	d.notesJobs.Add(1)                 // a meeting's notes job begins; its first call is not queued yet
	d.notesReqSlot.release()           // the slot frees with no notes call waiting
	rec := <-got
	d.notesJobs.Add(-1)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("the queued request -> %d, want 503 + Retry-After (it took the slot between the notes job's calls)", rec.Code)
	}
	if slotBusy(d.notesReqSlot) {
		t.Fatal("the refused request left the slot busy")
	}
}

// Turning the endpoint off while a stream is in flight cannot stop the child at
// once (Stop waits for the guard); when the stream's request ends, the large
// context goes — it is not left resident until the idle stop.
// Mutation: llmendpoint.go llmAdmit's release func, delete the
// d.recycleLargeCtxSoon() call -> RED (the child is still up after the stream).
func TestLLMEndpointOffRecyclesWhenTheStreamEnds(t *testing.T) {
	keep := llmWaitBudget
	llmWaitBudget = 400 * time.Millisecond // the first attempt, made at the toggle, gives up inside the stream
	t.Cleanup(func() { llmWaitBudget = keep })
	t.Setenv("OXSAY_FAKE_LLM_ENDLESS", "1")
	t.Setenv("OXSAY_FAKE_LLM_CHUNK_MS", "50")
	d, mux, _ := llmEndpointFixture(t, nil)
	llmPutSettings(t, d, mux, `{"llm_endpoint":"on","llm_endpoint_ctx":65536}`)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"notes","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+d.currentLLMKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil { // the stream runs
		t.Fatal(err)
	}
	llmPutSettings(t, d, mux, `{"llm_endpoint":"off"}`)
	time.Sleep(900 * time.Millisecond) // the toggle's own attempt has given up
	if _, live := d.LLMSup.LiveURL(); !live {
		t.Fatal("the child was stopped under a running stream")
	}
	cancel() // the stream's request ends
	waitUntil(t, 10*time.Second, "the large-context child to go once the stream ended", func() bool {
		_, live := d.LLMSup.LiveURL()
		return !live
	})
}
