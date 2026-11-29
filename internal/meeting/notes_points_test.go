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

// Grounding is exact on digits and whole on dates, and forgiving only on the
// writing of one number: grouping spaces, leading zeros, a time's separator.
// Mutations: notes_ground.go -- bind no month to a day -> the "3 июня" rows
// RED; collapse every space between digit runs -> the "3 14" rows RED; drop
// the time keys -> the "09:30" rows RED.
func TestGroundingOracle(t *testing.T) {
	tests := []struct {
		name  string
		chunk string
		cand  string
		keep  bool
	}{
		{"grouped rubles", "the budget is 120 000 ₽", "120 000 ₽", true},
		{"nbsp grouping", "the budget is 120 000 ₽", "120 000 ₽", true},
		{"thin grouping", "the budget is 120 000 ₽", "120 000 ₽", true},
		{"millions", "we raised 1 200 000 so far", "1 200 000", true},
		{"millions ungrouped", "we raised 1 200 000 so far", "1200000", true},
		{"invented amount", "the budget is 120 000 ₽", "130 000 ₽", false},
		{"ordinal", "до 3-го числа", "3-го", true},
		{"range", "рост 10–15%", "10–15%", true},
		{"range invented end", "рост 10–15%", "10–20%", false},
		{"decimal comma", "pi is 3,14", "3,14", true},
		{"decimal point is another writing", "pi is 3,14", "3.14", false},
		{"time leading zero", "встреча в 9:30 утра", "09:30", true},
		{"time dot", "встреча в 9.30 утра", "9:30", true},
		{"time space", "встреча в 9 30 утра", "09:30", true},
		{"time other minute", "встреча в 9:30 утра", "9:45", false},
		{"adjacent numbers are not one", "rooms 3 14 and 5", "314", false},
		{"adjacent numbers kept apart", "rooms 3 14 and 5", "3 14", true},
		{"day of another month", "3 мая, 10 июня", "3 июня", false},
		{"first date whole", "3 мая, 10 июня", "3 мая", true},
		{"second date whole", "3 мая, 10 июня", "10 июня", true},
		{"swapped day and month", "3 мая, 10 июня", "10 мая", false},
		{"ordinal day with month", "до 3-го июня", "3 июня", true},
		{"en month first, ru order", "deadline March 3", "3 March", true},
		{"en day first", "deadline 3 March", "March 3", true},
		{"en month without day", "we met in March", "March 3", false},
		{"en second date", "March 3, June 10", "June 3", false},
		{"year not spoken", "3 мая", "3 мая 2026", false},
		{"year spoken, not asked", "3 мая 2026", "3 мая", true},
		{"numeric date", "сдать до 03.06.2026", "3 июня 2026", true},
		{"numeric date other month", "сдать до 03.06.2026", "3 мая 2026", false},
		{"sentence end keeps the day away from the month", "Use room 12. June 3 is the deadline.", "June 3", true},
		{"invented day across a sentence end", "Use room 12. June 3 is the deadline.", "June 12", false},
		{"ru sentence end keeps the day away", "Комната 12. 3 июня дедлайн.", "3 июня", true},
		{"ru invented day across a sentence end", "Комната 12. 3 июня дедлайн.", "12 июня", false},
		{"semicolon splits too", "room 12; June 3 it is", "June 12", false},
		{"month without a day, day after a sentence end", "We meet in June. 12 people came.", "June 12", false},
		{"month without a day, day before a sentence end", "Room 12. June is the deadline.", "June 12", false},
		{"ru month without a day, day before a sentence end", "Комната 12. Июнь дедлайн.", "12 июня", false},
		{"ru month without a day, day after a sentence end", "Дедлайн в июне. 12 человек пришли.", "12 июня", false},
		{"spaced pair without time context", "rooms 3 14 and 5", "03:14", false},
		{"spaced time after at", "meet at 9 30 sharp", "9:30", true},
		{"spaced time before a marker", "приходи 9 30 вечера", "09:30", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			idx := newTextIndex("[0:01] Me: " + tc.chunk + "\n")
			kept := len(groundNumbers([]string{tc.cand}, idx)) == 1
			if kept != tc.keep {
				t.Errorf("groundNumbers(%q) over %q kept = %v, want %v", tc.cand, tc.chunk, kept, tc.keep)
			}
			if wantWhen := map[bool]string{true: tc.cand, false: ""}[tc.keep]; groundWhen(tc.cand, idx) != wantWhen {
				t.Errorf("groundWhen(%q) over %q = %q, want %q", tc.cand, tc.chunk, groundWhen(tc.cand, idx), wantWhen)
			}
		})
	}
}
