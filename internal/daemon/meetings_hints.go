package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// The hint routes and state are deliberately memory-only. The transcript and notes are already sensitive; a hint is
// derived speech and gets no new at-rest copy. Logs and the state endpoint carry counts, durations and reason codes only.

const (
	hintNotesMaxChars     = 20000
	hintLanguageMaxChars  = 16
	hintDemandMaxChars    = 128
	hintLocalProviderName = "local"
)

var (
	errHintNotRecording = errors.New("meeting hints: the meeting is not recording")
	errHintManagerStop  = errors.New("meeting hints: the hint manager is stopped")
	// hintExternalSlotWait bounds the wait for the daemon's one decode slot against an external notes server.
	// Admission of the daemon's own child is llmAdmit's own budget instead.
	hintExternalSlotWait = 3 * time.Second
)

// hintsAnswer is the top-level hints object of GET /v1/meetings/{id}/live when hints_after is present.
type hintsAnswer struct {
	Session      string            `json:"session"`
	Items        []meeting.Hint    `json:"items"`
	Next         int               `json:"next"`
	NeedsContext bool              `json:"needs_context"`
	State        meeting.HintState `json:"state"`
}

type hintStatusAnswer struct {
	Session string            `json:"session"`
	LeaseS  float64           `json:"lease_s"`
	State   meeting.HintState `json:"state"`
}

type hintSession struct {
	session string
	// demand is the app's token of the call this session serves; "" never matches (every PUT then rotates).
	demand  string
	context meeting.HintContext
	worker  *meeting.HintWorker
	cancel  context.CancelFunc
	// gate authorizes every effect of the session and owns its lease (meetings_hints_gate.go).
	gate    *hintGate
	end     chan struct{}
	endOnce sync.Once
	// stopped is closed when the worker loop has returned (its call, if any, is over).
	stopped chan struct{}
}

func (s *hintSession) finish() {
	s.gate.close()
	s.endOnce.Do(func() {
		close(s.end)
		s.worker.Invalidate()
		s.cancel()
	})
}

// hintManager owns the per-meeting sessions and their leases. All hint feed state lives inside the workers' memory.
type hintManager struct {
	d *Daemon

	mu           sync.Mutex
	sessions     map[string]*hintSession
	closed       bool
	wg           sync.WaitGroup
	now          func() time.Time
	after        func(time.Duration) <-chan time.Time
	newSessionID func() string
	// afterAdmit is a test seam: it runs between a request's admission and its send.
	afterAdmit func()
	// afterUnpublish is a test seam: it runs after a closer closed the gate and removed the session, before finish().
	afterUnpublish func()
	// afterContextUpdate is a test seam: it runs under the gate lock at the end of a same-token context update.
	afterContextUpdate func()
	// beforeCommit is a test seam: it runs between a finished reply and its commit through the gate.
	beforeCommit func()
	// afterGuard is a test seam: it runs after the session gate has decided one effect, carrying the verdict.
	afterGuard func(applied bool)
}

func newHintManager(d *Daemon) *hintManager {
	return &hintManager{
		d:            d,
		sessions:     map[string]*hintSession{},
		now:          time.Now,
		after:        time.After,
		newSessionID: randomHintSessionID,
	}
}

func randomHintSessionID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("h-%x", time.Now().UnixNano())
	}
	return "h-" + hex.EncodeToString(b[:])
}

func (m *hintManager) recording(id string) bool {
	if m == nil || m.d == nil || m.d.Meet == nil || m.d.Meet.Store == nil {
		return false
	}
	mf, err := m.d.Meet.Store.Load(id)
	return err == nil && mf.Status == meeting.StatusRecording
}

// liveGateReason is the recording/captions gate of a session that exists and is leased. The provider refuses on it,
// and a state read reports it at once rather than waiting for the next due trigger to discover it.
func (m *hintManager) liveGateReason(id string) string {
	if !m.recording(id) {
		return "not_recording"
	}
	if !m.d.liveEnabled() {
		return "captions_off"
	}
	return ""
}

func (m *hintManager) captions(id string, afterSeq int) []meeting.LiveSegment {
	dir, err := m.d.Meet.Store.Dir(id)
	if err != nil {
		return nil
	}
	segments, _, err := meeting.ReadLive(dir, afterSeq, 0)
	if err != nil {
		return nil
	}
	return segments
}

// put installs the session of one demand for a recording meeting. The status check and the install share rosterMu
// with the recording-end status write (Runner.RosterMu), so a session can never be created after the recording ended.
//
// The demand token is the app's name for one call's demand. A PUT with the token of the live, authorized session
// (a notes edit) keeps it: same id, ring, cursor and hints on screen; only the context changes and a reply built on
// the old notes is dropped. Any other PUT (a new token, no token, an expired or closed session, none) rotates: a new
// id, an empty ring, cursor 0 and a new worker; the old session is closed first and its call in flight is revoked.
func (m *hintManager) put(id string, hintContext meeting.HintContext, demand string) (string, error) {
	if m == nil {
		return "", errHintManagerStop
	}
	m.d.rosterMu.Lock()
	defer m.d.rosterMu.Unlock()
	mf, err := m.d.Meet.Store.Load(id)
	if err != nil {
		return "", err
	}
	if mf.Status != meeting.StatusRecording {
		return "", errHintNotRecording
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errHintManagerStop
	}
	replaced := m.sessions[id]
	if replaced != nil && demand != "" && replaced.demand == demand {
		// A context update is a state change like a reply commit: it runs under the gate lock, and the generation is
		// invalidated BEFORE the new context is published, so a reply grounded in the old notes can never commit
		// after the edit is visible. The ring stays.
		kept := replaced.gate.renewRun(func() {
			if replaced.context != hintContext {
				replaced.worker.Invalidate()
				replaced.context = hintContext
			}
			if m.afterContextUpdate != nil {
				m.afterContextUpdate()
			}
		})
		if kept {
			session := replaced.session
			m.mu.Unlock()
			return session, nil
		}
	}
	if replaced != nil {
		replaced.gate.close() // close first, then publish the replacement
	}
	delete(m.sessions, id)

	ctx, cancel := context.WithCancel(context.Background())
	sess := &hintSession{
		session: m.newSessionID(),
		demand:  demand,
		context: hintContext,
		cancel:  cancel,
		gate:    newHintGate(m.now),
		end:     make(chan struct{}),
		stopped: make(chan struct{}),
	}
	gate := func() string {
		m.mu.Lock()
		current := m.sessions[id] == sess
		m.mu.Unlock()
		alive, open, _ := sess.gate.state()
		if !current || !alive {
			return "no_session"
		}
		if reason := m.liveGateReason(id); reason != "" {
			return reason
		}
		if !open {
			return "no_session"
		}
		return ""
	}
	sess.worker = meeting.NewHintWorker(meeting.HintWorkerDeps{
		Provider: func() (meeting.HintProvider, string) {
			if reason := gate(); reason != "" {
				return nil, reason
			}
			return localHintProvider{d: m.d, gate: gate, admit: func(ctx context.Context) (context.Context, func(), error) {
				reqCtx, done, err := sess.gate.admit(ctx)
				if err == nil && m.afterAdmit != nil {
					m.afterAdmit()
				}
				return reqCtx, done, err
			}}, ""
		},
		Context: func() meeting.HintContext {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.sessions[id] != sess {
				return meeting.HintContext{}
			}
			return sess.context
		},
		Captions: func(afterSeq int) []meeting.LiveSegment { return m.captions(id, afterSeq) },
		Guard: func(effect func()) bool {
			if m.beforeCommit != nil {
				m.beforeCommit()
			}
			applied := sess.gate.run(effect)
			if m.afterGuard != nil {
				m.afterGuard(applied)
			}
			return applied
		},
		Now:   m.now,
		After: m.after,
		Log:   m.d.log,
	})
	m.sessions[id] = sess
	m.wg.Add(2)
	go func() {
		defer m.wg.Done()
		defer close(sess.stopped)
		sess.worker.Run(ctx)
	}()
	go func() {
		defer m.wg.Done()
		m.watchLease(id, sess)
	}()
	session := sess.session
	m.mu.Unlock()
	if replaced != nil {
		m.unpublished()
		replaced.finish()
	}
	return session, nil
}

// watchLease ends an abandoned session when its lease runs out. Renewal only moves the gate's deadline; the watcher
// reads the clock and the deadline under the gate lock, so a stale timer cannot end a renewed session.
func (m *hintManager) watchLease(id string, sess *hintSession) {
	for {
		m.mu.Lock()
		if m.closed || m.sessions[id] != sess {
			m.mu.Unlock()
			return
		}
		expired, left := sess.gate.expire() // closes the gate when expired: close first, then unpublish
		if expired {
			delete(m.sessions, id)
			m.mu.Unlock()
			m.unpublished()
			sess.finish()
			return
		}
		m.mu.Unlock()
		timer := m.after(left)
		select {
		case <-timer:
		case <-sess.end:
			return
		}
	}
}

// del ends the session now and drops its ring by dropping the session object itself.
func (m *hintManager) del(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	sess := m.sessions[id]
	if sess != nil {
		sess.gate.close()
	}
	delete(m.sessions, id)
	m.mu.Unlock()
	if sess != nil {
		m.unpublished()
		sess.finish()
	}
}

// caption forwards one successful live append. The worker decides whether it counts as a trigger.
func (m *hintManager) caption(id string, seg meeting.LiveSegment) {
	if m == nil {
		return
	}
	m.mu.Lock()
	sess := m.sessions[id]
	closed := m.closed
	m.mu.Unlock()
	if sess != nil && !closed {
		sess.worker.OnCaption(seg)
	}
}

func (m *hintManager) unpublished() {
	if m.afterUnpublish != nil {
		m.afterUnpublish()
	}
}

// closeForRecordingEnd is the recording-end closer. Runner.Finish calls it under rosterMu BEFORE it writes the
// queued status: from here no dispatch or reply commit of this meeting's session can pass the gate, and the request
// in flight is cancelled. It does not end the session or drop the ring: DELETE does that, and the app may still read
// the hints already fetched while the recording finishes.
func (m *hintManager) closeForRecordingEnd(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	sess := m.sessions[id]
	if sess != nil {
		sess.gate.close()
	}
	m.mu.Unlock()
}

// revokeInflight cancels the request in flight and drops its reply without closing the gate: the live caption worker
// stopped (captions turned off), and the session may serve a later one.
func (m *hintManager) revokeInflight(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	sess := m.sessions[id]
	if sess != nil {
		sess.gate.revoke()
	}
	m.mu.Unlock()
	if sess != nil {
		sess.worker.Invalidate()
	}
}

// stateWithGate overlays the gates that make the loop off right now. The worker learns the same reason when the next
// due trigger asks for a provider, but a recording that has just ended must not report idle/thinking until that retry.
func (m *hintManager) stateWithGate(id string, state meeting.HintState) meeting.HintState {
	if reason := m.liveGateReason(id); reason != "" {
		state.Status, state.Reason = "off", reason
	}
	return state
}

// read is the live poll's read: it renews the lease. GET /hints uses snapshot instead and never renews.
func (m *hintManager) read(id string, after int) (hintsAnswer, bool) {
	out := hintsAnswer{
		Items: make([]meeting.Hint, 0),
		Next:  after,
		State: meeting.HintState{Status: "off", Reason: "no_session", Provider: hintLocalProviderName},
	}
	if m == nil {
		out.NeedsContext = false
		return out, false
	}
	recording := m.recording(id)
	m.mu.Lock()
	sess := m.sessions[id]
	active := sess != nil && !m.closed && sess.gate.renew()
	var worker *meeting.HintWorker
	open := false
	if active {
		_, open, _ = sess.gate.state()
		worker = sess.worker
		out.Session = sess.session
	}
	m.mu.Unlock()
	if active {
		out.Items, out.Next = worker.Hints(after)
		out.State = m.stateWithGate(id, worker.State())
		if out.State.Provider == "" {
			out.State.Provider = hintLocalProviderName
		}
		// A gate closed while the meeting is still recording (a recording-end write that failed) can never serve
		// again: ask the app for a new demand rather than leaving it on a dead session.
		out.NeedsContext = recording && !open
	} else {
		out.NeedsContext = recording
	}
	return out, active
}

// snapshot is GET /hints: state and lease, never hint text, and deliberately no renewal.
func (m *hintManager) snapshot(id string) hintStatusAnswer {
	out := hintStatusAnswer{State: meeting.HintState{Status: "off", Reason: "no_session", Provider: hintLocalProviderName}}
	if m == nil {
		return out
	}
	m.mu.Lock()
	sess := m.sessions[id]
	var active bool
	var left time.Duration
	if sess != nil && !m.closed {
		active, _, left = sess.gate.state()
	}
	if active {
		out.Session = sess.session
		out.LeaseS = math.Max(0, left.Seconds())
	}
	m.mu.Unlock()
	if active {
		out.State = m.stateWithGate(id, sess.worker.State())
		if out.State.Provider == "" {
			out.State.Provider = hintLocalProviderName
		}
	}
	out.LeaseS = math.Round(out.LeaseS*10) / 10
	return out
}

func (m *hintManager) stopAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	sessions := make([]*hintSession, 0, len(m.sessions))
	for id, sess := range m.sessions {
		sess.gate.close()
		sessions = append(sessions, sess)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	m.unpublished()
	for _, sess := range sessions {
		sess.finish()
	}
	m.wg.Wait()
}

type hintPutRequest struct {
	Notes    string `json:"notes"`
	Language string `json:"language"`
	// Demand is the app-generated token of one demand for hints (off to on, or a new recording). Optional: without
	// it every PUT is a new session.
	Demand string `json:"demand"`
}

func (d *Daemon) handleMeetingHintsPut(w http.ResponseWriter, r *http.Request) {
	var in hintPutRequest
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "the hints context must be a JSON object with notes and language")
		return
	}
	if utf8.RuneCountInString(in.Notes) > hintNotesMaxChars {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("notes must be at most %d characters", hintNotesMaxChars))
		return
	}
	if utf8.RuneCountInString(in.Language) > hintLanguageMaxChars {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("language must be at most %d characters", hintLanguageMaxChars))
		return
	}
	if utf8.RuneCountInString(in.Demand) > hintDemandMaxChars {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("demand must be at most %d characters", hintDemandMaxChars))
		return
	}
	session, err := d.hints.put(r.PathValue("id"), meeting.HintContext{Notes: in.Notes, Language: in.Language}, in.Demand)
	if err != nil {
		if errors.Is(err, errHintNotRecording) {
			writeErr(w, http.StatusConflict, "This meeting is not recording.")
			return
		}
		d.writeMeetingErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"session": session})
}

func (d *Daemon) handleMeetingHintsDelete(w http.ResponseWriter, r *http.Request) {
	d.hints.del(r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

func (d *Daemon) handleMeetingHintsGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, d.hints.snapshot(r.PathValue("id")))
}

// localHintProvider is the only S1 provider. It resolves exactly like meeting notes: pinned/discovered external
// server first, otherwise the daemon's supervised child through llmAdmit. There is deliberately no cloud fallback.
type localHintProvider struct {
	d *Daemon
	// gate is the session/recording/captions gate of the session that owns this call. Admission can outlive any of
	// those, so hold checks it again before the request is sent.
	gate func() string
	// admit is the final step after every hold check: the session gate authorizes the request and registers it for
	// revocation; nil (tests that build a bare provider) skips it.
	admit func(context.Context) (context.Context, func(), error)
	// command marks a command-mode turn: it is the caller the "command" hold protects, so it skips that one hold.
	command bool
	// model is the index into the command model fallback list this call uses (OX_SAY_COMMAND_MODEL_ID).
	model int
}

// admission runs the slow hold checks and then the final admission; the returned context carries the request.
func (p localHintProvider) admission(ctx context.Context) (context.Context, func(), error) {
	if err := p.hold(); err != nil {
		return nil, nil, err
	}
	if p.admit == nil {
		return ctx, func() {}, nil
	}
	return p.admit(ctx)
}

func (localHintProvider) Name() string { return hintLocalProviderName }
func (localHintProvider) Cloud() bool  { return false }

func (p localHintProvider) hold() error {
	if p.d == nil {
		return errors.New("meeting hints: the daemon is not configured")
	}
	if p.gate != nil {
		if reason := p.gate(); reason != "" {
			return meeting.ErrHintHeld{Reason: reason}
		}
	}
	if p.command && p.d.commandSeparate() {
		// A command model of its own (cloud, or another local server) shares neither the dictation GPU, the memory
		// the hold protects, nor the notes engine: only the session gate above applies.
		return nil
	}
	if reason := p.d.hintHold(p.command); reason != "" {
		return meeting.ErrHintHeld{Reason: reason}
	}
	if p.d.notesJobs.Load() > 0 {
		return meeting.ErrHintHeld{Reason: "notes"}
	}
	// A command turn has priority over live hints (S1 priority rule): while one is in flight no hint call starts.
	if !p.command && p.d.cmd.turns.Load() > 0 {
		return meeting.ErrHintHeld{Reason: "command"}
	}
	return nil
}

func (p localHintProvider) Stream(ctx context.Context, system, user string, sent func(), onDelta func(string)) error {
	return p.stream(ctx, hintChatRequest(system, user), sent, onDelta)
}

// stream is Stream for any request: a command turn sends its own messages and token limit through the same
// resolution, holds and admission.
func (p localHintProvider) stream(ctx context.Context, req meeting.Request, sent func(), onDelta func(string)) (err error) {
	if err := p.hold(); err != nil {
		return err
	}
	if !p.command {
		// A command turn has priority: it cancels this call, which is held ("command") and retried later.
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer p.d.cmd.trackHint(cancel)()
		defer cancel(nil)
		if err := p.hold(); err != nil { // a turn that began before this call registered
			return err
		}
		defer func() {
			if err != nil && errors.Is(context.Cause(ctx), errHintPreempted) {
				err = meeting.ErrHintHeld{Reason: "command"}
			}
		}()
	}
	if ext := p.d.commandPinnedExternal(p.model); ext != nil && p.command {
		return p.streamExternal(ctx, ext, req, sent, onDelta)
	}
	if ext := p.d.notesExternalServer(ctx); ext != nil {
		return p.streamExternal(ctx, ext, req, sent, onDelta)
	}
	return p.streamChild(ctx, req, sent, onDelta)
}

func hintChatRequest(system, user string) meeting.Request {
	return meeting.Request{System: system, User: user, MaxTokens: meeting.HintMaxTokens}
}

func (p localHintProvider) streamExternal(ctx context.Context, ext *notesExternal, req meeting.Request, sent func(), onDelta func(string)) error {
	key, err := ext.Key()
	if err != nil {
		return err
	}
	if p.command && p.d.commandSeparate() {
		return p.chatExternal(ctx, ext, key, req, sent, onDelta)
	}
	slotCtx, cancel := context.WithTimeout(ctx, hintExternalSlotWait)
	err = p.d.takeNotesSlot(slotCtx, false)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			if held := p.hold(); held != nil {
				return held
			}
			return meeting.ErrHintHeld{Reason: "model_busy"}
		}
		return err
	}
	defer p.d.notesReqSlot.release()
	return p.chatExternal(ctx, ext, key, req, sent, onDelta)
}

// chatExternal is the admitted request to an external model server; the caller holds whatever slot the server needs.
func (p localHintProvider) chatExternal(ctx context.Context, ext *notesExternal, key string, req meeting.Request, sent func(), onDelta func(string)) error {
	ctx, done, err := p.admission(ctx)
	if err != nil {
		return err
	}
	defer done()
	chat := meeting.HTTPChat{
		BaseURL: ext.Base,
		Model:   ext.Model,
		Client:  notesExternalHTTP,
		Extra:   mlxBackend{}.ThinkingOff(),
	}
	if p.command && p.d.commandSeparate() {
		// A hosted model behind a gateway rejects reasoning_effort:"none" (400 "Reasoning is mandatory") on reasoning
		// models; the template flag alone is what the eval suite sends and every candidate accepted.
		chat.Extra = nil
	}
	if key != "" {
		chat.Key = func() (string, error) { return key, nil }
	}
	sent()
	err = chat.Stream(ctx, req, onDelta)
	if err != nil && ext.How == notesHowDiscovered && notesFailureForgetsDiscovery(err) {
		p.d.notesDiscoverForget()
	}
	return err
}

func (p localHintProvider) hintAdmissionError(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, errLLMNotesFirst) {
		return meeting.ErrHintHeld{Reason: "notes"}
	}
	var busy *engineBusyError
	if errors.As(err, &busy) {
		return meeting.ErrHintHeld{Reason: "memory"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		if held := p.hold(); held != nil {
			return held
		}
		return meeting.ErrHintHeld{Reason: "model_busy"}
	}
	var unavailable *llmUnavailableError
	if errors.As(err, &unavailable) {
		switch unavailable.code {
		case config.NotesReasonModelMissing, config.NotesReasonEngineMissing:
			return meeting.ErrHintHeld{Reason: "not_installed"}
		case config.NotesReasonUnsupported, config.NotesReasonUnsupportedOS, config.NotesReasonUnsupportedEngine:
			return meeting.ErrHintHeld{Reason: "memory"}
		}
	}
	return err
}

func (p localHintProvider) streamChild(ctx context.Context, req meeting.Request, sent func(), onDelta func(string)) error {
	base, release, err := p.d.llmAdmit(ctx)
	if err != nil {
		return p.hintAdmissionError(err)
	}
	defer release()
	// Everything that can block or fail is prepared before the final admission: the key read and the backend lookup.
	key, err := p.d.notesKey()
	if err != nil {
		return err
	}
	backend, spawned := p.d.spawnedBackend()
	ctx, done, err := p.admission(ctx)
	if err != nil {
		return err
	}
	defer done()
	sent()
	return meeting.HTTPChat{
		BaseURL: base,
		Key:     func() (string, error) { return key, nil },
		Model:   backend.Model(spawned),
		Extra:   backend.ThinkingOff(),
	}.Stream(ctx, req, onDelta)
}
