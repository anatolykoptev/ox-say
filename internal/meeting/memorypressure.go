package meeting

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// ErrMemoryPressure: the notes server refused a request because the Mac is short of memory — another app holds
// it. The refusal is transient (the server lowers its memory ceiling while the other app runs and raises it again
// after), so the Composer waits and asks again instead of losing the chunk. errors.Is matches *MemoryPressureError.
// A 507 whose binding is not "dynamic" (e.g. "static", "metal_cap") can never clear on its own: the request does
// not fit, so it is returned as the plain *StatusError and is not waited out.
var ErrMemoryPressure = errors.New("meeting: the notes server is short of memory")

// MemoryPressureError is a StatusError that is a memory refusal. Status keeps the code and the server's own
// sentence (never the raw body). Prefill is set when the server turned this one prompt away (HTTP 400): a smaller
// prompt may fit, so the Composer also halves the chunk. A 507 or 503 is the server's whole budget, not this
// prompt's size: it only waits. A 507 whose binding is not "dynamic" never clears and is not a MemoryPressureError.
type MemoryPressureError struct {
	Status  *StatusError
	Prefill bool
}

func (e *MemoryPressureError) Error() string {
	if e.Status.Detail == "" {
		return fmt.Sprintf("meeting: notes model is short of memory (%d)", e.Status.Code)
	}
	return fmt.Sprintf("meeting: notes model is short of memory (%d): %s", e.Status.Code, e.Status.Detail)
}

func (e *MemoryPressureError) Is(target error) bool { return target == ErrMemoryPressure }
func (e *MemoryPressureError) Unwrap() error        { return e.Status }

// memoryMarkers are the wordings oMLX v0.8.5 puts in a memory refusal's error fields (matched case-insensitively
// in memoryText): "memory guard" (omlx/server.py:1170 and :1172), "dynamic memory ceiling"
// (omlx/exceptions.py:533-536), "memory pressure" (omlx/server.py:1769-1775) and the omlx_code
// "prefill_memory_exceeded" / "prefill_memory_aborted" (omlx/server.py:1201-1205). llama.cpp sends none of them.
// The one place the wording lives.
var memoryMarkers = []string{"memory guard", "dynamic memory ceiling", "memory pressure", "prefill_memory"}

// staticCeiling matches oMLX's "does not fit under the <binding> memory ceiling" refusal, e.g. "static" or
// "metal_cap" (binding from omlx/exceptions.py:84-109).
var staticCeiling = regexp.MustCompile("does not fit under the (\\S+) memory ceiling")

// neverClears reports whether a 507 refusal can never clear on its own: the model does not fit under a static
// ceiling, not a dynamic one. No match (the aborted-before-scheduling wording, the empty body, a detail shape
// without the sentence) means false: the refusal may clear, so it is waited out as before.
func neverClears(detail string) bool {
	m := staticCeiling.FindStringSubmatch(strings.ToLower(detail))
	return m != nil && !strings.Contains(m[1], "dynamic")
}

// serverMessage is the server's whole message from its error fields, before any clipping: trim(type) + " " +
// fields(message) of {"error":{"type":..,"message":..}}; any other shape gives "". The one place the formula
// lives: errorDetail clips it, refusalMessage adds the top-level detail fallback (#782).
func serverMessage(data []byte) string {
	var b struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &b) != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimSpace(b.Error.Type) + " " + strings.Join(strings.Fields(b.Error.Message), " "))
}

// refusalMessage is the server's whole 507 message before any clipping, whatever shape its error has: the error
// fields serverMessage builds, else the top-level "detail" of a non-API answer (a string error, or no error at
// all, must not hide the sentence, #782). The never-clears decision reads this, never the capped Detail: a long
// model id can push the sentence past maxDetail (#761).
func refusalMessage(data []byte) string {
	if msg := serverMessage(data); msg != "" {
		return msg
	}
	return detailField(data)
}

// classifyStatus turns a non-200 answer into the error the chat call returns: a *MemoryPressureError for HTTP 507
// (whose binding is dynamic, its only transient use in oMLX is the memory ceiling) and for 400 or 503 whose
// error fields carry a memory marker; the plain *StatusError for everything else.
func classifyStatus(code int, data []byte) error {
	se := &StatusError{Code: code, Detail: errorDetail(data)}
	switch code {
	case http.StatusInsufficientStorage:
		if se.Detail == "" {
			se.Detail = clip(detailField(data))
		}
		// The decision is on the server's whole message, before the clip: a long model id can push the sentence
		// past maxDetail, and the capped Detail alone would miss it (#761). The Detail kept in se stays capped.
		if neverClears(refusalMessage(data)) {
			return se
		}
	case http.StatusBadRequest, http.StatusServiceUnavailable:
		if !hasMemoryMarker(data) {
			return se
		}
	default:
		return se
	}
	return &MemoryPressureError{Status: se, Prefill: code == http.StatusBadRequest}
}

// memoryText is the text of the fields oMLX writes its refusal into: error.message, error.type, error.code,
// error.omlx_code and the top-level detail of its non-API routes. The rest of the body is never read: it can echo
// the prompt, and a meeting about memory must not look like a refusal.
func memoryText(data []byte) string {
	var b struct {
		Error struct {
			Message  any `json:"message"`
			Type     any `json:"type"`
			Code     any `json:"code"`
			OmlxCode any `json:"omlx_code"`
		} `json:"error"`
		Detail any `json:"detail"`
	}
	if json.Unmarshal(data, &b) != nil {
		return ""
	}
	var parts []string
	for _, v := range []any{b.Error.Message, b.Error.Type, b.Error.Code, b.Error.OmlxCode, b.Detail} {
		if s, ok := v.(string); ok {
			parts = append(parts, s)
		}
	}
	return strings.ToLower(strings.Join(parts, " "))
}

func hasMemoryMarker(data []byte) bool {
	text := memoryText(data)
	for _, m := range memoryMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// detailField is the top-level "detail" string of a non-API oMLX answer, "" when absent.
func detailField(data []byte) string {
	var b struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(data, &b) != nil {
		return ""
	}
	return strings.Join(strings.Fields(b.Detail), " ")
}

// How long a chunk waits for memory. The sleeps double from memoryBackoffFirst to memoryBackoffMax and stop
// once memoryWaitCap has been spent on one chunk (its halves share it); the chunk is then lost as any failed one.
const (
	memoryBackoffFirst = 15 * time.Second
	memoryBackoffMax   = 60 * time.Second
	memoryWaitCap      = 5 * time.Minute
)

// memBudget is the wait one chunk and its halves may still spend.
type memBudget struct{ waited, step time.Duration }

// next is the next sleep, charged to the budget; ok is false once the cap is spent.
func (b *memBudget) next() (d time.Duration, ok bool) {
	if b.waited >= memoryWaitCap {
		return 0, false
	}
	if b.step == 0 {
		b.step = memoryBackoffFirst
	} else {
		b.step = min(b.step*2, memoryBackoffMax)
	}
	d = min(b.step, memoryWaitCap-b.waited)
	b.waited += d
	return d, true
}
