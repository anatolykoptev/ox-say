package daemon

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/pcm"
	"github.com/anatolykoptev/ox-say/internal/voices"
)

// fakePorts implements producePorts for producer tests: it renders a tone
// of secs per request and "hears" the request's text (or an override per
// render index). Shared by F1-3, F1-4 and F1-5 tests.
type fakePorts struct {
	coldStart    time.Duration // ColdStartSlack: the engine start budget a render may need on top
	renderDelay  time.Duration // Render takes this long (or ctx ends)
	lang         string        // ConfiguredLanguage: OX_SAY_LANG as the speak route resolves it
	mu           sync.Mutex
	home         string
	secs         float64
	gapAt        map[int]float64 // render index -> insert a silent gap of this many seconds mid-take
	silentAt     map[int]bool    // render index -> the whole take is silence
	heard        map[int]string  // render index -> transcript override
	warning      string
	renders      []renderParams
	inFlight     int
	maxInFlight  int
	block        chan struct{} // non-nil: Render waits for it (or ctx)
	started      chan struct{} // non-nil: Render signals each start
	hears        int
	quietWait    time.Duration
	onBattery    bool
	bg           []bool
	voice        voiceFacts
	voiceErr     error
	defaultVoice string
	unavailable  string
	engineID     string
	normErr      error
	normCalls    int
	normTargets  []float64                           // the LUFS target each Normalize call carried
	normHook     func()                              // non-nil: Normalize calls it first
	normNoop     bool                                // Normalize reports success and writes nothing
	normOut      []byte                              // non-nil: Normalize writes these bytes instead of its input
	normLimited  bool                                // Normalize reports a hard-limited take
	outRoot      string                              // non-empty: OutputRoot answers it
	hang         chan struct{}                       // non-nil: Render ignores its context and waits for this
	events       []string                            // "quiet", "render", "hear" in call order
	quietFn      func(context.Context, func()) error // non-nil: replaces Quiet
	hearHook     func()                              // non-nil: Hear calls it first
	noPID        bool                                // Render never reaches an engine child: reports no pid
	recycles     []int                               // pids Recycle was asked to stop
	recycleFrom  []uint64                            // the send stamp each Recycle call carried
	turns        int                                 // Turn calls
	turnHeld     bool                                // a Turn is held now
	releases     int                                 // Turn releases
	heldAtRender []bool                              // turnHeld at each Render
	turnErr      error                               // non-nil: Turn fails
}

func (f *fakePorts) Turn(context.Context) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.turnErr != nil {
		return nil, f.turnErr
	}
	f.turns++
	f.turnHeld = true
	return func() { f.mu.Lock(); f.turnHeld = false; f.releases++; f.mu.Unlock() }, nil
}

func newFakePorts(t *testing.T) *fakePorts {
	return &fakePorts{home: t.TempDir(), secs: 2, gapAt: map[int]float64{}, silentAt: map[int]bool{}, heard: map[int]string{},
		voice: voiceFacts{Name: "nar", RefText: "Привет, как дела у вас сегодня.", SHA: "aa"}, defaultVoice: "nar", engineID: "eng1"}
}

func toneClip(secs, gap float64) pcm.Clip {
	half := make([]int16, int(secs/2*48000))
	for i := range half {
		half[i] = int16(8000 * math.Sin(2*math.Pi*300*float64(i)/48000))
	}
	s := append(append(append([]int16{}, half...), make([]int16, int(gap*48000))...), half...)
	return pcm.Clip{Rate: 48000, S: s}
}

func (f *fakePorts) Render(ctx context.Context, p renderParams) (*synthOut, error) {
	if u := engineUseOf(ctx); u != nil && !f.noPID {
		u.seq.Store(fakeEngineSeq)
		u.pid.Store(fakeEnginePID) // the child the request reached
	}
	f.mu.Lock()
	idx := len(f.renders)
	f.renders = append(f.renders, p)
	f.heldAtRender = append(f.heldAtRender, f.turnHeld)
	f.events = append(f.events, "render")
	hang := f.hang
	f.inFlight++
	f.maxInFlight = max(f.maxInFlight, f.inFlight)
	block, started, gap, silent := f.block, f.started, f.gapAt[idx], f.silentAt[idx]
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.inFlight--; f.mu.Unlock() }()
	if started != nil {
		started <- struct{}{}
	}
	if hang != nil {
		<-hang
	}
	if f.renderDelay > 0 {
		select {
		case <-time.After(f.renderDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if silent {
		return &synthOut{WAV: pcm.Silence(48000, f.secs).Encode(), Model: config.TTSModelVoxCPM2}, nil
	}
	return &synthOut{WAV: toneClip(f.secs, gap).Encode(), Model: config.TTSModelVoxCPM2, Warning: f.warning}, nil
}

func (f *fakePorts) Hear(_ context.Context, _ string) ([]voices.Word, error) {
	if f.hearHook != nil {
		f.hearHook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hears++
	f.events = append(f.events, "hear")
	idx := len(f.renders) - 1
	text := f.renders[idx].Text
	if o, ok := f.heard[idx]; ok {
		text = o
	}
	fs := strings.Fields(text)
	ws := make([]voices.Word, len(fs))
	for i, w := range fs {
		s := f.secs * float64(i) / float64(len(fs))
		ws[i] = voices.Word{W: w, S: s, E: s + f.secs/float64(len(fs))}
	}
	return ws, nil
}

func (f *fakePorts) Voice(string) (voiceFacts, error) { return f.voice, f.voiceErr }
func (f *fakePorts) DefaultVoice(string) string       { return f.defaultVoice }
func (f *fakePorts) ColdStartSlack() time.Duration    { return f.coldStart }
func (f *fakePorts) ConfiguredLanguage() string       { return f.lang }
func (f *fakePorts) Unavailable() string              { return f.unavailable }
func (f *fakePorts) EngineID() (string, error)        { return f.engineID, nil }
func (f *fakePorts) Normalize(_ context.Context, in, out string, lufs, _ float64) (bool, error) {
	f.mu.Lock()
	f.normCalls++
	f.normTargets = append(f.normTargets, lufs)
	err, hook, noop, dyn := f.normErr, f.normHook, f.normNoop, f.normLimited
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil || noop {
		return false, err
	}
	raw, rerr := os.ReadFile(in)
	if rerr != nil {
		return false, rerr
	}
	if f.normOut != nil {
		raw = f.normOut
	}
	return dyn, os.WriteFile(out, raw, 0o600)
}
func (f *fakePorts) Quiet(ctx context.Context, onWait func()) error {
	if f.quietFn != nil {
		return f.quietFn(ctx, onWait)
	}
	f.mu.Lock()
	f.events = append(f.events, "quiet")
	f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.quietWait > 0 {
		onWait()
		select {
		case <-time.After(f.quietWait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (f *fakePorts) Power(context.Context) (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.onBattery, false
}

// fakeEnginePID is the child every fakePorts render reports reaching.
const fakeEnginePID = 4242

// fakeEngineSeq is the send stamp every fakePorts render reports.
const fakeEngineSeq = 77

func (f *fakePorts) Recycle(_ context.Context, pid int, from uint64) {
	f.mu.Lock()
	f.recycles = append(f.recycles, pid)
	f.recycleFrom = append(f.recycleFrom, from)
	f.mu.Unlock()
}

func (f *fakePorts) recycledFrom() []uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint64(nil), f.recycleFrom...)
}

func (f *fakePorts) recycled() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.recycles...)
}

func (f *fakePorts) Background(on bool) { f.mu.Lock(); f.bg = append(f.bg, on); f.mu.Unlock() }
func (f *fakePorts) Home() string       { return f.home }
func (f *fakePorts) OutputRoot() string {
	if f.outRoot != "" {
		return f.outRoot
	}
	return filepath.Join(f.home, "Movies", "ox-say")
}

func noQuiet(context.Context) error { return nil }

// Every input that changes audio is in the key; one row per field.
// Mutation: tag Seed `json:"-"` in takeSpec -> RED.
func TestTakeKeyCoversInputs(t *testing.T) {
	t.Parallel()
	base := takeSpec{V: takeKeyVersion, Engine: "e", Voice: "nar", VoiceSHA: "aa", RefText: "r", Mode: cloneReference,
		Style: "calm", Text: "Текст.", Seed: 1, Cfg: 2, Steps: 10}
	muts := []func(*takeSpec){
		func(s *takeSpec) { s.V = 99 }, func(s *takeSpec) { s.Engine = "e2" }, func(s *takeSpec) { s.Voice = "x" },
		func(s *takeSpec) { s.VoiceSHA = "bb" }, func(s *takeSpec) { s.RefText = "x" }, func(s *takeSpec) { s.Mode = cloneUltimate },
		func(s *takeSpec) { s.Style = "x" }, func(s *takeSpec) { s.Text = "x" }, func(s *takeSpec) { s.Seed = 2 },
		func(s *takeSpec) { s.Cfg = 1.6 }, func(s *takeSpec) { s.Steps = 16 },
	}
	for i, m := range muts {
		s := base
		m(&s)
		if s.key() == base.key() {
			t.Errorf("mutation %d does not change the key", i)
		}
	}
	if s := base.attempt(1); s.basis() != base.basis() || s.key() == base.key() {
		t.Error("basis must ignore seed/cfg; key must not")
	}
}

// A chunk's takes stay valid only for the steps they were rendered with:
// two specs differing only in Steps have different bases (so a steps change
// resets the chunk), while seed and cfg stay outside the basis.
// Mutation: produce_take.go basis, `s.Seed, s.Cfg = 0, 0` -> `s.Seed, s.Cfg, s.Steps = 0, 0, 0` -> RED.
func TestTakeBasisCoversSteps(t *testing.T) {
	t.Parallel()
	a := takeSpec{V: takeKeyVersion, Engine: "e", Voice: "nar", VoiceSHA: "aa", Mode: cloneReference, Text: "Текст.", Seed: 1, Cfg: 2, Steps: 10}
	b := a
	b.Steps = 8
	if a.basis() == b.basis() {
		t.Error("specs that differ only in Steps share a basis: a steps change would keep takes rendered with the old steps")
	}
	c := a
	c.Seed, c.Cfg = 9, 1.6
	if a.basis() != c.basis() {
		t.Error("seed and cfg must stay outside the basis")
	}
}

// Gates: silence and WER fail; the plausibility warning is a recorded
// reason, not a failure (#143.6).
// Mutation: append the warning to fails in take -> the warning case fails -> RED.
// Mutation: drop the WER branch in gateTake -> the wrong-words case passes -> RED.
func TestTakeGates(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	tk := &taker{ports: f, dir: t.TempDir(), quiet: noQuiet}
	spec := takeSpec{V: takeKeyVersion, Engine: "e", Voice: "nar", Mode: cloneReference, Seed: 1, Cfg: 2, Steps: 10}
	text := "Сохраните это видео, чтобы не забыть."
	cases := []struct {
		name    string
		setup   func()
		passed  bool
		reasons int
	}{
		{"clean", func() {}, true, 0},
		{"warning only", func() { f.warning = "the take is 30.0 s, longer than its text plausibly needs" }, true, 1},
		{"inner silence", func() { f.warning = ""; f.gapAt[len(f.renders)] = 2.0 }, false, 1},
		{"wrong words", func() { f.heard[len(f.renders)] = "совсем другие слова здесь звучат" }, false, 1},
	}
	for i, c := range cases {
		c.setup()
		s := spec
		s.Text, s.Seed = text, int64(100+i)
		ref, rendered, err := tk.take(context.Background(), s, 0)
		if err != nil || !rendered {
			t.Fatalf("%s: %v rendered=%v", c.name, err, rendered)
		}
		if ref.Passed != c.passed || len(ref.Reasons) != c.reasons {
			t.Errorf("%s: %+v", c.name, ref)
		}
	}
}

// A take with a sidecar is neither rendered nor transcribed again (Q3);
// a wav without a sidecar (crash between) is transcribed, not rendered.
// Mutation: skip the sidecar read in take -> second call hears again -> RED.
func TestTakeIsCached(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	tk := &taker{ports: f, dir: t.TempDir(), quiet: noQuiet}
	s := takeSpec{V: takeKeyVersion, Engine: "e", Voice: "nar", Mode: cloneReference, Text: "Раз два три.", Seed: 7, Cfg: 2, Steps: 10}
	for i := 0; i < 2; i++ {
		if _, _, err := tk.take(context.Background(), s, 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.renders) != 1 || f.hears != 1 {
		t.Fatalf("renders %d hears %d, want 1/1", len(f.renders), f.hears)
	}
	if err := os.Remove(filepath.Join(tk.dir, s.key()+".json")); err != nil {
		t.Fatal(err)
	}
	if _, rendered, err := tk.take(context.Background(), s, 0); err != nil || rendered || f.hears != 2 {
		t.Fatalf("rendered=%v hears=%d err=%v", rendered, f.hears, err)
	}
}

// A non-voxcpm2 take (a degraded qwen render) is refused, never stored.
func TestTakeRefusesOtherModels(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	tk := &taker{ports: &qwenPorts{f}, dir: t.TempDir(), quiet: noQuiet}
	s := takeSpec{V: takeKeyVersion, Text: "Текст.", Seed: 1, Cfg: 2, Steps: 10}
	if _, _, err := tk.take(context.Background(), s, 0); err == nil {
		t.Fatal("a qwen take was accepted")
	}
	if entries, _ := os.ReadDir(tk.dir); len(entries) != 0 {
		t.Fatalf("files written: %v", entries)
	}
}

type qwenPorts struct{ *fakePorts }

func (q *qwenPorts) Render(ctx context.Context, p renderParams) (*synthOut, error) {
	out, err := q.fakePorts.Render(ctx, p)
	if err == nil {
		out.Model = config.TTSModelQwen
	}
	return out, err
}
