package meeting

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type downChat struct{ calls int }

func (c *downChat) Complete(context.Context, Request) (string, error) {
	c.calls++
	return "", &EngineDownError{Err: errors.New("the server runs open")}
}

// A notes engine that is down is not retried per chunk: the run stops at the
// first such error and returns it, so the meeting records why (not "no
// notes"), and a long transcript does not reload the model once per chunk.
// Mutation: notes.go Compose, delete the EngineDownError early return ->
// RED (every chunk calls the model and ErrNoNotes hides the cause).
// Mutation: notes.go chunk, delete the EngineDownError early return -> RED
// (the second attempt calls the model again).
func TestComposeStopsAtTheFirstEngineDownError(t *testing.T) {
	chat := &downChat{}
	text := strings.Repeat("word ", ChunkChars/5*2)
	if n := len(Chunk(text, ChunkChars)); n < 2 {
		t.Fatalf("test transcript has %d chunk(s), want at least 2", n)
	}
	_, err := Composer{NoGlean: true, Chat: chat}.Compose(context.Background(), text, Labels{}, "en")
	var down *EngineDownError
	if !errors.As(err, &down) || errors.Is(err, ErrNoNotes) {
		t.Fatalf("err = %v, want the engine-down error itself", err)
	}
	if !strings.Contains(err.Error(), "runs open") {
		t.Fatalf("err = %q hides the cause", err)
	}
	if chat.calls != 1 {
		t.Fatalf("model calls = %d, want exactly 1", chat.calls)
	}
}

type scriptChat struct {
	errs  []error // one per call; nil entry = answer
	calls int
}

func (c *scriptChat) Complete(context.Context, Request) (string, error) {
	i := c.calls
	c.calls++
	if i < len(c.errs) && c.errs[i] != nil {
		return "", c.errs[i]
	}
	return `{"summary":"A planning call.","points":[{"text":"Ship Friday","status":"open","quote":""}],"action_items":[],"numbers":[]}`, nil
}

var startTimeout = &EngineDownError{Err: errors.New("engine did not become healthy"), Retryable: true}

// A start that timed out on health may succeed the second time: Compose
// allows exactly one more start per run, and the notes are written.
// Mutation: notes.go chunk, `!down.Retryable ||` made `true ||` -> RED (one
// call, no notes).
func TestComposeRestartsOnceAfterARetryableStartFailure(t *testing.T) {
	chat := &scriptChat{errs: []error{startTimeout}}
	n, err := Composer{NoGlean: true, Chat: chat}.Compose(context.Background(), "hello there", Labels{}, "en")
	if err != nil || n.Summary == "" {
		t.Fatalf("notes = %+v, err = %v, want the notes after one more start", n, err)
	}
	if chat.calls != 2 {
		t.Fatalf("model calls = %d, want 2", chat.calls)
	}
}

// Twice in a row stops the run with the cause, and the next chunk does not
// start the engine a third time.
// Mutation: notes.go Compose, disable the EngineDownError return -> RED (the
// second chunk calls the model: 3 calls).
func TestComposeStopsAfterTwoRetryableStartFailures(t *testing.T) {
	chat := &scriptChat{errs: []error{startTimeout, startTimeout, startTimeout}}
	text := strings.Repeat("word ", ChunkChars/5*2)
	_, err := Composer{NoGlean: true, Chat: chat}.Compose(context.Background(), text, Labels{}, "en")
	var down *EngineDownError
	if !errors.As(err, &down) || !strings.Contains(err.Error(), "healthy") {
		t.Fatalf("err = %v, want the engine-down error with its cause", err)
	}
	if chat.calls != 2 {
		t.Fatalf("model calls = %d, want 2", chat.calls)
	}
}

// The run's one extra start is spent on chunk 1; a retryable failure on
// chunk 2 then stops the run: 3 model calls, not a fresh retry per chunk.
// Mutation: notes.go chunk, delete `*restarts--` -> RED (the budget never runs
// out, chunk 2 restarts too and the run ends with err = nil).
func TestComposeSpendsItsOneExtraStartAcrossChunks(t *testing.T) {
	chat := &scriptChat{errs: []error{startTimeout, nil, startTimeout, nil}}
	text := strings.Repeat("word ", ChunkChars/5*2)
	_, err := Composer{NoGlean: true, Chat: chat}.Compose(context.Background(), text, Labels{}, "en")
	var down *EngineDownError
	if !errors.As(err, &down) {
		t.Fatalf("err = %v, want the engine-down error", err)
	}
	if chat.calls != 3 {
		t.Fatalf("model calls = %d, want 3 (chunk 1 twice, chunk 2 once)", chat.calls)
	}
}

// hangChat answers its first call, then every call waits out its own
// deadline and reports the engine still alive — the daemon's AnswerTimeout
// mark — so each later chunk splits to the depth limit: 7 calls, each
// burning a whole per-call deadline.
type hangChat struct{ calls int }

func (c *hangChat) Complete(ctx context.Context, _ Request) (string, error) {
	if c.calls++; c.calls == 1 {
		return `{"summary":"First part.","points":[],"action_items":[],"numbers":[]}`, nil
	}
	<-ctx.Done()
	return "", &AnswerTimeoutError{Err: ctx.Err()}
}

// The run's wall clock is bounded too: once it has spent three per-call
// deadlines per chunk, the chunks not yet started are marked skipped and
// the parts that landed merge — a pathological run does not pay every
// chunk's worst case.
// Mutation: notes.go Compose, summarise under ctx not runCtx -> RED (the
// run pays every chunk's worst case: ~50 calls, nothing skipped).
func TestComposeSpendsItsBudgetAndSkipsTheRest(t *testing.T) {
	chat := &hangChat{}
	text := strings.Repeat("word ", ChunkChars/5*8)
	if n := len(Chunk(text, ChunkChars)); n < 8 {
		t.Fatalf("test transcript has %d chunk(s), want at least 8", n)
	}
	n, err := Composer{NoGlean: true, Chat: chat, CallTimeout: 50 * time.Millisecond}.Compose(context.Background(), text, Labels{}, "en")
	if err != nil {
		t.Fatalf("err = %v, want the first chunk's notes to merge", err)
	}
	if n.Summary == "" {
		t.Fatal("the answered chunk's summary did not land")
	}
	// Which in-flight call the 1.2s budget lands in is timing, so the
	// assertions are a range: the tail must be skipped and the spend must
	// end early — an unbounded run pays 7 calls per wedged chunk (50 here).
	if len(n.SkippedChunks) < 3 || n.SkippedChunks[len(n.SkippedChunks)-1] != 7 {
		t.Fatalf("skipped = %v, want the tail chunks marked skipped once the budget ran out", n.SkippedChunks)
	}
	if chat.calls > 40 {
		t.Fatalf("model calls = %d, want the budget to have ended the spend", chat.calls)
	}
}
