package meeting

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// The stream watchdogs are variables so tests can shorten them without waiting for the contract's production values.
var (
	hintFirstDeltaTimeout = hintFirstDelta
	hintCallMaxDuration   = hintCallMax
)

// HintState is the state the live poll reports. It carries counts and reason codes only, never hint or transcript text.
type HintState struct {
	Status   string `json:"status"`
	Reason   string `json:"reason"`
	Provider string `json:"provider"`
	Cloud    bool   `json:"cloud"`
	Calls    int    `json:"calls"`
	Dropped  int    `json:"dropped"`
	LastMS   int    `json:"last_ms"`
}

// HintWorkerDeps are the outside facts of one hint session. Provider returns nil plus an off reason when the loop may
// not call a model now (no live lease, no recording, captions off); Captions reads the meeting's append-only captions.
type HintWorkerDeps struct {
	Provider func() (HintProvider, string)
	Context  func() HintContext
	Captions func(afterSeq int) []LiveSegment
	Now      func() time.Time
	After    func(time.Duration) <-chan time.Time
	Log      *slog.Logger
	// Guard runs one effect (the commit of a reply) if the session's authorization gate still allows it, under the
	// gate's lock, and reports whether it ran. Nil: always allowed.
	Guard func(effect func()) bool
}

// HintWorker is one hint session's loop: trigger timing, one call in flight, grounding, the memory and the ring.
type HintWorker struct {
	deps HintWorkerDeps
	log  *slog.Logger
	wake chan struct{}

	mu         sync.Mutex
	trigger    HintTrigger
	ring       []Hint
	nextSeq    int
	coveredSeq int
	memory     string
	state      HintState
	generation uint64
	inputSince time.Time
	// seenSeq is the highest caption sequence handed to OnCaption: the one boundary shared by the trigger (what a
	// call consumes) and the prompt snapshot (what it shows).
	seenSeq int
}

// NewHintWorker builds a worker. nil clocks fall back to the real time; nil providers mean off/provider.
func NewHintWorker(deps HintWorkerDeps) *HintWorker {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.After == nil {
		deps.After = time.After
	}
	if deps.Context == nil {
		deps.Context = func() HintContext { return HintContext{} }
	}
	if deps.Captions == nil {
		deps.Captions = func(int) []LiveSegment { return nil }
	}
	if deps.Guard == nil {
		deps.Guard = func(effect func()) bool { effect(); return true }
	}
	if deps.Provider == nil {
		deps.Provider = func() (HintProvider, string) { return nil, "provider" }
	}
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	return &HintWorker{
		deps: deps, log: log, wake: make(chan struct{}, 1),
		state: HintState{Status: "idle"}, generation: 1,
	}
}

// Invalidate drops any reply of the generation currently in flight. Session refreshes and recording-end use it; it
// does not stop later calls.
func (w *HintWorker) Invalidate() {
	w.mu.Lock()
	w.generation++
	w.mu.Unlock()
	w.notify()
}

func (w *HintWorker) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// OnCaption records one live-caption append. Only countable Them speech starts input timing, exactly as the trigger counts it.
func (w *HintWorker) OnCaption(seg LiveSegment) {
	now := w.deps.Now()
	w.mu.Lock()
	if seg.Channel == LiveThem && letterDigitCount(seg.Text) >= hintMinChars && w.trigger.newChars == 0 && w.inputSince.IsZero() {
		w.inputSince = now
	}
	w.trigger.OnCaption(seg, now)
	if seg.Seq > w.seenSeq {
		w.seenSeq = seg.Seq
	}
	w.mu.Unlock()
	w.notify()
}

// Hints returns the ring items after the cursor, oldest first, and the cursor for the next poll. The slice is never nil.
func (w *HintWorker) Hints(after int) ([]Hint, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	items := make([]Hint, 0, len(w.ring))
	next := after
	for _, hint := range w.ring {
		if hint.Seq > after {
			items = append(items, hint)
			next = hint.Seq
		}
	}
	return items, next
}

// State is the worker's count/reason state; safe to call from any goroutine.
func (w *HintWorker) State() HintState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

// Run is the session loop. It ends only with ctx; expiring demand is a provider off reason, so a later lease renewal
// does not need a new worker instance.
func (w *HintWorker) Run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		now := w.deps.Now()
		w.mu.Lock()
		due := w.trigger.Due(now)
		at, armed := w.trigger.Next()
		w.mu.Unlock()
		if due {
			w.runOne(ctx)
			continue
		}
		var timer <-chan time.Time
		if armed {
			delay := at.Sub(now)
			if delay < 0 {
				delay = 0
			}
			timer = w.deps.After(delay)
			// The delay was measured from the Now sampled above; After measures it from the clock's own reading at
			// registration. A clock that moved in between (a test advancing a fake one, a long stall) would park the
			// timer past the real deadline, so the deadline is judged again against a fresh reading.
			if !w.deps.Now().Before(at) {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-timer:
		}
	}
}

type hintPromptSnapshot struct {
	units        PromptEvidence
	captionCount int
	coveredEnd   int
	at           int
	t            float64
	since        time.Time
}

// hintCaptionsUpTo keeps the captions the trigger had seen when a call started. Captions that arrived after that
// stay pending: the trigger counted them toward the next call, so this prompt must not show them as well. A zero
// boundary (no sequenced caption seen) keeps everything.
func hintCaptionsUpTo(captions []LiveSegment, boundary int) []LiveSegment {
	if boundary <= 0 {
		return captions
	}
	for i, caption := range captions {
		if hintCaptionSeq(i, caption) > boundary {
			return captions[:i]
		}
	}
	return captions
}

func (w *HintWorker) promptSnapshot(context HintContext, captions []LiveSegment, memory string, shown []Hint, covered int) (string, string, hintPromptSnapshot) {
	earlier := make([]LiveSegment, 0, len(captions))
	fresh := make([]LiveSegment, 0, len(captions))
	endSeq, endAt := covered, 0
	endT := 0.0
	for i, caption := range captions {
		seq := hintCaptionSeq(i, caption)
		if seq <= covered {
			earlier = append(earlier, caption)
			continue
		}
		fresh = append(fresh, caption)
		endSeq = max(endSeq, seq)
		endAt = max(endAt, seq)
		if caption.End > endT {
			endT = caption.End
		}
	}
	system, user, units := BuildHintPrompt(context, memory, shown, earlier, fresh)
	return system, user, hintPromptSnapshot{
		units: units, captionCount: len(captions), coveredEnd: endSeq, at: endAt, t: endT,
	}
}

// sameEvidence compares the notes plus exactly the caption prefix the prompt used. Captions appended later do not
// change the ids or text of that prefix, so they do not invalidate a reply; a notes edit does.
func (w *HintWorker) sameEvidence(snapshot hintPromptSnapshot) bool {
	context := w.deps.Context()
	captions := w.deps.Captions(0)
	if len(captions) < snapshot.captionCount {
		return false
	}
	current := HintUnits(context.Notes, captions[:snapshot.captionCount])
	return snapshot.units.SameSnapshot(current)
}

type hintStreamResult struct {
	lines   []string
	skipped bool
	err     error
	timeout int // 1 first delta, 2 whole call
}

// streamCall runs the provider and the streaming gate. The watchdogs start only in sent: admission and a cold model
// load have their own bounds and must not consume the first-delta or whole-call budgets.
func (w *HintWorker) streamCall(ctx context.Context, provider HintProvider, system, user string) hintStreamResult {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	gate := &HintGate{}
	lines := make([]string, 0, 4)
	var firstDelta atomic.Bool
	var sentFlag atomic.Bool
	var timeoutKind atomic.Int32
	var gateErr error
	done := make(chan struct{})
	sent := func() {
		if !sentFlag.CompareAndSwap(false, true) {
			return
		}
		w.mu.Lock()
		w.state.Calls++
		w.mu.Unlock()
		go w.watchStream(callCtx, cancel, done, &firstDelta, &timeoutKind)
	}
	onDelta := func(delta string) {
		if delta != "" {
			firstDelta.Store(true)
		}
		if gateErr != nil {
			return
		}
		out, err := gate.Feed(delta)
		lines = append(lines, out...)
		if err != nil {
			// An oversized unterminated line ends the reply as failed: stop reading and commit nothing.
			gateErr = err
			cancel()
		}
	}
	err := provider.Stream(callCtx, system, user, sent, onDelta)
	if gateErr != nil {
		err = gateErr
	}
	close(done)
	cancel()
	out := hintStreamResult{lines: lines, err: err, timeout: int(timeoutKind.Load())}
	if err == nil {
		tail, skipped := gate.Close()
		out.lines = append(out.lines, tail...)
		out.skipped = skipped
	}
	return out
}

func (w *HintWorker) watchStream(ctx context.Context, cancel context.CancelFunc, done <-chan struct{}, firstDelta *atomic.Bool, timeoutKind *atomic.Int32) {
	firstTimer := w.deps.After(hintFirstDeltaTimeout)
	maxTimer := w.deps.After(hintCallMaxDuration)
	for firstTimer != nil || maxTimer != nil {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-firstTimer:
			if !firstDelta.Load() {
				timeoutKind.CompareAndSwap(0, 1)
				cancel()
				return
			}
			firstTimer = nil
		case <-maxTimer:
			timeoutKind.CompareAndSwap(0, 2)
			cancel()
			return
		}
	}
}

func (w *HintWorker) finishTriggerLocked(now time.Time, outcome HintOutcome, since time.Time) {
	w.trigger.Finished(now, outcome)
	if outcome != HintRan && !since.IsZero() && (w.inputSince.IsZero() || since.Before(w.inputSince)) {
		w.inputSince = since
	}
}

func hintHeldStatus(reason string) string {
	switch reason {
	case "no_session", "not_recording", "captions_off", "settings":
		return "off"
	default:
		return "held"
	}
}

func (w *HintWorker) finishNoProvider(reason string, since time.Time) {
	if reason == "" {
		reason = "provider"
	}
	now := w.deps.Now()
	w.mu.Lock()
	w.finishTriggerLocked(now, HintHeld, since)
	w.state.Status, w.state.Reason = hintHeldStatus(reason), reason
	w.mu.Unlock()
}

func hintFailureReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "provider"
}

func sameHint(a, b Hint) bool {
	if a.Kind != b.Kind {
		return false
	}
	if a.Kind == "ask" || a.Kind == "general" {
		return a.Text == b.Text
	}
	return a.ID != "" && a.ID == b.ID
}

// commitReply checks the generation and appends the reply atomically. Grounding uses exactly the Units of the prompt.
// It returns false when a newer generation made the whole reply stale before it entered the feed.
func (w *HintWorker) commitReply(generation uint64, snapshot hintPromptSnapshot, lines []string, skipped bool, since, now time.Time) (bool, int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation != w.generation {
		return false, 0, 0
	}
	if skipped {
		return true, 0, 0
	}
	candidates := make([]Hint, 0, 3)
	dropped := 0
	hintLines := 0
	for _, raw := range lines {
		line, ok := ParseHintLine(raw)
		if !ok {
			continue
		}
		if line.T == "" {
			w.memory = line.Memory
			continue
		}
		if hintLines >= 3 {
			continue
		}
		hintLines++
		hint, ok := GroundHint(line, snapshot.units)
		if !ok {
			dropped++
			continue
		}
		candidates = append(candidates, hint)
	}
	added := 0
	for _, hint := range candidates {
		duplicate := false
		for _, old := range w.ring {
			if sameHint(old, hint) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		w.nextSeq++
		hint.Seq = w.nextSeq
		hint.At = snapshot.at
		hint.T = snapshot.t
		w.ring = append(w.ring, hint)
		if len(w.ring) > hintRing {
			copy(w.ring, w.ring[len(w.ring)-hintRing:])
			w.ring = w.ring[:hintRing]
		}
		added++
	}
	if dropped > 0 {
		w.state.Dropped += dropped
	}
	if added > 0 {
		ms := int(now.Sub(since).Milliseconds())
		if ms < 0 {
			ms = 0
		}
		w.state.LastMS = ms
	}
	return true, added, dropped
}

func (w *HintWorker) finishCall(now time.Time, outcome HintOutcome, status, reason string, since time.Time, coveredEnd int) {
	w.mu.Lock()
	w.finishTriggerLocked(now, outcome, since)
	if outcome == HintRan && coveredEnd > w.coveredSeq {
		w.coveredSeq = coveredEnd
	}
	w.state.Status, w.state.Reason = status, reason
	w.mu.Unlock()
}

// runOne performs the one due call. Trigger.Started is what enforces one in flight; Run itself is serial, while
// OnCaption can keep arriving from the live worker.
func (w *HintWorker) runOne(ctx context.Context) {
	start := w.deps.Now()
	w.mu.Lock()
	if w.trigger.inFlight {
		w.mu.Unlock()
		return
	}
	w.trigger.Started(start)
	generation := w.generation
	since := w.inputSince
	if since.IsZero() {
		since = start
	}
	w.inputSince = time.Time{}
	covered := w.coveredSeq
	boundary := w.seenSeq
	memory := w.memory
	shown := append([]Hint(nil), w.ring...)
	w.mu.Unlock()

	provider, off := w.deps.Provider()
	if provider == nil {
		w.finishNoProvider(off, since)
		return
	}
	context := w.deps.Context()
	captions := hintCaptionsUpTo(w.deps.Captions(0), boundary)
	if len(captions) == 0 || hintCaptionSeq(len(captions)-1, captions[len(captions)-1]) <= covered {
		// Nothing new at the boundary this call consumed: no model turn for an empty NEW window.
		w.finishCall(w.deps.Now(), HintRan, "idle", "", since, covered)
		return
	}
	system, user, snapshot := w.promptSnapshot(context, captions, memory, shown, covered)
	snapshot.since = since
	w.mu.Lock()
	w.state.Status, w.state.Reason = "thinking", ""
	w.state.Provider, w.state.Cloud = provider.Name(), provider.Cloud()
	w.mu.Unlock()

	result := w.streamCall(ctx, provider, system, user)
	if ctx.Err() != nil {
		// Session end and daemon stop cancel the worker. That is not a provider failure and no part of the reply commits.
		return
	}
	now := w.deps.Now()
	outcome := HintRan
	status, reason := "idle", ""
	added, dropped := 0, 0
	switch {
	case result.timeout == 1:
		outcome, status, reason = HintHeld, "held", "model_busy"
	case result.timeout == 2:
		outcome, status, reason = HintFailed, "failed", "timeout"
	case result.err != nil:
		var held ErrHintHeld
		if errors.As(result.err, &held) {
			reason = held.Reason
			if reason == "" {
				reason = "provider"
			}
			outcome, status = HintHeld, hintHeldStatus(reason)
		} else {
			outcome, status, reason = HintFailed, "failed", hintFailureReason(result.err)
		}
	default:
		current := w.sameEvidence(snapshot)
		if current {
			// The commit passes the session's gate under the gate's lock, so a closer cannot interleave with it.
			var ok bool
			authorized := w.deps.Guard(func() {
				ok, added, dropped = w.commitReply(generation, snapshot, result.lines, result.skipped, since, now)
			})
			current = authorized && ok
		}
		if !current {
			// The input was not answered against the context now current, so it is retried rather than consumed.
			outcome = HintHeld
		}
	}
	w.finishCall(now, outcome, status, reason, since, snapshot.coveredEnd)
	w.log.Debug("meeting: hint call finished",
		slog.String("status", status), slog.String("reason", reason), slog.Int("hints", added),
		slog.Int("dropped", dropped), slog.Int64("duration_ms", now.Sub(start).Milliseconds()))
}
