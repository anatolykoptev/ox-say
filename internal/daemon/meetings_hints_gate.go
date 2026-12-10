package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// hintGate is the single authority on whether a live-hint effect of one session may still happen. Every effect (the
// dispatch of a model request, the commit of its reply) passes it under the gate's own lock, and every closer
// (recording end, DELETE, a replacing PUT, the lease watcher, daemon stop) closes it first and only then publishes
// its new state. The contract:
//
//	authorization is decided once at admit, with the clock sampled under the gate lock; anything after admit is
//	revoked by cancelling the request; the admit -> send interval is accepted by design.
//
// Lock order: Daemon.rosterMu -> hintManager.mu -> hintGate.mu -> HintWorker.mu. Nothing under the gate lock may
// take a lock to its left.
type hintGate struct {
	mu       sync.Mutex
	now      func() time.Time
	open     bool
	lease    time.Time
	inflight *hintCall
}

type hintCall struct{ cancel context.CancelFunc }

func newHintGate(now func() time.Time) *hintGate {
	return &hintGate{now: now, open: true, lease: now().Add(meeting.HintLease)}
}

// liveLocked: the gate is open and the lease has not run out, judged on a clock read under the lock.
func (g *hintGate) liveLocked() bool { return g.open && g.now().Before(g.lease) }

// admit is the last step before a model request leaves: it authorizes the request and registers its cancel function,
// so a closer that runs afterwards revokes it.
func (g *hintGate) admit(ctx context.Context) (context.Context, func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.liveLocked() {
		return nil, nil, meeting.ErrHintHeld{Reason: "no_session"}
	}
	reqCtx, cancel := context.WithCancel(ctx)
	call := &hintCall{cancel: cancel}
	g.inflight = call
	return reqCtx, func() {
		g.mu.Lock()
		if g.inflight == call {
			g.inflight = nil
		}
		g.mu.Unlock()
		cancel()
	}, nil
}

// run performs one effect (a reply commit) if the gate still authorizes it; the effect runs under the gate lock, so
// a closer either runs before it (the effect is refused) or after it (the effect already happened, then the close).
func (g *hintGate) run(effect func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.liveLocked() {
		return false
	}
	effect()
	return true
}

// close ends authorization for good and revokes the request in flight. Idempotent.
func (g *hintGate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closeLocked()
}

func (g *hintGate) closeLocked() {
	g.open = false
	g.revokeLocked()
}

// revoke cancels the request in flight without closing the gate (the live worker stopped; a later one may restart).
func (g *hintGate) revoke() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.revokeLocked()
}

func (g *hintGate) revokeLocked() {
	if g.inflight != nil {
		g.inflight.cancel()
		g.inflight = nil
	}
}

// renew extends the lease of a session whose lease has not run out (a session whose gate closed on a recording end
// keeps its ring readable until DELETE or expiry). It reports whether the session is still alive.
func (g *hintGate) renew() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if !now.Before(g.lease) {
		return false
	}
	g.lease = now.Add(meeting.HintLease)
	return true
}

// renewRun is run for a session-state change (a context update by a repeated PUT with an unchanged demand): if the
// gate still authorizes, the lease is renewed and the change runs under the gate lock, so it is ordered against every
// reply commit and closer.
func (g *hintGate) renewRun(change func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.liveLocked() {
		return false
	}
	g.lease = g.now().Add(meeting.HintLease)
	change()
	return true
}

// state reports lease aliveness, openness and the seconds left, on one clock read.
func (g *hintGate) state() (alive, open bool, left time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if !now.Before(g.lease) {
		return false, g.open, 0
	}
	return true, g.open, g.lease.Sub(now)
}

// expire is the lease watcher's decision: when the lease has run out it closes the gate and says so; otherwise it
// returns the time left. The clock is read under the same lock a renewal takes.
func (g *hintGate) expire() (expired bool, left time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if !now.Before(g.lease) {
		g.closeLocked()
		return true, 0
	}
	return false, g.lease.Sub(now)
}
