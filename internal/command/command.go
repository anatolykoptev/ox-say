// Package command is the daemon side of command mode: the constant system prompt, the layout of one turn's
// messages, and the splitter that turns the model's streamed text into command lines.
//
// Nothing here is logged: the observation, the request and the model's output are the user's screen.
package command

import (
	_ "embed"
	"strings"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// MaxTokens bounds one reply: a turn is a handful of short command lines.
const MaxTokens = 512

// AnalyzeMaxTokens bounds one analyze reply. The model reasons first and those tokens count against the limit.
const AnalyzeMaxTokens = 6144

// Sampling temperatures: act is deterministic; analyze writes prose and keeps a little variety.
const (
	ActTemperature     = 0.0
	AnalyzeTemperature = 0.3
)

// Modes of a turn. Act is the default: thinking off, a few short command lines. Analyze looks at an attached
// screenshot with thinking on.
const (
	ModeAct     = "act"
	ModeAnalyze = "analyze"
)

// ScreenshotMarker leads the user text of a turn that carries an image. The image itself is sent on that turn only;
// the app keeps this marker in its history for the turn instead of the bytes.
const ScreenshotMarker = "[screenshot]"

// MaxImageBytes caps one decoded image.
const MaxImageBytes = 4 << 20

// MaxHistory bounds the history one turn forwards (the app sends at most 50): the newest messages are kept.
const MaxHistory = 60

// Prompt is the system message of every turn. It is constant (no date, no per-turn data) so the model server's
// prefix cache hits on every turn.
//
//go:embed prompt.txt
var Prompt string

// Turn is one POST /v1/command/turn body.
type Turn struct {
	// Request is what the user asked for, as text.
	Request string `json:"request"`
	// Observation is the screen as text, read by the app.
	Observation string `json:"observation"`
	// History is the earlier turns of the same run. Observations already sent are not repeated in it: an earlier
	// user message holds only that turn's state lines and request.
	History []meeting.Message `json:"history"`
	// State is short lines from the app about the last turn; they lead the last user message.
	State []string `json:"state"`
	// Mode is "act" (the default) or "analyze".
	Mode string `json:"mode"`
	// Image is the optional screenshot of this turn.
	Image *Image `json:"image"`
}

// Image is a screenshot: Mime is image/jpeg or image/png, Data its standard base64.
type Image struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
}

// Chat is the chat request of the turn: Prompt, the history in order, then one user message.
func (t Turn) Chat() meeting.Request {
	var b strings.Builder
	n := len(t.Observation) + len(t.Request) + len(ScreenshotMarker) + 64
	for _, line := range t.State {
		n += len(line) + 1
	}
	b.Grow(n)
	for _, line := range t.State {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if t.Image != nil {
		b.WriteString(ScreenshotMarker)
		b.WriteByte('\n')
	}
	b.WriteString("OBSERVATION\n")
	b.WriteString(t.Observation)
	b.WriteString("\nEND OBSERVATION\n\nREQUEST: ")
	b.WriteString(t.Request)
	req := meeting.Request{System: Prompt, History: trimHistory(t.History), User: b.String(), MaxTokens: MaxTokens}
	if t.Image != nil {
		req.Image = &meeting.Image{Mime: t.Image.Mime, Data: t.Image.Data}
	}
	temp := ActTemperature // an action must be repeatable
	req.Temperature = &temp
	if t.Mode == ModeAnalyze {
		temp = AnalyzeTemperature
		req.Thinking = true
		req.MaxTokens = AnalyzeMaxTokens
	}
	return req
}

// trimHistory keeps the newest MaxHistory messages and never starts on an assistant message.
func trimHistory(h []meeting.Message) []meeting.Message {
	if len(h) > MaxHistory {
		h = h[len(h)-MaxHistory:]
	}
	for len(h) > 0 && h[0].Role == "assistant" {
		h = h[1:]
	}
	return h
}

// Splitter cuts streamed text into command lines: it splits on \n, trims \r and surrounding spaces and drops blank
// lines. The text of a line that has no newline yet waits until it arrives or Flush is called.
type Splitter struct{ tail string }

// Feed adds one chunk and returns the lines it completed.
func (s *Splitter) Feed(chunk string) []string {
	s.tail += chunk
	var out []string
	for {
		i := strings.IndexByte(s.tail, '\n')
		if i < 0 {
			return out
		}
		if line := strings.TrimSpace(s.tail[:i]); line != "" {
			out = append(out, line)
		}
		s.tail = s.tail[i+1:]
	}
}

// Flush returns the final line when the stream ended without a newline.
func (s *Splitter) Flush() []string {
	line := strings.TrimSpace(s.tail)
	s.tail = ""
	if line == "" {
		return nil
	}
	return []string{line}
}
