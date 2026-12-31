package meeting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const gleanTranscript = "[0:01] Me: let us review the budget for the next quarter and the hiring plan for the team\n" +
	"[0:02] Them: the budget for the next quarter is fixed at 150,000 dollars for the whole team this year\n"

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The line filter, on the ADDENDUM13 examples: a Details line is rendered only with more than six words and when less
// than 0.6 of its tokens sit in any one main line. Lines the audit read as trivia or restatements (short ones, and the
// contained ones) go; a line with a fact the main sections lack stays.
// Mutations: keepDetail, drop the word-count test -> the short rows RED; drop the containment test -> the contained row RED;
// change the threshold to 0.9 -> the borderline row RED.
func TestKeepDetailFollowsTheEvaluatedFilter(t *testing.T) {
	main := []string{
		"apple banana cherry damson elderberry fig grape",
		"Mintrud pays a one-off payment to SVO veterans via a social contract from 2027",
		"The city budget for 2027 was approved at 3 sessions",
	}
	var mt []map[string]struct{}
	for _, m := range main {
		mt = append(mt, detailTokens(m))
	}
	for _, tc := range []struct {
		line string
		keep bool
		why  string
	}{
		{"3 вида спорта из 6", false, "six words or fewer (a restatement)"},
		{"90% of businesses saw increased sales", false, "exactly six words is not more than six"},
		{"2027 city budget", false, "bare fragment"},
		{"Speaker 2 thanks Jennifer and Jordan", false, "six words, trivia"},
		{"Mintrud one-off payment to SVO veterans via social contract", false, "contained in a main line (all tokens present)"},
		{"the four reasons behind citizens attitude: staff shortage, weak process management, resources, infrastructure", true, "a fact the main sections lack"},
		{"The 1 Jan 2019 law after the North-West Parliamentary Association meeting set a 3 percent cap", true, "new fact; shares only a number token with the main lines"},
		{"apple banana cherry damson elderberry fig grape honey iguana jackfruit", false, "0.7 of its tokens sit in one main line: contained"},
		{"apple banana cherry damson elderberry zucchini xigua yam wasabi vanilla", true, "0.5 of its tokens sit in one main line: below the threshold"},
		{"The city budget for 2027 was approved with 14 amendments from the council in November", true, "borderline: shares less than 0.6 of its tokens with the budget line"},
	} {
		if got := keepDetail(tc.line, mt); got != tc.keep {
			t.Errorf("keepDetail(%q) = %v, want %v (%s)", tc.line, got, tc.keep, tc.why)
		}
	}
}

// The token definition is the evaluation's: lower-cased words of three or more characters cut to five, and every number
// as written, trailing separators included.
func TestDetailTokensAreTheEvaluatedDefinition(t *testing.T) {
	got := detailTokens("The Budget of 150,000. in Москве, 3.5% и 02.02.2022")
	// "150,000." keeps its trailing full stop: the evaluation's number token is \d[\d.,]*, separators included.
	for _, want := range []string{"the", "budge", "москв", "150,000.", "3.5", "02.02.2022", "150", "000", "2022"} {
		if _, ok := got[want]; !ok {
			t.Errorf("token %q missing from %v", want, got)
		}
	}
	for _, not := range []string{"of", "in", "и", "Budget", "москве", "150,000"} {
		if _, ok := got[not]; ok {
			t.Errorf("token %q should not be there: %v", not, got)
		}
	}
	if c := detailContainment(detailTokens("alpha beta gamma delta epsilon"), detailTokens("alpha beta gamma only")); c < 0.59 || c > 0.61 {
		t.Errorf("containment = %v, want 3 of 5 tokens = 0.6", c)
	}
}

// ---- default-on wiring ----

func chunkOnlyAnswer(t *testing.T) string {
	return mustJSON(t, chunkAnswer{Summary: "Budget review.", Points: []Point{{Text: "The team budget is fixed at 150,000 dollars", Status: "open"}}})
}

// With the zero-value Composer the second look runs: chunk, glean (the chunk request continued with the model's own answer
// and the glean prompt, under the glean caps), dedup (the keep schema); what survives is the Details section, and the
// first answer alone builds the main sections.
// Mutations: Compose, run no glean by default (NoGlean semantics inverted) -> RED; setDetails not called -> RED.
func TestDefaultComposerRunsTheSecondLookAndFillsDetails(t *testing.T) {
	first := chunkOnlyAnswer(t)
	glean := mustJSON(t, chunkAnswer{
		Points:  []Point{{Text: "Hiring for the team waits until the budget for the next quarter is signed off by the board", Status: "open"}, {Text: "The team budget is fixed at 150,000 dollars", Status: "open"}},
		Numbers: []string{"150,000"},
	})
	f := &fakeChat{replies: []string{first, glean, `{"keep":[1]}`}}
	n, err := (Composer{Chat: f}).Compose(context.Background(), gleanTranscript, Labels{Me: "Me", Them: "Them"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 3 {
		t.Fatalf("calls = %d, want 3 (chunk, glean, dedup)", len(f.reqs))
	}
	g := f.reqs[1]
	if g.Then != gleanPrompt || g.Assistant != first || g.System != f.reqs[0].System || g.User != f.reqs[0].User {
		t.Fatalf("the glean call is not the chunk request continued: %+v", g)
	}
	props := g.Schema["properties"].(map[string]any)
	for name, want := range map[string]int{"points": 83, "action_items": 12, "numbers": 82} {
		if got := props[name].(map[string]any)["maxItems"]; got != want {
			t.Errorf("glean cap %s = %v, want %d", name, got, want)
		}
	}
	mapProps := f.reqs[0].Schema["properties"].(map[string]any)
	for name, want := range map[string]int{"points": 45, "action_items": 12, "numbers": 63} {
		if got := mapProps[name].(map[string]any)["maxItems"]; got != want {
			t.Errorf("map cap %s = %v, want %d", name, got, want)
		}
	}
	if d := f.reqs[2]; d.MaxTokens != 4096 || !strings.Contains(d.User, "B1 [point] Hiring for the team") {
		t.Fatalf("dedup request = %+v", d)
	}
	if len(n.Details) != 1 || !strings.HasPrefix(n.Details[0], "Hiring for the team waits") {
		t.Fatalf("Details = %q, want the one kept glean line", n.Details)
	}
	if len(n.Decisions)+len(n.OpenQuestions) != 1 || n.OpenQuestions[0] != "The team budget is fixed at 150,000 dollars" {
		t.Fatalf("the main sections changed: decisions %q open %q", n.Decisions, n.OpenQuestions)
	}
	md := NotesMarkdown(Manifest{}, n, "en")
	if i := strings.Index(md, "## Details"); i < 0 || strings.Index(md, "## Open questions") > i || strings.Contains(md[i:], "## Key numbers") {
		t.Fatalf("Details is not the last section:\n%s", md)
	}
}

// The switch for an A/B turns the pass off; the shipped zero value has it on.
func TestNoGleanLeavesTheFirstPassAlone(t *testing.T) {
	f := &fakeChat{replies: []string{chunkOnlyAnswer(t)}}
	n, err := (Composer{Chat: f, NoGlean: true}).Compose(context.Background(), gleanTranscript, Labels{Me: "Me", Them: "Them"}, "en")
	if err != nil || len(f.reqs) != 1 || len(n.Details) != 0 {
		t.Fatalf("calls %d details %q err %v, want one call and no Details", len(f.reqs), n.Details, err)
	}
}

// If the glean call fails, hits its token limit, times out or answers nonsense, the first-pass notes ship unchanged. A
// failed dedup call keeps every glean line (recall first); a malformed keep list counts as a failed call.
// Mutation: glean, return the error to chunk -> the first rows go RED (the chunk is lost).
func TestAFailedSecondLookShipsTheFirstPassUnchanged(t *testing.T) {
	baseline := func() Notes {
		f := &fakeChat{replies: []string{chunkOnlyAnswer(t)}}
		n, err := (Composer{Chat: f, NoGlean: true}).Compose(context.Background(), gleanTranscript, Labels{Me: "Me", Them: "Them"}, "en")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}()
	for name, tc := range map[string]struct {
		reply string
		err   error
	}{
		"an error":        {"", errors.New("engine fell over")},
		"a cut-off":       {`{"summary":"x`, ErrTruncated},
		"a timeout":       {"", context.DeadlineExceeded},
		"unreadable":      {"not json at all", nil},
		"an unenforced":   {"", ErrUnenforcedSchema},
		"memory pressure": {"", ErrMemoryPressure},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeChat{replies: []string{chunkOnlyAnswer(t), tc.reply}, errs: []error{nil, tc.err}}
			n, err := (Composer{Chat: f}).Compose(context.Background(), gleanTranscript, Labels{Me: "Me", Them: "Them"}, "en")
			if err != nil {
				t.Fatalf("the failed second look failed the notes: %v", err)
			}
			if len(n.Details) != 0 || strings.Join(n.OpenQuestions, "|") != strings.Join(baseline.OpenQuestions, "|") || n.Summary != baseline.Summary {
				t.Fatalf("notes = %+v, want the first pass unchanged", n)
			}
		})
	}
	glean := mustJSON(t, chunkAnswer{Points: []Point{{Text: "Hiring for the team waits until the budget for the next quarter is signed off by the board", Status: "open"}}})
	for name, dedup := range map[string]string{"unreadable": "nope", "out of range": `{"keep":[7]}`, "zero based": `{"keep":[0]}`, "repeats": `{"keep":[1,1]}`} {
		t.Run("dedup "+name, func(t *testing.T) {
			f := &fakeChat{replies: []string{chunkOnlyAnswer(t), glean, dedup}}
			n, err := (Composer{Chat: f}).Compose(context.Background(), gleanTranscript, Labels{Me: "Me", Them: "Them"}, "en")
			if err != nil || len(n.Details) != 1 {
				t.Fatalf("details %q err %v, want the glean line kept when the dedup answer cannot be trusted", n.Details, err)
			}
		})
	}
}

// The keep list is validated: only the schema's object with unique indices in 1..m.
func TestParseGleanDedupAnswerRefusesAMalformedList(t *testing.T) {
	for _, bad := range []string{``, `{}`, `{"keep":null}`, `{"keep":[0]}`, `{"keep":[-1]}`, `{"keep":[4]}`, `{"keep":[1,1]}`, `{"keep":[1],"x":2}`, `{"keep":[1]} {}`, `[1]`} {
		if _, err := parseGleanDedupAnswer(bad, 3); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if got, err := parseGleanDedupAnswer(`{"keep":[3,1]}`, 3); err != nil || len(got) != 2 {
		t.Errorf("a good list: %v %v", got, err)
	}
	if got, err := parseGleanDedupAnswer(`{"keep":[]}`, 3); err != nil || len(got) != 0 {
		t.Errorf("an empty keep list (drop everything) is valid: %v %v", got, err)
	}
}

// A repeated keep key is refused: encoding/json would take the last one and silently drop every candidate (#715 item 4).
// Mutation: notes_glean.go parseGleanDedupAnswer, delete the `repeated_keep` branch -> RED.
func TestParseGleanDedupAnswerRefusesARepeatedKeepKey(t *testing.T) {
	_, err := parseGleanDedupAnswer(`{"keep":[1],"keep":[]}`, 3)
	var de *gleanDedupError
	if !errors.As(err, &de) || de.Reason != "repeated_keep" {
		t.Fatalf("err = %v, want reason repeated_keep", err)
	}
}

// A cut-off object reports cut_off (the object opened but never closed), not empty (no token ever arrived).
// Mutation: notes_glean.go parseGleanDedupAnswer, the key read in the `for dec.More()` loop: `dedupDecodeReasonAfterOpen` -> `dedupDecodeReason` -> RED (the cut-off object reports malformed). The closing-brace path is never the one that classifies this input.
func TestParseGleanDedupAnswerCutOffObject(t *testing.T) {
	_, err := parseGleanDedupAnswer(`{"keep":[1]`, 3)
	var de *gleanDedupError
	if !errors.As(err, &de) || de.Reason != "cut_off" {
		t.Fatalf("err = %v, want reason cut_off", err)
	}
	_, err = parseGleanDedupAnswer("", 3)
	if !errors.As(err, &de) || de.Reason != "empty" {
		t.Fatalf("err = %v, want reason empty", err)
	}
}

// The schema bounds every index to 1..m, so a grammar that honours it cannot emit what the parser refuses.
// Mutation: notes_glean.go gleanDedupSchema, drop minimum/maximum from the items -> RED.
func TestGleanDedupSchemaBoundsTheIndices(t *testing.T) {
	keep := gleanDedupSchema(7)["properties"].(map[string]any)["keep"].(map[string]any)
	item := keep["items"].(map[string]any)
	if item["minimum"] != 1 || item["maximum"] != 7 || keep["maxItems"] != 7 {
		t.Fatalf("keep schema = %v, want items 1..7 and maxItems 7", keep)
	}
}

// Splash answers 400 to a schema keyword its output grammar does not enforce, and uniqueItems is one.
// Mutation: notes_glean.go gleanDedupSchema, add "uniqueItems": true -> RED.
func TestGleanDedupSchemaHasNoUniqueItems(t *testing.T) {
	keep := gleanDedupSchema(7)["properties"].(map[string]any)["keep"].(map[string]any)
	if _, ok := keep["uniqueItems"]; ok {
		t.Fatalf("keep schema = %v, want no uniqueItems", keep)
	}
}

// Every refusal says which check failed, and the WARN of a failed dedup call names it without quoting the answer.
// Mutation: stagelog.go errClass, delete the *gleanDedupError case -> RED (the class falls back to gleanDedupError).
// Mutation: notes_glean.go parseGleanDedupAnswer, key read in the `for dec.More()` loop: `dedupDecodeReasonAfterOpen` -> `dedupDecodeReason` -> RED ("cut off object" reports malformed). value read dec.Decode: dedupDecodeReasonAfterOpen -> dedupDecodeReason -> RED ("cut off after the colon" reports empty or malformed).
func TestGleanDedupFailureWarnNamesTheCheck(t *testing.T) {
	glean := mustJSON(t, chunkAnswer{Points: []Point{{Text: "Hiring for the team waits until the budget for the next quarter is signed off by the board", Status: "open"}}})
	for name, tc := range map[string]struct {
		reply string
		err   error
		class string
	}{
		"cut off":                  {`{"keep":[1,`, nil, "glean_dedup_cut_off"},
		"cut off before the value": {`{"keep"`, nil, "glean_dedup_cut_off"},
		"cut off after the colon":  {`{"keep":`, nil, "glean_dedup_cut_off"},
		"empty":                    {``, nil, "glean_dedup_empty"},
		"cut off object":           {`{"keep":[1]`, nil, "glean_dedup_cut_off"},
		"malformed":                {`SECRET-ANSWER-TEXT`, nil, "glean_dedup_malformed"},
		"out of range":             {`{"keep":[7]}`, nil, "glean_dedup_index_out_of_range"},
		"zero":                     {`{"keep":[0]}`, nil, "glean_dedup_index_out_of_range"},
		"repeat index":             {`{"keep":[1,1]}`, nil, "glean_dedup_repeated_index"},
		"repeat key":               {`{"keep":[1],"keep":[]}`, nil, "glean_dedup_repeated_keep"},
		"no keep":                  {`{}`, nil, "glean_dedup_no_keep"},
		"extra field":              {`{"keep":[1],"x":2}`, nil, "glean_dedup_unknown_field"},
		"trailing":                 {`{"keep":[1]} {}`, nil, "glean_dedup_trailing_json"},
		"truncated":                {"", ErrTruncated, "truncated"},
		"unreadable":               {"", ErrUnreadableAnswer, "unreadable_answer"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeChat{replies: []string{chunkOnlyAnswer(t), glean, tc.reply}, errs: []error{nil, nil, tc.err}}
			var logs bytes.Buffer
			n, err := (Composer{Chat: f, Log: slog.New(slog.NewJSONHandler(&logs, nil))}).Compose(context.Background(), gleanTranscript, Labels{Me: "Me", Them: "Them"}, "en")
			if err != nil || len(n.Details) != 1 {
				t.Fatalf("details %q err %v, want the glean line kept", n.Details, err)
			}
			out := logs.String()
			if !strings.Contains(out, `"error_class":"`+tc.class+`"`) || !strings.Contains(out, `"items":1`) || !strings.Contains(out, fmt.Sprintf(`"answer_bytes":%d}`, len(tc.reply))) {
				t.Fatalf("WARN = %s, want error_class %s, items and answer_bytes", out, tc.class)
			}
			if strings.Contains(out, "SECRET-ANSWER-TEXT") || strings.Contains(out, "Hiring for the team") {
				t.Fatalf("WARN quotes the answer or the transcript: %s", out)
			}
		})
	}
}

// The unreadable answer, pinned end to end through the HTTP path: HTTPChat.Complete must refuse a malformed HTTP 200
// body with ErrUnreadableAnswer, and the dedup WARN must record the exact size of the answer the model returned.
// Mutation: chat.go HTTPChat.Complete, return a plain error instead of wrapping ErrUnreadableAnswer -> RED.
func TestGleanDedupMalformedHTTP200Bytes(t *testing.T) {
	const malformed = "not json at all" // 15 bytes

	// The direct pin: a 200 whose body is not a chat completion is refused with ErrUnreadableAnswer.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(malformed))
	}))
	defer srv.Close()
	if _, err := (HTTPChat{BaseURL: srv.URL}).Complete(context.Background(), Request{}); !errors.Is(err, ErrUnreadableAnswer) {
		t.Fatalf("a malformed 200 body = %v, want ErrUnreadableAnswer", err)
	}

	// The recorded-value pin: the dedup call's answer is the 15-byte malformed text, so the WARN records 15.
	envelope := func(content string) []byte {
		raw, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	glean := mustJSON(t, chunkAnswer{Points: []Point{{Text: "Hiring for the team waits until the budget for the next quarter is signed off by the board", Status: "open"}}})
	var calls int
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		switch calls {
		case 1: // chunk
			_, _ = w.Write(envelope(chunkOnlyAnswer(t)))
		case 2: // glean
			_, _ = w.Write(envelope(glean))
		case 3: // dedup: the model's answer is the malformed text
			_, _ = w.Write(envelope(malformed))
		default: // the summary merge
			_, _ = w.Write(envelope(`{"summary":"Budget review."}`))
		}
	}))
	defer srv2.Close()
	var logs bytes.Buffer
	n, err := (Composer{Chat: HTTPChat{BaseURL: srv2.URL}, Log: slog.New(slog.NewJSONHandler(&logs, nil))}).Compose(context.Background(), gleanTranscript, Labels{Me: "Me", Them: "Them"}, "en")
	if err != nil || len(n.Details) != 1 {
		t.Fatalf("details %q err %v, want the glean line kept", n.Details, err)
	}
	out := logs.String()
	if !strings.Contains(out, `"items":1`) || !strings.Contains(out, `"answer_bytes":15}`) {
		t.Fatalf("WARN = %s, want items 1 and answer_bytes 15", out)
	}
	if strings.Contains(out, malformed) || strings.Contains(out, "Hiring for the team") {
		t.Fatalf("WARN quotes the answer or the transcript: %s", out)
	}
}

// Details lines go through the same label rename as the other sections, and the Russian heading is "Подробности".
func TestDetailsFollowLabelsAndLanguage(t *testing.T) {
	n := Notes{ChunkNotes: ChunkNotes{Summary: "s", Details: []string{"Speaker 1 said the deadline is 1 March for the whole team"}}}
	md := NotesMarkdown(Manifest{}, n, "ru")
	if !strings.Contains(md, "## Подробности") {
		t.Fatalf("no Russian Details heading:\n%s", md)
	}
	if got := notesStrings(n); len(got) == 0 || !strings.Contains(strings.Join(got, "|"), "Speaker 1 said") {
		t.Fatalf("notesStrings omits the Details lines: %v", got)
	}
	changed := labelChanges{free: map[string]string{"Speaker 1": "Anna"}}.apply(n)
	if !strings.Contains(changed.Details[0], "Anna") {
		t.Fatalf("a rename did not reach Details: %q", changed.Details)
	}
}
