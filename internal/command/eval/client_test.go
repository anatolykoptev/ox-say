package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/command"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

var turn = command.Turn{
	Request:     "open Notes",
	Observation: "frontmost: Finder",
	History:     []meeting.Message{{Role: "user", Content: "earlier"}, {Role: "assistant", Content: "open Finder"}},
	State:       []string{"last: ok"},
}

func frame(w http.ResponseWriter, s string) {
	_, _ = io.WriteString(w, "data: "+s+"\n\n")
	w.(http.Flusher).Flush()
}

func delta(w http.ResponseWriter, text string) {
	enc, _ := json.Marshal(text)
	frame(w, fmt.Sprintf(`{"choices":[{"delta":{"content":%s}}]}`, enc))
}

func TestClient_ChatBodyIsTheDaemonsMessagesWithEvalSettings(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		if r.Header.Get("Authorization") != "Bearer k1" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		delta(w, "open No")
		time.Sleep(60 * time.Millisecond) // the first line completes now; the stream goes on for a while
		delta(w, "tes\npress \"1\"")
		frame(w, `{"choices":[],"usage":{"prompt_tokens":321,"completion_tokens":7}}`)
		frame(w, "[DONE]")
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL + "/v1/chat/completions", Model: "m", Key: "k1"}
	res, err := c.Run(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "open Notes\npress \"1\"" || res.PromptTokens != 321 || res.CompletionTokens != 7 {
		t.Fatalf("result = %+v", res)
	}
	if res.FirstLine < 55*time.Millisecond || res.FirstLine > res.Total {
		t.Fatalf("first line %v, total %v: the first line completes with the second chunk", res.FirstLine, res.Total)
	}
	want := turn.Chat()
	msgs := got["messages"].([]any)
	if len(msgs) != 2+len(turn.History) {
		t.Fatalf("%d messages", len(msgs))
	}
	if msgs[0].(map[string]any)["content"] != want.System || msgs[len(msgs)-1].(map[string]any)["content"] != want.User {
		t.Fatal("messages are not turn.Chat()")
	}
	kw, _ := got["chat_template_kwargs"].(map[string]any)
	opts, _ := got["stream_options"].(map[string]any)
	if got["temperature"] != float64(0) || got["stream"] != true || kw["enable_thinking"] != false || opts["include_usage"] != true || got["model"] != "m" {
		t.Fatalf("body = %v", got)
	}
}

func TestClient_RetriesBusyAndCountsThem(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) <= 2 {
			http.Error(w, `{"error":"echo of the prompt"}`, http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		delta(w, "done : ok\n")
		frame(w, "[DONE]")
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL + "/v1/chat/completions", Pauses: []time.Duration{time.Millisecond, time.Millisecond}}
	res, err := c.Run(context.Background(), turn)
	if err != nil || res.Retries != 2 || res.Text != "done : ok\n" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestClient_RetryAfterBeyondTheBudgetFailsWithoutWaiting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		http.Error(w, "busy", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL + "/v1/chat/completions", MaxWait: time.Second}
	start := time.Now()
	_, err := c.Run(context.Background(), turn)
	if err == nil || !strings.Contains(err.Error(), "would pass") || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestClient_ErrorDoesNotEchoTheBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "SECRET SCREEN TEXT", http.StatusInternalServerError)
	}))
	defer srv.Close()
	_, err := (&Client{URL: srv.URL + "/v1/chat/completions"}).Run(context.Background(), turn)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err = %v", err)
	}
}

func TestClient_DaemonRouteStreamsLines(t *testing.T) {
	var body command.Turn
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, s := range []string{"event: line\ndata: open Notes\n\n", "event: line\ndata: wait settle\n\n", "event: done\ndata: {\"lines\":2}\n\n"} {
			_, _ = io.WriteString(w, s)
		}
	}))
	defer srv.Close()
	res, err := (&Client{URL: srv.URL + "/v1/command/turn"}).Run(context.Background(), turn)
	if err != nil || res.Text != "open Notes\nwait settle" || res.PromptTokens != -1 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if body.Request != turn.Request || body.Observation != turn.Observation || len(body.History) != 2 {
		t.Fatalf("daemon body = %+v", body)
	}
}

func TestClient_DaemonHeldAndErrorAreErrors(t *testing.T) {
	for _, ev := range []string{"event: held\ndata: {\"reason\":\"model_busy\"}\n\n", "event: error\ndata: {\"error\":\"timeout\"}\n\n"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, ev) }))
		_, err := (&Client{URL: srv.URL + "/v1/command/turn"}).Run(context.Background(), turn)
		srv.Close()
		if err == nil {
			t.Errorf("%q was not an error", ev)
		}
	}
}

func TestClient_RejectsAnUnknownURLShape(t *testing.T) {
	if _, err := (&Client{URL: "http://127.0.0.1:1/"}).Run(context.Background(), turn); err == nil {
		t.Fatal("a URL that is neither route was accepted")
	}
}

func TestPrint_TableAndFailures(t *testing.T) {
	var b strings.Builder
	Print(&b, []Row{
		{ID: "a_ok", Res: Result{FirstLine: 120 * time.Millisecond, Total: 300 * time.Millisecond, PromptTokens: 900, CompletionTokens: 12}},
		{ID: "b_bad", Fails: []string{"no line matches x"}, Res: Result{Text: "open Notes", PromptTokens: -1, CompletionTokens: -1}},
		{ID: "c_err", Err: fmt.Errorf("status 500")},
	})
	out := b.String()
	for _, want := range []string{"a_ok", "PASS", "b_bad", "FAIL", "c_err", "ERROR", "no line matches x", "1/3 passed", "120", "900"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
