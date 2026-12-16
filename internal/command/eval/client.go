package eval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/anatolykoptev/ox-say/internal/command"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// Result is one case's run.
type Result struct {
	Text string
	// FirstLine is the time until the first complete line; Total until the stream ended.
	FirstLine, Total time.Duration
	// PromptTokens and CompletionTokens are -1 when the endpoint did not report usage (the daemon route never does).
	PromptTokens, CompletionTokens int
	// Retries counts 429/503 answers waited out before the reply started.
	Retries int
}

// Client sends a turn to a running daemon (URL ends in /v1/command/turn) or straight to a chat-completions endpoint
// (URL ends in /chat/completions). Both carry the same messages: command.Turn.Chat(). The chat-completions path adds
// what an eval needs to be repeatable: temperature 0, thinking off, usage in the stream.
type Client struct {
	URL, Model, Key string
	HTTP            *http.Client
	// Pauses are the waits before each retry of a busy server; nil means the defaults. A longer Retry-After wins.
	Pauses []time.Duration
	// MaxWait caps the total time spent waiting on a busy server; 0 means 90 s.
	MaxWait time.Duration
}

var defaultPauses = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second}

const (
	daemonSuffix = "/v1/command/turn"
	chatSuffix   = "/chat/completions"
)

// Run sends one turn and reads the whole reply.
func (c *Client) Run(ctx context.Context, t command.Turn) (Result, error) {
	var path string
	var body []byte
	var err error
	switch {
	case strings.HasSuffix(c.URL, daemonSuffix):
		path, body, err = "daemon", daemonBody(t), nil
	case strings.HasSuffix(c.URL, chatSuffix):
		path = "chat"
		body, err = c.chatBody(t)
	default:
		return Result{}, fmt.Errorf("eval url %q must end in %s or %s", c.URL, daemonSuffix, chatSuffix)
	}
	if err != nil {
		return Result{}, err
	}
	pauses, maxWait := c.Pauses, c.MaxWait
	if pauses == nil {
		pauses = defaultPauses
	}
	if maxWait == 0 {
		maxWait = 90 * time.Second
	}
	var waited time.Duration
	for attempt := 0; ; attempt++ {
		resp, err := c.post(ctx, body)
		if err != nil {
			return Result{}, err
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			_ = resp.Body.Close()
			if attempt >= len(pauses) {
				return Result{}, fmt.Errorf("server busy (%d) after %d retries", resp.StatusCode, attempt)
			}
			wait := max(pauses[attempt], retryAfter)
			if waited+wait > maxWait {
				return Result{}, fmt.Errorf("server busy (%d): the next wait would pass %s", resp.StatusCode, maxWait)
			}
			waited += wait
			if err := sleep(ctx, wait); err != nil {
				return Result{}, err
			}
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return Result{}, fmt.Errorf("status %d", resp.StatusCode) // the body can echo the prompt: never print it
		}
		// The clock of a case starts when the request that is answered goes out, so busy waits are not latency.
		begin := time.Now()
		res := Result{PromptTokens: -1, CompletionTokens: -1, Retries: attempt}
		if path == "daemon" {
			err = readDaemonStream(resp.Body, begin, &res)
		} else {
			err = readChatStream(resp.Body, begin, &res)
		}
		return res, err
	}
}

func (c *Client) post(ctx context.Context, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	return hc.Do(req)
}

func parseRetryAfter(v string) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	return 0
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func daemonBody(t command.Turn) []byte {
	if t.History == nil {
		t.History = []meeting.Message{}
	}
	if t.State == nil {
		t.State = []string{}
	}
	raw, _ := json.Marshal(t)
	return raw
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (c *Client) chatBody(t command.Turn) ([]byte, error) {
	req := t.Chat()
	msgs := []chatMessage{{"system", req.System}}
	for _, m := range req.History {
		msgs = append(msgs, chatMessage(m))
	}
	msgs = append(msgs, chatMessage{"user", req.User})
	body := map[string]any{
		"messages":             msgs,
		"temperature":          0,
		"max_tokens":           req.MaxTokens,
		"stream":               true,
		"stream_options":       map[string]any{"include_usage": true},
		"cache_prompt":         true,
		"chat_template_kwargs": meeting.ThinkingOffTemplateArgs(),
	}
	if c.Model != "" {
		body["model"] = c.Model
	}
	return json.Marshal(body)
}

// readFrames calls frame for each SSE event (name may be empty) until the stream ends.
func readFrames(r io.Reader, frame func(name, data string) (stop bool, err error)) error {
	rd := bufio.NewReaderSize(r, 64<<10)
	var name, data string
	for {
		line, err := rd.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(line[len("event:"):])
		case strings.HasPrefix(line, "data:"):
			data = strings.TrimSpace(line[len("data:"):])
		case line == "" && (name != "" || data != ""):
			stop, ferr := frame(name, data)
			name, data = "", ""
			if ferr != nil || stop {
				return ferr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func readChatStream(r io.Reader, begin time.Time, res *Result) error {
	var text strings.Builder
	var split command.Splitter
	err := readFrames(r, func(_, data string) (bool, error) {
		if data == "[DONE]" {
			return true, nil
		}
		var f struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
			} `json:"usage"`
			Error *struct{} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &f); err != nil {
			return false, errors.New("unreadable stream frame")
		}
		if f.Error != nil {
			return false, errors.New("the model server sent an error frame")
		}
		if f.Usage != nil {
			res.PromptTokens, res.CompletionTokens = f.Usage.Prompt, f.Usage.Completion
		}
		for _, ch := range f.Choices {
			if ch.Delta.Content == "" {
				continue
			}
			text.WriteString(ch.Delta.Content)
			if len(split.Feed(ch.Delta.Content)) > 0 && res.FirstLine == 0 {
				res.FirstLine = time.Since(begin)
			}
		}
		return false, nil
	})
	res.Total = time.Since(begin)
	if res.FirstLine == 0 {
		res.FirstLine = res.Total
	}
	res.Text = text.String()
	return err
}

func readDaemonStream(r io.Reader, begin time.Time, res *Result) error {
	var lines []string
	var failure error
	err := readFrames(r, func(name, data string) (bool, error) {
		switch name {
		case "line":
			if len(lines) == 0 {
				res.FirstLine = time.Since(begin)
			}
			lines = append(lines, data)
		case "done":
			return true, nil
		case "held", "error":
			failure = fmt.Errorf("daemon sent %s %s", name, data)
			return true, nil
		}
		return false, nil
	})
	res.Total = time.Since(begin)
	if res.FirstLine == 0 {
		res.FirstLine = res.Total
	}
	res.Text = strings.Join(lines, "\n")
	if err == nil {
		err = failure
	}
	return err
}
