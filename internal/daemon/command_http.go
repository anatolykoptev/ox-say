package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anatolykoptev/ox-say/internal/command"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// Command mode: POST /v1/command/turn takes the app's text observation of the screen and streams back the command
// lines the local model writes, one SSE event per line, so the app can run each as soon as it arrives.
//
// The route is off until command_mode_enabled is set. The request, the observation and the model's output are the
// user's screen: they are never logged or stored. Logs carry counts, durations and reason codes only.

const (
	// commandTurnMax bounds one turn, so a stuck model cannot hold the decode slot for the upstream's whole timeout.
	commandTurnMax = 2 * time.Minute
	// commandBusyBudget is the longest a turn waits for a busy model before it gives up with model_busy.
	commandBusyBudget = 8 * time.Second
)

// commandBusyWaits are the pauses before each retry of a busy model (HTTP 429 or 503). The production local server
// is a llama-swap front that answers 429 instead of queueing when another client holds the model.
var commandBusyWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

var errCommandSuperseded = errors.New("command turn superseded by a newer turn")

// commandState is the daemon's command-mode state; its zero value is ready.
type commandState struct {
	// turns counts the turns in flight. While it is above zero live-hint calls hold with reason "command".
	turns atomic.Int64

	// stats is the ring behind GET /v1/command/stats.
	stats commandStats

	mu     sync.Mutex
	gen    uint64
	cancel context.CancelCauseFunc

	// busyWaits and busyBudget are test seams; nil and 0 mean the defaults above.
	busyWaits  []time.Duration
	busyBudget time.Duration
}

// begin starts a turn. S1 rule: one command turn runs at a time. A new turn cancels the one in flight, whose
// stream then ends with the error "superseded" (if its client is still there); the newest request wins because the
// app only sends a turn when the older run is over for the user (a new request, or a new observation).
func (c *commandState) begin(parent context.Context) (ctx context.Context, end func()) {
	ctx, cancel := context.WithCancelCause(parent)
	c.turns.Add(1)
	c.mu.Lock()
	c.gen++
	mine, prev := c.gen, c.cancel
	c.cancel = cancel
	c.mu.Unlock()
	if prev != nil {
		prev(errCommandSuperseded)
	}
	return ctx, func() {
		c.mu.Lock()
		if c.gen == mine {
			c.cancel = nil
		}
		c.mu.Unlock()
		cancel(context.Canceled)
		c.turns.Add(-1)
	}
}

// commandBusy reports a refusal that means "another client holds the model": HTTP 429 or 503 (a 503 with a memory
// marker is a memory refusal, not this).
func commandBusy(err error) (*meeting.StatusError, bool) {
	var se *meeting.StatusError
	if errors.Is(err, meeting.ErrMemoryPressure) || !errors.As(err, &se) {
		return nil, false
	}
	return se, se.Code == http.StatusTooManyRequests || se.Code == http.StatusServiceUnavailable
}

// busyWait is how long to wait before retry number attempt (from 0) of a busy model, and false when the turn must
// give up. waited is the total already waited. The server's Retry-After wins over the backoff when it is longer.
func (c *commandState) busyWait(se *meeting.StatusError, attempt int, waited time.Duration) (time.Duration, bool) {
	waits, budget := c.busyWaits, c.busyBudget
	if waits == nil {
		waits, budget = commandBusyWaits, commandBusyBudget
	}
	if attempt >= len(waits) {
		return 0, false
	}
	wait := max(waits[attempt], se.RetryAfter)
	return wait, waited+wait <= budget
}

// commandEventWriter writes the turn's SSE events and flushes each at once.
type commandEventWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func (e commandEventWriter) send(event, data string) {
	_, _ = fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", event, data)
	_ = e.rc.Flush()
}

func (e commandEventWriter) sendJSON(event string, v any) {
	raw, _ := json.Marshal(v)
	e.send(event, string(raw))
}

func (d *Daemon) commandRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/command/turn", d.handleCommandTurn)
	mux.HandleFunc("GET /v1/command/stats", d.handleCommandStats)
}

func (d *Daemon) handleCommandTurn(w http.ResponseWriter, r *http.Request) {
	if !d.Meet.Store.Settings().CommandModeEnabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "command_mode_off"})
		return
	}
	var turn command.Turn
	if err := decodeStrict(r, &turn); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(turn.Request) == "" {
		writeErr(w, http.StatusBadRequest, "request is required")
		return
	}
	for _, m := range turn.History {
		if m.Role != "user" && m.Role != "assistant" {
			writeErr(w, http.StatusBadRequest, `history roles must be "user" or "assistant"`)
			return
		}
	}
	ctx, end := d.cmd.begin(r.Context())
	defer end()
	ctx, cancel := context.WithTimeout(ctx, commandTurnMax)
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	out := commandEventWriter{w: w, rc: http.NewResponseController(w)}
	_ = out.rc.Flush()

	start := time.Now()
	run, err := d.runCommandTurn(ctx, turn.Chat(), out)
	outcome := d.finishCommandTurn(ctx, out, run.lines, err)
	took := time.Since(start)
	first := int64(-1)
	if run.lines > 0 {
		first = run.firstLine.Milliseconds()
	}
	d.cmd.stats.add(commandTurnStat{At: start.UnixMilli(), Outcome: outcome, Lines: run.lines, FirstLineMS: first, TotalMS: took.Milliseconds(), Retries: run.retries})
	d.log.Info("command turn", slog.Int("lines", run.lines), slog.Duration("took", took), slog.String("outcome", outcome))
}

// runCommandTurn streams the model's reply as lines and returns what it measured (lines sent, busy retries, time to
// the first line). A busy model is retried only while no line has gone out: once one has, the app may already be
// running it, and a retry would repeat or contradict it.
func (d *Daemon) runCommandTurn(ctx context.Context, req meeting.Request, out commandEventWriter) (commandRun, error) {
	provider := localHintProvider{d: d, command: true}
	start := time.Now()
	var run commandRun
	emit := func(batch []string) {
		for _, line := range batch {
			if run.lines == 0 {
				run.firstLine = time.Since(start)
			}
			out.send("line", line)
			run.lines++
		}
	}
	var waited time.Duration
	for attempt := 0; ; attempt++ {
		var split command.Splitter // a failed attempt's half line is dropped with it
		err := provider.stream(ctx, req, func() {}, func(chunk string) { emit(split.Feed(chunk)) })
		if err == nil {
			// Only a whole reply flushes its last line: a cut-off one could be a half command.
			emit(split.Flush())
			return run, nil
		}
		se, busy := commandBusy(err)
		if run.lines > 0 || ctx.Err() != nil || !busy {
			return run, err
		}
		wait, ok := d.cmd.busyWait(se, attempt, waited)
		if !ok {
			return run, meeting.ErrHintHeld{Reason: "model_busy"}
		}
		waited += wait
		run.retries++
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return run, ctx.Err()
		case <-timer.C:
		}
	}
}

// finishCommandTurn writes the closing event and returns its outcome code for the log. A client that went away
// gets nothing.
func (d *Daemon) finishCommandTurn(ctx context.Context, out commandEventWriter, lines int, err error) string {
	var held meeting.ErrHintHeld
	switch {
	case err == nil:
		out.sendJSON("done", map[string]int{"lines": lines})
		return "done"
	case errors.As(err, &held):
		out.sendJSON("held", map[string]string{"reason": held.Reason})
		return "held_" + held.Reason
	case errors.Is(context.Cause(ctx), errCommandSuperseded):
		out.sendJSON("error", map[string]string{"error": "superseded"})
		return "superseded"
	case errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		out.sendJSON("error", map[string]string{"error": "timeout"})
		return "timeout"
	case ctx.Err() != nil:
		return "client_gone"
	case errors.Is(err, meeting.ErrTruncated):
		out.sendJSON("error", map[string]string{"error": "truncated"})
		return "truncated"
	}
	out.sendJSON("error", map[string]string{"error": "model_error"})
	return "model_error"
}
