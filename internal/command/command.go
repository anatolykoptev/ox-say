// Package command is the daemon side of command mode: the constant system prompt, the layout of one turn's
// messages, and the splitter that turns the model's streamed text into command lines.
//
// Nothing here is logged: the observation, the request and the model's output are the user's screen.
package command

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// MaxTokens bounds one reply: a turn is a handful of short command lines.
const MaxTokens = 512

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
}

// Chat is the chat request of the turn: Prompt, the history in order, then one user message.
func (t Turn) Chat() meeting.Request {
	var b strings.Builder
	for _, line := range t.State {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "OBSERVATION\n%s\nEND OBSERVATION\n\nREQUEST: %s", t.Observation, t.Request)
	return meeting.Request{System: Prompt, History: t.History, User: b.String(), MaxTokens: MaxTokens}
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
