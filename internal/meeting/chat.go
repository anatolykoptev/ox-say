package meeting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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
}

func (e *StatusError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("meeting: notes model answered %d", e.Code)
	}
	return fmt.Sprintf("meeting: notes model answered %d: %s", e.Code, e.Detail)
}

// maxDetail caps the error message kept from the server, in characters.
const maxDetail = 200

// errorDetail reads llama-server's {"error":{"type":..,"message":..}}; any
// other body gives "".
func errorDetail(data []byte) string {
	var e struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &e) != nil {
		return ""
	}
	d := strings.TrimSpace(strings.TrimSpace(e.Error.Type) + " " + strings.Join(strings.Fields(e.Error.Message), " "))
	return clip(d)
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
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

const jsonSchemaFormat = "json_schema"

// newChatBody is the wire body of one completion request.
func newChatBody(r Request, model string) chatBody {
	body := chatBody{
		Messages:     []chatMessage{{"system", r.System}, {"user", r.User}},
		Model:        model,
		Temperature:  0.3,
		TopP:         0.9,
		CachePrompt:  true, // every call shares its system prompt; llama-server reuses the prefix
		MaxTokens:    r.MaxTokens,
		TemplateArgs: ThinkingOffTemplateArgs(),
	}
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
func (h HTTPChat) Body(r Request) ([]byte, error) {
	return marshalChatBody(newChatBody(r, h.Model), h.Extra)
}

// marshalChatBody is the wire JSON of body plus the engine's extra top-level fields (a field of body wins).
func marshalChatBody(body chatBody, extra map[string]any) ([]byte, error) {
	raw, err := json.Marshal(body)
	if err != nil || len(extra) == 0 {
		return raw, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	for k, v := range extra {
		if _, taken := m[k]; taken {
			continue
		}
		enc, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		m[k] = enc
	}
	return json.Marshal(m)
}

// Complete sends one system+user exchange. Thinking is switched off: the
// notes spike measured Qwen3.5 without it (chat_template_kwargs).
func (h HTTPChat) Complete(ctx context.Context, r Request) (string, error) {
	raw, err := h.Body(r)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.BaseURL+"/v1/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.Key != nil {
		key, err := h.Key()
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(key))
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	// A warned answer to a schema request is untrusted whatever its body says, so it is refused before the body is
	// read: a server that warned and then stalls must not hold the chunk until its deadline.
	if r.Schema != nil && resp.StatusCode == http.StatusOK && len(resp.Header.Values("Warning")) > 0 {
		return "", ErrUnenforcedSchema
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", classifyStatus(resp.StatusCode, data)
	}
	var out struct {
		Choices []struct {
			Message      chatMessage `json:"message"`
			FinishReason string      `json:"finish_reason"`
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
