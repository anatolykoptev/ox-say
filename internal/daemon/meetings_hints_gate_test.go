package daemon

import (
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

const (
	gateTestReply   = "{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n"
	gateTestNotes   = "The synthetic budget is 150 units."
	gateTestCaption = "What is the synthetic budget?"
)

func putHintDemand(t *testing.T, r *hintDaemonRig, notes, demand string) (string, int) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"notes": notes, "language": "en", "demand": demand})
	if err != nil {
		t.Fatal(err)
	}
	rec := call(t, r.mux, http.MethodPut, "/v1/meetings/"+r.id+"/hints", string(raw))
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

func hintSessionOf(t *testing.T, d *Daemon, id string) *hintSession {
	t.Helper()
	d.hints.mu.Lock()
	defer d.hints.mu.Unlock()
	sess := d.hints.sessions[id]
	if sess == nil {
		t.Fatalf("no hints session for %s", id)
	}
	return sess
}

// Boundary 1: after the recording-end closer ran and before the status write. A reply that completes in that interval
// must not reach the ring, and the request in flight is cancelled. The hook wraps the closer the daemon installs, so
// nothing is changed in production code for the test. Mutation: runner.go Finish, do not call BeforeRecordingEnd (or
// meetings.go, drop the hook) -> RED: the hint lands in the ring.
func TestHintReplyCannotCommitBetweenTheCloseAndTheStatusWrite(t *testing.T) {
	r := newHintDaemonRig(t, gateTestReply, true)
	if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, gateTestCaption)
	r.model.waitRequest(t, "the call in flight")
	sess := hintSessionOf(t, r.d, r.id)

	var ringInWindow, statusInWindow atomic.Value
	closer := r.d.Meet.BeforeRecordingEnd
	r.d.Meet.BeforeRecordingEnd = func(id string) {
		closer(id) // the production closer: rosterMu is held, the status is not written yet
		r.model.releaseOne()
		waitUntil(t, 5*time.Second, "the reply to be decided inside the window", func() bool {
			return sess.worker.State().Status != "thinking"
		})
		items, _ := sess.worker.Hints(0)
		ringInWindow.Store(len(items))
		mf, err := r.d.Meet.Store.Load(id)
		if err != nil {
			t.Error(err)
			return
		}
		statusInWindow.Store(string(mf.Status))
	}
	if _, err := r.d.Meet.Finish(r.id, r.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got, _ := statusInWindow.Load().(string); got != string(meeting.StatusRecording) {
		t.Fatalf("the hook did not run before the status write (status %q)", got)
	}
	if got, _ := ringInWindow.Load().(int); got != 0 {
		t.Fatalf("a reply committed between the close and the status write (%d hints in the ring)", got)
	}
	if got := hintFeedLen(r.d, r.id); got != 0 {
		t.Fatalf("the ring holds %d hints after the recording ended", got)
	}
}

// Boundary 2: after admit and before the request leaves. Every closer revokes the admitted request by cancelling it,
// so the fake server sees no request. The asynchronous closers (DELETE, replacing PUT, daemon stop) are held after
// they closed and unpublished the session and before finish() runs, so only the pre-publication close can have
// revoked the request when it leaves. Mutations: meetings_hints_gate.go closeLocked, drop revokeLocked -> RED for
// every closer (the server is hit once); runner.go Finish without BeforeRecordingEnd -> RED for "recording end";
// del / put / stopAll without their pre-publication gate.close -> RED for "DELETE" / "replacing PUT" / "daemon stop".
func TestHintCloserAfterAdmitRevokesTheRequestBeforeItLeaves(t *testing.T) {
	for _, tc := range []struct {
		name  string
		async bool
		close func(*testing.T, *hintDaemonRig)
	}{
		{"recording end", false, func(t *testing.T, r *hintDaemonRig) {
			if _, err := r.d.Meet.Finish(r.id, r.clock.Now()); err != nil {
				t.Error(err)
			}
		}},
		{"DELETE", true, func(t *testing.T, r *hintDaemonRig) { r.d.hints.del(r.id) }},
		{"replacing PUT", true, func(t *testing.T, r *hintDaemonRig) {
			if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
				t.Errorf("PUT = %d", code)
			}
		}},
		{"daemon stop", true, func(t *testing.T, r *hintDaemonRig) { r.d.hints.stopAll() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHintDaemonRig(t, gateTestReply, false)
			if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
				t.Fatalf("PUT = %d", code)
			}
			sess := hintSessionOf(t, r.d, r.id)
			unpublished, proceed := make(chan struct{}), make(chan struct{})
			var unpublishOnce, proceedOnce sync.Once
			release := func() { proceedOnce.Do(func() { close(proceed) }) }
			t.Cleanup(release)
			r.d.hints.afterUnpublish = func() {
				unpublishOnce.Do(func() { close(unpublished) })
				select {
				case <-proceed:
				case <-time.After(10 * time.Second):
				}
			}
			var fired atomic.Bool
			r.d.hints.afterAdmit = func() {
				if !fired.CompareAndSwap(false, true) {
					return
				}
				if !tc.async {
					tc.close(t, r)
					return
				}
				go tc.close(t, r)
				select {
				case <-unpublished: // the session is closed and unpublished; finish() has not run
				case <-time.After(5 * time.Second):
					t.Error("the closer never unpublished the session")
				}
			}
			r.captionAndFire(t, gateTestCaption)
			waitUntil(t, 5*time.Second, "the closer to run after admit", fired.Load)
			waitUntil(t, 5*time.Second, "the call to end", func() bool {
				select {
				case <-sess.stopped:
					return true
				default:
					return sess.worker.State().Status != "thinking"
				}
			})
			release()
			if got := r.model.requestCount(); got != 0 {
				t.Fatalf("a request admitted and then revoked still reached the model %d times", got)
			}
			if items, _ := sess.worker.Hints(0); len(items) != 0 {
				t.Fatalf("a revoked call left %d hints in the ring", len(items))
			}
		})
	}
}

// parkCommit parks the first reply at the commit boundary (grounded, past the evidence check, gate not yet taken).
// It returns the channel that signals the parking and the function that lets the reply go on.
func parkCommit(t *testing.T, r *hintDaemonRig) (parked <-chan struct{}, release func()) {
	t.Helper()
	atCommit, go_ := make(chan struct{}), make(chan struct{})
	var first, once sync.Once
	r.d.hints.beforeCommit = func() {
		first.Do(func() {
			close(atCommit)
			select {
			case <-go_:
			case <-time.After(10 * time.Second):
			}
		})
	}
	release = func() { once.Do(func() { close(go_) }) }
	t.Cleanup(release)
	return atCommit, release
}

// observeGuardDecision installs the afterGuard seam and returns the function that observes the gate's decision on
// the first reply: an OBSERVED decision, not a bounded poll. The wait fails the test on timeout, never returns
// silently, so a closer can only proceed to finish() after the reply has been decided. The observation is
// idempotent: a later closer of the same test (or the daemon's shutdown stop) sees the already-closed channel.
func observeGuardDecision(t *testing.T, r *hintDaemonRig) func(what string) {
	t.Helper()
	observed := make(chan struct{})
	var once sync.Once
	r.d.hints.afterGuard = func(bool) {
		once.Do(func() { close(observed) })
	}
	return func(what string) {
		select {
		case <-observed:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s: the gate never decided the parked reply", what)
		}
	}
}

// A completed reply parked at the commit boundary is released between a closer's unpublication and its finish(): the
// pre-publication close alone must refuse it. Mutations: del / put (replace) / stopAll without the gate.close before
// the session is unpublished -> RED for that closer (the hint lands in the old ring).
func TestHintClosersCloseBeforeTheyUnpublish(t *testing.T) {
	for _, tc := range []struct {
		name  string
		close func(*testing.T, *hintDaemonRig)
	}{
		{"DELETE", func(t *testing.T, r *hintDaemonRig) { r.d.hints.del(r.id) }},
		{"replacing PUT", func(t *testing.T, r *hintDaemonRig) {
			if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
				t.Errorf("PUT = %d", code)
			}
		}},
		{"daemon stop", func(t *testing.T, r *hintDaemonRig) { r.d.hints.stopAll() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHintDaemonRig(t, gateTestReply, false)
			if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
				t.Fatalf("PUT = %d", code)
			}
			sess := hintSessionOf(t, r.d, r.id)
			parked, release := parkCommit(t, r)
			waitDecided := observeGuardDecision(t, r)
			r.d.hints.afterUnpublish = func() {
				release()
				waitDecided("the reply decision inside the closer window") // the reply commits here iff the gate is still open
			}
			r.captionAndFire(t, gateTestCaption)
			select {
			case <-parked:
			case <-time.After(5 * time.Second):
				t.Fatal("the reply never reached the commit boundary")
			}
			done := make(chan struct{})
			go func() { defer close(done); tc.close(t, r) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the closer did not return")
			}
			if items, _ := sess.worker.Hints(0); len(items) != 0 {
				t.Fatalf("a reply committed to the old ring after the closer unpublished it (%d hints)", len(items))
			}
		})
	}
}

// A same-token PUT with edited notes is a state change ordered by the gate: the generation is invalidated before the
// new context is published, both under the gate lock, so a reply already grounded in the old notes and parked at the
// commit boundary cannot enter the kept ring. Mutations: meetings_hints.go put, drop the Invalidate in the context
// update -> RED; publish the context, then Invalidate, outside the gate lock (the seam sits between them) -> RED.
func TestHintNotesEditDropsAParkedReplyOfTheOldNotes(t *testing.T) {
	r := newHintDaemonRig(t, gateTestReply, false)
	first, code := putHintDemand(t, r, gateTestNotes, "d-1")
	if code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	sess := hintSessionOf(t, r.d, r.id)
	parked, release := parkCommit(t, r)
	waitDecided := observeGuardDecision(t, r)
	r.d.hints.afterContextUpdate = func() {
		// Under the gate lock: the parked commit cannot decide until this update returns, so the decision is
		// observed only after the PUT returns, never here (that would deadlock).
		release()
	}
	r.captionAndFire(t, gateTestCaption)
	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		t.Fatal("the reply never reached the commit boundary")
	}
	edited := gateTestNotes + " Second note."
	again, code := putHintDemand(t, r, edited, "d-1")
	if code != http.StatusOK || again != first {
		t.Fatalf("PUT with the same demand = %q (%d), want the same session %q", again, code, first)
	}
	waitDecided("the reply decision after the notes edit")
	if items, _ := sess.worker.Hints(0); len(items) != 0 {
		t.Fatalf("a reply grounded in the old notes entered the ring after the edit (%d hints)", len(items))
	}
	r.d.hints.mu.Lock()
	notes := sess.context.Notes
	r.d.hints.mu.Unlock()
	if notes != edited {
		t.Fatalf("the context was not updated: %q", notes)
	}
}

// Every effect passes the gate: a finished reply whose gate closed (by any closer) just before its commit does not
// enter the ring. The seam sits between the reply and its commit and closes the gate alone, so the worker's
// generation cannot be what drops the reply. Mutation: meetings_hints.go put, Guard runs the effect without the gate
// (drop `sess.gate.run`) -> RED: the hint lands in the ring.
func TestHintReplyCommitPassesTheGate(t *testing.T) {
	r := newHintDaemonRig(t, gateTestReply, false)
	if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	sess := hintSessionOf(t, r.d, r.id)
	var fired atomic.Bool
	r.d.hints.beforeCommit = func() {
		if fired.CompareAndSwap(false, true) {
			sess.gate.close()
		}
	}
	r.captionAndFire(t, gateTestCaption)
	waitUntil(t, 5*time.Second, "the reply to reach its commit", fired.Load)
	waitUntil(t, 5*time.Second, "the call to end", func() bool { return sess.worker.State().Status != "thinking" })
	if r.model.requestCount() != 1 {
		t.Fatalf("the model saw %d requests, want the one whose reply is refused", r.model.requestCount())
	}
	if items, _ := sess.worker.Hints(0); len(items) != 0 {
		t.Fatalf("a reply entered the ring after its gate closed (%d hints)", len(items))
	}
}

// Authorization is decided at admit with the clock sampled under the gate lock: a lease that ran out is refused even
// when the watcher has not reaped the session yet (its timer never fires in this test). Mutation:
// meetings_hints_gate.go liveLocked, drop the lease comparison -> RED: the model is called.
func TestHintGateRefusesAnExpiredLeaseAtAdmitBeforeTheWatcherRuns(t *testing.T) {
	r := newHintDaemonRig(t, gateTestReply, false)
	if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	sess := hintSessionOf(t, r.d, r.id)
	var fired atomic.Bool
	r.d.hints.afterAdmit = func() { fired.Store(true) }
	// Inside admission, after the hold checks, the lease runs out: the gate must see it on its own clock read.
	old := memoryPressureLevel
	var calls atomic.Int32
	memoryPressureLevel = func() int {
		if calls.Add(1) == 2 {
			setHintLeaseForTest(t, r.d, r.id, r.clock.Now().Add(-time.Second))
		}
		return 0
	}
	t.Cleanup(func() { memoryPressureLevel = old })
	r.captionAndFire(t, gateTestCaption)
	waitUntil(t, 5*time.Second, "the call to be decided", func() bool {
		return calls.Load() >= 2 && sess.worker.State().Status != "thinking"
	})
	if fired.Load() || r.model.requestCount() != 0 {
		t.Fatalf("an expired lease was admitted (admitted=%v, requests=%d)", fired.Load(), r.model.requestCount())
	}
}

// The demand token: the same token is a notes edit (same session, ring and shown hints kept, context replaced); a new
// token, no token, or a session that can no longer authorize rotates. Mutation: meetings_hints.go put, drop the
// `replaced.demand == demand` branch -> RED on the first half; match an empty token -> RED on the no-token case.
func TestHintDemandTokenKeepsTheSessionOnANotesEdit(t *testing.T) {
	r := newHintDaemonRig(t, gateTestReply, false)
	first, code := putHintDemand(t, r, gateTestNotes, "d-1")
	if code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	r.captionAndFire(t, gateTestCaption)
	waitUntil(t, 5*time.Second, "one hint in the session", func() bool { return hintFeedLen(r.d, r.id) == 1 })

	edited := gateTestNotes + " Second note."
	again, code := putHintDemand(t, r, edited, "d-1")
	if code != http.StatusOK || again != first {
		t.Fatalf("PUT with the same demand = %q (%d), want the same session %q", again, code, first)
	}
	got, active := r.d.hints.read(r.id, 0)
	if !active || got.Session != first || len(got.Items) != 1 {
		t.Fatalf("after a notes edit read = %+v, want the hint on screen kept", got)
	}
	r.d.hints.mu.Lock()
	ctx := r.d.hints.sessions[r.id].context
	r.d.hints.mu.Unlock()
	if ctx.Notes != edited {
		t.Fatalf("the notes edit did not replace the context: %q", ctx.Notes)
	}

	rotated, code := putHintDemand(t, r, edited, "d-2")
	if code != http.StatusOK || rotated == first {
		t.Fatalf("PUT with a new demand = %q (%d), want a new session", rotated, code)
	}
	if got, _ := r.d.hints.read(r.id, 0); len(got.Items) != 0 || got.Session != rotated {
		t.Fatalf("a new demand kept the old ring: %+v", got)
	}
	a, _ := putHintDemand(t, r, edited, "")
	b, _ := putHintDemand(t, r, edited, "")
	if a == "" || a == b || a == rotated {
		t.Fatalf("PUTs without a token must each rotate: %q %q (before %q)", a, b, rotated)
	}
}

// A session whose gate is closed can never serve its token again: the same token rotates, and until then the poll
// asks the app for a new demand. Mutation: meetings_hints.go put, use renew instead of renewIfOpen -> RED.
func TestHintDemandTokenDoesNotReviveAClosedSession(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	first, _ := putHintDemand(t, r, gateTestNotes, "d-1")
	hintSessionOf(t, r.d, r.id).gate.close() // a recording-end write that failed leaves exactly this
	if got, _ := r.d.hints.read(r.id, 0); !got.NeedsContext {
		t.Fatalf("a closed session of a recording must ask for a new demand: %+v", got)
	}
	again, code := putHintDemand(t, r, gateTestNotes, "d-1")
	if code != http.StatusOK || again == first {
		t.Fatalf("the same token on a closed session = %q (%d), want a new session", again, code)
	}
}

// A repeated PUT with the live token must not block on or reorder anything held by the gate: concurrent notes edits,
// polls and a closer are race-clean. Run with -race.
func TestHintGateConcurrentUseIsRaceClean(t *testing.T) {
	r := newHintDaemonRig(t, "[skip]\n", false)
	if _, code := putHintDemand(t, r, gateTestNotes, "d-1"); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				switch i {
				case 0:
					putHintDemand(t, r, gateTestNotes, "d-1")
				case 1:
					r.d.hints.read(r.id, 0)
				case 2:
					r.d.hints.snapshot(r.id)
				default:
					r.d.hints.closeForRecordingEnd(r.id)
				}
			}
		}()
	}
	wg.Wait()
}
