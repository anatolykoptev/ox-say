package daemon

// The notes engine's start-time GPU fit and the OOM retry it feeds.
//
// On Apple Silicon the notes model shares the Metal wired budget with the
// rest of the machine — the resident STT, the window server, the browser in
// the call. llama.cpp (the pinned ox-llm) already carries a per-tensor
// fitter, on by default: with -ngl left unset it measures the real weights,
// the KV cache at the requested type and the recurrent state of the hybrid
// layers, and offloads as many layers as leave --fit-target MiB free. What
// it cannot see is the other processes' share: on Metal its "free" figure is
// the wired limit minus its OWN allocations. This file supplies exactly that
// missing figure — the system-wide IOAccelerator "Alloc system memory" read
// right before the spawn (our previous child is gone by then, so it does not
// count us) — as the fitter's target, plus a headroom for the call.
//
// So the spawn's argv is: no -ngl, an explicit -c (the fitter changes only
// the layer count, never the context), --fit on --fit-target <others' use +
// headroom>. There is no layer arithmetic of our own: an estimate of ours
// was the thing an OOM proved wrong, and the retry reused it.
//
// One coarse check stays, for an automatic choice only and only when the 4B
// file is installed: when the resolved model's WEIGHTS alone exceed the
// budget left after the others and the headroom, the spawn runs the 4B
// instead (never a download during a meeting). A saved or env choice is
// never swapped.
//
// A start that fails with an out-of-memory line in its log (the others
// allocated between the read and the load, or the budget was wrong) raises
// the floor: first the same model with --fit-target 2 GiB higher, then — an
// automatic choice with the 4B installed — the 4B; any other choice fails
// with an honest reason. The floor holds for notesFloorTTL and ends with the
// next meeting's notes job, so one browser spike does not pin the 4B until
// the daemon restarts. It applies even when the budget probe is unknown.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

const (
	// The values /status reports in notes.fit.
	fitFull      = "full"        // the plan is a full-offload fit
	fitPartial   = "partial"     // the weights exceed the room left: llama.cpp keeps part of the model on the CPU
	fitFitted    = "fitted"      // an OOM raised the fit target
	fitFallback  = "fallback_4b" // the automatic choice was swapped for the installed 4B
	fitUnchecked = "unchecked"   // the budget probe is unknown; llama.cpp fitted with its default margin

	// notesFitHeadroomMiB stays free on top of what the others hold: the
	// owner requires room for the browser in the call.
	notesFitHeadroomMiB = 1536
	// notesFitDefaultTargetMiB is llama.cpp's own --fit-target default, used
	// when the others' share is unknown.
	notesFitDefaultTargetMiB = 1024
	// notesFitOOMStepMiB is how much an OOM'd start raises the target.
	notesFitOOMStepMiB = 2048
	// notesFloorTTL is how long an OOM floor holds without a new OOM.
	notesFloorTTL = 10 * time.Minute
	// notesOOMScanTail bounds the child-log bytes the OOM scan reads.
	notesOOMScanTail = 256 << 10
)

// notesGPUWired reports the Metal wired limit and the bytes already
// allocated system-wide, in bytes; src is how the notes engine in use reads
// Metal's total (ox-llm --list-devices, or the MLX pack's Python on an MLX
// install, which has no ox-llm). On Darwin the limit is iogpu.wired_limit_mb
// when set, else that total (read in the background, retried at a spawn while
// it is unknown); the used figure is the IOAccelerator "Alloc system memory"
// from ioreg (notesfit_probe.go). It reports (0,0) elsewhere — and tests
// replace it. A zero limit means unknown: llama.cpp then fits with its
// default margin and /status says "unchecked".
var notesGPUWired = defaultNotesGPUWired

// notesGPUWarmup starts the background Metal-total read at daemon start (a
// no-op off Darwin); tests replace it so the fake ox-llm is not exec'd.
var notesGPUWarmup = notesGPUWarm

// notesPlan is one spawn's decision: which model file the argv names, the
// -c it starts with and the --fit-target MiB (0: no fitter, the config's
// default -ngl). ctx is what the argv gets (possibly room-reduced from want);
// want is the context the current settings ask for, recorded so a changed
// ask marks the resident child stale. fit and why feed /status and the log.
type notesPlan struct {
	model  string
	ctx    int
	want   int
	fitMiB int
	fit    string
	why    string
	// res and engine are the resolution the plan was made for and the backend decided for it, set by finishPlan: the
	// spawn's other hooks (argv, binary, environment, readiness) read them from the plan instead of classifying again.
	res    config.NotesResolution
	engine string
}

// notesSpawn is what the last spawn was planned for: the resolution's model
// path, the model the argv named and the context ask of the moment (want —
// not the possibly room-reduced ctx the argv got). The stale check compares
// the CURRENT resolution and ask with it — never a fresh plan, which would
// count the resident child's own GPU allocation as somebody else's.
type notesSpawn struct {
	set     bool
	resPath string
	model   string
	want    int
	// res is the resolution at the spawn and engine the backend decided for it, once: the record the stale-child
	// check compares with the current resolution (an MLX argv carries no -m to parse), and the backend of the child
	// that is up — never classified again from the filesystem.
	res    config.NotesResolution
	engine string
}

// matches reports whether the child spawned for sp still serves the resolution now: the same model path, catalog id
// and engine. The context ask is the caller's to compare (it is a setting, not a resolution).
func (sp notesSpawn) matches(res config.NotesResolution) bool {
	return sp.resPath == res.Path && sp.res.ID == res.ID && sp.engine == config.NotesEngineOf(res)
}

// notesFit is the daemon's record of the fit decisions: the OOM floor, the
// last spawn and the label /status reports for it.
type notesFit struct {
	mu sync.Mutex
	// esc is the OOM floor: 1 — the target raised, 2 — the compact model.
	// escPath keys it to the resolution it was proved against and escAt
	// stamps the last OOM; a different resolution, the TTL or the next
	// meeting's notes job ends it.
	esc     int
	escPath string
	escAt   time.Time
	spawn   notesSpawn
	fit     string
	why     string
	// offload is what the last spawn's own log said it put on the GPU; nil until that child has reported (a
	// finishPlan clears it, so an older child's count never describes the next one).
	offload *notesOffload
	// ctxMax caches each model file's own context_length from its GGUF, so
	// /status and a spawn plan re-read nothing. Keyed by the file's path,
	// size and mtime: a file replaced at the same path is a new entry, and a
	// path that cannot be stat'ed is never cached (a model installed later
	// must not inherit a 0 read while it was missing).
	ctxMax map[ggufStamp]int64
	// now is the clock; tests inject it.
	now func() time.Time
}

func (f *notesFit) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

// notesWeightBytes is the resolution's weight bytes: the catalog pin, or the
// custom file's own size. 0 when unknown.
func notesWeightBytes(res config.NotesResolution) int64 {
	if res.Entry != nil {
		return res.Entry.TotalBytes()
	}
	if n, ok := fileSize(res.Path); ok {
		return n
	}
	return 0
}

// notesSpawnPlan decides the next spawn: the resolution picks the backend and
// the backend plans. Called inside the supervisor's Args func, so it re-reads
// the resolution at every start.
func (d *Daemon) notesSpawnPlan() notesPlan {
	res := d.notesResolve()
	return notesBackendFor(res).Plan(d, res)
}

// llamaSpawnPlan decides the llama.cpp argv the next spawn gets, re-reading
// the budget at every start and recording the decision /status reports — every
// return path goes through finishPlan, so the label never outlives its spawn.
func (d *Daemon) llamaSpawnPlan(res config.NotesResolution) notesPlan {
	p := notesPlan{model: res.Path}
	if p.model == "" {
		p.model = d.Cfg.NotesModel
	}
	p.want = d.notesCtxWantFor(pickModelPath(res, d.Cfg))
	p.ctx = p.want
	if !d.Cfg.UnifiedMemory() || !res.Installed {
		return d.finishPlan(llamaBackend{}, res, p) // CPU decode decides nothing; a missing model fails as before
	}
	esc := d.fitEscalation(res)
	limit, used := notesGPUWired(llamaBackend{}.MetalSource(d.Cfg))
	known := limit > 0
	target := notesFitTargetMiB(limit, used)
	if esc > 0 {
		target += notesFitOOMStepMiB
	}
	p.fitMiB = target
	switch {
	case !known:
		p.fit = fitUnchecked
		p.why = fmt.Sprintf("the GPU budget could not be read; llama.cpp fits the model with --fit-target %d MiB", target)
	case esc > 0:
		p.fit = fitFitted
		p.why = fmt.Sprintf("an earlier start ran out of memory; llama.cpp fits the model with --fit-target raised to %d MiB", target)
	default:
		p.fit = fitFull
		p.why = fmt.Sprintf("llama.cpp fits the model with --fit-target %d MiB: the rest of the system's GPU memory plus %d MiB of headroom", target, notesFitHeadroomMiB)
	}
	d.planCompactFallback(res, &p, esc, limit, used, known)
	room := notesRoomBytes(limit, used)
	if known && p.fit == fitFull {
		// partial is promised the same room makeNotesRoom works for: the
		// weights plus the 1 GiB of KV/buffer slack.
		if notesWeightBytes(res)+notesRoomSlack > room {
			p.fit = fitPartial
			p.why = fmt.Sprintf("the model's weights (%s) plus 1 GiB of cache exceed the %s of GPU memory left after the rest of the system (%s) and the call's headroom; llama.cpp keeps part of the model on the CPU, so notes are slower",
				notesGiB(notesWeightBytes(res)), notesGiB(max(room, 0)), notesGiB(int64(used)))
		}
	}
	// The endpoint's larger context is chosen against the same room: when
	// its KV would not fit beside the weights, step down by whole 4096
	// blocks to the largest that does — never below the notes context.
	p.ctx = d.notesCtxFitted(p, room, known)
	return d.finishPlan(llamaBackend{}, res, p)
}

// planCompactFallback swaps an automatic choice onto the installed compact
// model when the resolved one's weights cannot fit (or its starts ran out of
// memory twice). The model that loads is the compact one, so the context ask
// is bounded by ITS own ceiling, not the resolved model's.
func (d *Daemon) planCompactFallback(res config.NotesResolution, p *notesPlan, esc int, limit, used uint64, known bool) {
	if res.Source != config.NotesSourceAutomatic {
		return
	}
	swap, why := esc >= 2, "an earlier start of the resolved model ran out of memory twice"
	if !swap && known {
		free := notesRoomBytes(limit, used)
		if w := notesWeightBytes(res); w > 0 && w > free {
			swap = true
			why = fmt.Sprintf("the resolved model's weights (%s) exceed the %s of GPU memory left after the rest of the system and the call's headroom",
				notesGiB(w), notesGiB(max(free, 0)))
		}
	}
	if !swap {
		return
	}
	if path, ok := d.compactInstalled(res); ok {
		p.model, p.fit = path, fitFallback
		p.why = why + "; the compact model is installed and writes this meeting's notes"
		p.want = d.notesCtxWantFor(path)
		p.ctx = p.want
	}
}

// llmCtxStep is the granularity the endpoint context is reduced in: the KV
// cache's allocation granularity in llama.cpp.
const llmCtxStep = 4096

// notesCtxWant is the context the settings currently ask for of the resolved
// model; see notesCtxWantFor.
func (d *Daemon) notesCtxWant(res config.NotesResolution) int {
	return d.notesCtxWantFor(pickModelPath(res, d.Cfg))
}

// notesCtxWantFor is the context the settings currently ask for of the model
// file at path: the notes context while the endpoint is off, llm_endpoint_ctx
// (default 131072, never below the notes context) while on — bounded above by
// that file's own context length, floored back to the notes context when a
// short model cannot even hold that.
func (d *Daemon) notesCtxWantFor(path string) int {
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		return meeting.NotesContextTokens() // a model directory is served by MLX, which takes no context argument
	}
	want := meeting.NotesContextTokens()
	if d.llmEndpointOn() && d.Meet != nil && d.Meet.Store != nil {
		want = d.Meet.Store.Settings().LLMEndpointCtxTokens()
	}
	if maxCtx := d.notesCtxMax(path); maxCtx > 0 && int64(want) > maxCtx {
		want = int(maxCtx / llmCtxStep * llmCtxStep)
	}
	return max(want, meeting.NotesContextTokens())
}

// pickModelPath is the model file a resolution resolves to (the config's
// default when the resolution carries none).
func pickModelPath(res config.NotesResolution, cfg *config.Config) string {
	if res.Path != "" {
		return res.Path
	}
	return cfg.NotesModel
}

// notesCtxEffective is the context the notes child actually runs with — the
// resident child's own -c when one is up, else the ask the next spawn would
// get — for /status and the Settings pane.
func (d *Daemon) notesCtxEffective() int {
	if d.LLMSup != nil {
		if c := notesFlagValue(d.LLMSup.SpawnArgs(), "-c"); c != "" {
			if n, err := strconv.Atoi(c); err == nil && n > 0 {
				return n
			}
		}
	}
	return d.notesCtxWant(d.notesResolve())
}

// notesCtxFitted reduces want to the largest multiple of 4096 whose KV at
// q8_0 fits the room beside the weights and the buffer slack — the same
// budget the fit labels are computed against. When the probe or the model's
// own KV layout is unknown the ask is kept: llama.cpp's fitter and the OOM
// ladder decide, as they always did.
func (d *Daemon) notesCtxFitted(p notesPlan, room int64, known bool) int {
	floor := meeting.NotesContextTokens()
	if !known || p.want <= floor {
		return p.want
	}
	kvToken := d.notesKVPerToken(p.model)
	if kvToken <= 0 {
		return p.want
	}
	return fitCtx(p.want, floor, kvToken, notesFileBytes(p.model), room)
}

// fitCtx is the largest multiple of llmCtxStep not above want whose KV
// (kvToken bytes per token) fits what is left of room after the weights and
// notesRoomSlack, never below floor. Closed-form and overflow-safe: the
// budget is one saturating subtraction and the token count one division — no
// product of a token count and a per-token size is ever formed.
func fitCtx(want, floor int, kvToken, weights, room int64) int {
	if kvToken <= 0 || weights < 0 || weights > math.MaxInt64-notesRoomSlack {
		return floor
	}
	need := weights + notesRoomSlack
	if room < math.MinInt64+need { // room - need would wrap
		return floor
	}
	avail := room - need
	if avail < 0 {
		return floor
	}
	fits := min(avail/kvToken, int64(want))
	return max(int(fits/llmCtxStep*llmCtxStep), floor)
}

// notesKVPerToken estimates the q8_0 KV bytes per token of the GGUF at path
// from its own metadata: the per-layer K+V element count times q8_0's 34
// bytes per 32 elements. 0 when the file's metadata cannot say — an estimate
// is never guessed.
func (d *Daemon) notesKVPerToken(path string) int64 {
	m, err := ggufReadMeta(path)
	if err != nil {
		return 0
	}
	return m.kvPerToken()
}

// ggufStamp identifies one version of a model file: where it is and what it
// was when read.
type ggufStamp struct {
	path  string
	size  int64
	mtime int64
}

// notesCtxMax is the model file's own context_length from its GGUF, cached per
// path+size+mtime so /status and spawn plans re-read nothing. 0 = unknown: a
// missing file, one that is not a GGUF, or one that says nothing; only a file
// that was actually read is cached.
func (d *Daemon) notesCtxMax(path string) int64 {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return 0
	}
	key := ggufStamp{path: path, size: st.Size(), mtime: st.ModTime().UnixNano()}
	d.fit.mu.Lock()
	v, ok := d.fit.ctxMax[key]
	d.fit.mu.Unlock()
	if ok {
		return v
	}
	v = 0
	if m, err := ggufReadMeta(path); err == nil {
		v = m.Nums["context_length"]
	}
	d.fit.mu.Lock()
	if d.fit.ctxMax == nil {
		d.fit.ctxMax = map[ggufStamp]int64{}
	}
	for k := range d.fit.ctxMax {
		if k.path == path && k != key {
			delete(d.fit.ctxMax, k) // the replaced version is dead weight
		}
	}
	d.fit.ctxMax[key] = v
	d.fit.mu.Unlock()
	return v
}

// notesFileBytes is a model file's own size (0 when unreadable): the weight
// bytes of the file the argv will name — possibly the fallback's, not the
// resolution's catalog pin.
func notesFileBytes(path string) int64 {
	n, _ := fileSize(path)
	return n
}

// notesFitTargetMiB is the figure llama.cpp's fitter aims for: what the rest
// of the system has allocated plus the headroom left for it to grow into.
// While the probe has no answer llama.cpp's own default stands.
func notesFitTargetMiB(limit, used uint64) int {
	if limit == 0 {
		return notesFitDefaultTargetMiB
	}
	return int(used>>20) + notesFitHeadroomMiB
}

// notesRoomBytes is the GPU memory left for the notes model: the wired limit minus what the rest of the system
// holds minus the call's headroom. Negative when the others already take more.
func notesRoomBytes(limit, used uint64) int64 {
	return int64(limit) - int64(used) - int64(notesFitHeadroomMiB)<<20
}

// notesTrialPlan is the plan the custom-model trial's spawn gets: the user's
// file is the model and is never swapped, but the fit is decided the way a
// real spawn decides it — llama.cpp's fitter with the rest of the system's
// allocation plus the headroom as its target on shared memory, no target
// elsewhere. A trial that skipped the fitter would pass a file the real
// spawn then cannot load (#542).
func (d *Daemon) notesTrialPlan(path string) notesPlan {
	p := notesPlan{model: path}
	if !d.Cfg.UnifiedMemory() {
		return p
	}
	p.fitMiB = notesFitTargetMiB(notesGPUWired(llamaBackend{}.MetalSource(d.Cfg)))
	return p
}

// notesRoomSlack is how much room beyond the weights makeNotesRoom wants before it leaves the voices alone: the
// KV cache and the compute buffers.
const notesRoomSlack = 1 << 30

// makeNotesRoom runs before a meeting's notes engine is spawned. In shared mode (no arbiter turn) the idle voices
// stay resident, and on a small Mac they leave the model less room than its weights; llama.cpp then keeps layers on
// the CPU and the notes run at a fraction of the speed (gate, 24 GB tier: 28 tok/s against 70). When the probe is
// known and the room is under weights + notesRoomSlack, the fast and the studio voice are stopped if they are idle.
// A voice that is rendering is never stopped (the spawn goes ahead and the fitter copes); a stopped voice starts
// again on its next request, as after its own idle stop. The spawn that follows plans from a fresh probe.
func (d *Daemon) makeNotesRoom(ctx context.Context) {
	if d.LLMSup == nil || !d.Cfg.UnifiedMemory() || d.mem.managed(d.LLMSup) {
		return // the arbiter makes the room by its own turn change
	}
	if _, live := d.LLMSup.LiveURL(); live {
		return // already spawned: later chunks of the same job
	}
	res := d.notesResolve()
	w := notesBackendFor(res).Weights(res)
	if !res.Installed || w <= 0 {
		return
	}
	src := notesBackendFor(res).MetalSource(d.Cfg)
	limit, used := notesGPUWired(src)
	if limit == 0 {
		return
	}
	before := notesRoomBytes(limit, used)
	if before >= w+notesRoomSlack {
		return
	}
	var stopped []string
	for _, v := range []*engine.Supervisor{d.Sup, d.VoxSup} {
		if v == nil || !v.Idle() {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := d.mem.stopEngine(sctx, v)
		cancel()
		if err != nil {
			d.log.Warn("notes: could not stop an idle voice to make room", slog.String("engine", v.Name()), slog.Any("error", err))
			continue
		}
		stopped = append(stopped, v.Name())
	}
	if len(stopped) == 0 {
		return
	}
	limitAfter, usedAfter := notesGPUWired(src)
	d.log.Info("notes: stopped idle voices to make room for the notes model",
		slog.Any("stopped", stopped), slog.String("weights", notesGiB(w)),
		slog.String("room_before", notesGiB(max(before, 0))), slog.String("room_after", notesGiB(max(notesRoomBytes(limitAfter, usedAfter), 0))))
}

// finishPlan records the spawn and the /status label of plan p, and says out loud when the spawn runs a substitute
// engine: no engine change is silent.
func (d *Daemon) finishPlan(b notesBackend, res config.NotesResolution, p notesPlan) notesPlan {
	p.res, p.engine = res, b.Name()
	d.fit.mu.Lock()
	d.fit.spawn = notesSpawn{set: true, resPath: res.Path, model: p.model, want: p.want, res: res, engine: p.engine}
	d.fit.offload = nil
	d.fit.mu.Unlock()
	if res.Fallback == config.NotesFallbackLegacyEngine {
		d.notesEngineFallbacks.Add(1)
		d.log.Warn("notes_engine_fallback",
			slog.String("fallback", res.Fallback), slog.String("cause", res.FallbackCause),
			slog.String("model", res.ID), slog.String("engine", p.engine))
	}
	return d.recordPlan(p)
}

// notesSpawnRecord is the last spawn's record.
func (d *Daemon) notesSpawnRecord() notesSpawn {
	d.fit.mu.Lock()
	defer d.fit.mu.Unlock()
	return d.fit.spawn
}

// fitDescribes reports whether the recorded fit label and offload belong to the given engine: they are llama.cpp's,
// and a label an earlier llama.cpp start left behind must not describe an MLX one.
func (d *Daemon) fitDescribes(engineName string) bool {
	sp := d.notesSpawnRecord()
	return !sp.set || sp.engine == engineName
}

// compactInstalled is the compact catalog model's path when it is installed
// (never downloaded mid-meeting) and is not the resolved model already.
func (d *Daemon) compactInstalled(res config.NotesResolution) (string, bool) {
	e := notesCompactEntry()
	if e == nil || (res.Entry != nil && res.Entry.ID == e.ID) {
		return "", false
	}
	path := e.Path(d.Cfg.ModelsDir())
	return path, notesInstalled(path)
}

// notesCompactEntry is the catalog's compact row — the automatic choice's
// lighter fallback.
func notesCompactEntry() *config.NotesModelEntry {
	for i := range config.NotesCatalog {
		if config.NotesCatalog[i].Kind == config.NotesKindCompact {
			return &config.NotesCatalog[i]
		}
	}
	return nil
}

// compactSwappable reports whether the OOM retry may end on the compact
// model: an automatic resolution of a different entry while the compact file
// is installed.
func (d *Daemon) compactSwappable(res config.NotesResolution) bool {
	_, ok := d.compactInstalled(res)
	return res.Source == config.NotesSourceAutomatic && ok
}

// fitEscalation is the OOM floor for this resolution; 0 when none is set,
// the resolved model changed since, or the last OOM is older than the TTL.
func (d *Daemon) fitEscalation(res config.NotesResolution) int {
	d.fit.mu.Lock()
	defer d.fit.mu.Unlock()
	if d.fit.esc != 0 && (d.fit.escPath != res.Path || d.fit.clock().Sub(d.fit.escAt) >= notesFloorTTL) {
		d.fit.esc = 0
	}
	return d.fit.esc
}

// liftNotesFloor ends the OOM floor: a new meeting's notes job decides the
// budget afresh.
func (d *Daemon) liftNotesFloor() {
	d.fit.mu.Lock()
	d.fit.esc = 0
	d.fit.mu.Unlock()
}

// notesEscalate raises the OOM floor after a start that failed with an OOM
// line: once to a higher fit target for any resolution, once more to the
// compact model for an automatic choice that has one installed. It reports
// whether a new floor was set — false means the ladder is spent and the
// failure is real.
func (d *Daemon) notesEscalate() bool {
	res := d.notesResolve()
	ceiling := 1
	if d.compactSwappable(res) {
		ceiling = 2
	}
	// Read through fitEscalation first: an expired or foreign floor counts as 0.
	cur := d.fitEscalation(res)
	d.fit.mu.Lock()
	defer d.fit.mu.Unlock()
	if cur >= ceiling {
		return false
	}
	d.fit.esc = cur + 1
	d.fit.escPath = res.Path
	d.fit.escAt = d.fit.clock()
	return true
}

// recordPlan stores the decision /status reports and logs a non-default one
// once per change. A full plan carries no reason.
func (d *Daemon) recordPlan(p notesPlan) notesPlan {
	d.fit.mu.Lock()
	changed := d.fit.fit != p.fit || d.fit.why != p.why
	d.fit.fit, d.fit.why = p.fit, p.why
	d.fit.mu.Unlock()
	if p.fit != "" && p.fit != fitFull && changed {
		d.log.Info("the notes engine starts with an adjusted GPU fit",
			slog.String("fit", p.fit), slog.String("reason", p.why),
			slog.String("model", filepath.Base(p.model)), slog.Int("fit_target_mib", p.fitMiB))
	}
	return p
}

// notesOffload is how many of the model's layers llama.cpp put on the GPU, of how many it has (the output layer
// counts as one).
type notesOffload struct {
	GPULayers   int `json:"gpu_layers"`
	TotalLayers int `json:"total_layers"`
}

// notesOffloadedRE is the line llama.cpp prints once the weights are placed ("load_tensors: offloaded 33/33 layers to
// GPU", src/llama-model.cpp at the pinned commit). It is an info-level line, so it is in the child's log at the
// default verbosity — the fitter's own per-device layer counts are trace-level, and a debug level also logs prompts
// (TestTheNotesChildNeverRunsAtDebugVerbosity). By then the fitter has written its choice into n_gpu_layers.
var notesOffloadedRE = regexp.MustCompile(`offloaded (\d+)/(\d+) layers to GPU`)

// parseNotesOffload reads the last offload line of a child's log. ok is false when there is none or it makes no
// sense (a count above the total, a total of 0): an absent answer is "unknown", never "on the CPU".
func parseNotesOffload(log []byte) (notesOffload, bool) {
	all := notesOffloadedRE.FindAllSubmatch(log, -1)
	if len(all) == 0 {
		return notesOffload{}, false
	}
	m := all[len(all)-1]
	n, err1 := strconv.Atoi(string(m[1]))
	total, err2 := strconv.Atoi(string(m[2]))
	if err1 != nil || err2 != nil || total <= 0 || n > total {
		return notesOffload{}, false
	}
	return notesOffload{GPULayers: n, TotalLayers: total}, true
}

// recordNotesOffload reads what the child spawned since mark said about its offload and keeps it for /status. A
// child that was already running wrote no such line since mark, and the earlier answer stands. Layers count whole
// layers: a mixture-of-experts model whose expert tensors the fitter overflows to the CPU still counts those layers
// as offloaded; the notes models shipped here are dense.
func (d *Daemon) recordNotesOffload(mark int64) {
	o, ok := parseNotesOffload(d.notesLogSince(mark))
	if !ok {
		return
	}
	d.fit.mu.Lock()
	d.fit.offload = &o
	d.fit.mu.Unlock()
	if o.GPULayers < o.TotalLayers {
		d.log.Info("the notes engine keeps part of the model on the CPU, so notes are slower",
			slog.Int("gpu_layers", o.GPULayers), slog.Int("total_layers", o.TotalLayers))
	}
}

// offloadSnapshot is the offload /status reports; nil when the child has not said.
func (d *Daemon) offloadSnapshot() *notesOffload {
	d.fit.mu.Lock()
	defer d.fit.mu.Unlock()
	if d.fit.offload == nil {
		return nil
	}
	o := *d.fit.offload
	return &o
}

// fitSnapshot is what /status reports.
func (d *Daemon) fitSnapshot() (fit, why string) {
	d.fit.mu.Lock()
	defer d.fit.mu.Unlock()
	return d.fit.fit, d.fit.why
}

// notesOOMSignatures are the words llama-server writes to stderr when the
// model load or the KV allocation runs out of memory — a Metal allocation
// failure, a full RAM — before /health ever answers. Matched lowercase.
var notesOOMSignatures = []string{
	"failed to allocate",  // ggml_metal_device_alloc: failed to allocate …
	"unable to allocate",  // llama_kv_cache_init: unable to allocate …
	"cannot allocate",     // ggml_backend_alloc_buffer: cannot allocate …
	"out of memory",       // ggml_backend_buffer … failed: out of memory
	"insufficient memory", // Metal/MTL reports
	"not enough memory",
}

// notesLogMark is the child log's size before a start attempt: the OOM
// check reads only the bytes the new child appended after it, so an older
// failure's line cannot masquerade as this one's.
func notesLogMark(logDir string) int64 {
	if st, err := os.Stat(filepath.Join(logDir, "notes.log")); err == nil {
		return st.Size()
	}
	return 0
}

// notesLogSince is the last notesOOMScanTail bytes of the child log written
// after mark. A mark past the end of the file means the supervisor truncated
// it (a log over its size cap restarts at 0): everything is new then.
func (d *Daemon) notesLogSince(mark int64) []byte {
	f, err := os.Open(filepath.Join(d.Cfg.EngineLogDir, "notes.log"))
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	start := mark
	if start < 0 || start > st.Size() {
		start = 0
	}
	if st.Size()-start > notesOOMScanTail {
		start = st.Size() - notesOOMScanTail
	}
	buf := make([]byte, st.Size()-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return nil
	}
	return buf[:n]
}

// notesStartOOMed reports whether the child spawned since mark left an
// out-of-memory line in its log.
func (d *Daemon) notesStartOOMed(mark int64) bool {
	low := bytes.ToLower(d.notesLogSince(mark))
	for _, sig := range notesOOMSignatures {
		if bytes.Contains(low, []byte(sig)) {
			return true
		}
	}
	return false
}

// notesGiB renders a byte count in the reason strings, in GiB like the MiB
// figures the probe reads.
func notesGiB(n int64) string {
	return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
}
