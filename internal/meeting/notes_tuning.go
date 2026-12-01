package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
)

// NotesTuning switches experimental variants of the notes pipeline, so an eval can A/B them. The zero value is
// the pipeline as it ships: every request is byte-identical to the one sent without this struct (see
// TestDefaultTuningSendsTheSameRequestBytesAsBefore). Nothing in production sets it.
type NotesTuning struct {
	// ChunkChars is the target size of one map step's transcript, in characters; 0 means ChunkChars. The chunker
	// still breaks only at turn ends and still keeps every chunk inside the token budget (chunkTokenBudget).
	ChunkChars int
	// OverlapTurns prepends the last N turns of the previous chunk to a chunk's prompt, marked as context that is
	// already covered; 0 sends none.
	OverlapTurns int
	// GleanPasses is the number of extra "what did you miss" calls after a chunk's answer: 0 or 1 (more is 1).
	GleanPasses int
	// HandoverNames asks the model to name a speaker by the name they were introduced or given the floor with.
	HandoverNames bool
	// SummarySchema sends the summary merge as a json_schema {"summary": string} call and reads the answer
	// from the JSON.
	SummarySchema bool
	// MaxItems caps arrays of the map step's json_schema by field name (points, action_items, numbers), so a
	// grammar-constrained answer cannot run away into an unbounded list; a field not named, or 0, has no cap.
	MaxItems map[string]int
}

// mapSchema is the map step's json_schema: chunkSchema, with MaxItems on the arrays it names.
func (c Composer) mapSchema() map[string]any {
	s := chunkSchema()
	for name, n := range c.Tuning.MaxItems {
		if n <= 0 {
			continue
		}
		if p, ok := s["properties"].(map[string]any)[name].(map[string]any); ok && p["type"] == "array" {
			p["maxItems"] = n
		}
	}
	return s
}

func (c Composer) chunkChars() int {
	if c.Tuning.ChunkChars > 0 {
		return c.Tuning.ChunkChars
	}
	return ChunkChars
}

// lastLines is the last n lines of a chunk (the chunker breaks only at turn ends, so a line is a turn or a cut
// piece of one); "" for n <= 0.
func lastLines(text string, n int) string {
	if n <= 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// chunkUser is the user message of a map call: with an overlap it carries the previous chunk's last turns as
// context only. The overlap is not part of the text the answer is checked against, so a quote from it never
// verifies.
func (c Composer) chunkUser(i, total int, text string) string {
	head := fmt.Sprintf("This is part %d of %d of a meeting transcript. Write the notes for this part only.\n\n", i+1, total)
	if c.overlap == "" {
		return head + "TRANSCRIPT PART:\n" + text
	}
	return head + "CONTEXT ONLY, already covered, do not extract points from this part (it is the end of the previous part, here so you can follow the conversation):\n" +
		c.overlap + "\n\nTRANSCRIPT PART:\n" + text
}

// handoverNamesRule is the one line HandoverNames adds to the map prompt.
const handoverNamesRule = "When a speaker is introduced or given the floor by name, such as \"Максут Игоревич, пожалуйста\" or \"over to you, Maria\", " +
	"use that name for that speaker's points instead of the generic speaker label (Speaker N). Never invent a surname that was not said."

func (c Composer) chunkSystem(l Labels, lang string) string {
	s := chunkSystem(l, lang)
	if c.Tuning.HandoverNames {
		s += " " + handoverNamesRule
	}
	return s
}

// gleanPrompt follows the gleaning step of Microsoft GraphRAG's entity extraction prompt ("MANY entities were
// missed in the last extraction. Add them below using the same format", github.com/microsoft/graphrag, MIT),
// adapted to meeting notes: the same chunkSchema, empty arrays when nothing is missing.
const gleanPrompt = "MANY facts, numbers, names, decisions and action items from this transcript part were missed in your previous answer. " +
	"Add ONLY the ones that are missing from it, in the same format and under the same rules; do not repeat anything your previous answer already holds. " +
	"If nothing is missing, answer with empty arrays and an empty summary."

// glean sends one more call on the same chunk: the chunk request unchanged, then the model's own answer and
// gleanPrompt. What it adds joins first (see withMore). Any failure keeps first: the extra call can only add.
func (c Composer) glean(ctx context.Context, req Request, raw string, first chunkAnswer) chunkAnswer {
	if c.Before != nil && c.Before(ctx) != nil {
		return first
	}
	req.Assistant, req.Then = raw, gleanPrompt
	got, err := c.call(ctx, req)
	if err == nil {
		var more chunkAnswer
		if err = json.Unmarshal([]byte(got), &more); err == nil {
			return first.withMore(more)
		}
	}
	c.logf("notes: the glean call failed, keeping the first answer", slog.String("error_class", errClass(err)))
	return first
}

// withMore is a plus the points, tasks and numbers of b that a does not already hold, compared by normKey. The
// summary stays a's.
func (a chunkAnswer) withMore(b chunkAnswer) chunkAnswer {
	out := chunkAnswer{Summary: a.Summary,
		Points:      append([]Point(nil), a.Points...),
		ActionItems: append([]modelAction(nil), a.ActionItems...),
		Numbers:     append([]string(nil), a.Numbers...)}
	seen := map[string]bool{}
	for _, p := range a.Points {
		seen["p:"+normKey(p.Text)] = true
	}
	for _, m := range a.ActionItems {
		seen["a:"+normKey(m.What)] = true
	}
	for _, n := range a.Numbers {
		seen["n:"+normKey(n)] = true
	}
	for _, p := range b.Points {
		if k := "p:" + normKey(p.Text); normKey(p.Text) != "" && !seen[k] {
			seen[k] = true
			out.Points = append(out.Points, p)
		}
	}
	for _, m := range b.ActionItems {
		if k := "a:" + normKey(m.What); normKey(m.What) != "" && !seen[k] {
			seen[k] = true
			out.ActionItems = append(out.ActionItems, m)
		}
	}
	for _, n := range b.Numbers {
		if k := "n:" + normKey(n); normKey(n) != "" && !seen[k] {
			seen[k] = true
			out.Numbers = append(out.Numbers, n)
		}
	}
	return out
}

// summarySchema is the answer shape of the summary merge under SummarySchema.
func summarySchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"summary": map[string]any{"type": "string"}},
		"required":             []string{"summary"},
		"additionalProperties": false,
	}
}

// summaryFromJSON reads the summary out of a summarySchema answer; an unreadable or empty one is an error, so
// mergeSummary keeps the partial summaries.
func summaryFromJSON(raw string) (string, error) {
	var a struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Summary) == "" {
		return "", errEmptyNotes
	}
	return a.Summary, nil
}
