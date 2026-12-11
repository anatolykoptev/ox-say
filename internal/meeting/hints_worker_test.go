package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// hintClock is the worker's injectable clock: timers fire only when the test advances it, so trigger, retry and
// stream-timeout tests never wait for the contract's real durations.
type hintClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []hintClockTimer
}

type hintClockTimer struct {
	at time.Time
	ch chan time.Time
}

func newHintClock() *hintClock {
	return &hintClock{now: hintTestTime()}
}

func (c *hintClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *hintClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	at := c.now.Add(d)
	if !at.After(c.now) {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, hintClockTimer{at: at, ch: ch})
	return ch
}

func (c *hintClock) Advance(d time.Duration) {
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

func (c *hintClock) timerCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

func (c *hintClock) hasTimerWithin(d time.Duration) bool {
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

// hasTimerAt reports whether a timer is registered at exactly this absolute deadline. Unlike hasTimerWithin it is
// immune to a clock that moves between the worker's Now() sample and its After() registration: the deadline it
// finds is the one the worker committed to, wherever the clock now reads.
func (c *hintClock) hasTimerAt(at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, timer := range c.timers {
		if timer.at.Equal(at) {
			return true
		}
	}
	return false
}

type hintStreamFunc func(call int, ctx context.Context, system, user string, sent func(), onDelta func(string)) error

// hintProviderSpy counts concurrent Stream calls and delegates the reply to the test.
type hintProviderSpy struct {
	mu        sync.Mutex
	streams   int
	inFlight  int
	maxFlight int
	fn        hintStreamFunc
}

func (p *hintProviderSpy) Name() string { return "local" }
func (p *hintProviderSpy) Cloud() bool  { return false }

func (p *hintProviderSpy) Stream(ctx context.Context, system, user string, sent func(), onDelta func(string)) error {
	p.mu.Lock()
	p.streams++
	call := p.streams
	p.inFlight++
	if p.inFlight > p.maxFlight {
		p.maxFlight = p.inFlight
	}
	fn := p.fn
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
	}()
	return fn(call, ctx, system, user, sent, onDelta)
}

func (p *hintProviderSpy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.streams
}

func (p *hintProviderSpy) maxConcurrent() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxFlight
}

type hintWorkerRig struct {
	clock    *hintClock
	provider *hintProviderSpy
	worker   *HintWorker

	mu         sync.Mutex
	notes      string
	language   string
	captions   []LiveSegment
	offReason  string
	noProvider bool
	// hook runs (once, outside mu) the next time the worker reads the captions.
	hook func()
	// guard, when set, is the session gate the commit passes through.
	guard func(effect func()) bool

	cancel context.CancelFunc
	done   chan struct{}
}

func newHintWorkerRig(t *testing.T, notes string, fn hintStreamFunc) *hintWorkerRig {
	t.Helper()
	clock := newHintClock()
	provider := &hintProviderSpy{fn: fn}
	r := &hintWorkerRig{clock: clock, provider: provider, notes: notes, language: "en", done: make(chan struct{})}
	r.worker = NewHintWorker(HintWorkerDeps{
		Provider: func() (HintProvider, string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.noProvider {
				return nil, r.offReason
			}
			return provider, ""
		},
		Context: func() HintContext {
			r.mu.Lock()
			defer r.mu.Unlock()
			return HintContext{Notes: r.notes, Language: r.language}
		},
		Captions: func(afterSeq int) []LiveSegment {
			r.mu.Lock()
			hook := r.hook
			r.hook = nil
			r.mu.Unlock()
			if hook != nil {
				hook()
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			out := make([]LiveSegment, 0, len(r.captions))
			for _, seg := range r.captions {
				if seg.Seq > afterSeq {
					out = append(out, seg)
				}
			}
			return out
		},
		Guard: func(effect func()) bool {
			r.mu.Lock()
			guard := r.guard
			r.mu.Unlock()
			if guard == nil {
				effect()
				return true
			}
			return guard(effect)
		},
		Now:   clock.Now,
		After: clock.After,
	})
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() {
		r.worker.Run(ctx)
		close(r.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			t.Error("the hint worker did not stop")
		}
	})
	return r
}

func (r *hintWorkerRig) appendCaption(text string) LiveSegment {
	r.mu.Lock()
	seq := len(r.captions) + 1
	seg := LiveSegment{Seq: seq, Channel: LiveThem, Text: text, Start: float64(seq), End: float64(seq) + 0.5}
	r.captions = append(r.captions, seg)
	r.mu.Unlock()
	r.worker.OnCaption(seg)
	return seg
}

func (r *hintWorkerRig) setNotes(notes string) {
	r.mu.Lock()
	r.notes = notes
	r.mu.Unlock()
}

func (r *hintWorkerRig) fireQuestionTimer(t *testing.T) {
	t.Helper()
	waitFor(t, "the question debounce timer", func() bool { return r.clock.hasTimerWithin(hintQuestionWait + time.Millisecond) })
	r.clock.Advance(hintQuestionWait)
}

func immediateHintStream(reply string) hintStreamFunc {
	return func(_ int, _ context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		onDelta(reply)
		return nil
	}
}

func workerHints(t *testing.T, w *HintWorker, after int) ([]Hint, int) {
	t.Helper()
	items, next := w.Hints(after)
	if items == nil {
		t.Fatal("Hints returned a nil slice; the wire needs items: []")
	}
	return items, next
}

// Mutation: hints_worker.go, use no failure backoff or the 5 s held retry -> RED.
func TestHintWorkerFailureBacksOffSixtySeconds(t *testing.T) {
	r := newHintWorkerRig(t, "", func(call int, _ context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		if call == 1 {
			return errors.New("synthetic provider failure")
		}
		onDelta("[skip]\n")
		return nil
	})
	r.appendCaption("What is the synthetic backoff question?")
	r.fireQuestionTimer(t)
	waitFor(t, "the failure", func() bool {
		st := r.worker.State()
		return st.Status == "failed" && st.Reason == "provider"
	})
	// The clock only moves when this test advances it, and the failure backoff is armed from the frozen finish
	// time: the retry timer's absolute deadline is exactly t0+hintFailBackoff. Waiting for that exact deadline
	// proves the worker registered its timer against this clock reading; advancing before that would race the
	// worker's Now()/After() pair and could land the timer past the real deadline, parking it forever.
	t0 := r.clock.Now()
	waitFor(t, "the retry timer at the absolute backoff deadline", func() bool {
		return r.clock.hasTimerAt(t0.Add(hintFailBackoff))
	})
	r.clock.Advance(hintFailBackoff - time.Second)
	if got := r.provider.count(); got != 1 {
		t.Fatalf("calls before the failure backoff ends = %d, want 1", got)
	}
	r.clock.Advance(time.Second)
	waitFor(t, "the retry after sixty seconds", func() bool { return r.provider.count() == 2 })
}

// Mutation: hints_worker.go, drop the per-reply cap -> RED: the fourth hint enters the ring.
func TestHintWorkerKeepsAtMostThreeHintsPerReply(t *testing.T) {
	r := newHintWorkerRig(t, "", immediateHintStream(
		"{\"t\":\"ask\",\"text\":\"first synthetic ask\"}\n"+
			"{\"t\":\"ask\",\"text\":\"second synthetic ask\"}\n"+
			"{\"t\":\"ask\",\"text\":\"third synthetic ask\"}\n"+
			"{\"t\":\"ask\",\"text\":\"fourth synthetic ask\"}\n"))
	r.appendCaption("What is the synthetic cap question?")
	r.fireQuestionTimer(t)
	waitFor(t, "the reply", func() bool { return r.provider.count() == 1 && r.worker.State().Status == "idle" })
	items, _ := workerHints(t, r.worker, 0)
	if len(items) != 3 {
		t.Fatalf("reply produced %d hints, want at most 3", len(items))
	}
}

// Mutation: hints_worker.go, remove the in-flight guard around Stream -> RED: the six captions overlap calls.
func TestHintWorkerNeverRunsTwoCallsAtOnce(t *testing.T) {
	gates := []chan struct{}{make(chan struct{}), make(chan struct{})}
	started := make(chan int, 4)
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", func(call int, ctx context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		started <- call
		select {
		case <-gates[call-1]:
			onDelta("[skip]\n")
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	select {
	case call := <-started:
		if call != 1 {
			t.Fatalf("first call = %d, want 1", call)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first call did not start")
	}
	for range 5 {
		r.appendCaption("What is the next synthetic checkpoint?")
	}
	if got := r.provider.count(); got != 1 {
		t.Fatalf("calls while the first is blocked = %d, want 1", got)
	}
	close(gates[0])
	// Let the first reply close its watchdog before moving the fake clock across the question gap; otherwise the
	// advance itself can win the race with the stream shutdown and turn this re-arm test into a first-delta timeout.
	waitFor(t, "the first call to finish", func() bool { return r.worker.State().Status != "thinking" })
	r.clock.Advance(hintQuestionGap + time.Second)
	select {
	case call := <-started:
		if call != 2 {
			t.Fatalf("follow-up call = %d, want 2", call)
		}
	case <-time.After(5 * time.Second):
		r.worker.mu.Lock()
		tr := r.worker.trigger
		st := r.worker.state
		r.worker.mu.Unlock()
		t.Fatalf("the captions during the first call did not re-arm exactly one follow-up: state %+v trigger %+v streams %d", st, tr, r.provider.count())
	}
	if got := r.provider.maxConcurrent(); got != 1 {
		t.Fatalf("max concurrent calls = %d, want 1", got)
	}
	close(gates[1])
	waitFor(t, "the follow-up to finish", func() bool { return r.worker.State().Status != "thinking" })
	if got := r.provider.count(); got != 2 {
		t.Fatalf("calls = %d, want exactly the first call and one follow-up", got)
	}
}

// Mutation: hints_worker.go, remove the generation compare before the append -> RED.
func TestHintWorkerDropsAReplyFromBeforeAnInvalidate(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", func(_ int, ctx context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		started <- struct{}{}
		select {
		case <-gate:
			onDelta("{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n")
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	<-started
	waitFor(t, "the call to be thinking", func() bool { return r.worker.State().Status == "thinking" })
	r.worker.Invalidate()
	close(gate)
	waitFor(t, "the invalidated reply to finish", func() bool { return r.worker.State().Status != "thinking" })
	items, _ := workerHints(t, r.worker, 0)
	if len(items) != 0 {
		t.Fatalf("the invalidated reply entered the feed: %+v", items)
	}
}

// New captions append new evidence but do not move the ids of the evidence already sent: they must not invalidate
// the in-flight reply. Mutation: compare the whole Version, including the last caption seq, -> RED.
func TestHintWorkerKeepsAReplyWhenOnlyNewCaptionsArrive(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", func(_ int, _ context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		started <- struct{}{}
		<-gate
		onDelta("{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n")
		return nil
	})
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	<-started
	r.appendCaption("And one synthetic detail followed afterward.")
	close(gate)
	waitFor(t, "the reply to land", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 1
	})
}

// Mutation: hints_worker.go, remove the snapshot/notes comparison -> RED: the reply grounded in the old notes lands.
func TestHintWorkerDropsAReplyWhenNotesChangedMidCall(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", func(_ int, _ context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		started <- struct{}{}
		<-gate
		onDelta("{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n")
		return nil
	})
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	<-started
	r.setNotes("A different synthetic note replaced the old one.")
	close(gate)
	waitFor(t, "the edited-notes reply to finish", func() bool { return r.worker.State().Status != "thinking" })
	items, _ := workerHints(t, r.worker, 0)
	if len(items) != 0 {
		t.Fatalf("the reply grounded in replaced notes entered the feed: %+v", items)
	}
}

// Mutation: hints_worker.go, skip GroundHint -> RED: the invented N9 reaches the feed.
func TestHintWorkerNeverFeedsAnUngroundedHint(t *testing.T) {
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", immediateHintStream(
		"{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n"+
			"{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N9\"}\n"))
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	waitFor(t, "one grounded hint", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 1
	})
	items, _ := workerHints(t, r.worker, 0)
	if items[0].Text != "The synthetic budget is 150 units." || items[0].ID != "N1" {
		t.Fatalf("hint = %+v, want the whole N1 unit", items[0])
	}
	if got := r.worker.State().Dropped; got != 1 {
		t.Fatalf("dropped = %d, want the invented evidence id counted once", got)
	}
}

// A skip is a successful empty answer, not a failure: the next question is not pushed behind the 60 s failure backoff.
// Mutation: hints_worker.go, treat skip as HintFailed -> RED (the follow-up waits a minute).
func TestHintWorkerSkipIsNotAFailure(t *testing.T) {
	r := newHintWorkerRig(t, "", immediateHintStream("[skip]\n"))
	r.appendCaption("What is the first synthetic question?")
	r.fireQuestionTimer(t)
	waitFor(t, "the skip call", func() bool { return r.provider.count() == 1 && r.worker.State().Status == "idle" })
	if got := r.worker.State().Calls; got != 1 {
		t.Fatalf("calls = %d, want the skip counted as one model call", got)
	}
	items, _ := workerHints(t, r.worker, 0)
	if len(items) != 0 {
		t.Fatalf("skip produced hints: %+v", items)
	}
	r.appendCaption("What is the second synthetic question?")
	r.clock.Advance(hintQuestionGap + time.Second)
	waitFor(t, "the follow-up inside the question gap, not after a failure backoff", func() bool { return r.provider.count() == 2 })
}

// Admission and a cold load happen before sent: hintFirstDelta and hintCallMax must not run yet.
// Mutation: hints_worker.go, start the call timer at Stream entry -> RED (the fake clock cancels before sent).
func TestHintWorkerColdModelLoadIsNotCutByCallTimers(t *testing.T) {
	allow := make(chan struct{})
	started := make(chan struct{}, 1)
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", func(_ int, ctx context.Context, _, _ string, sent func(), onDelta func(string)) error {
		started <- struct{}{}
		<-allow
		if err := ctx.Err(); err != nil {
			return err
		}
		sent()
		onDelta("{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n")
		return nil
	})
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	<-started
	r.clock.Advance(3 * hintCallMax)
	close(allow)
	waitFor(t, "the late-sent hint", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 1
	})
}

// Mutation: hints_worker.go, drop the first-delta watchdog -> RED: the silent stream is never cancelled.
func TestHintWorkerFirstDeltaTimeoutHolds(t *testing.T) {
	r := newHintWorkerRig(t, "", func(_ int, ctx context.Context, _, _ string, sent func(), _ func(string)) error {
		sent()
		<-ctx.Done()
		return ctx.Err()
	})
	r.appendCaption("What is the synthetic timeout question?")
	r.fireQuestionTimer(t)
	waitFor(t, "the stream sent state", func() bool { return r.worker.State().Status == "thinking" })
	waitFor(t, "the first-delta and total timers", func() bool { return r.clock.timerCount() >= 2 })
	r.clock.Advance(hintFirstDelta)
	waitFor(t, "held/model_busy", func() bool {
		st := r.worker.State()
		return st.Status == "held" && st.Reason == "model_busy"
	})
}

// Mutation: hints_worker.go, remove the whole-call watchdog -> RED: the endless stream is never cancelled.
func TestHintWorkerTotalTimeoutFails(t *testing.T) {
	cancelled := make(chan struct{}, 1)
	r := newHintWorkerRig(t, "", func(_ int, ctx context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		onDelta("{\"t\":\"ask\",")
		<-ctx.Done()
		cancelled <- struct{}{}
		return ctx.Err()
	})
	r.appendCaption("What is the synthetic endless-stream question?")
	r.fireQuestionTimer(t)
	waitFor(t, "the endless stream to start", func() bool { return r.worker.State().Status == "thinking" })
	r.clock.Advance(hintCallMaxDuration)
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("the whole-call timeout did not cancel the stream")
	}
	waitFor(t, "failed/timeout", func() bool {
		st := r.worker.State()
		return st.Status == "failed" && st.Reason == "timeout"
	})
}

// The ring cap is a hard memory bound: the fifty-first distinct hint evicts the oldest, cursor order intact.
// Mutation: hints_worker.go, remove the ring eviction -> RED (51 items remain).
func TestHintWorkerRingKeepsOnlyFifty(t *testing.T) {
	r := newHintWorkerRig(t, "", func(call int, _ context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		onDelta("{\"t\":\"ask\",\"text\":\"What is synthetic checkpoint " + strings.Repeat("x", call) + "?\"}\n")
		return nil
	})
	for i := 1; i <= hintRing+1; i++ {
		r.appendCaption("What is the synthetic ring question?")
		r.clock.Advance(hintQuestionWait)
		waitFor(t, "ring reply", func() bool { return r.provider.count() == i })
		waitFor(t, "ring reply to finish", func() bool { return r.worker.State().Status != "thinking" })
		r.clock.Advance(hintQuestionGap)
	}
	items, _ := workerHints(t, r.worker, 0)
	if len(items) != hintRing || items[0].Seq != 2 || items[len(items)-1].Seq != hintRing+1 {
		t.Fatalf("ring after 51 replies has len %d first/last %v", len(items), func() [2]int {
			if len(items) == 0 {
				return [2]int{}
			}
			return [2]int{items[0].Seq, items[len(items)-1].Seq}
		}())
	}
}

// Mutation: hints_worker.go, remove ring dedup -> RED: the repeated answer and ask are appended again.
func TestHintWorkerRingDedupsRepeatedHints(t *testing.T) {
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", func(call int, _ context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		if call == 1 {
			onDelta("{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n{\"t\":\"ask\",\"text\":\"What should we clarify?\"}\n")
		} else {
			onDelta("{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n{\"t\":\"note\",\"src\":\"notes\",\"id\":\"N1\"}\n{\"t\":\"ask\",\"text\":\"What should we clarify?\"}\n")
		}
		return nil
	})
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	waitFor(t, "the first two hints", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 2
	})
	r.appendCaption("What is the synthetic budget again?")
	r.clock.Advance(hintQuestionGap + time.Second)
	waitFor(t, "the second reply", func() bool { return r.provider.count() == 2 })
	waitFor(t, "only the distinct note to be added", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 3
	})
	items, _ := workerHints(t, r.worker, 0)
	counts := map[string]int{}
	for _, item := range items {
		counts[item.Kind]++
	}
	if counts["answer"] != 1 || counts["note"] != 1 || counts["ask"] != 1 {
		t.Fatalf("ring kinds = %v, want one answer, one note and one ask", counts)
	}
}

func TestHintWorkerAssignsSeqAtTAndCursor(t *testing.T) {
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", immediateHintStream(
		"{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n{\"t\":\"ask\",\"text\":\"What should we clarify?\"}\n"))
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	waitFor(t, "two hints", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 2
	})
	items, next := workerHints(t, r.worker, 0)
	if next != 2 || items[0].Seq != 1 || items[1].Seq != 2 {
		t.Fatalf("seq/next = %+v next %d, want seqs 1,2 and next 2", items, next)
	}
	if items[0].At != 1 || items[0].T != 1.5 {
		t.Fatalf("at/t = %d/%v, want the triggering caption's end 1/1.5", items[0].At, items[0].T)
	}
	raw, err := json.Marshal(items[0])
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"seq", "kind", "text", "src", "id", "label", "label_text", "at", "t"} {
		if _, ok := wire[key]; !ok {
			t.Fatalf("hint wire %s lacks %q", raw, key)
		}
	}
	rawAsk, err := json.Marshal(items[1])
	if err != nil {
		t.Fatal(err)
	}
	var askWire map[string]any
	if err := json.Unmarshal(rawAsk, &askWire); err != nil {
		t.Fatal(err)
	}
	if len(askWire) != 5 {
		t.Fatalf("ask wire %s, want exactly seq/kind/text/at/t", rawAsk)
	}
	for _, key := range []string{"src", "id", "label", "label_text"} {
		if _, ok := askWire[key]; ok {
			t.Fatalf("ask wire %s carries evidence-only %q", rawAsk, key)
		}
	}
	rest, next := workerHints(t, r.worker, 1)
	if next != 2 || len(rest) != 1 || rest[0].Seq != 2 {
		t.Fatalf("Hints(1) = %+v next %d, want only seq 2 and next 2", rest, next)
	}
	none, next := workerHints(t, r.worker, 2)
	if next != 2 || len(none) != 0 {
		t.Fatalf("Hints(2) = %+v next %d, want an empty page at the same cursor", none, next)
	}
}

// last_ms is the latency of the triggering input, not the age of the session: once a call consumes its input the next
// hint measures from the next caption. Mutation: hints_worker.go, never zero inputSince on success -> the second value is RED.
func TestHintWorkerLastMSStartsAgainAfterAConsumedCall(t *testing.T) {
	gates := []chan struct{}{make(chan struct{}), make(chan struct{})}
	r := newHintWorkerRig(t, "The first synthetic note.\nThe second synthetic note.", func(call int, ctx context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		select {
		case <-gates[call-1]:
		case <-ctx.Done():
			return ctx.Err()
		}
		if call == 1 {
			onDelta("{\"memory\":\"first\"}\n{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n")
		} else {
			onDelta("{\"memory\":\"second\"}\n{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N2\"}\n")
		}
		return nil
	})
	r.appendCaption("What is the first synthetic note?")
	r.fireQuestionTimer(t)
	waitFor(t, "the first latency call", func() bool { return r.provider.count() == 1 })
	r.clock.Advance(1700 * time.Millisecond)
	close(gates[0])
	waitFor(t, "the first latency hint", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 1
	})
	if got := r.worker.State().LastMS; got != 2000 {
		t.Fatalf("last_ms after the first hint = %d, want 2000", got)
	}

	r.appendCaption("What is the second synthetic note?")
	r.clock.Advance(hintQuestionWait) // fire the coalescing timer, which then waits out the six-second question gap
	r.clock.Advance(4 * time.Second)
	waitFor(t, "the second latency call", func() bool { return r.provider.count() == 2 })
	r.clock.Advance(900 * time.Millisecond)
	close(gates[1])
	waitFor(t, "the second latency hint", func() bool {
		items, _ := r.worker.Hints(0)
		return len(items) == 2
	})
	if got := r.worker.State().LastMS; got != 5200 {
		t.Fatalf("last_ms after the second hint = %d, want 5200 from its own caption", got)
	}
}

// Mutation: live.go decode, remove the OnCaption call after Append -> RED.
func TestHintWorkerGetsCaptionFromLiveAppend(t *testing.T) {
	dir := t.TempDir()
	writeChannel(t, dir, ThemPCM, (&pcmBuilder{}).quiet(1).speech(2).quiet(1))
	got := make(chan LiveSegment, 1)
	var recordingMu sync.Mutex
	recording := true
	ctx, cancel := context.WithCancel(context.Background())
	w, err := NewLiveWorker(LiveDeps{
		Dir:       dir,
		Recording: func() bool { recordingMu.Lock(); defer recordingMu.Unlock(); return recording },
		Hold:      func() string { return "" },
		Decode: func(context.Context, []byte) (string, error) {
			return "a synthetic live caption", nil
		},
		Tick: 2 * time.Millisecond,
		OnCaption: func(seg LiveSegment) {
			select {
			case got <- seg:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	select {
	case seg := <-got:
		if seg.Seq != 1 || seg.Text != "a synthetic live caption" || seg.Channel != LiveThem {
			t.Fatalf("OnCaption segment = %+v", seg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the live append did not reach OnCaption")
	}
	cancel()
	<-done
}

// A reply line that outgrows hintLineMax ends the call as failed (the gate's error), commits nothing of that reply
// and starts the failure backoff; the provider's stream is cancelled rather than read to the end. Mutation:
// hints_worker.go streamCall, ignore the error HintGate.Feed returns -> RED: the earlier complete line enters the feed
// and the status is idle.
func TestHintWorkerAnOverlongReplyLineFailsTheCall(t *testing.T) {
	valid := "{\"t\":\"ask\",\"text\":\"What is the synthetic overlong question?\"}\n"
	cancelled := make(chan struct{}, 1)
	r := newHintWorkerRig(t, "", func(_ int, ctx context.Context, _, _ string, sent func(), onDelta func(string)) error {
		sent()
		onDelta(valid)
		onDelta(strings.Repeat("x", hintLineMax+1))
		<-ctx.Done()
		cancelled <- struct{}{}
		return ctx.Err()
	})
	r.appendCaption("What is the synthetic overlong question?")
	r.fireQuestionTimer(t)
	waitFor(t, "the failed call", func() bool {
		st := r.worker.State()
		return st.Status == "failed" && st.Reason == "provider"
	})
	select {
	case <-cancelled:
	default:
		t.Fatal("the stream was not cancelled after the overlong line")
	}
	if items, _ := workerHints(t, r.worker, 0); len(items) != 0 {
		t.Fatalf("a failed reply committed %d hints", len(items))
	}
}

// One caption-sequence boundary serves both the trigger and the prompt: a question appended after the call started
// (between the trigger being consumed and the captions being read) stays pending for the next call instead of also
// entering this prompt. Mutation: hints_worker.go runOne, read the captions without hintCaptionsUpTo -> RED: the
// first prompt shows the second question.
func TestHintWorkerLaterCaptionsStayPendingForTheNextCall(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	r := newHintWorkerRig(t, "", func(_ int, _ context.Context, _, user string, sent func(), onDelta func(string)) error {
		mu.Lock()
		prompts = append(prompts, user)
		mu.Unlock()
		sent()
		onDelta("[skip]\n")
		return nil
	})
	r.mu.Lock()
	r.hook = func() { r.appendCaption("What is the second marker question?") }
	r.mu.Unlock()
	r.appendCaption("What is the first marker question?")
	r.fireQuestionTimer(t)
	waitFor(t, "the first call", func() bool { return r.provider.count() == 1 && r.worker.State().Status == "idle" })
	mu.Lock()
	first := prompts[0]
	mu.Unlock()
	if strings.Contains(first, "second marker") || !strings.Contains(first, "first marker") {
		t.Fatalf("the first prompt must hold only the captions at its boundary:\n%s", first)
	}
	waitFor(t, "the follow-up timer", func() bool { return r.clock.hasTimerWithin(hintQuestionGap + time.Second) })
	r.clock.Advance(hintQuestionGap)
	waitFor(t, "the second prompt to be published", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(prompts) >= 2
	})
	mu.Lock()
	second := prompts[1]
	mu.Unlock()
	if !strings.Contains(second, "second marker") {
		t.Fatalf("the pending question never reached the next prompt:\n%s", second)
	}
}

// The commit of a reply passes the session's gate: a refused effect never runs, so the ring stays empty, and the
// input is retried rather than consumed. Mutation: hints_worker.go runOne, call commitReply directly instead of
// through deps.Guard -> RED: the hint is in the ring.
func TestHintWorkerCommitPassesTheGuard(t *testing.T) {
	var refused atomic.Int32
	r := newHintWorkerRig(t, "The synthetic budget is 150 units.", immediateHintStream("{\"t\":\"answer\",\"src\":\"notes\",\"id\":\"N1\"}\n"))
	r.mu.Lock()
	r.guard = func(func()) bool { refused.Add(1); return false }
	r.mu.Unlock()
	r.appendCaption("What is the synthetic budget?")
	r.fireQuestionTimer(t)
	waitFor(t, "the guard to be asked", func() bool { return refused.Load() == 1 })
	waitFor(t, "the call to end", func() bool { return r.worker.State().Status != "thinking" })
	if items, _ := workerHints(t, r.worker, 0); len(items) != 0 {
		t.Fatalf("a reply refused by the guard entered the feed: %+v", items)
	}
}
