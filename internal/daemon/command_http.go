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
	"net"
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
	// commandHostedMaxTokens is the reply limit of a turn on a command server of its own. A hosted reasoning model
	// cannot switch reasoning off and spends the token budget before the first line, so command.MaxTokens (512) cut
	// it with no output. The limit stays finite (commandTurnMax and the fallback list still bound the turn) and
	// lines stream as they are written, so a model that does not reason pays nothing for the headroom.
	commandHostedMaxTokens = 4096
	// commandAnalyzeMax bounds an analyze turn: the model reasons about the screenshot before it answers.
	commandAnalyzeMax = 5 * time.Minute
	// commandTextMax bounds the request's text fields (everything but the image's base64): the old route limit.
	commandTextMax = 1 << 20
	// commandBodyMax bounds the request body: a MaxImageBytes image in base64 plus the text around it.
	commandBodyMax = command.MaxImageBytes/3*4 + commandTextMax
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

	// stats is the ring behind GET /v1/command/stats.
	stats commandStats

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
// commandUnreachable is a transport failure before any answer: the server refused or dropped the connection.
func commandUnreachable(err error) bool {
	var ne net.Error
	return errors.As(err, &ne)
}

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
	turn, rej := readCommandTurn(r)
	if rej != nil {
		rej.write(w)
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
	imageBytes, rej := checkCommandImage(turn.Image)
	if rej != nil {
		rej.write(w)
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
	chat := turn.Chat()
	run, err := d.runCommandTurn(ctx, chat, out)
	outcome := d.finishCommandTurn(ctx, out, run.lines, err)
	took := time.Since(start)
	first := int64(-1)
	if run.lines > 0 {
		first = run.firstLine.Milliseconds()
	}
	d.cmd.stats.add(commandTurnStat{At: start.UnixMilli(), Outcome: outcome, Lines: run.lines, FirstLineMS: first, TotalMS: took.Milliseconds(), Retries: run.retries, Skipped: run.skippedCounts()})
	d.log.Info("command turn", slog.Int("lines", run.lines), slog.Duration("took", took), slog.String("outcome", outcome),
		slog.String("mode", turn.Mode), slog.Int("image_bytes", imageBytes),
		slog.String("model", run.model), slog.Int("attempts", run.attempts), slog.String("skipped", run.skippedLog()),
		slog.Int("prompt_bytes", commandPromptBytes(chat)), slog.Duration("first_line", run.firstLine))
}

// commandReject is a refusal of the request: Code is the JSON error code of a 413, Msg the message of a 400.
type commandReject struct {
	Status int
	Code   string
	Msg    string
}

func (c *commandReject) write(w http.ResponseWriter) {
	if c.Code != "" {
		writeJSON(w, c.Status, map[string]string{"error": c.Code})
		return
	}
	writeErr(w, c.Status, c.Msg)
}

var (
	errBodyTooLarge  = &commandReject{Status: http.StatusRequestEntityTooLarge, Code: "body_too_large"}
	errImageTooLarge = &commandReject{Status: http.StatusRequestEntityTooLarge, Code: "image_too_large"}
)

func badCommandRequest(msg string) *commandReject {
	return &commandReject{Status: http.StatusBadRequest, Msg: msg}
}

// commandTurnKeys are the fields of a turn body; any other key is refused.
var commandTurnKeys = map[string]bool{"request": true, "observation": true, "history": true, "state": true, "mode": true, "image": true}

// readCommandTurn reads and decodes the request body. The body is read once into one buffer sized from
// Content-Length, and the screenshot's base64 stays a view into that buffer (command.Image), so a turn with a 4 MiB
// image costs about 2x its base64 text in allocations (the body, and the request sent to the model), not one copy per
// decoding step. Without an image the text fields keep the old 1 MiB bound.
func readCommandTurn(r *http.Request) (command.Turn, *commandReject) {
	var turn command.Turn
	if r.ContentLength > commandBodyMax {
		return turn, errBodyTooLarge
	}
	buf := bytes.NewBuffer(make([]byte, 0, max(r.ContentLength, 0)+bytes.MinRead))
	if _, err := buf.ReadFrom(http.MaxBytesReader(nil, r.Body, commandBodyMax)); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return turn, errBodyTooLarge
		}
		return turn, badCommandRequest("unreadable request body")
	}
	body := buf.Bytes()
	var keys map[string]span
	if err := json.Unmarshal(body, &keys); err != nil {
		return turn, badCommandRequest("invalid JSON body: " + err.Error())
	}
	for k := range keys {
		if !commandTurnKeys[k] {
			return turn, badCommandRequest(`invalid JSON body: unknown field "` + k + `"`)
		}
	}
	if err := json.Unmarshal(body, &turn); err != nil {
		return turn, badCommandRequest("invalid JSON body: " + err.Error())
	}
	if len(body)-imageLen(turn.Image) > commandTextMax {
		return turn, errBodyTooLarge
	}
	return turn, nil
}

func imageLen(img *command.Image) int {
	if img == nil {
		return 0
	}
	return len(img.Data)
}

// span is a JSON value kept as a view of the input: only its presence is read here.
type span struct{}

func (*span) UnmarshalJSON([]byte) error { return nil }

// checkCommandImage validates the turn's optional image and returns its decoded size. The size comes from the encoded
// length and the encoding is checked by streaming it through a decoder into nothing, so the image is never decoded
// into a buffer; only its first bytes are decoded, for the magic check, so a mime that lies about the data is refused.
func checkCommandImage(img *command.Image) (size int, rej *commandReject) {
	if img == nil {
		return 0, nil
	}
	var magic []byte
	switch img.Mime {
	case "image/jpeg":
		magic = []byte{0xff, 0xd8, 0xff}
	case "image/png":
		magic = []byte("\x89PNG\r\n\x1a\n")
	default:
		return 0, badCommandRequest(`image.mime must be "image/jpeg" or "image/png"`)
	}
	data := img.Data
	if len(data) == 0 || len(data)%4 != 0 {
		return 0, badCommandRequest("image.data must be standard base64")
	}
	size = len(data) / 4 * 3
	if data[len(data)-1] == '=' {
		size--
		if data[len(data)-2] == '=' {
			size--
		}
	}
	if size > command.MaxImageBytes {
		return 0, errImageTooLarge
	}
	head := make([]byte, 12)
	n, err := base64.StdEncoding.Decode(head, data[:min(len(data), 16)])
	if err != nil && len(data) > 16 {
		return 0, badCommandRequest("image.data must be standard base64")
	}
	if !bytes.HasPrefix(head[:n], magic) {
		return 0, badCommandRequest("image.data does not match image.mime")
	}
	if _, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, bytes.NewReader(data))); err != nil {
		return 0, badCommandRequest("image.data must be standard base64")
	}
	return size, nil
}

// runCommandTurn streams the model's reply as lines and returns what it measured (lines sent, busy retries, time to
// the first line). A busy model is retried only while no line has gone out: once one has, the app may already be
// running it, and a retry would repeat or contradict it.
func (d *Daemon) runCommandTurn(ctx context.Context, req meeting.Request, out commandEventWriter) (commandRun, error) {
	provider := localHintProvider{d: d, command: true}
	if d.commandSeparate() && req.MaxTokens < commandHostedMaxTokens {
		req.MaxTokens = commandHostedMaxTokens
	}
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
	nModels := max(len(d.commandModels()), 1)
	for attempt := 0; ; attempt++ {
		var split command.Splitter // a failed attempt's half line is dropped with it
		run.attempts++
		run.model = d.commandModelID(provider.model)
		err := provider.stream(ctx, req, func() {}, func(chunk string) { emit(split.Feed(chunk)) })
		if err == nil {
			// Only a whole reply flushes its last line: a cut-off one could be a half command.
			emit(split.Flush())
			return run, nil
		}
		se, busy := commandBusy(err)
		if run.lines == 0 && ctx.Err() == nil && (busy || commandUnreachable(err) || errors.Is(err, meeting.ErrTruncated)) && provider.model+1 < nModels && d.commandSeparate() {
			// The next model of the fallback list answers this turn at once, no wait: nothing has been sent. A reply
			// cut at the token limit before its first line (a reasoning model that spent the budget) counts too.
			run.skip(commandSkipReason(err))
			provider.model++
			run.retries++
			attempt--
			continue
		}
		if run.lines > 0 || ctx.Err() != nil || !busy {
			return run, err
		}
		provider.model = 0 // the whole list was busy: wait within the budget, then start again from the first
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

// commandModelID is the id of the idx-th model of the command fallback list, or "local" when command turns use the
// notes model.
func (d *Daemon) commandModelID(idx int) string {
	if ext := d.commandPinnedExternal(idx); ext != nil {
		return ext.Model
	}
	return "local"
}

// commandPromptBytes is the size of the request's text: system, user and history. The image is counted apart.
func commandPromptBytes(req meeting.Request) int {
	n := len(req.System) + len(req.User) + len(req.Assistant) + len(req.Then)
	for _, m := range req.History {
		n += len(m.Content)
	}
	return n
}
