package meeting

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A 507 whose model id is long enough to push the refusal sentence past the clip is still decided permanent: the
// decision reads the server's whole message (error.message, and the top-level detail shape), while the Detail kept
// in the *StatusError stays capped at maxDetail. A dynamic ceiling stays transient at any model id length.
// Mutation: internal/meeting/memorypressure.go classifyStatus, decide on se.Detail instead of
// refusalMessage(data) (clip before deciding) -> RED (the long-id static 507 is classified transient).
func TestClassifyStatusDecidesA507OnTheWholeMessage(t *testing.T) {
	longID := strings.Repeat("m", 300)
	refusal := func(binding string) string {
		return `{"error":{"message":"Model '` + longID + `' (5.10GB) does not fit under the ` + binding +
			` memory ceiling (4.25GB). Free system memory or raise memory_guard_tier (safe, balanced, aggressive).",` +
			`"type":"server_error","param":null,"code":null}}`
	}
	detailShape := `{"detail":"Model '` + longID + `' (5.10GB) does not fit under the static memory ceiling (4.25GB)."}`

	// The sentence sits past char maxDetail in the clipped Detail, so only the whole message can see it.
	permanent := func(t *testing.T, name, body string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			err := classifyStatus(507, []byte(body))
			var se *StatusError
			if !errors.As(err, &se) || se.Code != 507 {
				t.Fatalf("classifyStatus = %v, want the plain StatusError 507", err)
			}
			if errors.Is(err, ErrMemoryPressure) {
				t.Fatalf("classifyStatus = %v, want no ErrMemoryPressure: a long model id must not hide the static ceiling", err)
			}
			if n := runeLen(se.Detail); n != maxDetail {
				t.Fatalf("Detail is %d runes, want the cap %d kept: the decision must not uncap it", n, maxDetail)
			}
		})
	}
	permanent(t, "static, error.message shape", refusal("static"))
	permanent(t, "static, detail shape", detailShape)

	t.Run("dynamic stays transient at any model id length", func(t *testing.T) {
		err := classifyStatus(507, []byte(refusal("dynamic")))
		if !errors.Is(err, ErrMemoryPressure) {
			t.Fatalf("classifyStatus = %v, want ErrMemoryPressure: a dynamic ceiling can clear", err)
		}
	})
}

// A refusal that can never clear ends the chunk's attempts at once: one request, the piece lost, no wait and no
// second ask. Every other retry rule in chunk stays as it is.
// Mutation: internal/meeting/notes.go chunk, drop the permanent-507 early return -> RED (the first permanent 507
// is submitted twice before the chunk is lost).
func TestSummariseLosesAPermanentRefusalAtOnce(t *testing.T) {
	perm := classifyStatus(507, []byte(omlxModelDoesNotFitStatic))
	if errors.Is(perm, ErrMemoryPressure) {
		t.Fatalf("the fixture must be the classified permanent refusal, got %v", perm)
	}
	f := &fakeChat{errs: []error{perm, perm}}
	s := &sleeps{f: f}
	restarts := 1
	parts, lost, err := Composer{NoGlean: true, Chat: f, Sleep: s.sleep}.summarise(context.Background(), Labels{}, "en", 0, 1, pressureText(), &restarts, 0)
	if err != nil || len(parts) != 0 || !lost {
		t.Fatalf("summarise = %d parts, lost %v, err %v; want the piece lost", len(parts), lost, err)
	}
	if len(f.reqs) != 1 {
		t.Fatalf("requests = %d, want exactly 1: a refusal that can never clear is not submitted twice", len(f.reqs))
	}
	if len(s.d) != 0 {
		t.Fatalf("waits = %v, want none: the refusal cannot clear, there is nothing to wait for", s.d)
	}
}

// A 507 whose error is a plain string — the shape a non-object error takes — is still decided on the server's
// whole message: the top-level detail is read through the fallback, so a static ceiling stays permanent and a
// dynamic one stays transient in every shape (#782).
// Mutation: internal/meeting/memorypressure.go refusalMessage, drop the fallback to detailField(data) (return
// serverMessage(data) alone) -> RED (the string-error static 507 is classified transient, waited out for 5 min).
func TestClassifyStatusReadsAStringErrorBody(t *testing.T) {
	static := `{"error":"memory guard","detail":"Model 'notes' (5.10GB) does not fit under the static memory ceiling (4.25GB)."}`
	dynamic := `{"error":"memory guard","detail":"Model 'notes' (5.10GB) does not fit under the dynamic memory ceiling (4.25GB)."}`

	err := classifyStatus(507, []byte(static))
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 507 {
		t.Fatalf("classifyStatus = %v, want the plain StatusError 507", err)
	}
	if errors.Is(err, ErrMemoryPressure) {
		t.Fatalf("classifyStatus = %v, want no ErrMemoryPressure: a string error must not hide the static ceiling", err)
	}

	err = classifyStatus(507, []byte(dynamic))
	if !errors.Is(err, ErrMemoryPressure) {
		t.Fatalf("classifyStatus = %v, want ErrMemoryPressure: a dynamic ceiling can clear in every shape", err)
	}
}

// The long-id sibling of TestSummariseLosesAPermanentRefusalAtOnce: the permanent refusal arrives in the
// string-error shape with a model id long enough to push the sentence past maxDetail, so only the whole message
// can see the static ceiling. summarise must still lose the piece at once: one request, no wait (#782).
// Mutation: internal/meeting/memorypressure.go refusalMessage, drop the fallback to detailField(data) -> RED (the
// fixture classifies transient, and summarise waits the refusal out instead of losing the piece at once).
func TestSummariseLosesAPermanentRefusalInAStringErrorAtOnce(t *testing.T) {
	longID := strings.Repeat("m", 300)
	body := `{"error":"memory guard","detail":"Model '` + longID +
		`' (5.10GB) does not fit under the static memory ceiling (4.25GB)."}`
	perm := classifyStatus(507, []byte(body))
	if errors.Is(perm, ErrMemoryPressure) {
		t.Fatalf("the fixture must be the classified permanent refusal, got %v", perm)
	}
	f := &fakeChat{errs: []error{perm, perm}}
	s := &sleeps{f: f}
	restarts := 1
	parts, lost, err := Composer{NoGlean: true, Chat: f, Sleep: s.sleep}.summarise(context.Background(), Labels{}, "en", 0, 1, pressureText(), &restarts, 0)
	if err != nil || len(parts) != 0 || !lost {
		t.Fatalf("summarise = %d parts, lost %v, err %v; want the piece lost", len(parts), lost, err)
	}
	if len(f.reqs) != 1 {
		t.Fatalf("requests = %d, want exactly 1: a refusal that can never clear is not submitted twice", len(f.reqs))
	}
	if len(s.d) != 0 {
		t.Fatalf("waits = %v, want none: the refusal cannot clear, there is nothing to wait for", s.d)
	}
}
