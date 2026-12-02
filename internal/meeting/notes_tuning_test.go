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

// The model-judged dedup keeps exactly the B indices it returned; out-of-range indices are ignored.
// Mutation: internal/meeting/notes_tuning.go glean, remove the GleanDedup filtering before withMore -> RED.
func TestGleanDedupKeepsExactlyTheListedItems(t *testing.T) {
	first := chunkAnswer{Summary: "keep me", Points: []Point{{Text: "Budget is open", Status: statusOpen}},
		ActionItems: []modelAction{{What: "Send the deck", OwnerEvidence: evUnstated}}, Numbers: []string{"10 seats"}}
	glean := chunkAnswer{Summary: "ignored", Points: []Point{
		{Text: "Financial approval remains unresolved", Status: statusOpen},
		{Text: "New point", Status: statusOpen},
	}, ActionItems: []modelAction{
		{What: "Email the revised presentation", OwnerEvidence: evUnstated},
		{What: "Book a room", OwnerEvidence: evUnstated},
	}, Numbers: []string{"Ten seats are needed", "12 seats"}}
	rawFirst, _ := json.Marshal(first)
	rawGlean, _ := json.Marshal(glean)
	f := &tuneChat{fn: func(i int, r Request) (string, error) {
		switch i {
		case 0:
			return string(rawFirst), nil
		case 1:
			return string(rawGlean), nil
		case 2:
			return `{"keep":[2,4,6]}`, nil
		}
		return "", fmt.Errorf("unexpected request %d", i)
	}}
	var records []GleanDedupRecord
	comp := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1, GleanDedup: true},
		GleanDedupReport: func(r GleanDedupRecord) { records = append(records, r) }}
	n, err := comp.Compose(context.Background(), turnsTranscript(5), Labels{}, "en")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 3 {
		t.Fatalf("requests = %d, want the chunk, glean and dedup calls", len(f.reqs))
	}
	d := f.reqs[2]
	if d.Assistant != "" || d.Then != "" {
		t.Fatal("the dedup call is its own system+user exchange, not a continuation of the glean exchange")
	}
	if d.System == "" || d.System == f.reqs[0].System || len(d.System) > 200 {
		t.Fatalf("dedup system prompt = %q, want one short instruction of its own", d.System)
	}
	keepSchema := d.Schema["properties"].(map[string]any)["keep"].(map[string]any)
	if d.Schema["type"] != "object" || !reflect.DeepEqual(d.Schema["required"], []string{"keep"}) ||
		d.Schema["additionalProperties"] != false || keepSchema["type"] != "array" || keepSchema["maxItems"] != 6 ||
		keepSchema["uniqueItems"] != true || keepSchema["items"].(map[string]any)["type"] != "integer" {
		t.Fatalf("dedup schema = %+v", d.Schema)
	}
	for _, want := range []string{
		"A1 [point] Budget is open",
		"A2 [action_item] Send the deck",
		"A3 [number] 10 seats",
		"B1 [point] Financial approval remains unresolved",
		"B2 [point] New point",
		"B3 [action_item] Email the revised presentation",
		"B4 [action_item] Book a room",
		"B5 [number] Ten seats are needed",
		"B6 [number] 12 seats",
		"Which B items state a fact, number, decision, task or name that NO A item already states",
		"reworded or less detailed restatement of an A item is NOT new",
		"a different number, name, date or reason IS new",
		"When unsure, keep it.",
	} {
		if !strings.Contains(d.User, want) {
			t.Errorf("dedup user prompt lacks %q:\n%s", want, d.User)
		}
	}
	if got := strings.Join(n.OpenQuestions, "|"); got != "Budget is open|New point" {
		t.Fatalf("points = %q, want only the listed glean point kept", got)
	}
	var whats []string
	for _, a := range n.ActionItems {
		whats = append(whats, a.What)
	}
	if strings.Join(whats, "|") != "Send the deck|Book a room" {
		t.Fatalf("tasks = %q, want only the listed glean task kept", whats)
	}
	if strings.Join(n.Numbers, "|") != "10 seats|12 seats" {
		t.Fatalf("numbers = %q, want only the listed glean number kept", n.Numbers)
	}
	wantItems := []GleanDedupItem{
		{Kind: "point", Text: "Financial approval remains unresolved"},
		{Kind: "point", Text: "New point"},
		{Kind: "action_item", Text: "Email the revised presentation"},
		{Kind: "action_item", Text: "Book a room"},
		{Kind: "number", Text: "Ten seats are needed"},
		{Kind: "number", Text: "12 seats"},
	}
	if len(records) != 1 || records[0].Chunk != 0 || !reflect.DeepEqual(records[0].Items, wantItems) ||
		!reflect.DeepEqual(records[0].Kept, []int{2, 4, 6}) || records[0].Fallback {
		t.Fatalf("dedup records = %+v", records)
	}
}

// A dedup call that fails in any way keeps every glean item, exactly as the glean step did before dedup existed.
func TestGleanDedupFailureKeepsEveryGleanItem(t *testing.T) {
	first := chunkAnswer{Summary: "keep me", Points: []Point{{Text: "First point", Status: statusOpen}}}
	glean := chunkAnswer{Summary: "ignored", Points: []Point{{Text: "Glean point", Status: statusOpen}},
		ActionItems: []modelAction{{What: "Glean task", OwnerEvidence: evUnstated}}, Numbers: []string{"Glean number"}}
	rawFirst, _ := json.Marshal(first)
	rawGlean, _ := json.Marshal(glean)
	for name, reply := range map[string]struct {
		raw string
		err error
	}{
		"error":             {err: errors.New("boom")},
		"garbled":           {raw: "not json"},
		"missing keep":      {raw: `{"items":[1]}`},
		"wrong keep type":   {raw: `{"keep":"all"}`},
		"duplicate indices": {raw: `{"keep":[1,1]}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := &tuneChat{fn: func(i int, r Request) (string, error) {
				switch i {
				case 0:
					return string(rawFirst), nil
				case 1:
					return string(rawGlean), nil
				case 2:
					return reply.raw, reply.err
				}
				return "", fmt.Errorf("unexpected request %d", i)
			}}
			var records []GleanDedupRecord
			comp := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1, GleanDedup: true},
				GleanDedupReport: func(r GleanDedupRecord) { records = append(records, r) }}
			n, err := comp.Compose(context.Background(), turnsTranscript(5), Labels{}, "en")
			if err != nil {
				t.Fatalf("a dedup failure must never fail the run: %v", err)
			}
			if got := strings.Join(n.OpenQuestions, "|"); got != "First point|Glean point" {
				t.Fatalf("points = %q, want every glean item kept", got)
			}
			if len(n.ActionItems) != 1 || n.ActionItems[0].What != "Glean task" || strings.Join(n.Numbers, "|") != "Glean number" {
				t.Fatalf("notes = %+v, want the glean task and number kept", n)
			}
			if len(f.reqs) != 3 {
				t.Fatalf("requests = %d: a failed dedup is not retried", len(f.reqs))
			}
			if len(records) != 1 || !records[0].Fallback || !reflect.DeepEqual(records[0].Kept, []int{1, 2, 3}) {
				t.Fatalf("dedup records = %+v, want a fallback record keeping all three items", records)
			}
		})
	}
}

// A glean answer with no items has nothing to judge, so the experiment sends no dedup call.
func TestGleanDedupSkipsTheCallWhenGleanHasNoItems(t *testing.T) {
	f := &tuneChat{fn: func(i int, r Request) (string, error) {
		if i == 0 {
			return openPointsAnswer("A"), nil
		}
		return `{"summary":"","points":[],"action_items":[],"numbers":[]}`, nil
	}}
	var records []GleanDedupRecord
	comp := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1, GleanDedup: true},
		GleanDedupReport: func(r GleanDedupRecord) { records = append(records, r) }}
	n, err := comp.Compose(context.Background(), turnsTranscript(5), Labels{}, "en")
	if err != nil || strings.Join(n.OpenQuestions, "|") != "A" {
		t.Fatalf("notes = %+v err %v", n, err)
	}
	if len(f.reqs) != 2 {
		t.Fatalf("requests = %d, want no dedup call for an empty glean answer", len(f.reqs))
	}
	if len(records) != 1 || len(records[0].Items) != 0 || len(records[0].Kept) != 0 || records[0].Fallback {
		t.Fatalf("dedup records = %+v, want one empty non-fallback record", records)
	}
}

// On the wire the dedup call is a strict json_schema request with thinking off and the map call's temperature.
func TestGleanDedupWireCallUsesTheSchemaAndMapCallSettings(t *testing.T) {
	first := chunkAnswer{Summary: "S", Points: []Point{{Text: "A", Status: statusOpen}}}
	glean := chunkAnswer{Summary: "", Points: []Point{{Text: "B", Status: statusOpen}, {Text: "C", Status: statusOpen}}}
	rawFirst, _ := json.Marshal(first)
	rawGlean, _ := json.Marshal(glean)
	rs := newRecordingServer(t, func(kind string, n int, _ []byte) (string, int) {
		switch kind {
		case "chunk":
			return string(rawFirst), 0
		case "glean":
			return string(rawGlean), 0
		case "mergeschema": // kindOf sends every keep-only schema here; this run has no summary-merge call.
			return `{"keep":[2]}`, 0
		}
		return "", 500
	})
	c := Composer{Chat: HTTPChat{BaseURL: rs.URL, Client: rs.Client()}, Tuning: NotesTuning{GleanPasses: 1, GleanDedup: true}}
	if _, err := c.Compose(context.Background(), turnsTranscript(5), Labels{}, "en"); err != nil {
		t.Fatal(err)
	}
	if len(rs.bodies) != 3 {
		t.Fatalf("bodies = %d, want the chunk, glean and dedup calls", len(rs.bodies))
	}
	var b struct {
		Messages    []chatMessage  `json:"messages"`
		Temperature float64        `json:"temperature"`
		Args        map[string]any `json:"chat_template_kwargs"`
		RF          struct {
			Type string `json:"type"`
			JS   struct {
				Strict bool           `json:"strict"`
				Schema map[string]any `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal([]byte(rs.bodies[2]), &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Messages) != 2 || b.Messages[0].Role != "system" || b.Messages[1].Role != "user" {
		t.Fatalf("dedup messages = %+v, want one system+user exchange", b.Messages)
	}
	if b.Temperature != 0.3 || b.Args["enable_thinking"] != false {
		t.Fatalf("temperature = %v thinking args = %v, want the map call's 0.3 and thinking off", b.Temperature, b.Args)
	}
	props := b.RF.JS.Schema["properties"].(map[string]any)
	keep := props["keep"].(map[string]any)
	if b.RF.Type != jsonSchemaFormat || !b.RF.JS.Strict || len(props) != 1 || keep["maxItems"] != float64(2) || keep["uniqueItems"] != true {
		t.Fatalf("response_format = %+v", b.RF)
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
	for name, def := range map[string]int{"points": maxChunkPoints, "action_items": maxChunkActionItems, "numbers": maxChunkNumbers} {
		want := def // a field not named keeps the production cap
		if n, ok := caps[name]; ok {
			want = n
		}
		if got := props[name].(map[string]any)["maxItems"]; got != want {
			t.Errorf("%s: maxItems = %v, want %d", name, got, want)
		}
	}
}

// glean + dedup + details helpers: a chat that answers the chunk, the glean and (when asked) the dedup call.
func gleanChat(t *testing.T, first, glean chunkAnswer, dedup string) *tuneChat {
	t.Helper()
	rawFirst, _ := json.Marshal(first)
	rawGlean, _ := json.Marshal(glean)
	return &tuneChat{fn: func(i int, r Request) (string, error) {
		switch i {
		case 0:
			return string(rawFirst), nil
		case 1:
			return string(rawGlean), nil
		case 2:
			return dedup, nil
		}
		return "", fmt.Errorf("unexpected request %d", i)
	}}
}

var detailsFirst = chunkAnswer{Summary: "S", Points: []Point{{Text: "Budget is open", Status: statusOpen}},
	ActionItems: []modelAction{{What: "Send the deck", OwnerEvidence: evUnstated}}, Numbers: []string{"10 seats"}}

var detailsGlean = chunkAnswer{Summary: "ignored", Points: []Point{
	{Text: "Venue is booked for May", Status: statusOpen},
	{Text: "budget is OPEN.", Status: statusOpen}, // restates a main-section point
}, ActionItems: []modelAction{
	{What: "Prepare the invoice", When: "Friday", OwnerEvidence: evUnstated},
	{What: "send the deck!", OwnerEvidence: evUnstated}, // restates a main-section task
}, Numbers: []string{"12 seats", "10  Seats"}}

// GleanDetails: the first answer alone builds the main sections, the glean items land in Notes.Details, one line
// each, and an item a main section already holds is dropped.
// Mutation: notes_tuning.go glean, return first.withMore(more) for GleanDetails too -> RED.
func TestGleanDetailsKeepsTheMainSectionsAndFillsDetails(t *testing.T) {
	text := turnsTranscript(5)
	base, err := Composer{Chat: gleanChat(t, detailsFirst, detailsGlean, ""), Tuning: NotesTuning{GleanPasses: 0}}.Compose(context.Background(), text, Labels{}, "ru")
	if err != nil {
		t.Fatal(err)
	}
	n, err := Composer{Chat: gleanChat(t, detailsFirst, detailsGlean, ""), Tuning: NotesTuning{GleanPasses: 1, GleanDetails: true}}.Compose(context.Background(), text, Labels{}, "ru")
	if err != nil {
		t.Fatal(err)
	}
	if base.Details != nil {
		t.Fatalf("without GleanDetails the notes have Details = %q", base.Details)
	}
	if !reflect.DeepEqual(n.Decisions, base.Decisions) || !reflect.DeepEqual(n.OpenQuestions, base.OpenQuestions) ||
		!reflect.DeepEqual(n.ActionItems, base.ActionItems) || !reflect.DeepEqual(n.Numbers, base.Numbers) || n.Summary != base.Summary {
		t.Fatalf("main sections changed under GleanDetails:\n got %+v\nwant %+v", n.ChunkNotes, base.ChunkNotes)
	}
	want := []string{
		"Venue is booked for May",
		"Prepare the invoice — не указано — Friday",
		"12 seats",
	}
	if !reflect.DeepEqual(n.Details, want) {
		t.Fatalf("Details = %q, want %q", n.Details, want)
	}
}

// The same glean line from two chunks is one Details line (the fuzzy rule), and it is dropped when a main section
// of another chunk holds it.
// Mutation: notes_tuning.go mergeDetails, drop the anySamePoint(key, keys) test -> RED.
func TestGleanDetailsDedupesAcrossChunksAndAgainstMainSections(t *testing.T) {
	glean := chunkAnswer{Points: []Point{{Text: "Venue is booked for May", Status: statusOpen}, {Text: "Hiring plan needs a review", Status: statusOpen}}}
	rawGlean, _ := json.Marshal(glean)
	f := &tuneChat{fn: func(i int, r Request) (string, error) {
		switch {
		case r.Then != "":
			return string(rawGlean), nil
		case strings.Contains(r.User, "part 1 of"):
			return openPointsAnswer("Budget approval is pending"), nil
		case strings.Contains(r.User, "part 2 of"):
			return openPointsAnswer("Hiring plan needs a review"), nil
		}
		return "merged", nil
	}}
	n, err := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1, GleanDetails: true}}.Compose(context.Background(), twoChunkText(), Labels{}, "en")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(n.OpenQuestions, "|"); got != "Budget approval is pending|Hiring plan needs a review" {
		t.Fatalf("main points = %q, want one per chunk", got)
	}
	if got := strings.Join(n.Details, "|"); got != "Venue is booked for May" {
		t.Fatalf("Details = %q, want the repeated line once and the main-section duplicate gone", got)
	}
}

// Details render as the last section, titled in the notes language, and an empty list renders no section.
// Mutation: notes_render.go headings, change the ru details title -> RED.
func TestDetailsRenderUnderALocalisedLastTitle(t *testing.T) {
	n := Notes{ChunkNotes: ChunkNotes{Summary: "S", Numbers: []string{"1 day"},
		Details: []string{"Venue is booked for May", "Prepare the invoice — не указано — Friday"}}}
	ru := NotesMarkdown(Manifest{}, n, "ru")
	en := NotesMarkdown(Manifest{}, n, "en")
	wantTail := "\n## Подробности\n\n- Venue is booked for May\n- Prepare the invoice — не указано — Friday\n"
	if !strings.HasSuffix(ru, wantTail) || !strings.Contains(ru, "## Ключевые цифры и даты\n\n- 1 day\n"+wantTail) {
		t.Fatalf("ru notes_md does not end with the Details section after the numbers:\n%s", ru)
	}
	if !strings.HasSuffix(en, "\n## Details\n\n- Venue is booked for May\n- Prepare the invoice — не указано — Friday\n") {
		t.Fatalf("en notes_md:\n%s", en)
	}
	n.Details = nil
	if got := NotesMarkdown(Manifest{}, n, "ru"); strings.Contains(got, "Подробности") {
		t.Fatalf("empty Details rendered a section:\n%s", got)
	}
	t.Logf("rendered ru notes_md:\n%s", NotesMarkdown(Manifest{}, Notes{ChunkNotes: ChunkNotes{Summary: "Обсудили площадку.",
		OpenQuestions: []string{"Кто платит за зал?"}, Numbers: []string{"3 дня"},
		Details: []string{"Зал забронирован на май", "Подготовить счёт — не указано — пятница"}}}, "ru"))
}

// A keep list that is not exactly unique indices in 1..m cannot name the items to keep: every glean item stays and
// the record says fallback. The call also has room for a long list.
// Mutation: notes_tuning.go parseGleanDedupAnswer, delete the n < 1 || n > m test -> RED.
func TestGleanDedupMalformedKeepListKeepsEveryGleanItem(t *testing.T) {
	// 4 glean items: 2 points, 1 task, 1 number.
	glean := chunkAnswer{Points: []Point{{Text: "G1 alpha", Status: statusOpen}, {Text: "G2 beta", Status: statusOpen}},
		ActionItems: []modelAction{{What: "G3 gamma", OwnerEvidence: evUnstated}}, Numbers: []string{"G4 delta"}}
	for name, keep := range map[string]string{
		"negative":     `{"keep":[-1,-2,-3,-4]}`,
		"zero":         `{"keep":[0,1,2,3]}`,
		"above m":      `{"keep":[1,5]}`,
		"duplicate":    `{"keep":[2,2]}`,
		"one past m":   `{"keep":[1,2,3,4,5]}`,
		"mixed sign":   `{"keep":[1,-4]}`,
		"zero-indexed": `{"keep":[0,1,2,3,4]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := gleanChat(t, detailsFirst, glean, keep)
			var records []GleanDedupRecord
			n, err := Composer{Chat: f, Tuning: NotesTuning{GleanPasses: 1, GleanDedup: true},
				GleanDedupReport: func(r GleanDedupRecord) { records = append(records, r) }}.Compose(context.Background(), turnsTranscript(5), Labels{}, "en")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(n.OpenQuestions, "|"); got != "Budget is open|G1 alpha|G2 beta" {
				t.Fatalf("points = %q, want every glean point kept", got)
			}
			if len(n.ActionItems) != 2 || len(n.Numbers) != 2 {
				t.Fatalf("tasks %d numbers %d, want the glean task and number kept", len(n.ActionItems), len(n.Numbers))
			}
			if len(records) != 1 || !records[0].Fallback || !reflect.DeepEqual(records[0].Kept, []int{1, 2, 3, 4}) {
				t.Fatalf("dedup records = %+v, want a fallback keeping all four", records)
			}
			if got := f.reqs[2].MaxTokens; got != 4096 {
				t.Fatalf("dedup MaxTokens = %d, want 4096", got)
			}
		})
	}
}

func schemaCaps(t *testing.T, s map[string]any) map[string]int {
	t.Helper()
	out := map[string]int{}
	for name, p := range s["properties"].(map[string]any) {
		if n, ok := p.(map[string]any)["maxItems"].(int); ok {
			out[name] = n
		}
	}
	return out
}

// GleanMaxItems caps the glean call's arrays only; the map call keeps the production caps, and without the option
// the glean call sends the map schema.
// Mutation: notes_tuning.go glean, drop the req.Schema = c.gleanSchema() line -> RED.
func TestGleanMaxItemsCapsTheGleanSchemaOnly(t *testing.T) {
	run := func(tun NotesTuning) (mapSchema, gleanSchema map[string]any) {
		f := gleanChat(t, detailsFirst, chunkAnswer{}, "")
		if _, err := (Composer{Chat: f, Tuning: tun}).Compose(context.Background(), turnsTranscript(5), Labels{}, "en"); err != nil {
			t.Fatal(err)
		}
		return f.reqs[0].Schema, f.reqs[1].Schema
	}
	m, g := run(NotesTuning{GleanPasses: 1, GleanMaxItems: map[string]int{"points": 83, "action_items": 12, "numbers": 82}})
	if got, want := schemaCaps(t, m), (map[string]int{"points": 45, "action_items": 12, "numbers": 63}); !reflect.DeepEqual(got, want) {
		t.Fatalf("map schema caps = %v, want %v", got, want)
	}
	if got, want := schemaCaps(t, g), (map[string]int{"points": 83, "action_items": 12, "numbers": 82}); !reflect.DeepEqual(got, want) {
		t.Fatalf("glean schema caps = %v, want %v", got, want)
	}
	m, g = run(NotesTuning{GleanPasses: 1})
	if !reflect.DeepEqual(m, g) {
		t.Fatalf("without GleanMaxItems the glean schema differs from the map schema:\n%v\n%v", g, m)
	}
}
