package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	// commandAnalyzeMax bounds an analyze turn: the model reasons about the screenshot before it answers.
	commandAnalyzeMax = 5 * time.Minute
	// commandBodyMax bounds the request body: a MaxImageBytes image in base64 plus the text around it.
	commandBodyMax = command.MaxImageBytes/3*4 + 1<<20
)

// commandBusyWaits are the pauses before each retry of a busy model (HTTP 429 or 503). The production local server
// is a llama-swap front that answers 429 instead of queueing when another client holds the model.
var commandBusyWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

var errCommandSuperseded = errors.New("command turn superseded by a newer turn")

// errHintPreempted ends a live-hint call that a command turn displaced.
var errHintPreempted = errors.New("live hint displaced by a command turn")

// commandState is the daemon's command-mode state; its zero value is ready.
type commandState struct {
	// turns counts the turns in flight. While it is above zero live-hint calls hold with reason "command".
	turns atomic.Int64

	mu     sync.Mutex
	gen    uint64
	cancel context.CancelCauseFunc
	// hints are the in-flight live-hint calls; a starting turn cancels them so it takes the decode slot at once.
	hints map[*context.CancelCauseFunc]struct{}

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
	preempt := c.hints
	c.hints = nil
	c.mu.Unlock()
	for stop := range preempt {
		(*stop)(errHintPreempted)
	}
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

// trackHint registers a live-hint call's cancel so a command turn can displace it, and returns the release. A turn
// already running holds new hint calls (reason "command") before they get here.
func (c *commandState) trackHint(cancel context.CancelCauseFunc) (release func()) {
	c.mu.Lock()
	if c.hints == nil {
		c.hints = make(map[*context.CancelCauseFunc]struct{})
	}
	c.hints[&cancel] = struct{}{}
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.hints, &cancel)
		c.mu.Unlock()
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
}

func (d *Daemon) handleCommandTurn(w http.ResponseWriter, r *http.Request) {
	if !d.Meet.Store.Settings().CommandModeEnabled {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "command_mode_off"})
		return
	}
	// The body is decoded as a stream, so a screenshot lives once, as the decoded string field.
	body := &commandBody{r: http.MaxBytesReader(nil, r.Body, commandBodyMax)}
	var turn command.Turn
	if err := decodeStrictFrom(body, &turn); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(body.err, &tooBig) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
			return
		}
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
	imageBytes, status, msg := checkCommandImage(turn.Image)
	switch {
	case status == http.StatusRequestEntityTooLarge:
		writeJSON(w, status, map[string]string{"error": msg})
		return
	case status != 0:
		writeErr(w, status, msg)
		return
	}
	switch turn.Mode {
	case "":
		turn.Mode = command.ModeAct
	case command.ModeAct, command.ModeAnalyze:
	default:
		writeErr(w, http.StatusBadRequest, `mode must be "act" or "analyze"`)
		return
	}
	ctx, end := d.cmd.begin(r.Context())
	defer end()
	limit := commandTurnMax
	if turn.Mode == command.ModeAnalyze {
		limit = commandAnalyzeMax
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	out := commandEventWriter{w: w, rc: http.NewResponseController(w)}
	_ = out.rc.Flush()

	start := time.Now()
	lines, err := d.runCommandTurn(ctx, turn.Chat(), out)
	outcome := d.finishCommandTurn(ctx, out, lines, err)
	d.log.Info("command turn", slog.Int("lines", lines), slog.Duration("took", time.Since(start)), slog.String("outcome", outcome),
		slog.String("mode", turn.Mode), slog.Int("image_bytes", imageBytes))
}

// commandBody remembers the read error of the request body, which the JSON decoder folds into its own message.
type commandBody struct {
	r   io.Reader
	err error
}

func (b *commandBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

// checkCommandImage validates the turn's optional image and returns its decoded size. A non-zero status is the
// refusal: 413 "image_too_large" over the cap, 400 with a message for a type or encoding that is not allowed. The
// size comes from the encoded length and the encoding is checked by streaming it through a decoder into nothing, so
// the image is never decoded into a buffer; only its first bytes are decoded, for the magic check.
func checkCommandImage(img *command.Image) (size, status int, msg string) {
	if img == nil {
		return 0, 0, ""
	}
	var magic []byte
	switch img.Mime {
	case "image/jpeg":
		magic = []byte{0xff, 0xd8, 0xff}
	case "image/png":
		magic = []byte("\x89PNG\r\n\x1a\n")
	default:
		return 0, http.StatusBadRequest, `image.mime must be "image/jpeg" or "image/png"`
	}
	data := img.Data
	if len(data) == 0 || len(data)%4 != 0 {
		return 0, http.StatusBadRequest, "image.data must be standard base64"
	}
	size = len(data) / 4 * 3
	if strings.HasSuffix(data, "==") {
		size -= 2
	} else if strings.HasSuffix(data, "=") {
		size--
	}
	if size > command.MaxImageBytes {
		return 0, http.StatusRequestEntityTooLarge, "image_too_large"
	}
	head := make([]byte, 12)
	n, err := base64.StdEncoding.Decode(head, []byte(data[:min(len(data), 16)]))
	if err != nil && len(data) > 16 {
		return 0, http.StatusBadRequest, "image.data must be standard base64"
	}
	if !bytes.HasPrefix(head[:n], magic) {
		return 0, http.StatusBadRequest, "image.data does not match image.mime"
	}
	if _, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(data))); err != nil {
		return 0, http.StatusBadRequest, "image.data must be standard base64"
	}
	return size, 0, ""
}

// runCommandTurn streams the model's reply as lines and returns how many it sent. A busy model is retried only
// while no line has gone out: once one has, the app may already be running it, and a retry would repeat or
// contradict it.
func (d *Daemon) runCommandTurn(ctx context.Context, req meeting.Request, out commandEventWriter) (int, error) {
	provider := localHintProvider{d: d, command: true}
	lines := 0
	emit := func(batch []string) {
		for _, line := range batch {
			out.send("line", line)
			lines++
		}
	}
	var waited time.Duration
	for attempt := 0; ; attempt++ {
		var split command.Splitter // a failed attempt's half line is dropped with it
		err := provider.stream(ctx, req, func() {}, func(chunk string) { emit(split.Feed(chunk)) })
		if err == nil {
			// Only a whole reply flushes its last line: a cut-off one could be a half command.
			emit(split.Flush())
			return lines, nil
		}
		se, busy := commandBusy(err)
		if lines > 0 || ctx.Err() != nil || !busy {
			return lines, err
		}
		wait, ok := d.cmd.busyWait(se, attempt, waited)
		if !ok {
			return lines, meeting.ErrHintHeld{Reason: "model_busy"}
		}
		waited += wait
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return lines, ctx.Err()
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
