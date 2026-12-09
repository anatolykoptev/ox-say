package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeSSE(t *testing.T, w http.ResponseWriter, events ...string) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		if _, err := io.WriteString(w, "data: "+event+"\n\n"); err != nil {
			t.Errorf("write SSE: %v", err)
			return
		}
	}
}

func TestStreamForwardsContentDeltasInOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeSSE(t, w,
			`{"choices":[{"delta":{"content":"one"},"finish_reason":null}]}`,
			`{"choices":[{"delta":{"content":"two"},"finish_reason":null}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
			`[DONE]`,
		)
	}))
	defer srv.Close()

	var got []string
	err := (HTTPChat{BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(delta string) {
		got = append(got, delta)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"one", "two"}) {
		t.Fatalf("deltas = %q, want one,two in order", got)
	}
}

func TestStreamNeverForwardsReasoning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeSSE(t, w,
			`{"choices":[{"delta":{"reasoning_content":"synthetic hidden reasoning"}}]}`,
			`{"choices":[{"delta":{"reasoning_content":"more hidden","content":"visible"}}]}`,
			`[DONE]`,
		)
	}))
	defer srv.Close()

	var got []string
	err := (HTTPChat{BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(delta string) {
		got = append(got, delta)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"visible"}) {
		t.Fatalf("deltas = %q, want only the content delta", got)
	}
	for _, delta := range got {
		if strings.Contains(delta, "hidden") || strings.Contains(delta, "reasoning") {
			t.Fatalf("reasoning reached onDelta: %q", got)
		}
	}
}

func TestStreamSendsTheSameBodyAsCompletePlusStream(t *testing.T) {
	var bodies []map[string]any
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		bodies = append(bodies, body)
		if len(bodies) == 2 {
			writeSSE(t, w, `{"choices":[{"delta":{"content":"ok"}}]}`, `[DONE]`)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	chat := HTTPChat{
		BaseURL: srv.URL,
		Model:   "synthetic-model",
		Key:     func() (string, error) { return "synthetic-key", nil },
		Extra:   map[string]any{"reasoning_effort": "none", "thinking_budget": 0},
	}
	req := Request{
		System:    "synthetic system",
		User:      "synthetic user",
		Schema:    map[string]any{"type": "object"},
		MaxTokens: 77,
		Assistant: "synthetic assistant",
		Then:      "synthetic follow-up",
	}
	if _, err := chat.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := chat.Stream(context.Background(), req, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	complete, stream := bodies[0], bodies[1]
	if _, ok := complete["stream"]; ok {
		t.Fatalf("Complete body has stream: %v", complete)
	}
	if stream["stream"] != true {
		t.Fatalf("Stream body stream = %v, want true", stream)
	}
	delete(stream, "stream")
	if !reflect.DeepEqual(complete, stream) {
		t.Fatalf("bodies differ beyond stream:\ncomplete %#v\nstream   %#v", complete, stream)
	}
	if !reflect.DeepEqual(auths, []string{"Bearer synthetic-key", "Bearer synthetic-key"}) {
		t.Fatalf("Authorization headers = %q", auths)
	}
}

func TestStreamCancelsTheRequestWithItsContext(t *testing.T) {
	entered := make(chan struct{})
	serverDone := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
			close(serverDone)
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
		errCh <- (HTTPChat{BaseURL: srv.URL}).Stream(ctx, Request{}, func(string) {})
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream request did not reach the server")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Stream after cancel = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stream did not return after its context was cancelled")
	}
	select {
	case <-serverDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the server request context was not cancelled")
	}
}

func TestStreamCancelInsideACallbackSkipsBufferedFrames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\"second\"}}]}\n\n"+
			"data: [DONE]\n\n")
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var got []string
	err := (HTTPChat{BaseURL: srv.URL}).Stream(ctx, Request{}, func(delta string) {
		got = append(got, delta)
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Stream after the first callback cancelled = %v, want context.Canceled", err)
	}
	if !reflect.DeepEqual(got, []string{"first"}) {
		t.Fatalf("deltas = %q, want only the first delta", got)
	}
}

func TestStreamNon200IsAStatusErrorWithoutTheBody(t *testing.T) {
	const marker = "raw-body-sensitive-text"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(marker))
	}))
	defer srv.Close()

	err := (HTTPChat{BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(string) {
		t.Error("onDelta called for a non-200 response")
	})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
		t.Fatalf("err = %v, want a StatusError 500", err)
	}
	if strings.Contains(err.Error(), marker) {
		t.Fatalf("the raw response body reached the error: %v", err)
	}
}

func TestStreamLengthIsTruncatedAfterTheDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeSSE(t, w,
			`{"choices":[{"delta":{"content":"cut"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"length"}]}`,
			`[DONE]`,
		)
	}))
	defer srv.Close()

	var got []string
	err := (HTTPChat{BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(delta string) {
		got = append(got, delta)
	})
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", err)
	}
	if !reflect.DeepEqual(got, []string{"cut"}) {
		t.Fatalf("deltas = %q, want the content before the length finish", got)
	}
}

func TestStreamWithoutDoneOrContentIsUnreadable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	defer srv.Close()

	err := (HTTPChat{BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(string) {})
	if !errors.Is(err, ErrUnreadableAnswer) {
		t.Fatalf("err = %v, want ErrUnreadableAnswer", err)
	}
}
