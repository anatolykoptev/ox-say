package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// newSplitRig is a command rig whose notes model and command model are two different servers: notes answers
// "from notes", the command model "from command".
func newSplitRig(t *testing.T, edit func(*config.Config, string)) (rig *cmdRig, cmd *cmdModel) {
	t.Helper()
	cmd = newCmdModel(t, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "open Notes\n") })
	keyFile := filepath.Join(t.TempDir(), "command.key")
	if err := os.WriteFile(keyFile, []byte("cmd-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	notes := newCmdModel(t, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "say wrong model\n") })
	d, mux := meetingFixture(t, func(c *config.Config) {
		c.NotesURL = notes.srv.URL
		c.NotesModelID = "notes-model"
		c.CommandURL = cmd.srv.URL
		c.CommandModelID = "command-model"
		c.CommandKeyFile = keyFile
		c.GPUMemory = config.GPUMemoryUnified
		if edit != nil {
			edit(c, notes.srv.URL)
		}
	})
	if err := d.Meet.Store.UpdateSettings(func(cur meeting.Settings, _ error) (meeting.Settings, error) {
		cur.CommandModeEnabled = true
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	rig = newCmdRigOn(t, d, mux, notes)
	return rig, cmd
}

// A command turn goes to OX_SAY_COMMAND_URL with its own model id and key, never to the notes server.
// Mutation: meetings_hints.go stream, drop the commandPinnedExternal branch -> RED (the notes server answers).
func TestCommandModel_TurnGoesToTheCommandServer(t *testing.T) {
	rig, cmd := newSplitRig(t, nil)
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
	if rig.model.requests() != 0 || cmd.requests() != 1 {
		t.Fatalf("notes server got %d requests, command server %d; want 0 and 1", rig.model.requests(), cmd.requests())
	}
	body := string(cmd.bodies[0])
	if !strings.Contains(body, `"command-model"`) || strings.Contains(body, "notes-model") {
		t.Fatalf("request body names the wrong model: %.200s", body)
	}
	// Mutation: meetings_hints.go chatExternal, drop the chat.Extra = nil branch -> RED.
	if strings.Contains(body, "reasoning_effort") || strings.Contains(body, "thinking_budget") || !strings.Contains(body, "enable_thinking") {
		t.Fatalf("a hosted command model must get the template flag only: %.300s", body)
	}
}

// A command model of its own is not held by what protects the local model: dictation in flight, memory pressure,
// Low Power Mode, a notes job. The live-hint provider is still held by every one of them.
// Mutation: meetings_hints.go hold, drop the commandSeparate early return -> RED (the turn is held "dictation").
func TestCommandModel_SeparateServerIgnoresLocalHolds(t *testing.T) {
	rig, cmd := newSplitRig(t, nil)
	rig.d.inflight.Store(1)
	rig.d.notesJobs.Store(1)
	memoryPressureLevel = func() int { return 9 }
	if err := (localHintProvider{d: rig.d, command: true}).hold(); err != nil {
		t.Fatalf("a command turn on its own server is held: %v", err)
	}
	var held meeting.ErrHintHeld
	if err := (localHintProvider{d: rig.d}).hold(); err == nil || !asHeld(err, &held) || held.Reason != "dictation" {
		t.Fatalf("a live hint must stay held by dictation: %v", err)
	}
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
	if cmd.requests() != 1 {
		t.Fatalf("command server got %d requests, want 1", cmd.requests())
	}
}

// The command model does not queue behind a notes request holding the shared slot.
// Mutation: meetings_hints.go streamExternal, drop the separate-command early return -> RED (the turn waits and is
// held model_busy).
func TestCommandModel_SeparateServerSkipsTheNotesSlot(t *testing.T) {
	rig, cmd := newSplitRig(t, nil)
	if err := rig.d.takeNotesSlot(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rig.d.notesReqSlot.release)
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
	if cmd.requests() != 1 {
		t.Fatalf("command server got %d requests, want 1", cmd.requests())
	}
}

// OX_SAY_COMMAND_URL equal to the notes URL is the same server: it keeps the local holds and the shared slot.
// Mutation: notesdiscover.go commandSeparate, drop the != NotesURL clause -> RED (no hold).
func TestCommandModel_SameServerAsNotesKeepsTheHolds(t *testing.T) {
	rig, _ := newSplitRig(t, func(c *config.Config, notesURL string) { c.CommandURL = notesURL })
	rig.d.inflight.Store(1)
	err := (localHintProvider{d: rig.d, command: true}).hold()
	var held meeting.ErrHintHeld
	if !asHeld(err, &held) || held.Reason != "dictation" {
		t.Fatalf("command hold on the shared notes server = %v, want held dictation", err)
	}
}

// Unset, command turns use the notes model and its holds exactly as before.
func TestCommandModel_UnsetFallsBackToNotes(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "open Notes\n") })
	if rig.d.commandSeparate() || rig.d.commandPinnedExternal(0) != nil {
		t.Fatal("no command URL set, yet a separate command server is reported")
	}
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	if rig.model.requests() != 1 {
		t.Fatalf("notes server got %d requests, want 1", rig.model.requests())
	}
}

func newCmdRigOn(t *testing.T, d *Daemon, mux http.Handler, model *cmdModel) *cmdRig {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &cmdRig{d: d, srv: srv, model: model}
}

func asHeld(err error, held *meeting.ErrHintHeld) bool { return errors.As(err, held) }

// OX_SAY_COMMAND_MODEL_ID is an ordered fallback list: a 429 from the first model before any line moves the same
// turn to the next one at once, with no busy wait.
// Mutation: command_http.go runCommandTurn, drop the provider.model++ branch -> RED (the turn waits and retries the
// first model, which keeps answering 429).
func TestCommandModel_FallsBackToTheNextModelOn429(t *testing.T) {
	rig, cmd := newSplitRig(t, func(c *config.Config, _ string) { c.CommandModelID = "limited-model, good-model" })
	cmd.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cmd.mu.Lock()
		cmd.bodies = append(cmd.bodies, body)
		cmd.mu.Unlock()
		if strings.Contains(string(body), `"limited-model"`) {
			http.Error(w, `{"error":"temporarily rate-limited"}`, http.StatusTooManyRequests)
			return
		}
		cmdDeltas(w, "open Notes\n")
	})
	start := time.Now()
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
	if cmd.requests() != 2 || !strings.Contains(string(cmd.bodies[1]), `"good-model"`) {
		t.Fatalf("command server saw %d requests, want the limited model then the good one", cmd.requests())
	}
	if time.Since(start) > 400*time.Millisecond {
		t.Fatalf("the fallback waited %s, want no busy wait", time.Since(start))
	}
}

// A memory-pressure refusal is about the local model's RAM: a command model of its own (a cloud model behind the
// loopback gateway) still runs the turn, while the same refusal holds a turn that shares the notes model.
// Mutation: meetings_hints.go hold, drop the commandSeparate early return -> RED (held "memory").
func TestCommandModel_MemoryGateDoesNotHoldACloudCommandModel(t *testing.T) {
	rig, cmd := newSplitRig(t, nil)
	memoryPressureLevel = func() int { return 9 }
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
	if cmd.requests() != 1 {
		t.Fatalf("command server got %d requests, want 1", cmd.requests())
	}
	shared, _ := newSplitRig(t, func(c *config.Config, notesURL string) { c.CommandURL = notesURL })
	memoryPressureLevel = func() int { return 9 }
	var held meeting.ErrHintHeld
	if err := (localHintProvider{d: shared.d, command: true}).hold(); !asHeld(err, &held) || held.Reason != "memory" {
		t.Fatalf("a turn on the shared notes model under memory pressure = %v, want held memory", err)
	}
}

// A reasoning model that spends its token budget before the first line ends the reply with finish_reason=length and
// no content: the same turn moves to the next model of the list. Once a line has gone out there is no retry.
// Mutation: command_http.go runCommandTurn, drop the ErrTruncated clause -> RED (the turn ends "truncated").
func TestCommandModel_TruncatedBeforeAnyLineFallsBack(t *testing.T) {
	rig, cmd := newSplitRig(t, func(c *config.Config, _ string) { c.CommandModelID = "thinker-model,writer-model" })
	cmd.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cmd.mu.Lock()
		cmd.bodies = append(cmd.bodies, body)
		cmd.mu.Unlock()
		if strings.Contains(string(body), `"thinker-model"`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		cmdDeltas(w, "open Notes\n")
	})
	got := readEvents(t, rig.post(t, context.Background(), cmdBody))
	wantEvents(t, got, cmdEvent{"line", "open Notes"}, cmdEvent{"done", `{"lines":1}`})
	if cmd.requests() != 2 || !strings.Contains(string(cmd.bodies[1]), `"writer-model"`) {
		t.Fatalf("command server saw %d requests, want the truncated model then the writer", cmd.requests())
	}
}

// A command server of its own gets reasoning headroom; the notes model keeps the 512-token cap.
// Mutation: command_http.go runCommandTurn, drop the commandHostedMaxTokens raise -> RED.
func TestCommandModel_HostedServerGetsReasoningHeadroom(t *testing.T) {
	rig, cmd := newSplitRig(t, nil)
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	if !strings.Contains(string(cmd.bodies[0]), `"max_tokens":4096`) {
		t.Fatalf("hosted command request lacks max_tokens 4096: %.300s", cmd.bodies[0])
	}
}
