package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// tuneChat answers every call with fn(call index, request) and keeps the requests.
type tuneChat struct {
	mu   sync.Mutex
	reqs []Request
	fn   func(i int, r Request) (string, error)
}

func (s *tuneChat) Complete(_ context.Context, r Request) (string, error) {
	s.mu.Lock()
	i := len(s.reqs)
	s.reqs = append(s.reqs, r)
	s.mu.Unlock()
	return s.fn(i, r)
}

const partMarker = "TRANSCRIPT PART:\n"

// partText is the transcript a chunk request carries (after the marker).
func partText(r Request) string {
	_, after, _ := strings.Cut(r.User, partMarker)
	return after
}

func turnsTranscript(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "[0:%02d] Me: turn number %d %s\n", i%60, i, strings.Repeat("filler ", 12))
	}
	return b.String()
}

func openPointsAnswer(texts ...string) string {
	a := chunkAnswer{Summary: "S"}
	for _, t := range texts {
		a.Points = append(a.Points, Point{Text: t, Status: statusOpen})
	}
	raw, _ := json.Marshal(a)
	return string(raw)
}

func chunkOnlyChat() *tuneChat {
	return &tuneChat{fn: func(i int, r Request) (string, error) {
		if r.Schema == nil {
			return "merged", nil
		}
		return openPointsAnswer(fmt.Sprintf("point %d", i)), nil
	}}
}

// ChunkChars sets the chunk size, and the chunks still break only at turn ends.
func TestChunkCharsSetsTheChunkSizeAtTurnEdges(t *testing.T) {
	text := turnsTranscript(40) // ~4000 characters: one chunk by default
	def := chunkOnlyChat()
	if _, err := (Composer{Chat: def}).Compose(context.Background(), text, Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	if len(def.reqs) != 1 {
		t.Fatalf("default sends %d requests for 4000 characters, want 1", len(def.reqs))
	}
	f := chunkOnlyChat()
	if _, err := (Composer{Chat: f, Tuning: NotesTuning{ChunkChars: 1000}}).Compose(context.Background(), text, Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	var rebuilt string
	chunks := 0
	for _, r := range f.reqs {
		if r.Schema == nil {
			continue
		}
		chunks++
		p := partText(r)
		if runeLen(p) > 1000 {
			t.Fatalf("chunk %d has %d characters, want at most 1000", chunks, runeLen(p))
		}
		for _, line := range strings.Split(p, "\n") {
			if !turnPrefix.MatchString(line) || !strings.HasSuffix(line, "filler ") && !strings.HasSuffix(line, "filler") {
				t.Fatalf("chunk %d holds a partial turn: %q", chunks, line)
			}
		}
		rebuilt += strings.TrimRight(p, "\n") + "\n"
	}
	if chunks < 4 {
		t.Fatalf("ChunkChars=1000 made %d chunks of a 4000-character transcript, want at least 4", chunks)
	}
	if rebuilt != text {
		t.Fatal("the chunks do not rebuild the transcript turn for turn")
	}
}

// OverlapTurns prepends the previous chunk's last turns, marked as already covered.
func TestOverlapTurnsPrependsMarkedContext(t *testing.T) {
	text := turnsTranscript(40)
	f := chunkOnlyChat()
	c := Composer{Chat: f, Tuning: NotesTuning{ChunkChars: 1000, OverlapTurns: 2}}
	if _, err := c.Compose(context.Background(), text, Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	var parts []Request
	for _, r := range f.reqs {
		if r.Schema != nil {
			parts = append(parts, r)
		}
	}
	if len(parts) < 2 {
		t.Fatalf("only %d chunk requests", len(parts))
	}
	const marker = "already covered, do not extract points from this part"
	if strings.Contains(parts[0].User, marker) {
		t.Fatal("the first chunk has nothing before it, so it must carry no context block")
	}
	prev := strings.Split(strings.TrimRight(partText(parts[0]), "\n"), "\n")
	want := strings.Join(prev[len(prev)-2:], "\n")
	ctxPart, _, _ := strings.Cut(parts[1].User, partMarker)
	if !strings.Contains(ctxPart, marker) || !strings.Contains(ctxPart, want) {
		t.Fatalf("second chunk lacks the marked last 2 turns of the first:\n%s", ctxPart)
	}
	if strings.Contains(partText(parts[1]), want) {
		t.Fatal("the overlap turns must be context only, not part of the chunk's own transcript")
	}
}

// A glean call repeats the chunk request's system and user text, then adds the model's answer and an instruction.
func TestGleanRepeatsThePrefixAndAddsTheAnswerAndAnInstruction(t *testing.T) {
	first := openPointsAnswer("A")
	f := &tuneChat{fn: func(i int, r Request) (string, error) {
		return map[int]string{0: first, 1: openPointsAnswer("B")}[i], nil
	}}
	c := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1}}
	if _, err := c.Compose(context.Background(), turnsTranscript(5), Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 2 {
		t.Fatalf("requests = %d, want the chunk call and one glean call", len(f.reqs))
	}
	a, b := f.reqs[0], f.reqs[1]
	if b.System != a.System || b.User != a.User {
		t.Fatal("the glean call must keep the chunk call's system and user text so the prefix cache hits")
	}
	if a.Assistant != "" || a.Then != "" {
		t.Fatal("the chunk call is a single exchange")
	}
	if b.Assistant != first || !strings.Contains(b.Then, "missed") {
		t.Fatalf("glean continuation = assistant %q, then %q", b.Assistant, b.Then)
	}
	if b.Schema == nil || b.MaxTokens != a.MaxTokens {
		t.Fatal("the glean call asks for the same schema under the same cap")
	}
}

// On the wire the glean body starts with the chunk body's two messages, byte for byte, then the answer.
func TestGleanBodyExtendsTheChunkBodyMessages(t *testing.T) {
	rs := newRecordingServer(t, func(kind string, n int, _ []byte) (string, int) {
		if n == 1 {
			return openPointsAnswer("A"), 0
		}
		return openPointsAnswer("B"), 0
	})
	c := Composer{Chat: HTTPChat{BaseURL: rs.URL, Client: rs.Client()}, Tuning: NotesTuning{GleanPasses: 1}}
	if _, err := c.Compose(context.Background(), turnsTranscript(5), Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	type body struct {
		Messages []struct{ Role, Content string } `json:"messages"`
	}
	var b0, b1 body
	if len(rs.bodies) != 2 || json.Unmarshal([]byte(rs.bodies[0]), &b0) != nil || json.Unmarshal([]byte(rs.bodies[1]), &b1) != nil {
		t.Fatalf("want two request bodies, got %d", len(rs.bodies))
	}
	if len(b0.Messages) != 2 || len(b1.Messages) != 4 {
		t.Fatalf("messages = %d and %d, want 2 and 4", len(b0.Messages), len(b1.Messages))
	}
	for i := 0; i < 2; i++ {
		if b0.Messages[i] != b1.Messages[i] {
			t.Fatalf("message %d differs: the prefix would miss the cache", i)
		}
	}
	if b1.Messages[2].Role != "assistant" || b1.Messages[2].Content != openPointsAnswer("A") || b1.Messages[3].Role != "user" {
		t.Fatalf("tail = %+v", b1.Messages[2:])
	}
}

// Glean items join the chunk answer, de-duplicated by normalised text: points, tasks and numbers.
func TestGleanMergesNewItemsAndDropsDuplicates(t *testing.T) {
	first := chunkAnswer{Summary: "keep me", Points: []Point{{Text: "Budget is open", Status: statusOpen}},
		ActionItems: []modelAction{{What: "Send the deck", OwnerEvidence: evUnstated}}, Numbers: []string{"5 days"}}
	glean := chunkAnswer{Summary: "ignored", Points: []Point{{Text: "  budget is OPEN. ", Status: statusOpen}, {Text: "New point", Status: statusOpen}},
		ActionItems: []modelAction{{What: "send the deck!", OwnerEvidence: evUnstated}, {What: "Book a room", OwnerEvidence: evUnstated}},
		Numbers:     []string{"5  Days", "12 seats"}}
	rawFirst, _ := json.Marshal(first)
	rawGlean, _ := json.Marshal(glean)
	f := &tuneChat{fn: func(i int, r Request) (string, error) { return []string{string(rawFirst), string(rawGlean)}[i], nil }}
	n, err := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1}}.Compose(context.Background(), turnsTranscript(5), Labels{}, "en")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(n.OpenQuestions, "|"); got != "Budget is open|New point" {
		t.Fatalf("points = %q, want the duplicate dropped and the new one kept", got)
	}
	var whats []string
	for _, a := range n.ActionItems {
		whats = append(whats, a.What)
	}
	if strings.Join(whats, "|") != "Send the deck|Book a room" {
		t.Fatalf("tasks = %q", whats)
	}
	if strings.Join(n.Numbers, "|") != "5 days|12 seats" {
		t.Fatalf("numbers = %q", n.Numbers)
	}
	if n.Summary != "keep me" {
		t.Fatalf("summary = %q, the first answer's summary stays", n.Summary)
	}
}

// A glean call that fails in any way leaves the first answer as it was.
func TestGleanFailureKeepsTheFirstAnswer(t *testing.T) {
	first := openPointsAnswer("A", "B")
	for name, glean := range map[string]func() (string, error){
		"error":      func() (string, error) { return "", errors.New("boom") },
		"truncated":  func() (string, error) { return `{"summary":"x","points":[{"te`, ErrTruncated },
		"not json":   func() (string, error) { return "sorry, nothing", nil },
		"unenforced": func() (string, error) { return "", ErrUnenforcedSchema },
	} {
		t.Run(name, func(t *testing.T) {
			f := &tuneChat{fn: func(i int, r Request) (string, error) {
				if i == 0 {
					return first, nil
				}
				return glean()
			}}
			n, err := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1}}.Compose(context.Background(), turnsTranscript(5), Labels{}, "en")
			if err != nil {
				t.Fatalf("a glean failure must never fail the run: %v", err)
			}
			if got := strings.Join(n.OpenQuestions, "|"); got != "A|B" || len(n.SkippedChunks) != 0 {
				t.Fatalf("points = %q skipped %v, want the first answer untouched", got, n.SkippedChunks)
			}
			if len(f.reqs) != 2 {
				t.Fatalf("requests = %d: a failed glean is not retried", len(f.reqs))
			}
		})
	}
}

// An empty glean answer ("nothing is missing") is a valid answer, not a failure.
func TestGleanWithNothingMissingChangesNothing(t *testing.T) {
	f := &tuneChat{fn: func(i int, r Request) (string, error) {
		if i == 0 {
			return openPointsAnswer("A"), nil
		}
		return `{"summary":"","points":[],"action_items":[],"numbers":[]}`, nil
	}}
	n, err := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1}}.Compose(context.Background(), turnsTranscript(5), Labels{}, "en")
	if err != nil || strings.Join(n.OpenQuestions, "|") != "A" || n.Summary != "S" {
		t.Fatalf("notes = %+v err %v", n, err)
	}
}

// HandoverNames adds the naming line to the map prompt, and only then.
func TestHandoverNamesAddsOnePromptLine(t *testing.T) {
	var sys [2]string
	for i, on := range []bool{false, true} {
		f := chunkOnlyChat()
		if _, err := (Composer{Chat: f, Tuning: NotesTuning{HandoverNames: on}}).Compose(context.Background(), turnsTranscript(5), Labels{}, "en"); err != nil {
			t.Fatal(err)
		}
		sys[i] = f.reqs[0].System
	}
	extra := strings.TrimPrefix(sys[1], sys[0])
	if extra == sys[1] || strings.Count(extra, "\n") > 0 {
		t.Fatalf("the option must only append to the shipped prompt; got extra %q", extra)
	}
	for _, want := range []string{"Максут Игоревич, пожалуйста", "over to you, Maria", "instead of", "Never invent a surname"} {
		if !strings.Contains(extra, want) {
			t.Fatalf("the added line lacks %q: %q", want, extra)
		}
	}
}

func twoChunkText() string { return turnsTranscript(150) } // > 16000 characters

// SummarySchema sends the merge with a {"summary"} schema, thinking off and the same cap, and reads the JSON.
func TestSummarySchemaSendsASchemaAndReadsTheJSON(t *testing.T) {
	rs := newRecordingServer(t, func(kind string, n int, _ []byte) (string, int) {
		switch kind {
		case "chunk":
			return openPointsAnswer(fmt.Sprintf("p%d", n)), 0
		case "mergeschema":
			return `{"summary":"The merged words."}`, 0
		}
		return "plain merge", 0
	})
	c := Composer{Chat: HTTPChat{BaseURL: rs.URL, Client: rs.Client()}, Tuning: NotesTuning{SummarySchema: true}}
	n, err := c.Compose(context.Background(), twoChunkText(), Labels{}, "en")
	if err != nil {
		t.Fatal(err)
	}
	if n.Summary != "The merged words." {
		t.Fatalf("summary = %q, want the one parsed from the JSON answer", n.Summary)
	}
	last := rs.bodies[len(rs.bodies)-1]
	var b struct {
		MaxTokens int            `json:"max_tokens"`
		Args      map[string]any `json:"chat_template_kwargs"`
		RF        struct {
			JS struct {
				Strict bool `json:"strict"`
				Schema struct {
					Type     string                     `json:"type"`
					Props    map[string]json.RawMessage `json:"properties"`
					Required []string                   `json:"required"`
				} `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal([]byte(last), &b); err != nil {
		t.Fatal(err)
	}
	if kindOf([]byte(last)) != "mergeschema" || len(b.RF.JS.Schema.Props) != 1 || string(b.RF.JS.Schema.Props["summary"]) != `{"type":"string"}` ||
		strings.Join(b.RF.JS.Schema.Required, ",") != "summary" || !b.RF.JS.Strict {
		t.Fatalf("merge request schema = %+v", b.RF.JS.Schema)
	}
	if b.Args["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs = %v, want enable_thinking=false", b.Args)
	}
	if b.MaxTokens != mergeAnswer {
		t.Fatalf("max_tokens = %d, want the unchanged cap %d", b.MaxTokens, mergeAnswer)
	}
}

// The schema'd merge keeps the fallback: a failed, unparseable or empty answer leaves the concatenated summaries.
func TestSummarySchemaFallsBackToThePartSummaries(t *testing.T) {
	run := func(tun NotesTuning, merge func() (string, int)) string {
		rs := newRecordingServer(t, func(kind string, n int, _ []byte) (string, int) {
			if kind == "chunk" {
				return openPointsAnswer(fmt.Sprintf("p%d", n)), 0
			}
			return merge()
		})
		n, err := Composer{Chat: HTTPChat{BaseURL: rs.URL, Client: rs.Client()}, Tuning: tun}.Compose(context.Background(), twoChunkText(), Labels{}, "en")
		if err != nil {
			t.Fatal(err)
		}
		return n.Summary
	}
	want := run(NotesTuning{}, func() (string, int) { return "", 500 })
	if want == "" || want == "merged" {
		t.Fatalf("baseline fallback = %q", want)
	}
	for name, merge := range map[string]func() (string, int){
		"status":    func() (string, int) { return "", 500 },
		"not json":  func() (string, int) { return "just words", 0 },
		"empty":     func() (string, int) { return `{"summary":"  "}`, 0 },
		"wrong key": func() (string, int) { return `{"text":"x"}`, 0 },
	} {
		if got := run(NotesTuning{SummarySchema: true}, merge); got != want {
			t.Fatalf("%s: summary = %q, want the fallback %q", name, got, want)
		}
	}
}

func TestMaxItemsCapsTheNamedMapArrays(t *testing.T) {
	if got, want := (Composer{}).mapSchema(), chunkSchema(); !reflect.DeepEqual(got, want) {
		t.Fatalf("no MaxItems changed the schema:\n got %v\nwant %v", got, want)
	}
	caps := map[string]int{"points": 45, "action_items": 12}
	props := (Composer{Tuning: NotesTuning{MaxItems: caps}}).mapSchema()["properties"].(map[string]any)
	for _, name := range []string{"points", "action_items", "numbers"} {
		got := props[name].(map[string]any)["maxItems"]
		if want, ok := caps[name]; ok && got != want {
			t.Errorf("%s: maxItems = %v, want %d", name, got, want)
		} else if !ok && got != nil {
			t.Errorf("%s: maxItems = %v, want none", name, got)
		}
	}
}
