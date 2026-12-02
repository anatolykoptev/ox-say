package meeting

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// memErr is what HTTPChat returns for an oMLX memory refusal (see chat_memory_test.go for the wire shapes).
func memErr(code int, prefill bool) error {
	return &MemoryPressureError{Status: &StatusError{Code: code, Detail: "memory guard"}, Prefill: prefill}
}

// pressureText is one chunk of about 3 000 characters: long enough to be halved, short enough to stay one chunk.
func pressureText() string {
	return strings.Repeat("[0:01] Me: "+strings.Repeat("word ", 30)+"\n", 20)
}

// sleeps records the waits a Composer asks for without taking them, and what the Chat had been asked by then.
type sleeps struct {
	d    []time.Duration
	reqs []int
	f    *fakeChat
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.d = append(s.d, d)
	s.reqs = append(s.reqs, len(s.f.reqs))
	return nil
}

func (s *sleeps) total() (sum time.Duration) {
	for _, d := range s.d {
		sum += d
	}
	return sum
}

// 507: the chunk waits, then the same request is asked again and lands.
// Mutation: internal/meeting/notes.go summarise, delete the ErrMemoryPressure branch -> RED (the chunk is lost on
// the first refusal, as before).
func TestComposeWaitsOutMemoryPressureThenSucceeds(t *testing.T) {
	f := &fakeChat{errs: []error{memErr(507, false)}, replies: []string{"", replyJSON(t, ChunkNotes{Summary: "got it"})}}
	s := &sleeps{f: f}
	n, err := Composer{NoGlean: true, Chat: f, Sleep: s.sleep}.Compose(context.Background(), pressureText(), Labels{}, "en")
	if err != nil {
		t.Fatalf("Compose = %v", err)
	}
	if n.Summary != "got it" || len(n.SkippedChunks) != 0 {
		t.Fatalf("notes = %+v, want the retried chunk's notes and nothing skipped", n)
	}
	if len(s.d) != 1 || s.d[0] != 15*time.Second {
		t.Fatalf("waits = %v, want one 15s wait", s.d)
	}
	if s.reqs[0] != 1 {
		t.Fatalf("the wait came after %d requests, want 1: no immediate second try before waiting", s.reqs[0])
	}
	if len(f.reqs) != 2 || f.reqs[0].User != f.reqs[1].User {
		t.Fatalf("requests = %d, want the same request asked twice", len(f.reqs))
	}
}

// 400 with the prefill-guard wording: after the wait the chunk is halved, so a smaller prompt can fit.
// Mutation: internal/meeting/notes.go outwaitMemory, drop the `mp.Prefill` split branch -> RED (the whole chunk is
// asked again).
func TestComposeSplitsAChunkTheMemoryGuardRejected(t *testing.T) {
	text := pressureText()
	f := &fakeChat{errs: []error{memErr(400, true)}, replies: []string{"", replyJSON(t, ChunkNotes{Summary: "a"}), replyJSON(t, ChunkNotes{Summary: "b"})}}
	s := &sleeps{f: f}
	restarts := 1
	parts, lost, err := Composer{NoGlean: true, Chat: f, Sleep: s.sleep}.summarise(context.Background(), Labels{}, "en", 0, 1, text, &restarts, 0)
	if err != nil || lost || len(parts) != 2 {
		t.Fatalf("summarise = %d parts, lost %v, err %v; want the two halves' notes", len(parts), lost, err)
	}
	if len(f.reqs) != 3 {
		t.Fatalf("requests = %d, want the rejected whole and then two halves", len(f.reqs))
	}
	for _, r := range f.reqs[1:] {
		if len(r.User) >= len(f.reqs[0].User)*3/4 {
			t.Fatalf("a retried piece is %d bytes against the whole's %d: not halved", len(r.User), len(f.reqs[0].User))
		}
	}
	if len(s.d) != 1 || s.d[0] != 15*time.Second {
		t.Fatalf("waits = %v, want the 15s wait before the split", s.d)
	}
}

// A 507 is not a size problem the prompt can fix: it waits and asks the same chunk, never halves it.
func TestComposeDoesNotSplitOnA507(t *testing.T) {
	f := &fakeChat{errs: []error{memErr(507, false)}, replies: []string{"", replyJSON(t, ChunkNotes{Summary: "whole"})}}
	restarts := 1
	parts, _, err := Composer{NoGlean: true, Chat: f, Sleep: (&sleeps{f: f}).sleep}.summarise(context.Background(), Labels{}, "en", 0, 1, pressureText(), &restarts, 0)
	if err != nil || len(parts) != 1 || len(f.reqs) != 2 {
		t.Fatalf("summarise = %d parts, %d requests, err %v; want one part from the whole chunk asked twice", len(parts), len(f.reqs), err)
	}
}

// Today's behaviour, untouched: a 400 that is not the memory guard is retried once at once and the chunk is lost,
// with no wait and no split.
// Mutation: internal/meeting/chat.go, classify every 400 as memory pressure -> RED (a wait appears).
func TestComposeLeavesAnOrdinary400Alone(t *testing.T) {
	plain := &StatusError{Code: 400, Detail: "exceed_context_size_error the request exceeds the available context size"}
	f := &fakeChat{errs: []error{plain, plain}}
	s := &sleeps{f: f}
	restarts := 1
	parts, lost, err := Composer{NoGlean: true, Chat: f, Sleep: s.sleep}.summarise(context.Background(), Labels{}, "en", 0, 1, pressureText(), &restarts, 0)
	if err != nil || len(parts) != 0 || !lost {
		t.Fatalf("summarise = %d parts, lost %v, err %v; want the piece lost", len(parts), lost, err)
	}
	if len(f.reqs) != 2 || len(s.d) != 0 {
		t.Fatalf("requests = %d, waits = %v; want the one inline retry and no wait", len(f.reqs), s.d)
	}
}

// The wait is bounded: 15 s, 30 s, 60 s, 60 s ... up to 5 minutes in all, then the chunk is lost as before and
// the log names the class.
// Mutation: internal/meeting/memorypressure.go next, drop the `b.waited >= memoryWaitCap` stop -> RED (it waits forever).
func TestComposeGivesUpAfterTheCapAndLosesTheChunk(t *testing.T) {
	errs := make([]error, 40)
	for i := range errs {
		errs[i] = memErr(507, false)
	}
	f := &fakeChat{errs: errs}
	s := &sleeps{f: f}
	var logs bytes.Buffer
	c := Composer{NoGlean: true, Chat: f, Sleep: s.sleep, Log: slog.New(slog.NewJSONHandler(&logs, nil))}
	restarts := 1
	parts, lost, err := c.summarise(context.Background(), Labels{}, "en", 0, 1, pressureText(), &restarts, 0)
	if err != nil || len(parts) != 0 || !lost {
		t.Fatalf("summarise = %d parts, lost %v, err %v; want the piece lost", len(parts), lost, err)
	}
	if got := s.total(); got != 5*time.Minute {
		t.Fatalf("waited %v in all (%v), want exactly the 5 minute cap", got, s.d)
	}
	if len(s.d) != 7 || len(f.reqs) != 8 {
		t.Fatalf("%d waits and %d requests, want 7 and 8: the chunk must stop asking once the cap is spent", len(s.d), len(f.reqs))
	}
	want := []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second, 60 * time.Second}
	for i, w := range want {
		if s.d[i] != w {
			t.Fatalf("waits = %v, want them to start %v", s.d, want)
		}
	}
	if !strings.Contains(logs.String(), `"error_class":"memory_pressure"`) {
		t.Fatalf("the log must name the failure class memory_pressure: %s", logs.String())
	}
}

// The cap covers a chunk and its halves together, not each half afresh: driven through Compose, which hands the
// chunk its budget.
// Mutation: internal/meeting/notes.go Compose, drop `chunkC.mem = &memBudget{}` -> RED (each half waits 5 minutes).
func TestComposeCapIsSharedByTheHalves(t *testing.T) {
	errs := make([]error, 200)
	for i := range errs {
		errs[i] = memErr(400, true)
	}
	f := &fakeChat{errs: errs}
	s := &sleeps{f: f}
	_, err := Composer{NoGlean: true, Chat: f, Sleep: s.sleep}.Compose(context.Background(), pressureText(), Labels{}, "en")
	if !errors.Is(err, ErrNoNotes) {
		t.Fatalf("Compose = %v, want ErrNoNotes once every piece is lost", err)
	}
	if got := s.total(); got != 5*time.Minute {
		t.Fatalf("waited %v (%v), want exactly the 5 minute cap across the chunk and its halves", got, s.d)
	}
}

// A cancelled run stops the wait at once: the backoff is not a sleep the context cannot cut.
// Mutation: internal/meeting/notes.go memoryPause, replace the ctx-aware sleep with time.Sleep -> RED (the run
// holds for the whole 15 s).
func TestComposeBackoffObeysCancel(t *testing.T) {
	f := &fakeChat{errs: []error{memErr(507, false)}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := Composer{NoGlean: true, Chat: f}.Compose(ctx, pressureText(), Labels{}, "en")
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		n := len(f.reqs)
		f.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Compose = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled run still sits in the memory backoff")
	}
}

// While a chunk waits for memory the hook says so, and says it is over when the wait ends: the daemon turns
// that into the /status reason.
// Mutation: internal/meeting/notes.go memoryPause, delete the OnMemoryWait calls -> RED.
func TestComposeReportsTheMemoryWait(t *testing.T) {
	f := &fakeChat{errs: []error{memErr(507, false)}, replies: []string{"", replyJSON(t, ChunkNotes{Summary: "s"})}}
	var during []bool
	waiting := false
	c := Composer{NoGlean: true, Chat: f, OnMemoryWait: func(w bool) { waiting = w }}
	c.Sleep = func(context.Context, time.Duration) error {
		during = append(during, waiting)
		return nil
	}
	if _, err := c.Compose(context.Background(), pressureText(), Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	if len(during) != 1 || !during[0] {
		t.Fatalf("waiting during the sleep = %v, want [true]", during)
	}
	if waiting {
		t.Fatal("the hook was not told the wait ended")
	}
}

// The Runner hands the daemon's hook and its own Sleep to the Composer.
// Mutation: internal/meeting/runner.go compose, drop OnMemoryWait from the Composer literal -> RED.
func TestRunnerComposeWiresTheMemoryWait(t *testing.T) {
	f := &fakeChat{errs: []error{memErr(507, false)}, replies: []string{"", replyJSON(t, ChunkNotes{Summary: "s"})}}
	var events []bool
	slept := 0
	r := &Runner{Deps: Deps{
		Chat:            f,
		NotesMemoryWait: func(w bool) { events = append(events, w) },
		Sleep:           func(context.Context, time.Duration) error { slept++; return nil },
	}}
	if _, err := r.compose(context.Background(), nil, pressureText(), Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	if slept != 1 || len(events) != 2 || !events[0] || events[1] {
		t.Fatalf("slept %d times, events %v; want one wait announced and ended", slept, events)
	}
}

// errClass names the new failures (#675 F1 folded in).
// Mutation: internal/meeting/stagelog.go errClass, delete either case -> RED.
func TestErrClassNamesMemoryPressureAndUnenforcedSchema(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{memErr(507, false), "memory_pressure"},
		{memErr(400, true), "memory_pressure"},
		{errors.Join(errors.New("ctx"), memErr(507, false)), "memory_pressure"},
		{ErrUnenforcedSchema, "unenforced_schema"},
		{&StatusError{Code: 400}, "http_400"},
	} {
		if got := errClass(tc.err); got != tc.want {
			t.Errorf("errClass(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
