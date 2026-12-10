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
// so the fake server sees no request. Mutations: meetings_hints_gate.go closeLocked, drop revokeLocked -> RED for every
// closer (the server is hit once); runner.go Finish without BeforeRecordingEnd -> RED for "recording end";
// hintManager.del without gate.close/finish -> RED for "DELETE"; put without closing the replaced gate -> RED for
// "replacing PUT".
func TestHintCloserAfterAdmitRevokesTheRequestBeforeItLeaves(t *testing.T) {
	for _, tc := range []struct {
		name  string
		close func(*testing.T, *hintDaemonRig)
	}{
		{"recording end", func(t *testing.T, r *hintDaemonRig) {
			if _, err := r.d.Meet.Finish(r.id, r.clock.Now()); err != nil {
				t.Error(err)
			}
		}},
		{"DELETE", func(t *testing.T, r *hintDaemonRig) { r.d.hints.del(r.id) }},
		{"replacing PUT", func(t *testing.T, r *hintDaemonRig) {
			if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
				t.Errorf("PUT = %d", code)
			}
		}},
		{"daemon stop", func(t *testing.T, r *hintDaemonRig) { go r.d.hints.stopAll() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHintDaemonRig(t, gateTestReply, false)
			if _, code := putHintSession(t, r.mux, r.id, gateTestNotes); code != http.StatusOK {
				t.Fatalf("PUT = %d", code)
			}
			sess := hintSessionOf(t, r.d, r.id)
			var fired atomic.Bool
			r.d.hints.afterAdmit = func() {
				if fired.CompareAndSwap(false, true) {
					tc.close(t, r)
				}
			}
			r.captionAndFire(t, gateTestCaption)
			waitUntil(t, 5*time.Second, "the closer to run after admit", fired.Load)
			waitUntil(t, 5*time.Second, "the call to end", func() bool {
				select {
				case <-sess.stopped: // the closer ended the worker: its call is over
					return true
				default:
					return sess.worker.State().Status != "thinking"
				}
			})
			if got := r.model.requestCount(); got != 0 {
				t.Fatalf("a request admitted and then revoked still reached the model %d times", got)
			}
			if items, _ := sess.worker.Hints(0); len(items) != 0 {
				t.Fatalf("a revoked call left %d hints in the ring", len(items))
			}
		})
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
