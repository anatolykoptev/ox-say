package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// hintManagerClock is the manager/worker clock in daemon tests; timers fire only when the test advances it.
type hintManagerClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []hintManagerTimer
}

type hintManagerTimer struct {
	at time.Time
	ch chan time.Time
}

func newHintManagerClock() *hintManagerClock {
	return &hintManagerClock{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
}

func (c *hintManagerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *hintManagerClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	at := c.now.Add(d)
	if !at.After(c.now) {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, hintManagerTimer{at: at, ch: ch})
	return ch
}

func (c *hintManagerClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.timers[:0]
	for _, timer := range c.timers {
		if !timer.at.After(c.now) {
			timer.ch <- c.now
			continue
		}
		kept = append(kept, timer)
	}
	c.timers = kept
}

func (c *hintManagerClock) hasTimerWithin(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	limit := c.now.Add(d)
	for _, timer := range c.timers {
		if !timer.at.After(limit) {
			return true
		}
	}
	return false
}

func (c *hintManagerClock) timerCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// hintModelServer is the pinned notes model: an httptest loopback server, never the real daemon or a real oMLX.
type hintModelServer struct {
	srv      *httptest.Server
	reply    string
	block    bool
	started  chan struct{}
	release  chan struct{}
	canceled chan struct{}

	mu       sync.Mutex
	requests int
	bodies   [][]byte
	auths    []string

	releaseOnce sync.Once
	cancelOnce  sync.Once
}

func newHintModelServer(t *testing.T, reply string, block bool) *hintModelServer {
	t.Helper()
	h := &hintModelServer{
		reply:    reply,
		block:    block,
		started:  make(chan struct{}, 8),
		release:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		h.requests++
		h.bodies = append(h.bodies, append([]byte(nil), body...))
		h.auths = append(h.auths, r.Header.Get("Authorization"))
		h.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		if fl != nil {
			fl.Flush()
		}
		select {
		case h.started <- struct{}{}:
		default:
		}
		if h.block {
			select {
			case <-h.release:
			case <-r.Context().Done():
				h.cancelOnce.Do(func() { close(h.canceled) })
				return
			}
		}
		if r.Context().Err() != nil {
			h.cancelOnce.Do(func() { close(h.canceled) })
			return
		}
		writeHintSSE(w, fl, h.reply)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func writeHintSSE(w io.Writer, fl http.Flusher, reply string) {
	encoded, _ := json.Marshal(reply)
	_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", encoded)
	if fl != nil {
		fl.Flush()
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if fl != nil {
		fl.Flush()
	}
}

func (h *hintModelServer) URL() string { return h.srv.URL }

func (h *hintModelServer) requestCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.requests
}

func (h *hintModelServer) bodyAndAuth(t *testing.T, index int) ([]byte, string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if index < 0 || index >= len(h.bodies) {
		t.Fatalf("fake model has %d requests, want index %d", len(h.bodies), index)
	}
	return append([]byte(nil), h.bodies[index]...), h.auths[index]
}

func (h *hintModelServer) waitRequest(t *testing.T, what string) {
	t.Helper()
	select {
	case <-h.started:
	case <-time.After(5 * time.Second):
		t.Fatalf("the fake notes model saw no request: %s", what)
	}
}

func (h *hintModelServer) releaseOne() {
	h.releaseOnce.Do(func() { close(h.release) })
}

func (h *hintModelServer) cancelled() bool {
	select {
	case <-h.canceled:
		return true
	default:
		return false
	}
}

type hintCaptionWriter struct {
	log *meeting.LiveLog
	n   int
}

func newHintCaptionWriter(t *testing.T, dir string) *hintCaptionWriter {
	t.Helper()
	log, err := meeting.OpenLiveLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &hintCaptionWriter{log: log}
}

func (w *hintCaptionWriter) append(t *testing.T, text string) meeting.LiveSegment {
	t.Helper()
	w.n++
	seg, err := w.log.Append(meeting.LiveThem, float64(w.n), float64(w.n)+0.5, text)
	if err != nil {
		t.Fatal(err)
	}
	return seg
}

type hintDaemonRig struct {
	d        *Daemon
	mux      *http.ServeMux
	clock    *hintManagerClock
	model    *hintModelServer
	id       string
	dir      string
	captions *hintCaptionWriter
}

func newHintDaemonRig(t *testing.T, reply string, block bool) *hintDaemonRig {
	t.Helper()
	model := newHintModelServer(t, reply, block)
	if block {
		// A failed assertion must not leave the httptest handler parked forever; explicit releaseOne calls remain the
		// normal path and sync.Once makes this cleanup a no-op after them.
		t.Cleanup(model.releaseOne)
	}
	d, mux := meetingFixture(t, func(c *config.Config) {
		c.NotesURL = model.URL()
		c.NotesModelID = "synthetic-hint-model"
		c.GPUMemory = config.GPUMemoryUnified
	})
	clock := newHintManagerClock()
	if d.hints == nil {
		t.Fatal("the daemon has no hint manager")
	}
	d.hints.now = clock.Now
	d.hints.after = clock.After
	mf, dir, err := d.Meet.Store.Create(meeting.Manifest{}, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return &hintDaemonRig{
		d: d, mux: mux, clock: clock, model: model, id: mf.ID, dir: dir,
		captions: newHintCaptionWriter(t, dir),
	}
}

func requireJSONKeys(t *testing.T, obj map[string]any, keys ...string) {
	t.Helper()
	if len(obj) != len(keys) {
		t.Fatalf("JSON keys = %v, want exactly %v", obj, keys)
	}
	for _, key := range keys {
		if _, ok := obj[key]; !ok {
			t.Fatalf("JSON keys = %v, missing %q", obj, keys)
		}
	}
}

func putHintSession(t *testing.T, mux *http.ServeMux, id, notes string) (string, int) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"notes": notes, "language": "en"})
	if err != nil {
		t.Fatal(err)
	}
	rec := call(t, mux, http.MethodPut, "/v1/meetings/"+id+"/hints", string(raw))
	if rec.Code != http.StatusOK {
		return "", rec.Code
	}
	var out struct {
		Session string `json:"session"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Session, rec.Code
}

func (r *hintDaemonRig) captionAndFire(t *testing.T, text string) {
	t.Helper()
	seg := r.captions.append(t, text)
	r.d.hints.caption(r.id, seg)
	waitUntil(t, 5*time.Second, "the hint question timer", func() bool {
		return r.clock.hasTimerWithin(500 * time.Millisecond)
	})
	r.clock.Advance(300 * time.Millisecond)
}

func setHintLeaseForTest(t *testing.T, d *Daemon, id string, at time.Time) {
	t.Helper()
	d.hints.mu.Lock()
	defer d.hints.mu.Unlock()
	sess := d.hints.sessions[id]
	if sess == nil {
		t.Fatalf("no hints session for %s", id)
	}
	sess.gate.mu.Lock()
	sess.gate.lease = at
	sess.gate.mu.Unlock()
}

func hintLeaseForTest(t *testing.T, d *Daemon, id string) time.Time {
	t.Helper()
	d.hints.mu.Lock()
	defer d.hints.mu.Unlock()
	sess := d.hints.sessions[id]
	if sess == nil {
		t.Fatalf("no hints session for %s", id)
	}
	sess.gate.mu.Lock()
	defer sess.gate.mu.Unlock()
	return sess.gate.lease
}

func hintFeedLen(d *Daemon, id string) int {
	ans, _ := d.hints.read(id, 0)
	return len(ans.Items)
}

func hintRawWorkerState(d *Daemon, id string) meeting.HintState {
	d.hints.mu.Lock()
	sess := d.hints.sessions[id]
	d.hints.mu.Unlock()
	if sess == nil {
		return meeting.HintState{}
	}
	return sess.worker.State()
}

func waitHintState(t *testing.T, d *Daemon, id, status, reason string) {
	t.Helper()
	waitUntil(t, 5*time.Second, "hint state "+status+"/"+reason, func() bool {
		ans, _ := d.hints.read(id, 0)
		return ans.State.Status == status && ans.State.Reason == reason
	})
}

// Mutation: meetings_hints.go put, remove the recording status check -> RED; meetings_live.go, remove the
// recording-ended notification -> the in-flight variant of this rule turns red in TestRecordingEndDropsAHintReply.
func TestHintsNeverCallTheModelWithoutARecording(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	queued, _, err := r.d.Meet.Store.Create(meeting.Manifest{}, r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Meet.Store.Update(queued.ID, func(m *meeting.Manifest) { m.Status = meeting.StatusQueued }); err != nil {
		t.Fatal(err)
	}
	if _, code := putHintSession(t, r.mux, queued.ID, "synthetic notes"); code != http.StatusConflict {
		t.Fatalf("PUT on a queued meeting = %d, want 409", code)
	}
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("the queued meeting reached the model %d times", got)
	}

	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT on a recording meeting = %d", code)
	}
	seg := r.captions.append(t, "What is the synthetic status question?")
	r.d.hints.caption(r.id, seg)
	if _, err := r.d.Meet.Store.Update(r.id, func(m *meeting.Manifest) { m.Status = meeting.StatusQueued }); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "the armed question timer", func() bool {
		return r.clock.hasTimerWithin(500 * time.Millisecond)
	})
	r.clock.Advance(300 * time.Millisecond)
	waitHintState(t, r.d, r.id, "off", "not_recording")
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("the stopped meeting reached the model %d times", got)
	}

	idle, _, err := r.d.Meet.Store.Create(meeting.Manifest{}, r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, code := putHintSession(t, r.mux, idle.ID, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT on the idle recording = %d", code)
	}
	if _, err := r.d.Meet.Store.Update(idle.ID, func(m *meeting.Manifest) { m.Status = meeting.StatusQueued }); err != nil {
		t.Fatal(err)
	}
	if state := r.d.hints.snapshot(idle.ID).State; state.Status != "off" || state.Reason != "not_recording" {
		t.Fatalf("a stopped session with no due trigger reports %+v, want off/not_recording now", state)
	}
}

// The lease and the recording are validated together at the final admission step, after the slow hold checks (here the
// memory-pressure read stands for the settings/power reads inside liveHold). The authorization given at the start of
// the call goes stale while that check is blocked; releasing it must not dispatch. Mutation: meetings_hints.go
// localHintProvider.admission, skip p.admit -> RED: the model is called once.
func TestHintStaleAuthorizationNeverDispatchesAfterTheSlowChecks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale func(*testing.T, *hintDaemonRig)
	}{
		{"lease expires", func(t *testing.T, r *hintDaemonRig) {
			setHintLeaseForTest(t, r.d, r.id, r.clock.Now().Add(-time.Second))
		}},
		{"recording ends", func(t *testing.T, r *hintDaemonRig) {
			if _, err := r.d.Meet.Finish(r.id, r.clock.Now()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHintDaemonRig(t, "[skip]\n", false)
			entered, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			old := memoryPressureLevel
			memoryPressureLevel = func() int {
				if calls.Add(1) == 2 { // the second hold is the one inside admission, after the gate passed
					close(entered)
					<-release
				}
				return 0
			}
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(func() { unblock(); memoryPressureLevel = old })
			if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
				t.Fatalf("PUT = %d", code)
			}
			r.captionAndFire(t, "What is the synthetic lease question?")
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the hint call never reached the slow check")
			}
			tc.stale(t, r)
			unblock()
			waitUntil(t, 5*time.Second, "the call to end", func() bool {
				return hintRawWorkerState(r.d, r.id).Status != "thinking"
			})
			if got := r.model.requestCount(); got != 0 {
				t.Fatalf("a stale authorization reached the model %d times", got)
			}
		})
	}
}

// The live poll is the only lease renewal: with the lease gone before the call is selected, no call is made.
func TestHintNoPollNoCalls(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	// Let the lease watcher enter its first wait before moving the deadline backwards; otherwise it can lawfully
	// start after the write and end the session before the caption, which tests deletion rather than the provider's
	// lease check (the real expiry path is TestHintLeaseExpiresWithoutAPoll).
	waitUntil(t, 5*time.Second, "the lease watcher's first timer", func() bool { return r.clock.timerCount() == 1 })
	setHintLeaseForTest(t, r.d, r.id, r.clock.Now().Add(-time.Second))
	r.captionAndFire(t, "What is the synthetic lease question?")
	waitHintState(t, r.d, r.id, "off", "no_session")
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("an expired lease reached the model %d times", got)
	}
}

// A reply that finishes after Runner.Finish committed the queued status but before the caption worker exits (no live
// worker runs in this test, so nothing else could drop it) must not reach the feed. Mutation: meetings.go, drop the
// OnRecordingEnd hook (or meeting/runner.go Finish, do not call it) -> RED: the reply lands in the feed.
func TestHintReplyInTheRecordingEndWindowIsDropped(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", true)
	if _, code := putHintSession(t, r.mux, r.id, "The synthetic budget note."); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the call in flight")
	if _, err := r.d.Meet.Finish(r.id, r.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if mf, err := r.d.Meet.Store.Load(r.id); err != nil || mf.Status == meeting.StatusRecording {
		t.Fatalf("the meeting must be past recording here: %v %v", mf.Status, err)
	}
	r.model.releaseOne()
	waitUntil(t, 5*time.Second, "the call to end", func() bool {
		return hintRawWorkerState(r.d, r.id).Status != "thinking"
	})
	if got := hintFeedLen(r.d, r.id); got != 0 {
		t.Fatalf("a reply finishing after the recording ended entered the feed (%d items)", got)
	}
}

// A poll renewing the lease while the watcher decides on the old deadline must not make the watcher give up: when
// polling stops the session is still reaped. The clock hook renews the lease exactly between the watcher's unlocked
// deadline read and its recheck. Mutation: meetings_hints.go watchLease, return after a recheck that finds a renewal
// (the old shape) -> RED: the session is never reaped.
func TestHintLeaseWatcherSurvivesARenewalRace(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	orig := r.clock.Now
	var armed, renewed atomic.Bool
	r.d.hints.now = func() time.Time {
		if armed.Load() && fromWatchLease() {
			// The unlocked read of the old watcher: take the lock for real (retrying against the test's own polling).
			// A watcher that reads the clock under the lock itself never gets here, and the retries give up.
			for range 200 {
				if r.d.hints.mu.TryLock() {
					if sess := r.d.hints.sessions[r.id]; sess != nil && sess.gate.mu.TryLock() && armed.CompareAndSwap(true, false) {
						sess.gate.lease = orig().Add(meeting.HintLease)
						sess.gate.mu.Unlock()
						renewed.Store(true)
					}
					r.d.hints.mu.Unlock()
					break
				}
				time.Sleep(time.Millisecond)
			}
		}
		return orig()
	}
	sessionsEmpty := func() bool {
		r.d.hints.mu.Lock()
		defer r.d.hints.mu.Unlock()
		return len(r.d.hints.sessions) == 0
	}
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	waitUntil(t, 5*time.Second, "the lease watcher's first timer", func() bool { return r.clock.timerCount() == 1 })
	armed.Store(true)
	r.clock.Advance(meeting.HintLease) // the watcher wakes on the old deadline
	waitUntil(t, 5*time.Second, "the watcher's decision (a renewal under it, or the reap)", func() bool {
		return renewed.Load() || sessionsEmpty()
	})
	if renewed.Load() {
		// Move to the renewed deadline only once the watcher is waiting for it. A watcher that gave up never
		// registers that timer: the wait times out and the assertion below fails on the leaked session.
		deadline := time.Now().Add(time.Second)
		for r.clock.timerCount() != 1 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		r.clock.Advance(meeting.HintLease + time.Second)
	}
	waitUntil(t, 5*time.Second, "the idle session to be reaped (no poll renewed it)", sessionsEmpty)
}

func fromWatchLease() bool {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, "watchLease") {
			return true
		}
		if !more {
			return false
		}
	}
}

// The live poll is the lease renewal; GET /hints is a probe and must not keep the loop alive.
// Mutation: meetings_hints.go read, remove the renewal -> RED; meetings_http.go GET, renew there -> the first half turns RED.
func TestLivePollRenewsHintLeaseAndStatusGetDoesNot(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	probeLease := r.clock.Now().Add(200 * time.Millisecond)
	setHintLeaseForTest(t, r.d, r.id, probeLease)
	if rec := call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/hints", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /hints = %d", rec.Code)
	}
	if got := hintLeaseForTest(t, r.d, r.id); !got.Equal(probeLease) {
		t.Fatalf("GET /hints moved the lease to %s, want the probe not to renew it", got)
	}
	if rec := call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/live?after=0&hints_after=0", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /live = %d", rec.Code)
	}
	if got := hintLeaseForTest(t, r.d, r.id); !got.After(probeLease.Add(time.Second)) {
		t.Fatalf("the live poll left the lease at %s, want a fresh lease", got)
	}
	r.clock.Advance(300 * time.Millisecond) // past the pre-poll lease, inside the renewed one
	r.captionAndFire(t, "What is the synthetic renewal question?")
	r.model.waitRequest(t, "a call inside the renewed lease")
}

// Mutation: meetings_hints.go localHintProvider.Stream, remove the hold/notes-job gate -> RED: the fake server is hit.
func TestAHintNeverRunsOverADictation(t *testing.T) {
	cases := []struct {
		name    string
		hold    func(*Daemon)
		release func(*Daemon)
		reason  string
	}{
		{"dictation", func(d *Daemon) { d.inflight.Add(1) }, func(d *Daemon) { d.inflight.Add(-1) }, "dictation"},
		{"notes job", func(d *Daemon) { d.notesJobs.Add(1) }, func(d *Daemon) { d.notesJobs.Add(-1) }, "notes"},
		{"memory pressure", func(d *Daemon) {
			old := memoryPressureLevel
			memoryPressureLevel = func() int { return 2 }
			t.Cleanup(func() { memoryPressureLevel = old })
		}, func(*Daemon) { memoryPressureLevel = func() int { return 0 } }, "memory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newHintDaemonRig(t, "[skip]\n", false)
			if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
				t.Fatalf("PUT = %d", code)
			}
			tc.hold(r.d)
			r.captionAndFire(t, "What is the synthetic priority question?")
			waitHintState(t, r.d, r.id, "held", tc.reason)
			if got := r.model.requestCount(); got != 0 {
				t.Fatalf("the model was called %d times during %s", got, tc.name)
			}
			tc.release(r.d)
			r.clock.Advance(5 * time.Second)
			r.model.waitRequest(t, "the retry after "+tc.name)
		})
	}
}

// Mutation: hints_worker.go, skip GroundHint -> RED at the daemon surface too.
func TestAnUngroundedHintNeverReachesTheFeed(t *testing.T) {
	r := newHintDaemonRig(t,
		"{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n"+
			"{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N9\"}\n", false)
	if _, code := putHintSession(t, r.mux, r.id, "The synthetic budget is 150 units."); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the grounding call")
	waitUntil(t, 5*time.Second, "one grounded hint", func() bool { return hintFeedLen(r.d, r.id) == 1 })
	ans, _ := r.d.hints.read(r.id, 0)
	if ans.State.Dropped != 1 {
		t.Fatalf("dropped = %d, want the invented evidence id counted once", ans.State.Dropped)
	}
}

// A reply grounded in the notes before a refresh must never land in the session after it; the dedicated generation
// and the worker evidence test isolate the two guards that together enforce this end-to-end rule.
func TestHintEditedNotesGroundTheNextCall(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", true)
	first, code := putHintSession(t, r.mux, r.id, "The first synthetic budget note.")
	if code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the blocked first call")
	waitHintState(t, r.d, r.id, "thinking", "")
	second, code := putHintSession(t, r.mux, r.id, "The replacement synthetic note.")
	if code != http.StatusOK || second == first {
		t.Fatalf("second PUT = session %q code %d, want a new session (first %q)", second, code, first)
	}
	r.model.releaseOne()
	waitUntil(t, 5*time.Second, "the old reply to finish", func() bool {
		ans, _ := r.d.hints.read(r.id, 0)
		return ans.State.Status != "thinking"
	})
	if got := hintFeedLen(r.d, r.id); got != 0 {
		t.Fatalf("the pre-refresh reply entered the feed (%d items)", got)
	}
}

// A context replacement is a newer session even when the note text later returns to the prompt's exact bytes: the
// evidence comparison alone would accept this reply, so only ending the older session drops it. The worker-level
// generation compare has its own RED test (TestHintWorkerDropsAReplyFromBeforeAnInvalidate). Mutation: meetings_hints.go
// put, do not finish the replaced session -> RED.
func TestHintGenerationDropsAReplyAfterContextRefresh(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", true)
	const notes = "The synthetic budget is 150 units."
	if _, code := putHintSession(t, r.mux, r.id, notes); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the generation call")
	if _, code := putHintSession(t, r.mux, r.id, "A replacement synthetic note."); code != http.StatusOK {
		t.Fatalf("second PUT = %d", code)
	}
	if _, code := putHintSession(t, r.mux, r.id, notes); code != http.StatusOK {
		t.Fatalf("third PUT = %d", code)
	}
	r.model.releaseOne()
	waitUntil(t, 5*time.Second, "the older generation's reply to finish", func() bool {
		return hintRawWorkerState(r.d, r.id).Status != "thinking"
	})
	if got := hintFeedLen(r.d, r.id); got != 0 {
		t.Fatalf("the older generation's reply entered the feed (%d items)", got)
	}
}

// Admission can outlive the recording itself (a slot wait or a cold model load). The gate is checked again with the
// slot in hand, so the request never leaves after the meeting stopped. Mutation: meetings_hints.go streamExternal /
// streamChild, remove the post-admission hold check -> RED: the fake server is hit.
func TestHintRecordingEndDuringAdmissionSendsNoModelCall(t *testing.T) {
	oldWait := hintExternalSlotWait
	hintExternalSlotWait = 30 * time.Second // the test releases the slot by hand; the timeout must not win a loaded-machine race
	t.Cleanup(func() { hintExternalSlotWait = oldWait })
	r := newHintDaemonRig(t, "[skip]\n", false)
	if err := r.d.takeNotesSlot(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	releaseSlot := true
	defer func() {
		if releaseSlot {
			r.d.notesReqSlot.release()
		}
	}()
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic admission race question?")
	waitUntil(t, 5*time.Second, "the hint call to enter admission", func() bool {
		return hintRawWorkerState(r.d, r.id).Status == "thinking"
	})
	if _, err := r.d.Meet.Store.Update(r.id, func(m *meeting.Manifest) { m.Status = meeting.StatusQueued }); err != nil {
		t.Fatal(err)
	}
	r.d.notesReqSlot.release()
	releaseSlot = false
	waitUntil(t, 5*time.Second, "the admission-gated hint call to finish", func() bool {
		return hintRawWorkerState(r.d, r.id).Status != "thinking"
	})
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("the model was called %d times after the recording ended during admission", got)
	}
	if state := hintRawWorkerState(r.d, r.id); state.Calls != 0 || state.Status != "off" || state.Reason != "not_recording" {
		t.Fatalf("state after the admission race = %+v, want off/not_recording and no sent call", state)
	}
}

// Voice work can also start while the hint is inside admission. The same post-admission gate keeps the shared model
// for the dictation. Mutation: meetings_hints.go streamExternal / streamChild, remove the post-admission hold check -> RED.
func TestHintDictationArrivingDuringAdmissionSendsNoModelCall(t *testing.T) {
	oldWait := hintExternalSlotWait
	hintExternalSlotWait = 30 * time.Second
	t.Cleanup(func() { hintExternalSlotWait = oldWait })
	r := newHintDaemonRig(t, "[skip]\n", false)
	if err := r.d.takeNotesSlot(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	releaseSlot := true
	defer func() {
		if releaseSlot {
			r.d.notesReqSlot.release()
		}
	}()
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic dictation race question?")
	waitUntil(t, 5*time.Second, "the hint call to enter admission", func() bool {
		return hintRawWorkerState(r.d, r.id).Status == "thinking"
	})
	r.d.inflight.Add(1)
	defer r.d.inflight.Add(-1)
	r.d.notesReqSlot.release()
	releaseSlot = false
	waitUntil(t, 5*time.Second, "the dictation-gated hint call to finish", func() bool {
		return hintRawWorkerState(r.d, r.id).Status != "thinking"
	})
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("the model was called %d times after dictation arrived during admission", got)
	}
	if state := hintRawWorkerState(r.d, r.id); state.Calls != 0 || state.Status != "held" || state.Reason != "dictation" {
		t.Fatalf("state after the dictation race = %+v, want held/dictation and no sent call", state)
	}
}

func TestHintReplyFromBeforeAStopIsDropped(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", true)
	if _, code := putHintSession(t, r.mux, r.id, "The synthetic budget note."); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the call to delete")
	if rec := call(t, r.mux, http.MethodDelete, "/v1/meetings/"+r.id+"/hints", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", rec.Code)
	}
	waitUntil(t, 5*time.Second, "the upstream stream cancellation", r.model.cancelled)
	r.model.releaseOne()
	ans, exists := r.d.hints.read(r.id, 0)
	if exists || ans.Session != "" || len(ans.Items) != 0 || !ans.NeedsContext {
		t.Fatalf("after DELETE read = %+v exists %v, want no session and needs_context", ans, exists)
	}
}

// Mutation: meetings_live.go ensure, remove the recordingEnded call after the live worker exits -> RED.
func TestRecordingEndDropsAHintReply(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", true)
	r.d.live.tick = 2 * time.Millisecond
	r.d.live.ensure(r.id)
	if _, code := putHintSession(t, r.mux, r.id, "The synthetic budget note."); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the recording-end call")
	waitHintState(t, r.d, r.id, "thinking", "")
	if _, err := r.d.Meet.Store.Update(r.id, func(m *meeting.Manifest) { m.Status = meeting.StatusQueued }); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "the live worker to exit", func() bool {
		r.d.live.mu.Lock()
		defer r.d.live.mu.Unlock()
		return r.d.live.workers[r.id] == nil
	})
	if state := r.d.hints.snapshot(r.id).State; state.Status != "off" || state.Reason != "not_recording" {
		t.Fatalf("state after the recording end = %+v, want off/not_recording even before the retry", state)
	}
	r.model.releaseOne()
	waitUntil(t, 5*time.Second, "the recording-end reply to finish", func() bool {
		return hintRawWorkerState(r.d, r.id).Status != "thinking"
	})
	if got := hintFeedLen(r.d, r.id); got != 0 {
		t.Fatalf("the recording-end reply entered the feed (%d items)", got)
	}
}

func TestHintsCursorAndSession(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", false)
	ids := []string{"h-test-first", "h-test-second"}
	r.d.hints.newSessionID = func() string {
		id := ids[0]
		ids = ids[1:]
		return id
	}
	first, code := putHintSession(t, r.mux, r.id, "The synthetic budget is 150 units.")
	if code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the wire call")
	waitUntil(t, 5*time.Second, "one wire hint", func() bool { return hintFeedLen(r.d, r.id) == 1 })

	rec := call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/live?after=0&hints_after=0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /live = %d", rec.Code)
	}
	rawAnswer := append([]byte(nil), rec.Body.Bytes()...)
	var top map[string]any
	if err := json.Unmarshal(rawAnswer, &top); err != nil {
		t.Fatal(err)
	}
	hintsObj, ok := top["hints"].(map[string]any)
	if !ok {
		t.Fatalf("GET /live with hints_after has no hints object: %v", top)
	}
	requireJSONKeys(t, hintsObj, "session", "items", "next", "needs_context", "state")
	stateObj, ok := hintsObj["state"].(map[string]any)
	if !ok {
		t.Fatalf("hints state is %T, want an object", hintsObj["state"])
	}
	requireJSONKeys(t, stateObj, "status", "reason", "provider", "cloud", "calls", "dropped", "last_ms")
	var ans liveAnswer
	if err := json.Unmarshal(rawAnswer, &ans); err != nil {
		t.Fatal(err)
	}
	if ans.Hints == nil {
		t.Fatal("GET /live with hints_after has no hints key")
	}
	hints := ans.Hints
	if hints.Session != first || hints.Next != 1 || hints.NeedsContext || len(hints.Items) != 1 {
		t.Fatalf("hints answer = %+v, want session %q one item next 1", hints, first)
	}
	item := hints.Items[0]
	if item.Seq != 1 || item.Kind != "answer" || item.Text != "The synthetic budget is 150 units." ||
		item.Src != "notes" || item.ID != "N1" || item.Label != meeting.HintLabelFromNotes ||
		item.LabelText != "from notes" || item.At != 1 || item.T != 1.5 {
		t.Fatalf("wire item = %+v", item)
	}
	rawItem, _ := json.Marshal(item)
	var keys map[string]any
	if err := json.Unmarshal(rawItem, &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 9 {
		t.Fatalf("hint wire keys = %v, want exactly seq/kind/text/src/id/label/label_text/at/t", keys)
	}

	rec = call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/live?after=0&hints_after=1", "")
	var page struct {
		Hints struct {
			Items []meeting.Hint `json:"items"`
			Next  int            `json:"next"`
		} `json:"hints"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if page.Hints.Next != 1 || page.Hints.Items == nil || len(page.Hints.Items) != 0 {
		t.Fatalf("Hints page after cursor = %+v, want an empty non-null page at cursor 1", page.Hints)
	}

	other, _, err := r.d.Meet.Store.Create(meeting.Manifest{}, r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec = call(t, r.mux, http.MethodGet, "/v1/meetings/"+other.ID+"/live?after=0&hints_after=0", "")
	var noSession liveAnswer
	if err := json.NewDecoder(rec.Body).Decode(&noSession); err != nil {
		t.Fatal(err)
	}
	if noSession.Hints == nil || !noSession.Hints.NeedsContext || noSession.Hints.Session != "" {
		t.Fatalf("recording without a session: %+v, want needs_context and an empty session", noSession.Hints)
	}

	if rec := call(t, r.mux, http.MethodDelete, "/v1/meetings/"+r.id+"/hints", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d", rec.Code)
	}
	second, code := putHintSession(t, r.mux, r.id, "The synthetic budget is 150 units.")
	if code != http.StatusOK || second == first {
		t.Fatalf("DELETE+PUT session = %q code %d, want a new session id", second, code)
	}

	rec = call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/hints", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /hints = %d", rec.Code)
	}
	var status map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	requireJSONKeys(t, status, "session", "lease_s", "state")
	if status["session"] != second {
		t.Fatalf("GET /hints = %v, want session %q", status, second)
	}
	if _, ok := status["items"]; ok {
		t.Fatalf("GET /hints carries hint items: %v", status)
	}
}

// The lease is enforced by time, not only by a test writing leaseUntil: at hintLease without one hints_after poll the
// manager ends the session itself. Mutation: meetings_hints.go watchLease, delete the expiry branch -> RED.
func TestHintLeaseExpiresWithoutAPoll(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	first, code := putHintSession(t, r.mux, r.id, "synthetic notes")
	if code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	// The watcher's timer must exist before the clock moves, or a fake clock that advanced in between never fires it.
	waitUntil(t, 5*time.Second, "the lease watcher's first timer", func() bool { return r.clock.timerCount() == 1 })
	r.clock.Advance(meeting.HintLease)
	waitUntil(t, 5*time.Second, "the hint session lease to expire", func() bool {
		r.d.hints.mu.Lock()
		defer r.d.hints.mu.Unlock()
		return r.d.hints.sessions[r.id] == nil
	})
	ans, active := r.d.hints.read(r.id, 0)
	if active || ans.Session != "" || !ans.NeedsContext {
		t.Fatalf("after lease expiry read = %+v active %v, want needs_context and no session", ans, active)
	}
	second, code := putHintSession(t, r.mux, r.id, "synthetic notes")
	if code != http.StatusOK || second == first {
		t.Fatalf("PUT after lease expiry = session %q code %d, want a new session", second, code)
	}
}

// Turning live captions off is an off reason even when a trigger was already armed; turning them back on lets the
// unconsumed input retry. Mutation: meetings_hints.go liveGateReason, delete the captions-off branch -> RED.
func TestHintsStopWhenLiveCaptionsAreOff(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	seg := r.captions.append(t, "What is the synthetic captions-off question?")
	r.d.hints.caption(r.id, seg)
	waitUntil(t, 5*time.Second, "the armed hint timer", func() bool { return r.clock.hasTimerWithin(500 * time.Millisecond) })
	if rec := call(t, r.mux, http.MethodPut, "/v1/meetings/settings", `{"live_captions":false}`); rec.Code != http.StatusOK {
		t.Fatalf("settings off = %d", rec.Code)
	}
	r.clock.Advance(300 * time.Millisecond)
	waitHintState(t, r.d, r.id, "off", "captions_off")
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("captions off still reached the model %d times", got)
	}
	if rec := call(t, r.mux, http.MethodPut, "/v1/meetings/settings", `{"live_captions":true}`); rec.Code != http.StatusOK {
		t.Fatalf("settings on = %d", rec.Code)
	}
	r.clock.Advance(5 * time.Second)
	r.model.waitRequest(t, "the retry after captions return")
}

// An external notes server has one decode slot. While it is held the hint is held as model_busy instead of queueing a
// second request; releasing the slot lets the same input retry. Mutation: streamExternal, drop takeNotesSlot -> RED.
func TestHintProviderHoldsWhenTheDecodeSlotIsBusy(t *testing.T) {
	oldWait := hintExternalSlotWait
	hintExternalSlotWait = 25 * time.Millisecond
	t.Cleanup(func() { hintExternalSlotWait = oldWait })
	r := newHintDaemonRig(t, "[skip]\n", false)
	if err := r.d.notesReqSlot.take(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	releaseSlot := true
	defer func() {
		if releaseSlot {
			r.d.notesReqSlot.release()
		}
	}()
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic busy-slot question?")
	waitHintState(t, r.d, r.id, "held", "model_busy")
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("the busy decode slot still admitted %d hint requests", got)
	}
	r.d.notesReqSlot.release()
	releaseSlot = false
	r.clock.Advance(5 * time.Second)
	r.model.waitRequest(t, "the retry after the decode slot")
}

// D4's real seam: the live worker's successful Append is what reaches the hint manager, and the live worker's exit is
// what invalidates the call when recording ends. Mutation: meetings_live.go ensure, delete the OnCaption wiring or the
// recordingEnded call -> RED.
func TestLiveWorkerAppendFeedsTheHintManager(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"ask\",\"text\":\"syntheticfollowup\"}\n", true)
	r.d.live.tick = 2 * time.Millisecond
	r.d.live.decode = func(context.Context, []byte) (string, error) { return "What is the live synthetic hint?", nil }
	rec := call(t, r.mux, http.MethodPost, "/v1/meetings", `{"title":"Live hint integration"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d", rec.Code)
	}
	var created createMeetingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if _, code := putHintSession(t, r.mux, created.ID, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	pcmFile(t, filepath.Join(created.Dir, meeting.MePCM), 1, 1, 1)
	pcmFile(t, filepath.Join(created.Dir, meeting.ThemPCM), 1, 1, 1)
	waitUntil(t, 5*time.Second, "the live append's hint timer", func() bool {
		return r.clock.hasTimerWithin(500 * time.Millisecond)
	})
	r.clock.Advance(300 * time.Millisecond)
	r.model.waitRequest(t, "the hint call started by the live append")
	if state := hintRawWorkerState(r.d, created.ID); state.Status != "thinking" {
		t.Fatalf("the live-triggered call state = %+v, want thinking before the recording ends", state)
	}
	if rec := call(t, r.mux, http.MethodPost, "/v1/meetings/"+created.ID+"/finish", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("finish = %d", rec.Code)
	}
	waitUntil(t, 5*time.Second, "the live worker to observe the recording end", func() bool {
		_, ok := r.d.live.state(created.ID)
		return !ok
	})
	if state := r.d.hints.snapshot(created.ID).State; state.Status != "off" || state.Reason != "not_recording" {
		t.Fatalf("state after the recording end = %+v, want off/not_recording", state)
	}
	r.model.releaseOne()
	waitUntil(t, 5*time.Second, "the ended recording's reply to finish", func() bool {
		return hintRawWorkerState(r.d, created.ID).Status != "thinking"
	})
	if got := hintFeedLen(r.d, created.ID); got != 0 {
		t.Fatalf("the reply from before the recording end entered the feed (%d hints)", got)
	}
}

// Mutation: meetings_http.go handleMeetingLive, emit hints unconditionally -> RED.
func TestLiveAnswerIsUnchangedWithoutHintsAfter(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	rec := call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/live?after=0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /live = %d", rec.Code)
	}
	var obj map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&obj); err != nil {
		t.Fatal(err)
	}
	if _, ok := obj["hints"]; ok {
		t.Fatalf("GET /live without hints_after gained hints: %v", obj)
	}
	for _, key := range []string{"id", "segments", "next", "state"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("GET /live lacks %q: %v", key, obj)
		}
	}
	if rec := call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/live?after=0&hints_after=-1", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /live with a negative hints_after = %d, want 400", rec.Code)
	}
	typ := reflect.TypeOf(meetingLiveOut{})
	for i := range typ.NumField() {
		if strings.Contains(typ.Field(i).Tag.Get("json"), "hints") {
			t.Fatalf("meetingLiveOut gained hint field %s", typ.Field(i).Name)
		}
	}
}

// Hints are memory-only and never logged: the notes, the caption and the model text all carry unique synthetic
// markers, and none may reach either the daemon log or any meeting file other than the caption already in live.jsonl.
func TestHintTextIsNeverLogged(t *testing.T) {
	notesMarker := "zxqnotesmarker synthetic evidence"
	captionMarker := "zxqcaptionmarker what is meant?"
	replyMarker := "zxqreplymarker synthetic followup"
	r := newHintDaemonRig(t, "{\"t\":\"ask\",\"text\":\""+replyMarker+"\"}\n", false)
	if _, code := putHintSession(t, r.mux, r.id, notesMarker); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, captionMarker)
	r.model.waitRequest(t, "the privacy call")
	waitUntil(t, 5*time.Second, "the marker reply", func() bool { return hintFeedLen(r.d, r.id) == 1 })
	for _, marker := range []string{notesMarker, captionMarker, replyMarker} {
		if testLogSaw(t, marker) {
			t.Fatalf("daemon log contains hint/caption marker %q", marker)
		}
	}
	if err := filepath.WalkDir(r.dir, func(path string, de os.DirEntry, err error) error {
		if err != nil || !de.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), notesMarker) || strings.Contains(string(data), replyMarker) {
			t.Fatalf("meeting file %s persisted hint-only text", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The pinned external server is the same resolution meeting notes use, and the call is a streaming OpenAI request
// with the key read at call time and the MLX thinking-off fields. Mutation: meetings_hints.go streamExternal, use
// Complete or drop Extra/the key -> RED.
func TestLocalHintProviderStreamsPinnedNotesModelWithThinkingOff(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"ask\",\"text\":\"syntheticfollowup\"}\n", false)
	keyFile := filepath.Join(t.TempDir(), "notes-key")
	if err := os.WriteFile(keyFile, []byte("synthetic-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.d.Cfg.NotesKeyFile = keyFile
	if _, code := putHintSession(t, r.mux, r.id, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic provider question?")
	r.model.waitRequest(t, "the pinned notes model call")
	waitUntil(t, 5*time.Second, "the pinned model hint", func() bool { return hintFeedLen(r.d, r.id) == 1 })
	raw, auth := r.model.bodyAndAuth(t, 0)
	if auth != "Bearer synthetic-test-key" {
		t.Fatalf("the pinned call's authorization is %q, want the synthetic key read at call time", auth)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body["stream"] != true {
		t.Fatal("the local hint provider did not use HTTPChat.Stream")
	}
	if body["model"] != "synthetic-hint-model" || body["max_tokens"] != float64(220) {
		t.Fatalf("model/max_tokens = %v/%v", body["model"], body["max_tokens"])
	}
	template, ok := body["chat_template_kwargs"].(map[string]any)
	if !ok || template["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs = %v, want enable_thinking false", body["chat_template_kwargs"])
	}
	if body["reasoning_effort"] != "none" || body["thinking_budget"] != float64(0) {
		t.Fatalf("thinking-off extras = %v/%v", body["reasoning_effort"], body["thinking_budget"])
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("the chat request messages shape is %T", body["messages"])
	}
}

// With no pinned/discovered server the provider admits and uses the daemon's own notes child; the fake child's
// request log is the evidence that the stream and thinking-off request reached that path. Mutation: meetings_hints.go
// streamChild, bypass llmAdmit or use a non-streaming call -> RED.
func TestLocalHintProviderUsesOwnChildThroughLLMAdmit(t *testing.T) {
	t.Setenv("OXSAY_FAKE_LLM_JSON", "{\"t\":\"ask\",\"text\":\"synthetichint\"}")
	t.Setenv("OXSAY_FAKE_LLM_CHUNK_MS", "1")
	reqlog := filepath.Join(t.TempDir(), "req.log")
	t.Setenv("OXSAY_FAKE_LLM_REQLOG", reqlog)
	d, mux, _ := llmEndpointFixture(t, func(c *config.Config) { c.GPUMemory = config.GPUMemoryUnified })
	clock := newHintManagerClock()
	d.hints.now = clock.Now
	d.hints.after = clock.After
	mf, dir, err := d.Meet.Store.Create(meeting.Manifest{}, clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	r := &hintDaemonRig{d: d, mux: mux, clock: clock, id: mf.ID, dir: dir, captions: newHintCaptionWriter(t, dir)}
	if _, code := putHintSession(t, mux, mf.ID, "synthetic notes"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic own-child question?")
	waitUntil(t, 10*time.Second, "the own-child hint", func() bool { return hintFeedLen(d, mf.ID) == 1 })
	raw, err := os.ReadFile(reqlog)
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	if !strings.Contains(log, "chat stream=true") {
		t.Fatal("the own child did not see a streaming hint request")
	}
	if !strings.Contains(log, `"chat_template_kwargs":{"enable_thinking":false}`) {
		t.Fatal("the own child request lacks enable_thinking:false")
	}
	if !strings.Contains(log, `"max_tokens":220`) {
		t.Fatal("the own child request lacks the hint token cap")
	}
}

func TestHintRouteValidationRefusesBadContextOrCursor(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	for _, tc := range []struct {
		name string
		body string
	}{
		{"unknown field", `{"notes":"x","extra":true}`},
		{"notes too long", `{"notes":"` + strings.Repeat("x", hintNotesMaxChars+1) + `"}`},
		{"language too long", `{"language":"` + strings.Repeat("x", hintLanguageMaxChars+1) + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := call(t, r.mux, http.MethodPut, "/v1/meetings/"+r.id+"/hints", tc.body); rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d, want 400", rec.Code)
			}
		})
	}
	for _, raw := range []string{"-1", "not-a-number"} {
		if rec := call(t, r.mux, http.MethodGet, "/v1/meetings/"+r.id+"/live?after=0&hints_after="+raw, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("GET /live with hints_after=%s = %d, want 400", raw, rec.Code)
		}
	}
	if got := r.model.requestCount(); got != 0 {
		t.Fatalf("invalid contexts reached the model %d times", got)
	}
}

// Mutation: hints_worker.go, remove the first-delta watchdog -> RED: the fake server never sees cancellation.
func TestHintFirstDeltaTimeoutHolds(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", true)
	if _, code := putHintSession(t, r.mux, r.id, "The synthetic budget note."); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic timeout question?")
	r.model.waitRequest(t, "the silent stream")
	waitUntil(t, 5*time.Second, "the first-delta timer", func() bool {
		return r.clock.hasTimerWithin(7 * time.Second)
	})
	r.clock.Advance(6 * time.Second)
	waitUntil(t, 5*time.Second, "the fake server to see cancellation", r.model.cancelled)
	waitHintState(t, r.d, r.id, "held", "model_busy")
	r.model.releaseOne()
}

// A PUT is refused after the recording ended, and the check is atomic with the session's creation: it shares rosterMu
// with the recording-end status write. The recording ends while the PUT waits for the lock; the PUT must then see the
// ended status, answer 409 and create no session. Mutation: meetings_hints.go put, drop the rosterMu lock -> RED (the
// PUT would have loaded "recording" and installed a session before the end); drop the status check -> RED.
func TestHintPutIsAtomicWithTheRecordingEnd(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	r.d.rosterMu.Lock()
	locked := true
	defer func() {
		if locked {
			r.d.rosterMu.Unlock()
		}
	}()
	type result struct {
		session string
		code    int
	}
	done := make(chan result, 1)
	go func() {
		session, code := putHintSession(t, r.mux, r.id, "synthetic notes")
		done <- result{session, code}
	}()
	select {
	case got := <-done:
		t.Fatalf("PUT answered %+v while the recording-end lock was held: its status check is not under rosterMu", got)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := r.d.Meet.Store.Update(r.id, func(m *meeting.Manifest) { m.Status = meeting.StatusQueued }); err != nil {
		t.Fatal(err)
	}
	r.d.rosterMu.Unlock()
	locked = false
	select {
	case got := <-done:
		if got.code != http.StatusConflict {
			t.Fatalf("PUT after the recording ended = %+v, want 409", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PUT did not return after the lock was released")
	}
	if snap := r.d.hints.snapshot(r.id); snap.Session != "" {
		t.Fatalf("a session %q exists for a meeting that is not recording", snap.Session)
	}
	r.d.hints.mu.Lock()
	n := len(r.d.hints.sessions)
	r.d.hints.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d hint sessions after a refused PUT", n)
	}
}

// A replacement PUT is always a fresh session, with no DELETE in between: new id, empty ring, cursor 0, and the old
// session's reply in flight never lands in it. Mutation: meetings_hints.go put, reuse the existing leased session
// (keep its id and ring) -> RED.
func TestHintPutReplacesTheSessionWithoutADelete(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", false)
	const notes = "The synthetic budget is 150 units."
	first, code := putHintSession(t, r.mux, r.id, notes)
	if code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	waitUntil(t, 5*time.Second, "one hint in the first session", func() bool { return hintFeedLen(r.d, r.id) == 1 })
	if old, _ := r.d.hints.read(r.id, 0); old.Session != first || old.Next != 1 {
		t.Fatalf("first session read = %+v", old)
	}

	second, code := putHintSession(t, r.mux, r.id, notes) // the DELETE for the first session never arrived
	if code != http.StatusOK || second == "" || second == first {
		t.Fatalf("replacement PUT = session %q code %d, want a new session (first %q)", second, code, first)
	}
	got, active := r.d.hints.read(r.id, 0)
	if !active || got.Session != second || len(got.Items) != 0 || got.Next != 0 || got.State.Calls != 0 {
		t.Fatalf("replacement session read = %+v active %v, want a fresh session: no items, cursor 0, no calls", got, active)
	}
	// The old cursor is meaningless in the new session: nothing at seq 1 until the new session produces it.
	if got, _ := r.d.hints.read(r.id, 1); len(got.Items) != 0 || got.Next != 1 {
		t.Fatalf("read after the old cursor = %+v", got)
	}
}

// The replaced session is ended, not just forgotten: its call in flight is cancelled and its reply never lands in the
// new session. Mutation: meetings_hints.go put, do not finish the replaced session -> RED (the model request is never
// cancelled).
func TestHintPutCancelsTheReplacedSessionsCall(t *testing.T) {
	r := newHintDaemonRig(t, "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n", true)
	t.Cleanup(r.model.releaseOne) // runs before the rig's stop: a leaked call must fail the test, not hang it
	const notes = "The synthetic budget is 150 units."
	first, code := putHintSession(t, r.mux, r.id, notes)
	if code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, "What is the synthetic budget?")
	r.model.waitRequest(t, "the first session's call")
	second, code := putHintSession(t, r.mux, r.id, notes)
	if code != http.StatusOK || second == first {
		t.Fatalf("replacement PUT = %q code %d, want a new session", second, code)
	}
	select {
	case <-r.model.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the replaced session's model call was not cancelled")
	}
	r.model.releaseOne()
	if got := hintFeedLen(r.d, r.id); got != 0 {
		t.Fatalf("the replaced session's reply entered the new session (%d items)", got)
	}
}
