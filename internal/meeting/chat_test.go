package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The request carries what the spike measured: thinking off, the schema as a
// json_schema response format, the bearer key.
// Mutation: internal/meeting/chat.go Complete, delete the TemplateArgs line ->
// RED (Qwen3.5 would think before answering and blow the token budget).
func TestHTTPChatSendsThinkingOffSchemaAndKey(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"summary\":\"x\"}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	c := HTTPChat{BaseURL: srv.URL, Key: func() (string, error) { return "k1", nil }}
	out, err := c.Complete(context.Background(), Request{System: "s", User: "u", Schema: map[string]any{"type": "object"}, MaxTokens: 100})
	if err != nil || out != `{"summary":"x"}` {
		t.Fatalf("Complete = %q, %v", out, err)
	}
	if auth != "Bearer k1" {
		t.Errorf("Authorization = %q", auth)
	}
	args, _ := got["chat_template_kwargs"].(map[string]any)
	if args["enable_thinking"] != false {
		t.Errorf("chat_template_kwargs = %v, want enable_thinking false", got["chat_template_kwargs"])
	}
	rf, _ := got["response_format"].(map[string]any)
	if rf["type"] != "json_schema" {
		t.Errorf("response_format = %v", got["response_format"])
	}
}

func TestHTTPChatErrors(t *testing.T) {
	status, body := http.StatusServiceUnavailable, "loading"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := HTTPChat{BaseURL: srv.URL}
	if _, err := c.Complete(context.Background(), Request{}); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("a 503 must be an error naming the status: %v", err)
	}
	status, body = http.StatusOK, `{"choices":[{"message":{"content":"{\"summ"},"finish_reason":"length"}]}`
	if _, err := c.Complete(context.Background(), Request{Schema: map[string]any{}}); err != ErrTruncated {
		t.Fatalf("a structured answer cut at the token limit = %v, want ErrTruncated", err)
	}
}

// A 200 whose only signal is the Warning header is not structured output: the
// schema request fails closed, while a free-text request may use the answer.
// Mutation: internal/meeting/chat.go Complete, delete the Warning check -> RED.
func TestHTTPChatUnenforcedSchemaFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Warning", `299 - "response_format json_schema not enforced"`)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	c := HTTPChat{BaseURL: srv.URL}
	if _, err := c.Complete(context.Background(), Request{Schema: map[string]any{"type": "object"}}); !errors.Is(err, ErrUnenforcedSchema) {
		t.Errorf("a schema answer with an unenforced-schema Warning = %v, want ErrUnenforcedSchema", err)
	}
	if _, err := c.Complete(context.Background(), Request{}); err != nil {
		t.Errorf("the same Warning on a free-text answer = %v, want no error", err)
	}
}

// The OpenAI model id travels only when the endpoint needs one: llama-server's
// local single-model endpoint must not see the key at all.
// Mutation: internal/meeting/chat.go Complete, delete the Model assignment -> RED on the set case.
func TestHTTPChatSendsModelOnlyWhenSet(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got map[string]any
		_ = json.NewDecoder(r.Body).Decode(&got)
		bodies = append(bodies, got)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	if _, err := (HTTPChat{BaseURL: srv.URL, Model: "x"}).Complete(context.Background(), Request{}); err != nil {
		t.Fatal(err)
	}
	if _, err := (HTTPChat{BaseURL: srv.URL}).Complete(context.Background(), Request{}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	if bodies[0]["model"] != "x" {
		t.Errorf("model field with Model set = %v, want %q", bodies[0]["model"], "x")
	}
	if _, ok := bodies[1]["model"]; ok {
		t.Errorf("model field with Model empty = %v, want the key absent", bodies[1]["model"])
	}
}

// The Warning header decides before the body is read: a server that warned and
// then stalls must still fail closed, not hold the chunk until its deadline.
// Mutation: internal/meeting/chat.go Complete, move the Warning check back
// below io.ReadAll -> RED (the stalled body ends in a deadline error).
func TestHTTPChatWarningDecidesBeforeTheBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Warning", `299 - "response_format json_schema not enforced"`)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done() // the body never comes
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := HTTPChat{BaseURL: srv.URL}.Complete(ctx, Request{Schema: map[string]any{"type": "object"}})
	if !errors.Is(err, ErrUnenforcedSchema) {
		t.Fatalf("a warned 200 with a stalled body = %v, want ErrUnenforcedSchema", err)
	}
}

func TestCompleteReturnsTheContextErrorWhenCancelled(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := (HTTPChat{BaseURL: srv.URL}).Complete(ctx, Request{})
		errCh <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the complete request did not reach the server")
	}
	cancel()
	select {
	case err := <-errCh:
		if err != context.Canceled {
			t.Fatalf("Complete after cancel = %#v, want exactly context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Complete did not return after its context was cancelled")
	}
}

// Mutation: chat.go Complete, return errors.New("x") instead of ErrUnreadableAnswer -> this test fails.
func TestCompleteNamesAnUnreadableAnswer(t *testing.T) {
	for _, body := range []string{`not json at all`, `{"choices":[]}`, `{}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		c := HTTPChat{BaseURL: srv.URL}
		_, err := c.Complete(context.Background(), Request{})
		srv.Close()
		if !errors.Is(err, ErrUnreadableAnswer) {
			t.Fatalf("body %s: err = %v, want ErrUnreadableAnswer", body, err)
		}
	}
}
