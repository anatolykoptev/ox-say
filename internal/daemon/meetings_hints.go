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
	session    string
	context    meeting.HintContext
	worker     *meeting.HintWorker
	cancel     context.CancelFunc
	leaseUntil time.Time
	end        chan struct{}
	endOnce    sync.Once
	// inflight cancels the model request admitted for this session (one at a time), under hintManager.mu.
	inflight context.CancelFunc
}

func (s *hintSession) finish() {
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
}

// activeLocked is the lease half of session liveness: the manager is open and the deadline has not arrived. The caller
// proves the session is still the meeting's current one (by lookup or pointer equality); m.mu must be held.
func (m *hintManager) activeLocked(sess *hintSession, now time.Time) bool {
	return sess != nil && !m.closed && now.Before(sess.leaseUntil)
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

// put starts a fresh session for a recording meeting. Every PUT is a new session: a new id, an empty ring, cursor 0
// and a new worker, even when the previous session is still leased (its DELETE failed or never arrived). The app
// forgets what it holds when the id changes, so nothing of the old context can leak into the new one; the old session
// is ended and a reply of its call in flight is dropped. The status check and the install of the session share
// rosterMu with the recording-end status write (Runner.RosterMu), so a session can never be created after the
// recording has ended.
func (m *hintManager) put(id string, hintContext meeting.HintContext) (string, error) {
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
	now := m.now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errHintManagerStop
	}
	// Whatever is there, leased or expired, ends: a later PUT is a new session with a fresh cursor and ring, never a
	// refresh of the old one.
	replaced := m.sessions[id]
	delete(m.sessions, id)

	ctx, cancel := context.WithCancel(context.Background())
	sess := &hintSession{
		session:    m.newSessionID(),
		context:    hintContext,
		cancel:     cancel,
		leaseUntil: now.Add(meeting.HintLease),
		end:        make(chan struct{}),
	}
	gate := func() string {
		now := m.now()
		m.mu.Lock()
		current := m.sessions[id]
		active := current == sess && m.activeLocked(sess, now)
		m.mu.Unlock()
		if !active {
			return "no_session"
		}
		return m.liveGateReason(id)
	}
	sess.worker = meeting.NewHintWorker(meeting.HintWorkerDeps{
		Provider: func() (meeting.HintProvider, string) {
			if reason := gate(); reason != "" {
				return nil, reason
			}
			return localHintProvider{d: m.d, gate: gate, admit: func(ctx context.Context) (context.Context, func(), error) {
				return m.admit(ctx, id, sess)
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
		Now:      m.now,
		After:    m.after,
		Log:      m.d.log,
	})
	m.sessions[id] = sess
	m.wg.Add(2)
	go func() {
		defer m.wg.Done()
		sess.worker.Run(ctx)
	}()
	go func() {
		defer m.wg.Done()
		m.watchLease(id, sess)
	}()
	session := sess.session
	m.mu.Unlock()
	if replaced != nil {
		replaced.finish()
	}
	return session, nil
}

// watchLease ends an abandoned session when its lease runs out. Renewal only moves leaseUntil; the watcher
// re-reads the deadline under the manager lock when a wait ends, so a stale timer cannot end a renewed session.
func (m *hintManager) watchLease(id string, sess *hintSession) {
	for {
		m.mu.Lock()
		if m.closed || m.sessions[id] != sess {
			m.mu.Unlock()
			return
		}
		// The clock is sampled under the same lock a renewal takes, so "expired" and "renewed" cannot both be
		// decided on stale readings: while this session is current the watcher keeps watching its moving deadline.
		now := m.now()
		until := sess.leaseUntil
		if !now.Before(until) {
			delete(m.sessions, id)
			m.mu.Unlock()
			sess.finish()
			return
		}
		m.mu.Unlock()
		timer := m.after(until.Sub(now))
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
	delete(m.sessions, id)
	m.mu.Unlock()
	if sess != nil {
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

// recordingEnded invalidates a reply in flight. It does not end the session or drop the ring: DELETE does that, and
// the app may still read the hints already fetched while the recording finishes.
func (m *hintManager) recordingEnded(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	sess := m.sessions[id]
	var cancel context.CancelFunc
	if sess != nil {
		cancel = sess.inflight
	}
	m.mu.Unlock()
	if sess != nil {
		sess.worker.Invalidate()
	}
	if cancel != nil {
		cancel()
	}
}

// admit is the final admission step of one model request, run after every slow check (settings, power state, slot
// waits) and immediately before the request leaves. Under rosterMu (the recording-end status write's lock) it
// validates the recording, the current session and its lease together, and registers the request's cancel function
// with the session: a recording that ends afterwards cancels it (recordingEnded runs under the same lock), so a stale
// authorization can never dispatch. done unregisters and cancels.
func (m *hintManager) admit(ctx context.Context, id string, sess *hintSession) (context.Context, func(), error) {
	m.d.rosterMu.Lock()
	defer m.d.rosterMu.Unlock()
	if !m.recording(id) {
		return nil, nil, meeting.ErrHintHeld{Reason: "not_recording"}
	}
	reqCtx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	if m.sessions[id] != sess || !m.activeLocked(sess, m.now()) {
		m.mu.Unlock()
		cancel()
		return nil, nil, meeting.ErrHintHeld{Reason: "no_session"}
	}
	sess.inflight = cancel
	m.mu.Unlock()
	return reqCtx, func() {
		m.mu.Lock()
		sess.inflight = nil
		m.mu.Unlock()
		cancel()
	}, nil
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
	now := m.now()
	sess := m.sessions[id]
	active := m.activeLocked(sess, now)
	var worker *meeting.HintWorker
	if active {
		sess.leaseUntil = now.Add(meeting.HintLease)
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
	now := m.now()
	sess := m.sessions[id]
	active := m.activeLocked(sess, now)
	if active {
		out.Session = sess.session
		out.LeaseS = math.Max(0, sess.leaseUntil.Sub(now).Seconds())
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
		sessions = append(sessions, sess)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, sess := range sessions {
		sess.finish()
	}
	m.wg.Wait()
}

type hintPutRequest struct {
	Notes    string `json:"notes"`
	Language string `json:"language"`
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
	session, err := d.hints.put(r.PathValue("id"), meeting.HintContext{Notes: in.Notes, Language: in.Language})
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
	// admit is the final step after every hold check: it validates recording, session and lease together and
	// registers the request with the session; nil (tests that build a bare provider) skips it.
	admit func(context.Context) (context.Context, func(), error)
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
	if reason := p.d.liveHold(); reason != "" {
		return meeting.ErrHintHeld{Reason: reason}
	}
	if p.d.notesJobs.Load() > 0 {
		return meeting.ErrHintHeld{Reason: "notes"}
	}
	return nil
}

func (p localHintProvider) Stream(ctx context.Context, system, user string, sent func(), onDelta func(string)) error {
	if err := p.hold(); err != nil {
		return err
	}
	if ext := p.d.notesExternalServer(ctx); ext != nil {
		return p.streamExternal(ctx, ext, system, user, sent, onDelta)
	}
	return p.streamChild(ctx, system, user, sent, onDelta)
}

func hintChatRequest(system, user string) meeting.Request {
	return meeting.Request{System: system, User: user, MaxTokens: meeting.HintMaxTokens}
}

func (p localHintProvider) streamExternal(ctx context.Context, ext *notesExternal, system, user string, sent func(), onDelta func(string)) error {
	key, err := ext.Key()
	if err != nil {
		return err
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
	if key != "" {
		chat.Key = func() (string, error) { return key, nil }
	}
	sent()
	err = chat.Stream(ctx, hintChatRequest(system, user), onDelta)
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

func (p localHintProvider) streamChild(ctx context.Context, system, user string, sent func(), onDelta func(string)) error {
	base, release, err := p.d.llmAdmit(ctx)
	if err != nil {
		return p.hintAdmissionError(err)
	}
	defer release()
	ctx, done, err := p.admission(ctx)
	if err != nil {
		return err
	}
	defer done()
	backend, spawned := p.d.spawnedBackend()
	sent()
	return meeting.HTTPChat{
		BaseURL: base,
		Key:     p.d.notesKey,
		Model:   backend.Model(spawned),
		Extra:   backend.ThinkingOff(),
	}.Stream(ctx, hintChatRequest(system, user), onDelta)
}
