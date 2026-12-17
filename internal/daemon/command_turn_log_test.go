package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
)

// logCapture collects the attributes of every log record by message.
type logCapture struct {
	mu   sync.Mutex
	recs []map[string]string
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *logCapture) WithGroup(string) slog.Handler            { return c }
func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	m := map[string]string{"msg": r.Message}
	r.Attrs(func(a slog.Attr) bool { m[a.Key] = a.Value.String(); return true })
	c.mu.Lock()
	c.recs = append(c.recs, m)
	c.mu.Unlock()
	return nil
}

// turn waits for the "command turn" record (it is logged just after the closing event).
func (c *logCapture) turn(t *testing.T) map[string]string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		for _, r := range c.recs {
			if r["msg"] == "command turn" {
				c.mu.Unlock()
				return r
			}
		}
		c.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("no command turn record after 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func wantAttr(t *testing.T, rec map[string]string, key, want string) {
	t.Helper()
	if got, ok := rec[key]; !ok || got != want {
		t.Fatalf("command turn %s = %q (present %v), want %q; record %v", key, got, ok, want, rec)
	}
}

// fallbackRig is a split rig over a two-model list whose first model answers with firstBad.
func fallbackRig(t *testing.T, firstBad func(w http.ResponseWriter)) (*cmdRig, *logCapture) {
	t.Helper()
	rig, cmd := newSplitRig(t, func(c *config.Config, _ string) { c.CommandModelID = "first-model,second-model" })
	cmd.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if firstBad != nil && strings.Contains(string(body), `"first-model"`) {
			firstBad(w)
			return
		}
		cmdDeltas(w, "open Notes\n")
	})
	logs := &logCapture{}
	rig.d.log = slog.New(logs)
	return rig, logs
}

// The turn log names the model that answered, the attempts, the request size and the time to the first line.
// Mutation: command_http.go handleCommandTurn, drop the slog.String("model", ...) attr (or prompt_bytes / first_line /
// attempts) from the "command turn" line -> RED.
func TestCommandTurnLog_FirstModelAnswers(t *testing.T) {
	rig, logs := fallbackRig(t, nil)
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	rec := logs.turn(t)
	wantAttr(t, rec, "model", "first-model")
	wantAttr(t, rec, "attempts", "1")
	wantAttr(t, rec, "skipped", "")
	if rec["prompt_bytes"] == "" || rec["prompt_bytes"] == "0" {
		t.Fatalf("prompt_bytes = %q, want the request size", rec["prompt_bytes"])
	}
	if d, err := time.ParseDuration(rec["first_line"]); err != nil || d <= 0 {
		t.Fatalf("first_line = %q (%v), want a positive duration", rec["first_line"], err)
	}
}

// A 429 from the first model: the second answers, the log names the skipped id with its reason.
// Mutation: command_http.go runCommandTurn, drop the run.skip(...) call in the fallback branch -> RED.
func TestCommandTurnLog_FallbackOn429(t *testing.T) {
	rig, logs := fallbackRig(t, func(w http.ResponseWriter) {
		http.Error(w, `{"error":"rate-limited"}`, http.StatusTooManyRequests)
	})
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	rec := logs.turn(t)
	wantAttr(t, rec, "model", "second-model")
	wantAttr(t, rec, "attempts", "2")
	wantAttr(t, rec, "skipped", "first-model:429")
}

// A reply truncated before its first line is skipped with reason "truncated".
// Mutation: command_http.go commandSkipReason, drop the ErrTruncated case -> RED (reason "error").
func TestCommandTurnLog_FallbackOnTruncated(t *testing.T) {
	rig, logs := fallbackRig(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	})
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	rec := logs.turn(t)
	wantAttr(t, rec, "model", "second-model")
	wantAttr(t, rec, "attempts", "2")
	wantAttr(t, rec, "skipped", "first-model:truncated")
}

// GET /v1/command/stats counts the skipped models per reason.
// Mutation: command_http.go handleCommandTurn, drop Skipped from the commandTurnStat -> RED.
func TestCommandTurnLog_StatsCountSkippedByReason(t *testing.T) {
	rig, _ := fallbackRig(t, func(w http.ResponseWriter) {
		http.Error(w, `{"error":"rate-limited"}`, http.StatusTooManyRequests)
	})
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	b, raw := rig.getStats(t, 1)
	if got := decodeStat(t, b.Turns[0]).Skipped["429"]; got != 1 {
		t.Fatalf("stats skipped[429] = %d, want 1: %s", got, raw)
	}
}
