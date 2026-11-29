package meeting

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A number the model invented is dropped; one the transcript holds stays.
// Mutation: internal/meeting/notes_points.go groundNumbers, return lines unchanged -> RED.
func TestGroundNumbersKeepOnlyDigitsPresentInChunk(t *testing.T) {
	idx := newTextIndex("[0:01] Me: the budget is 120 000 rubles.\n")
	got := groundNumbers([]string{"budget 120 000 rubles", "deadline March 3"}, idx)
	if len(got) != 1 || got[0] != "budget 120 000 rubles" {
		t.Fatalf("groundNumbers = %q, want only the budget line", got)
	}
}

// Grouping spaces inside a number are spelling, not substance: ASCII space,
// NBSP, thin space and narrow NBSP all normalize away; the decimal separator
// does not. A line with no digits is not the model inventing a number and is
// kept as written.
func TestGroundNumbersNormalisesGroupingSpaces(t *testing.T) {
	idx := newTextIndex("[0:01] Me: the budget is 120 000 rubles and pi is 3,14.\n")
	lines := []string{
		"budget 120 000 rubles",
		"budget 120 000 rubles",
		"budget 120 000 rubles",
		"budget 120 000 rubles",
		"pi 3,14",
		"pi 3.14",
		"no digits here",
	}
	got := groundNumbers(lines, idx)
	want := []string{
		"budget 120 000 rubles",
		"budget 120 000 rubles",
		"budget 120 000 rubles",
		"budget 120 000 rubles",
		"pi 3,14",
		"no digits here",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("groundNumbers = %q, want %q", got, want)
	}
}

// Mutation: internal/meeting/notes_points.go groundWhen, return when unchanged -> RED.
func TestGroundWhenDropsADateWhoseDigitsAreNotInChunk(t *testing.T) {
	idx := newTextIndex("[0:01] Me: we spoke about March.\n")
	if got := groundWhen("March 3", idx); got != "" {
		t.Fatalf("groundWhen = %q, want empty", got)
	}
}

// The Composer's map-step check is the production call site: an invented key
// number and an invented action date never reach ChunkNotes.
// Mutation: internal/meeting/notes_points.go chunkAnswer.notes, delete the
// groundNumbers call -> RED on Numbers; modelAction.checked, delete the
// groundWhen call -> RED on When.
func TestChunkAnswerNotesGroundsNumbersAndActionDates(t *testing.T) {
	a := chunkAnswer{
		Summary: "s",
		Numbers: []string{"budget 120 000 rubles", "deadline March 3"},
		ActionItems: []modelAction{
			{What: "send the invoice", When: "March 3"},
			{What: "prepare the budget review", When: "after the budget review"},
		},
	}
	got := a.notes("[0:01] Me: the budget is 120 000 rubles.\n", Labels{})
	if len(got.Numbers) != 1 || got.Numbers[0] != "budget 120 000 rubles" {
		t.Fatalf("Numbers = %q, want only the grounded budget line", got.Numbers)
	}
	if len(got.ActionItems) != 2 {
		t.Fatalf("ActionItems = %+v, want both tasks", got.ActionItems)
	}
	if got.ActionItems[0].When != "" {
		t.Errorf("invented action date = %q, want empty", got.ActionItems[0].When)
	}
	if got.ActionItems[1].When != "after the budget review" {
		t.Errorf("date text without digits = %q, want unchanged", got.ActionItems[1].When)
	}
}

// An unenforced schema is a failed chunk, not malformed JSON worth a second
// identical call: the Composer takes ErrTruncated's no-retry path and the
// generic failure path marks the piece lost.
func TestComposeCountsAnUnenforcedSchemaAsAFailedChunk(t *testing.T) {
	f := &fakeChat{errs: []error{ErrUnenforcedSchema}}
	_, err := Composer{Chat: f}.Compose(context.Background(), "[0:01] Me: hello there everyone\n", Labels{}, "en")
	if !errors.Is(err, ErrNoNotes) {
		t.Fatalf("err = %v, want ErrNoNotes", err)
	}
	if len(f.reqs) != 1 {
		t.Fatalf("requests = %d, want one: an unenforced schema must not be retried as malformed JSON", len(f.reqs))
	}
	f = &fakeChat{errs: []error{ErrUnenforcedSchema}}
	restarts := 1
	parts, lost, err := Composer{Chat: f}.summarise(context.Background(), Labels{}, "en", 0, 1,
		"[0:01] Me: hello there everyone\n", &restarts, 0)
	if err != nil || len(parts) != 0 || !lost {
		t.Fatalf("summarise = %d parts, lost %v, err %v; want the piece lost", len(parts), lost, err)
	}
}
