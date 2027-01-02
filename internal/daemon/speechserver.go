package daemon

// The language pack's side of recognition. A selected TinyASR pack runs on its own resident server (ox-tinyasr, the
// ox-stt contract) beside the main one, which recognizes the English speech of a pack that has no English. A pack has
// no backup: Parakeet writes nonsense in the languages only a pack knows, so a missing or failing pack is an error.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/stt"
)

// packArgs is what ox-tinyasr takes besides the model, for the server and the per-call run alike.
func packArgs(r config.Recognizer) []string {
	args := []string{"-l", r.Lang}
	if r.LID != "" {
		args = append(args, "--lid", r.LID)
	}
	return args
}

// packUnusable is why the selected pack cannot run at all, as a user sees it; nil when it can.
func packUnusable(r config.Recognizer) error {
	cause, err := stt.Unusable(r.Bin, r.Model)
	if cause == "" && r.LID != "" {
		if _, err = os.Stat(r.LID); err != nil {
			cause = stt.FallbackModelMissing
		}
	}
	switch cause {
	case "":
		return nil
	case stt.FallbackEngineMissing:
		return stt.NewModelError(fmt.Sprintf("stt: the engine of the %s speech pack (ox-tinyasr) is not installed", r.Pack))
	}
	return stt.NewModelError(fmt.Sprintf("stt: the %s speech pack is missing — choose the language again to download it (%v)", r.Pack, errors.Unwrap(err)))
}

func (d *Daemon) packSpawned() config.Recognizer {
	d.speech.spawnMu.Lock()
	defer d.speech.spawnMu.Unlock()
	return d.speech.spawned
}

// packSpawnArgs is the pack server supervisor's Args.
func (d *Daemon) packSpawnArgs(port int) []string {
	var r config.Recognizer
	if p := d.Cfg.Route().Pack; p != nil {
		r = *p
	}
	d.speech.spawnMu.Lock()
	d.speech.spawned = r
	d.speech.spawnMu.Unlock()
	args := []string{"--serve", "--port", strconv.Itoa(port), "-m", r.Model, "--engine", r.ID}
	args = append(args, packArgs(r)...)
	if _, err := os.Stat(d.Cfg.STTVADModel); err == nil {
		args = append(args, "--vad", d.Cfg.STTVADModel)
	}
	return append(args, "--redecode-max-s", "15")
}

// packReady is the one way to the pack server, holding the selected pack: a server holding another is restarted,
// except under a live dictation.
func (d *Daemon) packReady(ctx context.Context) (base string, release func(), err error) {
	p := d.Cfg.Route().Pack
	if p == nil {
		return "", nil, errors.New("stt: no language pack is selected")
	}
	if d.PackSup == nil {
		return "", nil, errors.New("stt: the resident server is off")
	}
	if err := packUnusable(*p); err != nil {
		return "", nil, err
	}
	if p.LID != "" {
		if _, err := os.Stat(d.Cfg.STTVADModel); err != nil {
			return "", nil, stt.NewModelError(fmt.Sprintf("stt: the %s speech pack needs the voice activity model, which is missing — run the installer again", p.Pack))
		}
	}
	have := d.packSpawned()
	if have.ID != "" && have != *p {
		if d.sessionsOn(d.PackSup) > 0 {
			return "", nil, fmt.Errorf("stt: a dictation is still using the %s pack", have.Pack)
		}
		if err := d.PackSup.Stop(ctx); err != nil {
			return "", nil, fmt.Errorf("stt: cannot restart the pack server: %w", err)
		}
		d.PackSup.ResetBackoff() // another pack is not what failed
	}
	// A server that just died is waited for, as long as the request lasts: a pack has no other recognizer, so failing
	// at once saves nothing and loses the dictation.
	g := d.PackSup.Acquire()
	if base, err = d.PackSup.EnsureReady(ctx); err != nil {
		g.Release()
		return "", nil, err
	}
	return base, g.Release, nil
}

// packReadyNow is packReady for live captions, which would rather skip a chunk than wait out a restart: waiting past
// their deadline counts as the server refusing the audio.
func (d *Daemon) packReadyNow(ctx context.Context) (string, func(), error) {
	if d.PackSup != nil {
		if b := d.PackSup.Backoff(); b > 0 {
			return "", nil, fmt.Errorf("stt pack server cooling down (%s)", b)
		}
	}
	return d.packReady(ctx)
}

// stopUnusedPackServer unloads the pack server once no pack is selected and no dictation holds it.
func (d *Daemon) stopUnusedPackServer(ctx context.Context) {
	if d.PackSup == nil || d.Cfg.Route().Pack != nil || d.sessionsOn(d.PackSup) > 0 {
		return
	}
	if err := d.PackSup.Stop(ctx); err != nil {
		d.log.Info("stt: the pack server is still busy; it stops when idle", slog.Any("error", err))
	}
}

// warmEnglish starts the main server while a pack dictation records, so its English speech does not wait for the
// model to load after the key is released.
func (d *Daemon) warmEnglish() {
	d.speech.warm.Add(1)
	go func() {
		defer d.speech.warm.Done()
		ctx, cancel := context.WithTimeout(d.speech.warmCtx, time.Minute)
		defer cancel()
		_, release, err := d.sttReady(ctx)
		if err != nil {
			d.log.Info("stt: the main server did not warm up", slog.Any("error", err))
			return
		}
		release()
	}()
}

// packOptions is one request's stt.Options for the selected pack.
func (d *Daemon) packOptions(p config.Recognizer) stt.Options {
	opts := stt.Options{
		Recognizer: p.ID, Bin: p.Bin, Model: p.Model, RecognizerArgs: packArgs(p),
		GPU: config.STTGPUOff, Timeout: d.Cfg.STTTimeout, MaxAudio: d.Cfg.STTMaxAudio, Log: d.log,
		// With an identification model a recording can hold two languages, which only the server tells apart.
		ServerOnly: p.LID != "",
	}
	if d.PackSup != nil {
		opts.Server = d.packReady
		opts.OnServerError = func(err error) {
			d.log.Warn("stt pack server failed; retrying via CLI", slog.Any("error", err))
		}
	}
	return opts
}

// englishOnly reports that a pack's answer names English speech it cannot recognize: the main recognizer takes it.
func englishOnly(p config.Recognizer, res *stt.Result) bool {
	return !p.English && res.Language != nil && *res.Language == "en"
}
