package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/stt"
)

// mainRetryAfter is how long the resident server keeps the backup after the main recognizer's engine failed to start.
const mainRetryAfter = 10 * time.Minute

// recognizerState is what the daemon knows about its speech recognizer beyond the config's choice: what the resident
// server was last started with, and why the backup is answering.
type recognizerState struct {
	mu        sync.Mutex
	spawned   config.Recognizer // the resident server's last spawn
	downUntil time.Time         // the main's engine did not start: the server takes the backup until then
	answered  string            // the recognizer of the last default-recognizer transcription
	fallback  string            // why the backup answers; "" while the main one does
	logged    map[string]bool   // causes already logged; cleared when the main one answers again
	// portRefused is the recognizer whose server was last refused over the port; "" after a start.
	portRefused string
}

// noteFallback records why the backup answers, and says it once per cause.
func (d *Daemon) noteFallback(cause string, err error) {
	main, backup := d.Cfg.Recognizers()
	if backup == nil {
		return
	}
	d.rec.mu.Lock()
	said := d.rec.logged[cause]
	if d.rec.logged == nil {
		d.rec.logged = map[string]bool{}
	}
	d.rec.logged[cause] = true
	d.rec.fallback = cause
	d.rec.mu.Unlock()
	if !said {
		d.log.Warn("stt: the main recognizer cannot answer; the backup does", slog.String("main", main.ID),
			slog.String("backup", backup.ID), slog.String("cause", cause), slog.Any("error", err))
	}
}

// noteAnswered records which recognizer produced a transcription.
func (d *Daemon) noteAnswered(id string) {
	main, _ := d.Cfg.Recognizers()
	d.rec.mu.Lock()
	defer d.rec.mu.Unlock()
	d.rec.answered = id
	if id == main.ID {
		d.rec.fallback, d.rec.logged = "", nil
	}
}

// finishAnswered is the rewrite of a successful session finish: the glossary rewrite, plus the recognizer that
// decoded the dictation, named in the body and recorded for /status. A server is never swapped under a live session,
// so the last spawned one is the one that held it.
func (d *Daemon) finishAnswered(raw []byte, id string) []byte {
	out := d.finishRewrite(raw)
	var top map[string]json.RawMessage
	if json.Unmarshal(out, &top) != nil || top == nil {
		return out
	}
	d.noteAnswered(id)
	top["engine"], _ = json.Marshal(id)
	b, err := json.Marshal(top)
	if err != nil {
		return out
	}
	return b
}

// serverRecognizer is what the next spawn of the resident server loads: the main recognizer, or the backup while the
// main one's model or engine is missing or its engine just failed to start.
func (d *Daemon) serverRecognizer() config.Recognizer {
	main, backup := d.Cfg.Recognizers()
	if backup == nil {
		return main
	}
	cause, err := stt.Unusable(main.Bin, main.Model)
	d.rec.mu.Lock()
	down := time.Now().Before(d.rec.downUntil)
	d.rec.mu.Unlock()
	if cause == "" && !down {
		return main
	}
	if c, _ := stt.Unusable(backup.Bin, backup.Model); c != "" {
		return main
	}
	if cause != "" {
		d.noteFallback(cause, err)
	}
	return *backup
}

func (d *Daemon) spawnedRecognizer() config.Recognizer {
	d.rec.mu.Lock()
	defer d.rec.mu.Unlock()
	return d.rec.spawned
}

// sttSpawnArgs is the resident server supervisor's Args: it picks the recognizer of this spawn. The supervisor asks
// for the argv before the binary (sttSpawnBin), so the two agree.
func (d *Daemon) sttSpawnArgs(port int) []string {
	r := d.serverRecognizer()
	d.rec.mu.Lock()
	d.rec.spawned = r
	d.rec.mu.Unlock()
	return sttServeArgs(d.Cfg, port, r)
}

// sttSpawnBin is the supervisor's BinFunc: the binary of the recognizer sttSpawnArgs picked.
func (d *Daemon) sttSpawnBin() string { return d.spawnedRecognizer().Bin }

// sttReady is the one way to the resident server: it restarts a server holding the wrong recognizer (the main one's
// model went away, or came back), starts it when needed, and starts the backup when the main one's engine will not
// start. The caller runs release once it is done with the server.
func (d *Daemon) sttReady(ctx context.Context) (base string, release func(), err error) {
	want := d.serverRecognizer()
	// Dictation sessions live in the child: it is never swapped under one.
	have := d.spawnedRecognizer()
	changed := have.ID != "" && have.ID != want.ID
	if changed && d.sessionsOn(d.STTSup) == 0 {
		if err := d.STTSup.Stop(ctx); err != nil {
			d.log.Warn("stt: cannot restart the server on another recognizer yet", slog.Any("error", err))
		}
	}
	// Another recognizer is not what failed, so it does not sleep out the old one's backoff — unless its own start was
	// already refused over the port: that refusal comes before the spawn, so have stays the old one.
	d.rec.mu.Lock()
	refused := d.rec.portRefused == want.ID
	d.rec.mu.Unlock()
	if changed && !refused {
		d.STTSup.ResetBackoff()
	}
	// A server cooling down after a crash or a failed start would make this caller sleep out the rest of the restart
	// backoff inside EnsureReady — under stt's serialization sem, so every queued dictation would pay it too. The CLI
	// fallback is cheaper; the first request past the window still launches the next start attempt.
	if b := d.STTSup.Backoff(); b > 0 {
		return "", nil, fmt.Errorf("stt server cooling down (%s)", b)
	}
	g := d.STTSup.Acquire()
	base, err = d.STTSup.EnsureReady(ctx)
	if err != nil && ctx.Err() == nil && d.mainFailedToStart(err) {
		d.STTSup.ResetBackoff()
		base, err = d.STTSup.EnsureReady(ctx)
	}
	d.notePortRefusal(err)
	if err != nil {
		g.Release()
		return "", nil, err
	}
	return base, g.Release, nil
}

// notePortRefusal records the recognizer the next request will want when this one's start was refused over the port,
// and clears it after a start.
func (d *Daemon) notePortRefusal(err error) {
	id := ""
	if errors.Is(err, engine.ErrPort) {
		id = d.serverRecognizer().ID
	} else if err != nil {
		return
	}
	d.rec.mu.Lock()
	defer d.rec.mu.Unlock()
	d.rec.portRefused = id
}

// mainFailedToStart marks the main recognizer down when the server that did not start was the main one's and a
// backup can take its place; it reports whether it did. A refused port is no fault of the main one.
func (d *Daemon) mainFailedToStart(err error) bool {
	main, backup := d.Cfg.Recognizers()
	if backup == nil || errors.Is(err, engine.ErrPort) || d.spawnedRecognizer().ID != main.ID {
		return false
	}
	if c, _ := stt.Unusable(backup.Bin, backup.Model); c != "" {
		return false
	}
	d.rec.mu.Lock()
	d.rec.downUntil = time.Now().Add(mainRetryAfter)
	d.rec.mu.Unlock()
	d.noteFallback(stt.FallbackEngineStart, err)
	return true
}

// recognizerStatus is /status recognizer.
type recognizerStatus struct {
	// Main recognizes the user's own language.
	Main      string   `json:"main"`
	Backup    string   `json:"backup,omitempty"`
	Languages []string `json:"languages"`
	// Language is the selected speech language and Source where it came from (env | saved | system).
	Language string `json:"language"`
	Source   string `json:"source"`
	// Pack is the TinyASR language pack in use, English what recognizes English speech beside it.
	Pack    string `json:"pack,omitempty"`
	English string `json:"english,omitempty"`
	// NeedsPack is the pack the selected language needs and does not have.
	NeedsPack string `json:"needs_pack,omitempty"`
	// Server is the recognizer the resident server was last started with; absent before its first start.
	Server string `json:"server,omitempty"`
	// LastAnswered is the recognizer of the last transcription; absent before the first one.
	LastAnswered string `json:"last_answered,omitempty"`
	// Fallback is why the backup answers (model_missing | engine_missing | engine_start_failed | decode_failed);
	// absent while the main recognizer does.
	Fallback string `json:"fallback,omitempty"`
}

func (d *Daemon) recognizerStatus() recognizerStatus {
	r := d.Cfg.Route()
	s := recognizerStatus{Main: r.Main.ID, Languages: append([]string{}, d.Cfg.STTLanguages...),
		Language: r.Language, Source: r.Source, NeedsPack: r.NeedsPack}
	if r.Backup != nil {
		s.Backup = r.Backup.ID
	}
	if r.Pack != nil {
		s.Main, s.Pack, s.English = r.Pack.ID, r.Pack.Pack, r.Main.ID
		if r.Pack.English {
			s.English = r.Pack.ID
		}
	}
	d.rec.mu.Lock()
	defer d.rec.mu.Unlock()
	s.Server, s.LastAnswered, s.Fallback = d.rec.spawned.ID, d.rec.answered, d.rec.fallback
	return s
}
