package meeting

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// HTTPChat speaks the OpenAI chat-completions protocol — llama-server's, and
// any compatible cloud endpoint's. BaseURL has no trailing slash.
//
// The caller must not set Client.Timeout: it caps the whole exchange, and a
// notes call on a slow CPU legitimately runs for many minutes. The Composer
// puts a deadline on every call through the request context instead.
type HTTPChat struct {
	BaseURL string
	// Model is the OpenAI model id, sent only when the endpoint wants one.
	Model string
	// Key returns the bearer token, read per call: the daemon rewrites the
	// local server's key file on every spawn.
	Key    func() (string, error)
	Client *http.Client
	// Extra is a set of top-level request fields the engine needs to honour "no thinking" (the backend decides them: see
	// notesBackend.ThinkingOff). They are added to every body and never override a field the body already has.
	Extra map[string]any
}

// ErrTruncated: the model stopped at the token limit, so its answer, structured
// or free text, is cut off. Complete returns the cut-off text together with
// it; a caller that needs a whole answer must treat the error as failure.
var ErrTruncated = errors.New("meeting: the model's answer hit the token limit")

// ErrUnenforcedSchema: the server answered a json_schema request without
// enforcing the schema, so the answer is untrusted text, not structured output.
// ErrUnreadableAnswer: the server answered 200 with a body that is not a chat completion the daemon can read.
var ErrUnreadableAnswer = errors.New("meeting: notes model sent an answer the daemon cannot read")

var ErrUnenforcedSchema = errors.New("meeting: the notes model did not enforce the response schema")

// StatusError: the model server answered with a status other than 200. Detail
// is the server's own error type and message, never the raw body: a body can
// echo the prompt, and the prompt is the user's meeting.
type StatusError struct {
	Code   int
	Detail string
	// RetryAfter is the server's Retry-After header in whole seconds; 0 when absent or not a number of seconds.
	RetryAfter time.Duration
}

func (e *StatusError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("meeting: notes model answered %d", e.Code)
	}
	return fmt.Sprintf("meeting: notes model answered %d: %s", e.Code, e.Detail)
}

// maxDetail caps the error message kept from the server, in characters.
const maxDetail = 200

// errorDetail reads llama-server's {"error":{"type":..,"message":..}} and clips the whole message; any
// other body gives "". The formula itself lives once, in serverMessage (#782).
func errorDetail(data []byte) string {
	return clip(serverMessage(data))
}

// clip caps a server's message at maxDetail characters.
func clip(d string) string {
	if utf8.RuneCountInString(d) > maxDetail {
		return string([]rune(d)[:maxDetail])
	}
	return d
}

type chatBody struct {
	Messages       []chatMessage  `json:"messages"`
	Model          string         `json:"model,omitempty"`
	Temperature    float64        `json:"temperature"`
	TopP           float64        `json:"top_p"`
	MaxTokens      int            `json:"max_tokens"`
	CachePrompt    bool           `json:"cache_prompt"`
	ResponseFormat map[string]any `json:"response_format,omitempty"`
	TemplateArgs   map[string]any `json:"chat_template_kwargs"`
	Stream         bool           `json:"stream,omitempty"`
}

// chatMessage is one request message. Content is a string, or the content parts of a message that carries an image.
type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// chatReply is the message of a non-streamed answer: its content is always text.
type chatReply struct {
	Content string `json:"content"`
}

type contentPart struct {
	Type     string         `json:"type"`
	Text     string         `json:"text,omitempty"`
	ImageURL *contentImgURL `json:"image_url,omitempty"`
}

type contentImgURL struct {
	URL string `json:"url"`
}

// imageSlot stands for the image's base64 in the marshalled body; spliceImage swaps the real bytes in, so the image is
// never copied through a string or the JSON encoder.
const imageSlot = "@@OX_IMAGE_BASE64@@"

// spliceImage replaces the last imageSlot in raw (the image part follows the user text, which may hold the same
// characters) with the image's base64, in one allocation.
func spliceImage(raw []byte, data []byte) []byte {
	i := bytes.LastIndex(raw, []byte(imageSlot))
	if i < 0 {
		return raw
	}
	out := make([]byte, 0, len(raw)-len(imageSlot)+len(data))
	out = append(out, raw[:i]...)
	out = append(out, data...)
	return append(out, raw[i+len(imageSlot):]...)
}

// userContent is the content of the final user message: plain text, or a text part and an image part.
func userContent(text string, img *Image) any {
	if img == nil {
		return text
	}
	return []contentPart{
		{Type: "text", Text: text},
		{Type: "image_url", ImageURL: &contentImgURL{URL: "data:" + img.Mime + ";base64," + imageSlot}},
	}
}

const jsonSchemaFormat = "json_schema"

// newChatBody is the wire body of one completion request.
func newChatBody(r Request, model string) chatBody {
	body := chatBody{
		Messages:     []chatMessage{{"system", r.System}},
		Model:        model,
		Temperature:  0.3,
		TopP:         0.9,
		CachePrompt:  true, // every call shares its system prompt; llama-server reuses the prefix
		MaxTokens:    r.MaxTokens,
		TemplateArgs: ThinkingOffTemplateArgs(),
	}
	if r.Temperature != nil {
		body.Temperature = *r.Temperature
	}
	if r.Thinking {
		body.TemplateArgs = map[string]any{"enable_thinking": true}
	}
	for _, m := range r.History {
		body.Messages = append(body.Messages, chatMessage{m.Role, m.Content})
	}
	body.Messages = append(body.Messages, chatMessage{"user", userContent(r.User, r.Image)})
	if r.Then != "" { // a continued exchange: the earlier messages stay byte-identical, so the prefix cache hits
		body.Messages = append(body.Messages, chatMessage{"assistant", r.Assistant}, chatMessage{"user", r.Then})
	}
	if r.Schema != nil {
		body.ResponseFormat = map[string]any{
			"type":           jsonSchemaFormat,
			jsonSchemaFormat: map[string]any{"name": "notes", "strict": true, "schema": r.Schema},
		}
	}
	return body
}

// ThinkingOffTemplateArgs is the chat_template_kwargs value every notes request carries; the engine's readiness probe and
// the liveness probe build theirs from it, so no request defines "thinking off" on its own.
func ThinkingOffTemplateArgs() map[string]any { return map[string]any{"enable_thinking": false} }

// ThinkingOffFields is the whole thinking-off part of a request as top-level fields: chat_template_kwargs plus the
// engine's extra fields (notesBackend.ThinkingOff). A probe adds its own model, messages and limits to it.
func ThinkingOffFields(extra map[string]any) map[string]any {
	out := map[string]any{"chat_template_kwargs": ThinkingOffTemplateArgs()}
	for k, v := range extra {
		if _, taken := out[k]; !taken {
			out[k] = v
		}
	}
	return out
}

// Body is the wire JSON of one completion request exactly as Complete sends it, extra fields included.
func (h HTTPChat) Body(r Request) ([]byte, error) { return h.body(r, false) }

// body is Body with stream:true when asked. The stream field is part of the body, so an engine extra cannot switch it back off.
func (h HTTPChat) body(r Request, stream bool) ([]byte, error) {
	extra := h.Extra
	if r.Thinking {
		extra = nil // the engine's extras switch reasoning off
	}
	b := newChatBody(r, h.Model)
	b.Stream = stream
	raw, err := marshalChatBody(b, extra)
	if err != nil || r.Image == nil {
		return raw, err
	}
	return spliceImage(raw, r.Image.Data), nil
}

// has reports whether the body already carries the top-level field k: an engine extra never replaces one.
func (b chatBody) has(k string) bool {
	switch k {
	case "messages", "temperature", "top_p", "max_tokens", "cache_prompt", "chat_template_kwargs":
		return true
	case "model":
		return b.Model != ""
	case "response_format":
		return b.ResponseFormat != nil
	case "stream":
		return b.Stream
	}
	return false
}

// marshalChatBody is the wire JSON of body plus the engine's extra top-level fields (a field of body wins). The body is
// marshalled once and the extras are spliced in before its closing brace: a request carries the whole transcript, and a
// screenshot, so it is never decoded and encoded again.
func marshalChatBody(body chatBody, extra map[string]any) ([]byte, error) {
	raw, err := json.Marshal(body)
	if err != nil || len(extra) == 0 {
		return raw, err
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		if !body.has(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	raw = raw[:len(raw)-1] // the closing brace; the body always has fields before it
	for _, k := range keys {
		name, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		enc, err := json.Marshal(extra[k])
		if err != nil {
			return nil, err
		}
		raw = append(append(append(append(raw, ','), name...), ':'), enc...)
	}
	return append(raw, '}'), nil
}

func (h HTTPChat) send(ctx context.Context, r Request, raw []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.BaseURL+"/v1/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.Key != nil {
		key, err := h.Key()
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(key))
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	// A warned answer to a schema request is untrusted whatever its body says, so it is refused before the body is
	// read: a server that warned and then stalls must not hold the chunk until its deadline.
	if r.Schema != nil && resp.StatusCode == http.StatusOK && len(resp.Header.Values("Warning")) > 0 {
		_ = resp.Body.Close()
		return nil, ErrUnenforcedSchema
	}
	if resp.StatusCode != http.StatusOK {
		data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		err = classifyStatus(resp.StatusCode, data)
		var se *StatusError
		if secs, convErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); convErr == nil && secs > 0 && errors.As(err, &se) {
			se.RetryAfter = time.Duration(secs) * time.Second
		}
		return nil, err
	}
	return resp, nil
}

// Complete sends one system+user exchange. Thinking is switched off: the
// notes spike measured Qwen3.5 without it (chat_template_kwargs).
func (h HTTPChat) Complete(ctx context.Context, r Request) (string, error) {
	raw, err := h.Body(r)
	if err != nil {
		return "", err
	}
	resp, err := h.send(ctx, r, raw)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			Message      chatReply `json:"message"`
			FinishReason string    `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Choices) == 0 {
		// A memory refusal under a 200 is about this prompt's prefill, so it is reported as a 400:
		// the Composer halves the chunk, exactly as for the same body under a real 400.
		if hasMemoryMarker(data) {
			return "", classifyStatus(http.StatusBadRequest, data)
		}
		return "", ErrUnreadableAnswer
	}
	if out.Choices[0].FinishReason == "length" {
		return out.Choices[0].Message.Content, ErrTruncated
	}
	return out.Choices[0].Message.Content, nil
}

// Bounds of one streamed answer, all in bytes. A server or model that outgrows one ends the call with a typed error
// instead of growing a buffer without limit.
const (
	streamFrameMax   = 64 << 10  // one SSE line, newline included
	streamContentMax = 256 << 10 // all content deltas of one answer together
	hintLineMax      = 16 << 10  // the unterminated tail HintGate holds while a hint line has no newline yet
)

// ErrStreamTooLarge: one SSE frame or the answer's content outgrew its bound (streamFrameMax, streamContentMax).
var ErrStreamTooLarge = errors.New("meeting: the streamed answer is too large")

// ErrHintLineTooLong: a hint reply line outgrew hintLineMax without a newline.
var ErrHintLineTooLong = errors.New("meeting: a hint reply line is too long")

// ErrStreamServerError: the server sent an error object inside the stream. The error carries the server's own type
// and message (clipped, as StatusError.Detail), never the raw frame: a frame can echo the prompt.
var ErrStreamServerError = errors.New("meeting: the model reported an error mid-stream")

type streamChunk struct {
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

type streamState struct {
	content   bool
	truncated bool
	bytes     int
}

// streamLine handles one SSE line. done means the terminal [DONE] arrived. Malformed JSON in a data line makes the
// whole answer unreadable; event names, comments and blank lines are not content.
func streamLine(ctx context.Context, line string, onDelta func(string), state *streamState) (done bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "data:") {
		return false, nil
	}
	data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if data == "" {
		return false, nil
	}
	if data == "[DONE]" {
		return true, nil
	}
	var chunk streamChunk
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return false, ErrUnreadableAnswer
	}
	// An error envelope has no choices; it is checked first so it is never skipped as an empty chunk, and it fails the
	// call even after content was forwarded.
	if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
		if detail := errorDetail([]byte(data)); detail != "" {
			return false, fmt.Errorf("%w: %s", ErrStreamServerError, detail)
		}
		return false, ErrStreamServerError
	}
	if len(chunk.Choices) == 0 {
		return false, nil
	}
	choice := chunk.Choices[0]
	if choice.Delta.Content != "" {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		state.bytes += len(choice.Delta.Content)
		if state.bytes > streamContentMax {
			return false, fmt.Errorf("%w: content over %d bytes", ErrStreamTooLarge, streamContentMax)
		}
		state.content = true
		onDelta(choice.Delta.Content)
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if choice.FinishReason == "length" {
		state.truncated = true
	}
	return false, nil
}

func readChatStream(ctx context.Context, body io.Reader, onDelta func(string)) error {
	// The reader's buffer is the frame bound: ReadSlice never grows it, so a frame without a newline fails with
	// bufio.ErrBufferFull once it fills streamFrameMax.
	reader := bufio.NewReaderSize(body, streamFrameMax)
	state := &streamState{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		slice, readErr := reader.ReadSlice('\n')
		if errors.Is(readErr, bufio.ErrBufferFull) {
			return fmt.Errorf("%w: an SSE frame over %d bytes", ErrStreamTooLarge, streamFrameMax)
		}
		line := string(slice)
		if len(line) > 0 {
			done, err := streamLine(ctx, line, onDelta, state)
			if err != nil {
				return err
			}
			if done {
				if err := ctx.Err(); err != nil {
					return err
				}
				if state.truncated {
					return ErrTruncated
				}
				return nil
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			if err := ctx.Err(); err != nil {
				return err
			}
			if state.truncated {
				return ErrTruncated
			}
			if !state.content {
				return ErrUnreadableAnswer
			}
			return nil
		}
		return readErr
	}
}

// Stream sends the same chat completion as Complete with stream:true and forwards only content deltas. Reasoning
// deltas are part of the server's JSON objects but are never passed to onDelta.
func (h HTTPChat) Stream(ctx context.Context, r Request, onDelta func(string)) error {
	raw, err := h.body(r, true)
	if err != nil {
		return err
	}
	resp, err := h.send(ctx, r, raw)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := readChatStream(ctx, resp.Body, onDelta); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}
