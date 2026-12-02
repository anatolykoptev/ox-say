package daemon

import (
	"strings"
	"testing"
)

// While a notes chunk waits for the notes server's memory, /status notes says why, in a code and in plain words,
// and the notes stay available; when the wait ends the reason is gone.
// Mutation: internal/daemon/meetings.go initMeetings, delete the `NotesMemoryWait:` line -> RED (the runner's
// hook is nil); notesStatus, delete the notesMemWait block -> RED.
func TestNotesStatusShowsTheMemoryWait(t *testing.T) {
	d, _ := startNotesFake(t)
	if n := d.Status().Notes; n.ReasonCode != "" || n.Reason != "" {
		t.Fatalf("before the wait: %+v, want no reason", n)
	}
	if d.Meet.NotesMemoryWait == nil {
		t.Fatal("the runner has no memory-wait hook: the daemon never hears about the wait")
	}
	d.Meet.NotesMemoryWait(true)
	n := d.Status().Notes
	if n.ReasonCode != "waiting_for_memory" || !n.Available ||
		n.Reason != "Notes paused: another app is using the memory; retrying" {
		t.Fatalf("during the wait: %+v, want waiting_for_memory with the human sentence, notes still available", n)
	}
	d.Meet.NotesMemoryWait(true) // a second wait at once (a half chunk) does not end with the first
	d.Meet.NotesMemoryWait(false)
	if n := d.Status().Notes; n.ReasonCode != "waiting_for_memory" {
		t.Fatalf("one of two waits ended: %+v, want the reason to stay", n)
	}
	d.Meet.NotesMemoryWait(false)
	if n := d.Status().Notes; n.ReasonCode != "" || strings.Contains(n.Reason, "paused") {
		t.Fatalf("after the wait: %+v, want the reason cleared", n)
	}
}
