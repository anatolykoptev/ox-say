package meeting

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Server answers the HTTPChat tests replay. The memory ones are oMLX v0.8.4's own wording and body shapes
// (github.com/jundot/omlx, tag v0.8.4); the others are what llama-server and a generic endpoint send.
const (
	// omlx/server.py:1171-1174 (the prefix and the advice) around the scheduler's estimate (omlx/scheduler.py:13324);
	// OpenAI body shape from server.py:1002-1011 and :1215-1226 (omlx_code, estimated/limit bytes).
	omlxPrefillRejected = `{"type":"error","error":{"message":"oMLX prefill memory guard rejected this prompt: ` +
		`Prefill would require ~16.16GB peak (current 9.20GB + KV+SDPA 6.96GB) over the 16.03GB limit. ` +
		`To continue, set Memory Guard to aggressive, raise the custom memory guard ceiling, free system memory, ` +
		`or compact/reduce context.","type":"invalid_request_error","param":null,"code":"prefill_memory_exceeded",` +
		`"omlx_code":"prefill_memory_exceeded","estimated_bytes":17352000000,"limit_bytes":17211000000}}`
	// omlx/server.py:1169 (a request admitted, then killed mid-prefill by the process memory enforcer).
	omlxPrefillAborted = `{"type":"error","error":{"message":"oMLX memory guard aborted this request mid-prefill: ` +
		`usage crossed the hard watermark.","type":"invalid_request_error","param":null,` +
		`"code":"prefill_memory_aborted","omlx_code":"prefill_memory_aborted"}}`
	// omlx/exceptions.py:533-538 via the 507 mapping at omlx/server.py:1594; the dynamic label comes from
	// omlx/exceptions.py:84-109.
	omlxModelDoesNotFit = `{"error":{"message":"Model 'notes' (5.10GB) does not fit under the dynamic memory ceiling ` +
		`(4.25GB). Free system memory or raise memory_guard_tier (safe, balanced, aggressive).",` +
		`"type":"server_error","param":null,"code":null}}`
	// omlx/server.py:1752-1758, a 507 raised while the enforcer asks the model to unload.
	omlxAbortedBeforeScheduling = `{"error":{"message":"Request aborted before scheduling because process memory ` +
		`pressure requested this model to unload. Retry with a shorter context or after memory pressure drops.",` +
		`"type":"server_error","param":null,"code":null}}`
	// The same 507 on a non-API route: omlx/server.py:1022 answers {"detail": message}.
	omlxDetailShape = `{"detail":"Model 'notes' (5.10GB) does not fit under the dynamic memory ceiling (4.25GB)."}`

	// llama-server: a prompt past the context window (not memory), and its busy answer.
	llamaContextExceeded = `{"error":{"code":400,"message":"the request exceeds the available context size, try increasing it","type":"exceed_context_size_error"}}`
	llamaLoading         = `{"error":{"code":503,"message":"Loading model","type":"unavailable_error"}}`
)

func serveStatus(t *testing.T, code int, body string) HTTPChat {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return HTTPChat{BaseURL: srv.URL}
}

// A memory refusal is typed so the Composer can wait it out instead of losing the chunk.
// Mutation: internal/meeting/chat.go Complete, return the plain StatusError for every non-200 -> RED.
func TestHTTPChatClassifiesMemoryPressure(t *testing.T) {
	cases := []struct {
		name        string
		code        int
		body        string
		wantPrefill bool
	}{
		{"507 model does not fit under the dynamic ceiling", 507, omlxModelDoesNotFit, false},
		{"507 aborted before scheduling", 507, omlxAbortedBeforeScheduling, false},
		{"507 in the detail shape", 507, omlxDetailShape, false},
		{"507 with an empty body", 507, "", false},
		{"400 prefill rejected", 400, omlxPrefillRejected, true},
		{"400 aborted mid-prefill", 400, omlxPrefillAborted, true},
		{"503 with the memory-pressure wording", 503, omlxAbortedBeforeScheduling, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := serveStatus(t, tc.code, tc.body).Complete(context.Background(), Request{})
			if !errors.Is(err, ErrMemoryPressure) {
				t.Fatalf("Complete = %v, want ErrMemoryPressure", err)
			}
			var mp *MemoryPressureError
			if !errors.As(err, &mp) || mp.Prefill != tc.wantPrefill {
				t.Fatalf("MemoryPressureError = %+v, want Prefill %v", mp, tc.wantPrefill)
			}
			var se *StatusError
			if !errors.As(err, &se) || se.Code != tc.code {
				t.Fatalf("the status must stay reachable through the error: %v", err)
			}
		})
	}
}

// Only oMLX's memory wording makes a 400 or 503 a memory refusal: llama.cpp never sends these, and a
// context-size 400, a loading 503 and a 500 behave as before — a plain StatusError, no wait, no split.
// Mutation: internal/meeting/memorypressure.go, make hasMemoryMarker return true -> RED.
func TestHTTPChatLeavesOtherFailuresAlone(t *testing.T) {
	cases := []struct {
		name string
		code int
		body string
	}{
		{"400 context exceeded", 400, llamaContextExceeded},
		{"400 plain text", 400, "bad request"},
		{"503 loading", 503, llamaLoading},
		{"500 with a memory word in the prompt echo", 500, `{"error":{"message":"memory guard","type":"server_error"}}`},
		{"400 whose marker sits outside the error fields", 400, `{"error":{"message":"bad json","type":"invalid_request_error"},"echo":"the memory guard"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := serveStatus(t, tc.code, tc.body).Complete(context.Background(), Request{})
			var se *StatusError
			if !errors.As(err, &se) || se.Code != tc.code {
				t.Fatalf("Complete = %v, want the plain StatusError %d", err, tc.code)
			}
			if errors.Is(err, ErrMemoryPressure) {
				t.Fatalf("%d %q must not be memory pressure", tc.code, tc.body)
			}
		})
	}
}

// The wrapped error carries the server's words, never the raw body.
func TestMemoryPressureErrorCarriesTheServerText(t *testing.T) {
	_, err := serveStatus(t, 507, omlxModelDoesNotFit).Complete(context.Background(), Request{})
	if msg := err.Error(); !strings.Contains(msg, "507") || !strings.Contains(msg, "dynamic memory ceiling (4.25GB)") {
		t.Fatalf("error = %q, want the status and the server's sentence", msg)
	}
}

// oMLX commits a 200 once a non-streaming request runs past ~2 s, so a memory abort after that point arrives as
// the error JSON under the 200. The refusal is reported as a 400 (prefill): the Composer halves the chunk.
// Mutation: internal/meeting/chat.go Complete, delete the hasMemoryMarker branch -> RED.
func TestHTTPChatReadsAMemoryRefusalUnderA200(t *testing.T) {
	t.Run("aborted mid-prefill", func(t *testing.T) {
		_, err := serveStatus(t, 200, omlxPrefillAborted).Complete(context.Background(), Request{})
		if !errors.Is(err, ErrMemoryPressure) {
			t.Fatalf("Complete = %v, want ErrMemoryPressure", err)
		}
		var mp *MemoryPressureError
		if !errors.As(err, &mp) || mp.Prefill != true {
			t.Fatalf("MemoryPressureError = %+v, want Prefill true", mp)
		}
	})
	t.Run("rejected by the guard", func(t *testing.T) {
		_, err := serveStatus(t, 200, omlxPrefillRejected).Complete(context.Background(), Request{})
		if !errors.Is(err, ErrMemoryPressure) {
			t.Fatalf("Complete = %v, want ErrMemoryPressure", err)
		}
		var mp *MemoryPressureError
		if !errors.As(err, &mp) || mp.Prefill != true {
			t.Fatalf("MemoryPressureError = %+v, want Prefill true", mp)
		}
	})
	t.Run("error body without a memory marker", func(t *testing.T) {
		_, err := serveStatus(t, 200, `{"error":{"message":"boom","type":"server_error"}}`).Complete(context.Background(), Request{})
		if !errors.Is(err, ErrUnreadableAnswer) {
			t.Fatalf("Complete = %v, want ErrUnreadableAnswer", err)
		}
		if errors.Is(err, ErrMemoryPressure) {
			t.Fatalf("Complete = %v, must not be memory pressure", err)
		}
	})
	t.Run("marker outside the error fields", func(t *testing.T) {
		_, err := serveStatus(t, 200, `{"choices":[],"echo":"the memory guard"}`).Complete(context.Background(), Request{})
		if !errors.Is(err, ErrUnreadableAnswer) {
			t.Fatalf("Complete = %v, want ErrUnreadableAnswer", err)
		}
	})
}

// The same 507 wording with the static bindings instead of "dynamic".
const (
	omlxModelDoesNotFitStatic = `{"error":{"message":"Model 'notes' (5.10GB) does not fit under the static memory ceiling ` +
		`(4.25GB). Free system memory or raise memory_guard_tier (safe, balanced, aggressive).",` +
		`"type":"server_error","param":null,"code":null}}`
	omlxModelDoesNotFitMetalCap = `{"error":{"message":"Model 'notes' (5.10GB) does not fit under the metal_cap memory ceiling ` +
		`(4.25GB). Free system memory or raise memory_guard_tier (safe, balanced, aggressive).",` +
		`"type":"server_error","param":null,"code":null}}`
)

// A 507 whose binding is not dynamic can never clear: the Composer must lose the chunk at once, not wait it out.
func TestHTTPChatAModelThatNeverFitsIsNotMemoryPressure(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"static", omlxModelDoesNotFitStatic},
		{"metal_cap", omlxModelDoesNotFitMetalCap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := serveStatus(t, 507, tc.body).Complete(context.Background(), Request{})
			var se *StatusError
			if !errors.As(err, &se) || se.Code != 507 {
				t.Fatalf("Complete = %v, want the plain StatusError 507", err)
			}
			if errors.Is(err, ErrMemoryPressure) {
				t.Fatalf("Complete = %v, want no ErrMemoryPressure", err)
			}
			if !strings.Contains(err.Error(), "does not fit under the") || !strings.Contains(err.Error(), "memory ceiling (4.25GB)") {
				t.Fatalf("error = %q, want the server's sentence", err)
			}
		})
	}
}
