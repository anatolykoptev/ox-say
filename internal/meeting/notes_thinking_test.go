package meeting

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Extra top-level fields reach the wire beside chat_template_kwargs, and never replace a field the body already has.
// Mutation: marshalChatBody, ignore extra -> RED.
func TestHTTPChatSendsTheEnginesExtraThinkingFields(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	extra := map[string]any{"reasoning_effort": "none", "thinking_budget": 0, "max_tokens": 1}
	if _, err := (HTTPChat{BaseURL: srv.URL, Extra: extra}).Complete(context.Background(), Request{System: "s", User: "u", MaxTokens: 77}); err != nil {
		t.Fatal(err)
	}
	if got["reasoning_effort"] != "none" || got["thinking_budget"] != float64(0) {
		t.Fatalf("body = %v, want the extra thinking fields", got)
	}
	if kw, _ := got["chat_template_kwargs"].(map[string]any); kw["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs = %v, want enable_thinking:false kept", got["chat_template_kwargs"])
	}
	if got["max_tokens"] != float64(77) {
		t.Fatalf("max_tokens = %v: an extra field replaced one the body has", got["max_tokens"])
	}
}

// The merge-summary call carries the {"summary"} schema (the evaluated pipeline's -summary-schema) and its answer is read
// from that object; an answer that is not that object leaves the partial summaries as they were.
// Mutation: mergeSummary, send no Schema -> RED (isSummaryCall is false); read the raw text -> the unparsable row RED.
func TestMergeSummaryUsesTheSummarySchema(t *testing.T) {
	parts := []ChunkNotes{{Summary: "first part"}, {Summary: "second part"}}
	for name, tc := range map[string]struct{ reply, want string }{
		"an object":         {`{"summary":"Merged."}`, "Merged."},
		"plain text":        {"Merged.", "fallback"},
		"an empty summary":  {`{"summary":"  "}`, "fallback"},
		"an unknown shape":  {`{"text":"x"}`, "fallback"},
		"an oversized text": {`{"summary":"` + strings.Repeat("x", 2100) + `"}`, "fallback"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeChat{replies: []string{tc.reply}}
			got := Composer{NoGlean: true, Chat: f}.mergeSummary(context.Background(), parts, "fallback", "en")
			if len(f.reqs) != 1 || !isSummaryCall(f.reqs[0]) {
				t.Fatalf("requests = %+v, want one call with the {summary} schema", f.reqs)
			}
			if got != tc.want {
				t.Fatalf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}
