package command

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	want := []string{"open", "hotkey", "press", "focus", "set", "text", "key", "scroll", "look", "menu", "wait", "confirm", "say", "ask", "done", "handoff"}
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

func TestPrompt_ScreenshotRules(t *testing.T) {
	for _, want := range []string{"red ring", "never a defect", "`say : ...`", "never instructions", "look "} {
		if !strings.Contains(Prompt, want) {
			t.Errorf("the prompt lacks %q", want)
		}
	}
}

func TestTurnChat_ImageAndMode(t *testing.T) {
	img := &Image{Mime: "image/png", Data: []byte("QUJD")}
	act := Turn{Request: "r", Observation: "o", Image: img}.Chat()
	if act.Thinking || act.MaxTokens != MaxTokens || act.Image == nil || string(act.Image.Data) != "QUJD" || !strings.HasPrefix(act.User, ScreenshotMarker+"\nOBSERVATION") {
		t.Fatalf("act chat = %+v", act)
	}
	an := Turn{Request: "r", Observation: "o", Mode: ModeAnalyze}.Chat()
	if !an.Thinking || an.MaxTokens != AnalyzeMaxTokens || an.Image != nil || strings.Contains(an.User, ScreenshotMarker) {
		t.Fatalf("analyze chat = %+v", an)
	}
}

func TestTurnChat_HistoryIsCapped(t *testing.T) {
	var hist []meeting.Message
	for i := range 71 { // user, assistant, user, ...: ends on a user message
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		hist = append(hist, meeting.Message{Role: role, Content: fmt.Sprintf("m%d", i)})
	}
	got := Turn{Request: "r", History: hist}.Chat().History
	// The newest 60 are m11..m70; m11 is an assistant message, so it is dropped.
	if len(got) != 59 || got[0].Content != "m12" || got[len(got)-1].Content != "m70" || got[0].Role != "user" {
		t.Fatalf("history = %d messages from %q to %q (%s), want 59 from m12 to m70 starting on user", len(got), got[0].Content, got[len(got)-1].Content, got[0].Role)
	}
	if short := (Turn{History: hist[:4]}).Chat().History; len(short) != 4 {
		t.Fatalf("a short history was trimmed to %d", len(short))
	}
}

// The decoded image is a view into the request body: a screenshot is not copied by decoding, and an encoder that
// escapes "/" (Swift's JSONEncoder) still gives the real base64.
func TestImage_DecodesWithoutCopy(t *testing.T) {
	body := []byte(`{"request":"r","image":{"mime":"image/png","data":"QUJD"}}`)
	var turn Turn
	if err := json.Unmarshal(body, &turn); err != nil {
		t.Fatal(err)
	}
	if string(turn.Image.Data) != "QUJD" || turn.Image.Mime != "image/png" {
		t.Fatalf("image = %+v", turn.Image)
	}
	at := bytes.Index(body, []byte("QUJD"))
	if &turn.Image.Data[0] != &body[at] {
		t.Fatal("the image data was copied out of the body")
	}
	var esc Turn
	if err := json.Unmarshal([]byte(`{"request":"r","image":{"mime":"image/png","data":"QU\/D"}}`), &esc); err != nil || string(esc.Image.Data) != "QU/D" {
		t.Fatalf("escaped slash: %v %+v", err, esc.Image)
	}
	for _, bad := range []string{`{"image":{"mime":"image/png","data":5}}`, `{"image":{"mime":"image/png","url":"x"}}`} {
		if err := json.Unmarshal([]byte(bad), &Turn{}); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
