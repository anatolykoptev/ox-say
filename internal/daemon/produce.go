package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/anatolykoptev/ox-say/internal/vproject"
	"github.com/anatolykoptev/ox-say/internal/vscript"
)

// Layout and bounds of the producer.
const (
	produceDir       = "produce"
	maxProduceChars  = 40000 // ~48 min at estCharsPerSec: within ~60 min of estimated audio
	estCharsPerSec   = 13.9
	bytesPerAudioSec = 96000 // 48 kHz s16 mono
	diskFactor       = 2.0
	maxTakesPerChunk = 3
	// maxListedProjects caps GET /v1/produce and produce_status without an id.
	maxListedProjects = 20
	stopBound         = 10 * time.Second // launchd ExitTimeOut is 20 s
	defaultPreset     = "youtube"
	// renderRTF is the measured warm real-time factor (parent Task 1 result).
	renderRTF = 0.58
	// tempSweepMinAge is how long a crash leftover must have been untouched
	// before a project start removes it: an ffmpeg orphaned by a SIGKILLed
	// daemon keeps modifying its output, so a file that is not fresh has no
	// live writer left to race (#154 amendment 4).
	tempSweepMinAge = 2 * time.Minute
)

// stepFactor is how much longer than the default a render at steps sampling
// steps is expected to take: max(1, steps/defaultTimesteps). ASSUMPTION: render
// time is linear in the steps. Only the default (renderRTF, renderBudgetRTF)
// was measured; 11-50 steps were not. Fewer steps never shorten a deadline or
// an ETA, so a low-step project keeps today's numbers.
func stepFactor(steps int) float64 {
	return math.Max(1, float64(steps)/float64(defaultTimesteps))
}

// powerPoll is how often a paused job re-checks the power source (tests lower it).
var powerPoll = 30 * time.Second

var (
	errCancelled       = errors.New("produce: cancelled")
	errProducerStopped = errors.New("the voiceover producer is not running")
	errNoProject       = errors.New("no such voiceover project")
	errNotRunning      = errors.New("this voiceover is not running, so there is nothing to cancel")
)

// cancellingError: the job was told to stop and has not yet (HTTP 409).
type cancellingError struct{ id string }

func (e *cancellingError) Error() string {
	return "this voiceover is still cancelling, try again in a moment"
}

// busyError: one job at a time (HTTP 409, with the running id).
type busyError struct{ id string }

func (e *busyError) Error() string {
	return fmt.Sprintf("another voiceover is being produced (%s): wait for it or cancel it", e.id)
}

// noSavedVoiceCode is the stable code of a produce request that can name no voice: the caller must save or
// design one first (HTTP 400). The app keys on it (StudioClient.refusal), never on the sentence.
const noSavedVoiceCode = "no_saved_voice"

// noSavedVoiceError is a requestError the app can name with its own sentence: it carries the code on the wire.
type noSavedVoiceError struct{ msg string }

func (e *noSavedVoiceError) Error() string { return e.msg }

// preset is a named set of defaults (D17; chunk sizes from F1-0).
type preset struct {
	opts  vscript.Options
	lufs  float64
	takes int
}

func presetOpts(chunkPause, paraPause float64) vscript.Options {
	return vscript.Options{TargetChars: 250, MaxChars: 400, MinChars: 80, MaxScriptChars: maxProduceChars, MaxSpokenChars: maxVoxChars,
		ChunkPause: chunkPause, ParagraphPause: paraPause}
}

// presets: owner defaults, two-way door (QF1, QF2, QF6).
var presets = map[string]preset{
	"youtube":           {presetOpts(0.30, 0.70), -16, 1},
	"reels":             {presetOpts(0.20, 0.45), -14, 2},
	"voice-under-music": {presetOpts(0.30, 0.70), -18, 1},
}

// produceInput is a create request.
type produceInput struct {
	Script, Title, Voice, Style, Preset, OutPath, CloneMode string
	Seed                                                    *int64
	Takes                                                   int
	Overwrite, AllowBattery                                 bool
	LoudnessLUFS                                            *float64 // nil = the preset's target
	Timesteps                                               int      // 0 = defaultTimesteps; the boundary refuses an explicit 0
}

// job is the running project.
type job struct {
	dir          string
	m            *vproject.Manifest // guarded by producer.mu
	regen        map[int]int        // chunk -> extra takes requested
	cancel       atomic.Bool
	allowBattery atomic.Bool
	// assembleOnly marks a pause-only delivery run: settled chunks are
	// re-assembled without entering runChunks (no renders, no checkpoint).
	// Set before launch; run reads it after the goroutine starts.
	assembleOnly bool
	// pendingLUFS is the target a loudness-only delivery asked for: it is
	// carried on the job, applied to the manifest's clone at assembly and
	// written to Settings.LUFS only once the new file is published, so a
	// failed re-assembly or a crash mid-run never leaves the manifest
	// describing a file that does not exist. prevStatus is what the project
	// read as before the run — the status a failed loudness-only run puts
	// back. Both are set before launch; run reads them after start.
	pendingLUFS *float64
	prevStatus  string

	// ctx ends when the producer shuts down or the job is cancelled; waits
	// (dictation, battery) end with it, renders do not: they run under the
	// producer's own context so a cancelled job keeps its in-flight take.
	ctx      context.Context
	stopWait context.CancelFunc

	// turn is the studio voice's memory turn while runChunks holds it (nil otherwise); the pauses give it back.
	turn *turnHold

	started  time.Time // when this run began
	elapsedS float64   // the elapsed time the export recorded (guarded by producer.mu)
}

// producer runs at most one job, through ports only.
type producer struct {
	ports producePorts
	root  string
	log   *slog.Logger
	mu    sync.Mutex
	cur   *job
	// removing is the id of the project remove is deleting: the lock is not
	// held across the delete, so launch and remove treat it as busy.
	removing string
	ctx      context.Context // shutdown context: renders run under it
	stop     context.CancelFunc
	wg       sync.WaitGroup
	once     sync.Once
}

func newProducer(ports producePorts) *producer {
	return &producer{ports: ports, root: filepath.Join(ports.Home(), produceDir), log: slog.Default()}
}

func (p *producer) start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx == nil {
		p.ctx, p.stop = context.WithCancel(context.Background())
	}
}

// shutdown cancels the running job (it ends interrupted) and waits up to
// stopBound; false when the bound was exceeded.
func (p *producer) shutdown() bool {
	ok := true
	p.once.Do(func() {
		p.mu.Lock()
		stop := p.stop
		p.mu.Unlock()
		if stop == nil {
			return
		}
		stop()
		done := make(chan struct{})
		go func() { p.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(stopBound):
			ok = false
			p.log.Warn("produce: a job was still stopping at shutdown")
		}
	})
	return ok
}

func (p *producer) ready() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx == nil || p.ctx.Err() != nil {
		return errProducerStopped
	}
	return nil
}

// active is the count of jobs a restart would interrupt: the producer
// runs at most one.
func (p *producer) active() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == nil && p.removing == "" { // a delete in flight must not be killed by a restart
		return 0
	}
	return 1
}

// launch makes j the running job, or answers busy. Crash leftovers are swept
// here, under the lock and behind the busy check, so the sweep never touches
// the directory of a running job (#154.6); fresh files are spared.
func (p *producer) launch(j *job) (vproject.Summary, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx == nil || p.ctx.Err() != nil { // shutdown began: wg.Add must not race wg.Wait
		return vproject.Summary{}, errProducerStopped
	}
	if p.cur != nil {
		return vproject.Summary{}, &busyError{p.cur.m.ID}
	}
	if p.removing != "" {
		return vproject.Summary{}, &busyError{p.removing}
	}
	if n := vproject.SweepStaleTemp(j.dir, tempSweepMinAge); n > 0 {
		p.log.Info("produce: removed crash leftovers", slog.String("job", j.m.ID), slog.Int("files", n))
	}
	p.cur = j
	j.started = time.Now()
	j.ctx, j.stopWait = context.WithCancel(p.ctx)
	j.m.Status, j.m.Error = vproject.StatusRunning, ""
	if j.pendingLUFS == nil {
		// Only a loudness-only delivery carries a pending change into its own
		// launch; at any other launch a value left by a crashed run is stale
		// and must not be reported a second time.
		j.m.PendingLUFS, j.m.PendingStatus = nil, ""
	}
	if err := j.m.Save(j.dir); err != nil {
		p.cur = nil
		j.stopWait() // the job never ran: release its context
		return vproject.Summary{}, err
	}
	p.wg.Add(1)
	go p.run(j)
	return j.m.Summary(), nil
}

// run is one pass over a project: settle every chunk, then assemble.
func (p *producer) run(j *job) {
	defer p.wg.Done()
	defer j.stopWait()
	p.ports.Background(true)
	var err error
	if j.assembleOnly && countSettled(j.m.Chunks) == len(j.m.Chunks) {
		err = p.assemble(j)
	} else {
		err = p.runChunks(j, j.started)
		if err == nil {
			err = p.assemble(j)
		}
	}
	p.ports.Background(false)
	status, msg := p.outcome(j, err)
	// Superseded takes go while the job still holds the producer: a resume of
	// the same project cannot start rendering into takes/ during the prune.
	n, perr := pruneTakes(j)
	p.mu.Lock()
	j.m.Status, j.m.Error = status, msg
	// A run that ends carries no pending change: the loudness was applied or
	// dropped, and the outcome says which.
	j.m.PendingLUFS, j.m.PendingStatus = nil, ""
	if j.elapsedS > 0 {
		j.m.Progress.ElapsedS = j.elapsedS
	} else {
		j.m.Progress.ElapsedS = round2(time.Since(j.started).Seconds())
	}
	j.m.Progress.ETAS = 0
	saveErr := j.m.Save(j.dir)
	review := 0
	for _, c := range j.m.Chunks {
		if c.Status == vproject.ChunkReview {
			review++
		}
	}
	renders, chunks := j.m.Progress.Renders, len(j.m.Chunks)
	p.cur = nil
	p.mu.Unlock()
	if saveErr != nil {
		p.log.Error("produce: cannot save the manifest", slog.String("job", j.m.ID), slog.Any("error", saveErr))
	}
	if perr != nil || n > 0 {
		p.log.Info("produce: pruned superseded takes", slog.Int("removed", n), slog.Any("error", perr))
	}
	p.log.Info("produce done", slog.String("job", j.m.ID), slog.String("status", status), slog.Int("chunks", chunks),
		slog.Int("renders", renders), slog.Int("review", review), slog.Float64("elapsed_s", time.Since(j.started).Seconds()))
}

func (p *producer) outcome(j *job, err error) (string, string) {
	switch {
	case err == nil && j.m.AnyReview():
		return vproject.StatusReview, ""
	case err == nil:
		return vproject.StatusDone, ""
	case errors.Is(err, errCancelled):
		return vproject.StatusCancelled, ""
	case errors.Is(err, errOutputsBroken):
		// The publish could not put the previous set back whole: the outputs
		// the manifest names may not all be the previous ones, so not even a
		// loudness-only run gets its old status back.
		return vproject.StatusFailed, p.public(err)
	case p.ctx.Err() != nil:
		if j.pendingLUFS != nil {
			// A loudness-only run cut before its publish: the project keeps
			// the status it had - its file and target are untouched - and
			// the error says the change did not apply.
			return j.prevStatus, loudnessDropped(*j.pendingLUFS)
		}
		return vproject.StatusInterrupted, ""
	default:
		p.log.Warn("produce failed", slog.String("job", j.m.ID), slog.Any("error", err))
		if j.pendingLUFS != nil {
			// A loudness-only re-assembly changed nothing yet: the project
			// keeps the status it had, and the error still says why.
			return j.prevStatus, p.public(err)
		}
		return vproject.StatusFailed, p.public(err)
	}
}

// loudnessDropped is the error a loudness-only run that was cut before its
// publish leaves on the project: the manifest never recorded the target, so
// the change did not apply. It names the target so the person knows what to
// ask for again.
func loudnessDropped(lufs float64) string {
	return fmt.Sprintf("the loudness change to %v LUFS did not apply: the daemon stopped before it could be recorded; set the loudness again to retry", lufs)
}

// loudnessMaybeDropped is the same for a daemon that was killed: the publish
// may have finished just before the stop, so it cannot say the change failed.
func loudnessMaybeDropped(lufs float64) string {
	return fmt.Sprintf("the loudness change to %v LUFS may not have applied: the daemon stopped while it was being made; check the file, or set the loudness again to be sure", lufs)
}

// setStatus records a transient status (waiting, paused, running).
func (p *producer) setStatus(j *job, s string) {
	p.mu.Lock()
	if j.m.Status != s {
		j.m.Status = s
		if err := j.m.Save(j.dir); err != nil {
			p.log.Warn("produce: cannot save the manifest", slog.Any("error", err))
		}
	}
	p.mu.Unlock()
}

// checkpoint runs between takes: cancel, shutdown, power, dictation.
func (p *producer) checkpoint(j *job) error {
	if j.cancel.Load() {
		return errCancelled
	}
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if err := p.waitPower(j); err != nil {
		return err
	}
	return p.quiet(j)(j.ctx)
}

// quiet waits for dictation to be quiet, showing the waiting status (D12).
// The wait ends at once when the job is cancelled (errCancelled) or the
// producer shuts down; the caller's ctx is not used for the wait, because a
// render in flight must not be cut by a cancel.
func (p *producer) quiet(j *job) func(context.Context) error {
	return func(context.Context) error {
		err := p.ports.Quiet(j.ctx, func() {
			j.turn.drop() // a dictation wait can last minutes: the memory turn goes back until it ends
			p.setStatus(j, vproject.StatusWaitingForDictation)
		})
		// Whatever ended the wait, the job is no longer waiting: a rendered take
		// is still heard and kept after a cancel, and must not show "waiting".
		p.setStatus(j, vproject.StatusRunning)
		if err != nil && j.cancel.Load() {
			return errCancelled
		}
		if err != nil {
			return err
		}
		return j.turn.take() // the next take needs the turn again
	}
}

// waitPower pauses on battery or in Low Power Mode unless allowed (D13).
func (p *producer) waitPower(j *job) error {
	for !j.allowBattery.Load() {
		onBattery, lowPower := p.ports.Power(p.ctx)
		if !onBattery && !lowPower {
			break
		}
		p.setStatus(j, vproject.StatusPausedOnBattery)
		j.turn.drop() // a battery pause can last hours: the memory turn goes back until it ends
		select {
		case <-j.ctx.Done():
			if j.cancel.Load() {
				return errCancelled
			}
			return p.ctx.Err()
		case <-time.After(powerPoll):
		}
		if j.cancel.Load() {
			return errCancelled
		}
	}
	p.setStatus(j, vproject.StatusRunning)
	// The turn is taken again by the quiet check that always follows (checkpoint): one place takes it back after
	// any pause.
	return nil
}

// runChunks refreshes the live inputs and settles every chunk in order.
func (p *producer) runChunks(j *job, start time.Time) error {
	specs, err := p.refresh(j)
	if err != nil {
		return err
	}
	tk := &taker{ports: p.ports, dir: filepath.Join(j.dir, vproject.TakesDir), quiet: p.quiet(j)}
	return p.holdTurn(j, func() error {
		for i := range specs {
			if err := p.checkpoint(j); err != nil {
				return err
			}
			if err := p.runChunk(j, tk, i, specs[i], start); err != nil {
				return err
			}
		}
		return nil
	})
}

// holdTurn runs fn holding the studio voice's turn among the large engines for the whole job, so a fast-voice request
// or a notes call between two takes neither evicts the engine (a ~14 s cold start per take) nor eats a take's render
// deadline waiting for it: it waits at the busy answer instead. The turn is released on every way out of fn,
// a panic included. Its wait is cut by a cancel like any wait of the job.
func (p *producer) holdTurn(j *job, fn func() error) error {
	h := &turnHold{p: p, j: j}
	if err := h.take(); err != nil {
		return err
	}
	j.turn = h
	defer func() {
		h.drop()
		j.turn = nil
	}()
	return fn()
}

// turnHold is the job's claim on the studio voice's turn. One claim at a time, one release per claim: a pause (battery,
// dictation) drops it, so a person who unplugs the laptop or dictates does not lock the fast voice out for hours, and
// the next take takes it again. All calls come from the job's own goroutine; a nil hold is a no-op.
type turnHold struct {
	p       *producer
	j       *job
	mu      sync.Mutex
	release func()
}

// take claims the turn when the job does not hold it, waiting on the job's context. A cancel during the wait is
// errCancelled, like every other wait of the job.
func (h *turnHold) take() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.release != nil {
		return nil
	}
	release, err := h.p.ports.Turn(h.j.ctx)
	if err != nil {
		if h.j.cancel.Load() {
			return errCancelled
		}
		return fmt.Errorf("the studio voice could not take its turn: %w", err)
	}
	h.release = release
	return nil
}

// drop gives the turn back if the job holds it.
func (h *turnHold) drop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.release != nil {
		h.release()
		h.release = nil
	}
}

// runChunk renders attempts until Takes passing takes exist (or 3
// automatic attempts), or exactly the requested extra takes on regenerate;
// then settles the pick.
func (p *producer) runChunk(j *job, tk *taker, i int, base takeSpec, start time.Time) error {
	p.mu.Lock()
	c := j.m.Chunks[i]
	want, extra := j.m.Settings.Takes, j.regen[i]
	first, passing := len(c.Takes), countPassing(c.Takes)
	done := extra == 0 && c.Status != vproject.ChunkPending && c.Pick != ""
	p.mu.Unlock()
	if done {
		return nil
	}
	last := maxTakeAttempts
	if extra > 0 {
		last = first + extra
	}
	for a := first; a < last && (extra > 0 || passing < want); a++ {
		if a > first {
			if err := p.checkpoint(j); err != nil {
				return err
			}
		}
		ref, rendered, err := tk.take(p.ctx, base.attempt(a), a)
		if err != nil {
			return err
		}
		if ref.Passed {
			passing++
		}
		if err := p.record(j, i, ref, rendered, start); err != nil {
			return err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	settle(&j.m.Chunks[i])
	delete(j.regen, i)
	j.m.Progress.ChunksDone = countSettled(j.m.Chunks)
	return j.m.Save(j.dir)
}

// record appends a take and updates progress and ETA. The seed in the
// manifest is the one the take carries (TakeRef.Seed), never base + attempt.
func (p *producer) record(j *job, i int, ref vproject.TakeRef, rendered bool, start time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := &j.m.Chunks[i]
	c.Takes = append(c.Takes, ref)
	if rendered {
		j.m.Progress.Renders++
	}
	j.m.Progress.ElapsedS = round2(time.Since(start).Seconds())
	j.m.Progress.ETAS = round2(eta(j.m, time.Since(start).Seconds()))
	p.log.Info("produce take", slog.String("job", j.m.ID), slog.Int("chunk", i), slog.Int("attempt", ref.Attempt),
		slog.Int64("seed", ref.Seed), slog.Int("chars", utf8.RuneCountInString(c.Text)), slog.Float64("audio_s", ref.DurationS),
		slog.Float64("wer", ref.WER), slog.Bool("passed", ref.Passed), slog.Bool("rendered", rendered))
	return j.m.Save(j.dir)
}

// settle picks: a still-listed user pick wins and, being the person's choice
// after listening, is ok even if it failed the checks (UserPick; a silent take
// is never accepted, the assembly needs audio); else the first passing take;
// else the take with the lowest WER among the audible ones (review); a take
// that is silent is picked only when every take is, so the chunk is flagged
// for a listen instead of failing the assembly (#154 amendment 3).
func settle(c *vproject.Chunk) {
	var pick *vproject.TakeRef
	for k := range c.Takes {
		if c.Takes[k].Key == c.Pick {
			pick = &c.Takes[k]
		}
	}
	if pick == nil {
		c.UserPick = false // the take the person chose is gone: back to the checks
		for k := range c.Takes {
			if c.Takes[k].Passed {
				pick = &c.Takes[k]
				break
			}
		}
	}
	if pick == nil {
		for k := range c.Takes {
			t := &c.Takes[k]
			if pick == nil || better(t, pick) {
				pick = t
			}
		}
	}
	if pick == nil {
		return
	}
	c.Pick, c.Reasons = pick.Key, pick.Reasons
	c.Status = vproject.ChunkOK
	if !pick.Passed && (!c.UserPick || isSilent(pick)) {
		c.Status = vproject.ChunkReview
	}
	if c.Status == vproject.ChunkOK {
		// An ok chunk shows no failure reasons: a user pick overrode them, and the take
		// keeps its own in the manifest (#165.2). A plausibility note is no failure and
		// stays (#143.6).
		c.Reasons = noteReasons(c.Reasons)
	}
}

// better reports whether take a is a better fallback than b: audible over
// silent, then fewer word errors.
func better(a, b *vproject.TakeRef) bool {
	as, bs := isSilent(a), isSilent(b)
	if as != bs {
		return bs
	}
	return a.WER < b.WER
}

func isSilent(t *vproject.TakeRef) bool {
	for _, r := range t.Reasons {
		if r == reasonSilent {
			return true
		}
	}
	return false
}

func countPassing(ts []vproject.TakeRef) int {
	n := 0
	for _, t := range ts {
		if t.Passed {
			n++
		}
	}
	return n
}

func countSettled(cs []vproject.Chunk) int {
	n := 0
	for _, c := range cs {
		if c.Status != vproject.ChunkPending {
			n++
		}
	}
	return n
}

// eta extrapolates the remaining spoken characters at the observed pace.
func eta(m *vproject.Manifest, elapsed float64) float64 {
	doneChars, left := 0, 0
	for _, c := range m.Chunks {
		if c.Status == vproject.ChunkPending {
			left += utf8.RuneCountInString(c.Spoken)
		} else {
			doneChars += utf8.RuneCountInString(c.Spoken)
		}
	}
	if doneChars == 0 {
		return float64(left) / estCharsPerSec * renderRTF * stepFactor(m.Settings.Steps)
	}
	return float64(left) * elapsed / float64(doneChars)
}

// pruneTakes removes take files no chunk lists any more, keeping the
// superseded keys a delivery change recorded so a revert stays a cache hit.
func pruneTakes(j *job) (int, error) {
	keep := map[string]bool{}
	for _, c := range j.m.Chunks {
		for _, t := range c.Takes {
			keep[t.Key] = true
		}
		for _, k := range c.Superseded {
			keep[k] = true
		}
	}
	dir := filepath.Join(j.dir, vproject.TakesDir)
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() { // Lstat: a symlinked takes/ is not ours to prune
		return 0, fmt.Errorf("produce: takes is not a directory of this project")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		key := e.Name()
		if ext := filepath.Ext(key); ext == ".wav" || ext == ".json" {
			key = key[:len(key)-len(ext)]
		}
		if !keep[key] && !e.IsDir() && os.Remove(filepath.Join(dir, e.Name())) == nil {
			n++
		}
	}
	return n, nil
}

// absPathRe finds absolute path tokens in an error text: a "/" that starts a token (after a space, quote, bracket,
// backtick, comma, colon, equals sign or the start), up to the next space, quote, bracket or separator, so a path
// closed by ")", "]", "," or ";" is found as well as one closed by a space.
var absPathRe = regexp.MustCompile("(^|[^\\w./~-])(/[^\\s\"'()<>\\[\\]{}`,;]+)")

// public is an error's text for a caller: no internal absolute path, ever
// (#154.5). Typed write/path errors become plain words naming only the file's
// base name; any other text has the daemon's own roots and any remaining
// absolute path removed. The detail belongs in the log, not in the answer.
func (p *producer) public(err error) string {
	return publicMessage(err, p.ports.Home(), p.ports.OutputRoot())
}

func publicMessage(err error, roots ...string) string {
	var we *vproject.WriteError
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return errDiskFull.Error()
	case errors.As(err, &we):
		return fmt.Sprintf("cannot write %s: %s", filepath.Base(we.Path), plainErrno(we.Err))
	case errors.As(err, &pe):
		return fmt.Sprintf("%s failed: %s", pe.Op, plainErrno(pe.Err))
	case errors.As(err, &le):
		return fmt.Sprintf("%s failed: %s", le.Op, plainErrno(le.Err))
	}
	msg := err.Error()
	for _, r := range roots {
		if r != "" && r != "/" {
			msg = regexp.MustCompile(regexp.QuoteMeta(r)+`[^\s"'()<>:]*`).ReplaceAllString(msg, "…")
		}
	}
	var re *requestError
	if errors.As(err, &re) {
		return msg // the caller's own words about the caller's own input: roots are already gone
	}
	return scrubPaths(msg)
}

// urlRe finds web addresses, whose "/…" parts are not paths of this machine.
var urlRe = regexp.MustCompile("https?://[^\\s\"'()<>\\[\\]{}`,;]+")

// scrubPaths drops the directory of every absolute path in msg. A web address is kept, without its query (a signed
// download link's is long and means nothing to the reader).
func scrubPaths(msg string) string {
	scrub := func(s string) string {
		return absPathRe.ReplaceAllStringFunc(s, func(m string) string {
			sub := absPathRe.FindStringSubmatch(m)
			return sub[1] + filepath.Base(sub[2])
		})
	}
	var out strings.Builder
	last := 0
	for _, at := range urlRe.FindAllStringIndex(msg, -1) {
		address, _, _ := strings.Cut(msg[at[0]:at[1]], "?")
		if strings.HasSuffix(msg[at[0]:at[1]], ":") && !strings.HasSuffix(address, ":") {
			address += ":"
		}
		out.WriteString(scrub(msg[last:at[0]]) + address)
		last = at[1]
	}
	return out.String() + scrub(msg[last:])
}

// plainErrno is the OS reason of err without any path in it.
func plainErrno(err error) string {
	var en syscall.Errno
	if errors.As(err, &en) {
		return strings.ToLower(en.Error())
	}
	return "an error"
}

// Limits the CLI shares with the daemon, so a text there cannot drift.
const (
	MaxTakesPerChunk  = maxTakesPerChunk
	MaxListedProjects = maxListedProjects
)

// noteReasons is rs without the failure reasons: only the "note: ..." ones remain (nil when none).
func noteReasons(rs []string) []string {
	var out []string
	for _, r := range rs {
		if strings.HasPrefix(r, noteReason) {
			out = append(out, r)
		}
	}
	return out
}
