package command

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

func TestSplitter_ChunkBoundaries(t *testing.T) {
	const stream = "open Notes\r\n\n  press \"4\"  \nkey cmd+n\n\r\ndone : ok"
	want := []string{"open Notes", `press "4"`, "key cmd+n", "done : ok"}
	// Every way of cutting the stream in two, then one byte at a time.
	cuts := [][]string{{stream}}
	for i := 1; i < len(stream); i++ {
		cuts = append(cuts, []string{stream[:i], stream[i:]})
	}
	bytewise := strings.Split(stream, "")
	cuts = append(cuts, bytewise)
	for _, chunks := range cuts {
		var s Splitter
		var got []string
		for _, c := range chunks {
			got = append(got, s.Feed(c)...)
		}
		got = append(got, s.Flush()...)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("chunks %q: got %q, want %q", chunks, got, want)
		}
	}
}

func TestSplitter_NoLineBeforeNewline(t *testing.T) {
	var s Splitter
	if got := s.Feed("press e1"); len(got) != 0 {
		t.Fatalf("a line without a newline was released: %q", got)
	}
	if got := s.Flush(); !reflect.DeepEqual(got, []string{"press e1"}) {
		t.Fatalf("flush = %q", got)
	}
	if got := s.Flush(); got != nil {
		t.Fatalf("second flush = %q, want nothing", got)
	}
}

func TestPrompt_GrammarVerbs(t *testing.T) {
	_, section, ok := strings.Cut(Prompt, "Commands:\n")
	if !ok {
		t.Fatal("the prompt has no Commands: section")
	}
	section, _, _ = strings.Cut(section, "\n\n")
	var got []string
	for _, line := range strings.Split(section, "\n") {
		if verb := strings.Fields(line)[0]; !slices.Contains(got, verb) { // press has two forms
			got = append(got, verb)
		}
	}
	want := []string{"open", "hotkey", "press", "focus", "set", "text", "key", "scroll", "menu", "wait", "confirm", "say", "ask", "done"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("grammar verbs = %v, want %v", got, want)
	}
}

func TestTurnRequest_Layout(t *testing.T) {
	hist := []meeting.Message{{Role: "user", Content: "REQUEST: open Notes"}, {Role: "assistant", Content: "open Notes"}}
	a := Turn{Request: "make a note", Observation: "e1 button \"New\"", History: hist, State: []string{"refused: press e7: no such element", "user took control"}}
	b := Turn{Request: "make a note", Observation: "completely different screen", History: hist}
	ra, rb := a.Chat(), b.Chat()
	if ra.System != rb.System || ra.System != Prompt {
		t.Fatal("the system prompt differs between turns")
	}
	if !reflect.DeepEqual(ra.History, hist) {
		t.Fatalf("history = %v", ra.History)
	}
	wantUser := "refused: press e7: no such element\nuser took control\nOBSERVATION\ne1 button \"New\"\nEND OBSERVATION\n\nREQUEST: make a note"
	if ra.User != wantUser {
		t.Fatalf("user message = %q, want %q", ra.User, wantUser)
	}
	if rb.User != "OBSERVATION\ncompletely different screen\nEND OBSERVATION\n\nREQUEST: make a note" {
		t.Fatalf("user message without state = %q", rb.User)
	}
	if ra.MaxTokens != 512 {
		t.Fatalf("max tokens = %d", ra.MaxTokens)
	}
}
