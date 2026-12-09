package meeting

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func hintTestTime() time.Time { return time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) }

func hintTestSegment(channel, text string) LiveSegment {
	return LiveSegment{Channel: channel, Text: text, Seq: 1, Start: 1, End: 2}
}

func requireNextAt(t *testing.T, tr *HintTrigger, want time.Time) {
	t.Helper()
	at, ok := tr.Next()
	if !ok || !at.Equal(want) {
		t.Fatalf("Next = %v, %v; want %v", at, ok, want)
	}
}

func TestMyOwnSpeechNeverTriggers(t *testing.T) {
	tr := &HintTrigger{}
	start := hintTestTime()
	for i := range 20 {
		tr.OnCaption(hintTestSegment(LiveMe, "a synthetic answer with enough letters"), start.Add(time.Duration(i)*time.Second))
	}
	if at, ok := tr.Next(); ok {
		t.Fatalf("Next = %v, true; want never armed", at)
	}
	if tr.Due(start.Add(time.Hour)) {
		t.Fatal("Due = true after only me captions")
	}
}

func TestAQuestionRunsAfter300msButNotInsideTheGap(t *testing.T) {
	tr := &HintTrigger{}
	start := hintTestTime()
	tr.OnCaption(hintTestSegment(LiveThem, "What is the synthetic deadline?"), start)
	requireNextAt(t, tr, start.Add(hintQuestionWait))
	if tr.Due(start.Add(hintQuestionWait - time.Millisecond)) {
		t.Fatal("the question became due before its 300 ms coalesce")
	}
	runAt := start.Add(hintQuestionWait)
	if !tr.Due(runAt) {
		t.Fatal("the question was not due at 300 ms")
	}
	tr.Started(runAt)
	tr.Finished(runAt, HintRan)

	second := runAt.Add(3 * time.Second)
	tr.OnCaption(hintTestSegment(LiveThem, "When is the next synthetic checkpoint?"), second)
	requireNextAt(t, tr, second.Add(hintQuestionWait))
	if tr.Due(second.Add(hintQuestionWait)) {
		t.Fatal("a question 3 s after a run became due inside the 6 s gap")
	}
	requireNextAt(t, tr, runAt.Add(hintQuestionGap))
	if !tr.Due(runAt.Add(hintQuestionGap)) {
		t.Fatal("the question was not due when the 6 s gap ended")
	}
}

func TestVolumeLaneNeedsCharsQuietAndGap(t *testing.T) {
	start := hintTestTime()
	t.Run("chars", func(t *testing.T) {
		tr := &HintTrigger{}
		tr.OnCaption(hintTestSegment(LiveThem, strings.Repeat("a", 40)), start)
		tr.OnCaption(hintTestSegment(LiveThem, strings.Repeat("b", 39)), start.Add(100*time.Millisecond))
		if tr.Due(start.Add(100*time.Millisecond + hintDebounce)) {
			t.Fatal("79 chars made the volume lane due")
		}
		if at, ok := tr.Next(); ok {
			t.Fatalf("Next = %v, true after 79 chars; want no further timer", at)
		}
	})

	t.Run("quiet and rearm", func(t *testing.T) {
		tr := &HintTrigger{}
		tr.OnCaption(hintTestSegment(LiveThem, strings.Repeat("a", hintVolumeChars)), start)
		requireNextAt(t, tr, start.Add(hintDebounce))
		tr.OnCaption(hintTestSegment(LiveThem, "more synthetic speech"), start.Add(time.Second))
		requireNextAt(t, tr, start.Add(time.Second+hintDebounce))
		if tr.Due(start.Add(hintDebounce)) {
			t.Fatal("the first debounce stayed due after a later caption")
		}
		if !tr.Due(start.Add(time.Second + hintDebounce)) {
			t.Fatal("the re-armed debounce was not due")
		}
	})

	t.Run("gap", func(t *testing.T) {
		tr := &HintTrigger{}
		tr.OnCaption(hintTestSegment(LiveThem, strings.Repeat("a", hintVolumeChars)), start)
		runAt := start.Add(hintDebounce)
		if !tr.Due(runAt) {
			t.Fatal("the first volume run was not due")
		}
		tr.Started(runAt)
		tr.Finished(runAt, HintRan)

		later := runAt.Add(10 * time.Second)
		tr.OnCaption(hintTestSegment(LiveThem, strings.Repeat("b", hintVolumeChars)), later)
		if tr.Due(later.Add(hintDebounce)) {
			t.Fatal("volume became due inside the 15 s gap")
		}
		requireNextAt(t, tr, runAt.Add(hintVolumeGap))
		if !tr.Due(runAt.Add(hintVolumeGap)) {
			t.Fatal("volume was not due when the 15 s gap ended")
		}
	})
}

func TestShortNoiseNeverCounts(t *testing.T) {
	tr := &HintTrigger{}
	start := hintTestTime()
	for i, text := range []string{"ok", "да", "yes", "123"} {
		tr.OnCaption(hintTestSegment(LiveThem, text), start.Add(time.Duration(i)*time.Second))
	}
	if at, ok := tr.Next(); ok {
		t.Fatalf("Next = %v, true after short noise", at)
	}
	if tr.Due(start.Add(time.Hour)) {
		t.Fatal("Due = true after short noise")
	}
}

func TestACaptionDuringACallSetsAgainAndRunsOnce(t *testing.T) {
	tr := &HintTrigger{}
	start := hintTestTime()
	tr.OnCaption(hintTestSegment(LiveThem, "What is the synthetic first question?"), start)
	runAt := start.Add(hintQuestionWait)
	if !tr.Due(runAt) {
		t.Fatal("the first question was not due")
	}
	tr.Started(runAt)
	for i := range 3 {
		tr.OnCaption(hintTestSegment(LiveThem, fmt.Sprintf("What is synthetic follow-up %d?", i+1)), runAt.Add(time.Duration(i+1)*100*time.Millisecond))
	}
	finishAt := runAt.Add(time.Second)
	tr.Finished(finishAt, HintRan)
	if tr.Due(finishAt) {
		t.Fatal("the follow-up became due inside the question gap")
	}
	secondAt := runAt.Add(hintQuestionGap)
	if !tr.Due(secondAt) {
		t.Fatal("captions during the call did not arm exactly one follow-up run")
	}
	tr.Started(secondAt)
	tr.Finished(secondAt, HintRan)
	if at, ok := tr.Next(); ok {
		t.Fatalf("Next = %v, true after the one follow-up run; want no third run", at)
	}
}

func TestHeldRetriesAfter5sFailedAfter60s(t *testing.T) {
	start := hintTestTime()
	for _, tc := range []struct {
		name    string
		outcome HintOutcome
		wait    time.Duration
	}{
		{"held", HintHeld, hintHeldRetry},
		{"failed", HintFailed, hintFailBackoff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &HintTrigger{}
			tr.OnCaption(hintTestSegment(LiveThem, "What is the synthetic retry question?"), start)
			runAt := start.Add(hintQuestionWait)
			if !tr.Due(runAt) {
				t.Fatal("the initial question was not due")
			}
			tr.Started(runAt)
			finishAt := runAt.Add(700 * time.Millisecond)
			tr.Finished(finishAt, tc.outcome)
			requireNextAt(t, tr, finishAt.Add(tc.wait))
			if tr.Due(finishAt.Add(tc.wait - time.Millisecond)) {
				t.Fatalf("a %s call retried before %v", tc.name, tc.wait)
			}
			if !tr.Due(finishAt.Add(tc.wait)) {
				t.Fatalf("a %s call did not retry at %v", tc.name, tc.wait)
			}
		})
	}
}

func TestSkipSplitAcrossDeltas(t *testing.T) {
	var gate HintGate
	if lines := gate.Feed("[sk"); len(lines) != 0 {
		t.Fatalf("Feed([sk) released %v", lines)
	}
	if lines := gate.Feed("ip]\n"); len(lines) != 0 {
		t.Fatalf("Feed(ip]\\n) released %v", lines)
	}
	lines, skipped := gate.Close()
	if !skipped || len(lines) != 0 {
		t.Fatalf("Close = lines %v skipped %v; want no lines and skipped", lines, skipped)
	}

	gate = HintGate{}
	_ = gate.Feed("[skip] extra")
	lines, skipped = gate.Close()
	if skipped {
		t.Fatalf("[skip] extra was treated as a skip; lines %v", lines)
	}
}

func TestSkipAfterAReleasedLineIsNotASkip(t *testing.T) {
	for _, tail := range []string{"[skip]", "[skip]\n", "[skip]\n\n"} {
		t.Run(fmt.Sprintf("tail %q", tail), func(t *testing.T) {
			var gate HintGate
			first := `{"memory":"synthetic memory"}`
			if lines := gate.Feed(first + "\n"); len(lines) != 1 || lines[0] != first {
				t.Fatalf("the first JSON line released %v", lines)
			}
			lines := gate.Feed(tail)
			tailLines, skipped := gate.Close()
			lines = append(lines, tailLines...)
			if skipped {
				t.Fatalf("[skip] after a released line was treated as a skip; lines %v", lines)
			}
		})
	}
}

func TestLinesAreReleasedAsTheyClose(t *testing.T) {
	first := `{"memory":"synthetic memory"}`
	second := `{"k":"answer","text":"synthetic answer","src":"general","quote":""}`
	third := `{"k":"note","text":"synthetic note","src":"general","quote":""}`
	var gate HintGate
	feeds := []string{
		first[:10],
		first[10:] + "\n" + second[:12],
		second[12:] + "\n" + third[:8],
		third[8:],
	}
	var released []string
	for i, delta := range feeds {
		lines := gate.Feed(delta)
		released = append(released, lines...)
		switch i {
		case 0:
			if len(lines) != 0 {
				t.Fatalf("delta %d released %v before a newline", i, lines)
			}
		case 1:
			if len(lines) != 1 || lines[0] != first {
				t.Fatalf("delta %d released %v, want only the first line", i, lines)
			}
		case 2:
			if len(lines) != 1 || lines[0] != second {
				t.Fatalf("delta %d released %v, want only the second line", i, lines)
			}
		case 3:
			if len(lines) != 0 {
				t.Fatalf("delta %d released %v before Close", i, lines)
			}
		}
	}
	lines, skipped := gate.Close()
	if skipped {
		t.Fatal("JSON lines were treated as [skip]")
	}
	released = append(released, lines...)
	if len(lines) != 1 || lines[0] != third {
		t.Fatalf("Close released %v, want the unterminated third line", lines)
	}
	if len(released) != 3 {
		t.Fatalf("released %d lines, want 3: %q", len(released), released)
	}
}

func TestProseIsIgnored(t *testing.T) {
	var gate HintGate
	lines := gate.Feed("Sure! Here are hints\n")
	tail, skipped := gate.Close()
	lines = append(lines, tail...)
	if skipped {
		t.Fatal("prose was treated as [skip]")
	}
	for _, line := range lines {
		if _, ok := ParseHintLine(line); ok {
			t.Fatalf("prose line %q parsed as a hint", line)
		}
	}
}

func TestParseHintLineReadsMemoryAndCutsHintText(t *testing.T) {
	memory, ok := ParseHintLine(`{"memory":"` + strings.Repeat("m", hintMemoryChars+20) + `"}`)
	if !ok {
		t.Fatal("a memory line did not parse")
	}
	if utf8.RuneCountInString(memory.Memory) != hintMemoryChars {
		t.Fatalf("memory length = %d, want %d", utf8.RuneCountInString(memory.Memory), hintMemoryChars)
	}
	line, ok := ParseHintLine(`prefix {"k":"answer","text":"` + strings.Repeat("x", 150) + `","src":"general","quote":""} suffix`)
	if !ok {
		t.Fatal("a hint line inside prose did not parse")
	}
	if line.K != "answer" || line.Src != "general" || utf8.RuneCountInString(line.Text) != 140 {
		t.Fatalf("hint = %#v, want answer/general with text cut to 140 chars", line)
	}
	if _, ok := ParseHintLine(`{"k":"answer","text":"","src":"general"}`); ok {
		t.Fatal("a hint with empty text parsed")
	}
}

func TestAQuoteThatIsNotInItsSourceIsDropped(t *testing.T) {
	line := HintLine{K: "answer", Text: "A synthetic answer", Src: "notes", Quote: "absent synthetic words"}
	if _, _, _, ok := GroundHint(line, "completely different synthetic notes", "synthetic transcript"); ok {
		t.Fatal("a quote absent from its notes source passed grounding")
	}
	line.Text = "thetic words"
	line.Quote = "thetic words"
	if _, _, _, ok := GroundHint(line, "synthetic words", "synthetic transcript"); ok {
		t.Fatal("a partial-word quote passed grounding")
	}
}

func TestQuoteMatchingIgnoresCasePunctuationAndYo(t *testing.T) {
	line := HintLine{K: "answer", Text: "Ещё тариф 150 в час", Src: "notes", Quote: "Ещё, тариф 150 $/час"}
	kind, text, src, ok := GroundHint(line, "Синтетическая заметка: еще тариф 150 $ / час.", "synthetic transcript")
	if !ok || kind != "answer" || text != line.Text || src != "notes" {
		t.Fatalf("GroundHint = %q %q %q %v, want the notes-grounded answer", kind, text, src, ok)
	}
}

func TestAnInventedNumberNeverPasses(t *testing.T) {
	notes := "Budget synthetic note: 150 units."
	base := HintLine{K: "answer", Src: "notes", Quote: "Budget synthetic note: 150 units"}
	base.Text = "The synthetic budget is 200 units"
	if _, _, _, ok := GroundHint(base, notes, "synthetic transcript"); ok {
		t.Fatal("an invented 200 passed grounding")
	}
	base.Text = "The synthetic budget is 150 units"
	if _, _, _, ok := GroundHint(base, notes, "synthetic transcript"); !ok {
		t.Fatal("the grounded 150 was dropped")
	}
}

func TestARealQuoteCannotCarryAnInventedClaim(t *testing.T) {
	line := HintLine{K: "note", Text: "Acme signed the deal", Src: "notes", Quote: "Project is in discovery"}
	if _, _, _, ok := GroundHint(line, "Project is in discovery", "synthetic transcript"); ok {
		t.Fatal("a real quote carried the invented claim")
	}
}

func TestAHintNumberMustOccurInsideTheQuote(t *testing.T) {
	line := HintLine{K: "note", Text: "Budget: 200 units", Src: "notes", Quote: "Budget: 150 units"}
	if _, _, _, ok := GroundHint(line, "Budget: 150 units", "200 attendees"); ok {
		t.Fatal("200 came from the transcript outside the quote and passed grounding")
	}
}

func TestGroundedClaimsPassInEnglishAndRussian(t *testing.T) {
	en := HintLine{K: "note", Text: "Acme signed the deal for 200 units", Src: "notes", Quote: "Acme signed the deal for 200 units"}
	if _, _, _, ok := GroundHint(en, "Acme signed the deal for 200 units in March.", "synthetic transcript"); !ok {
		t.Fatal("the grounded English claim was dropped")
	}
	ru := HintLine{K: "note", Text: "Акме подпишет сделку на 200 единиц", Src: "notes", Quote: "Акме подписала сделку на 200 единиц"}
	if _, _, _, ok := GroundHint(ru, "Акме подписала сделку на 200 единиц в марте.", "synthetic transcript"); !ok {
		t.Fatal("the grounded Russian claim was dropped")
	}
}

func TestSourceFreeAskCannotUseItsQuoteAsEvidence(t *testing.T) {
	line := HintLine{K: "ask", Text: "Can we confirm the $999 deposit?", Quote: "999 deposit"}
	if _, _, _, ok := GroundHint(line, "", ""); ok {
		t.Fatal("a source-free ask used its own quote as digit evidence")
	}
	if _, _, _, ok := GroundHint(line, "", "The deposit is $999."); !ok {
		t.Fatal("a source-free ask grounded in the transcript was dropped")
	}
}

func TestGeneralMayNotSpeakInTheFirstPerson(t *testing.T) {
	for _, text := range []string{"I have 8 years of Go", "у меня 8 лет"} {
		line := HintLine{K: "answer", Text: text, Src: "general"}
		if _, _, _, ok := GroundHint(line, "", ""); ok {
			t.Fatalf("general first-person text %q passed grounding", text)
		}
	}
	line := HintLine{K: "answer", Text: "Kubernetes: container orchestration", Src: "general"}
	if _, _, _, ok := GroundHint(line, "", ""); !ok {
		t.Fatal("a neutral general answer was dropped")
	}
}

func TestLooksLikeQuestion(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"What time does the synthetic call end", true},
		{"когда начинается синтетическая проверка", true},
		{"This ends with a question mark?", true},
		{"A synthetic statement.", false},
		{"?", true},
	} {
		if got := LooksLikeQuestion(tc.text); got != tc.want {
			t.Errorf("LooksLikeQuestion(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestPromptKeepsNotesInTheSystemMessageAndCapsTheWindows(t *testing.T) {
	notes := "SYNTHETIC_NOTES_BLUE"
	system, user := BuildHintPrompt(
		HintContext{Notes: notes, Language: "en"},
		"SYNTHETIC_MEMORY",
		[]Hint{{Text: "first synthetic shown"}, {Text: "latest synthetic shown"}},
		[]LiveSegment{
			{Channel: LiveMe, Text: "You first synthetic part"},
			{Channel: LiveMe, Text: "you second synthetic part"},
			{Channel: LiveThem, Text: "Them synthetic question"},
		},
		[]LiveSegment{{Channel: LiveThem, Text: "FRESH_HEAD" + strings.Repeat("x", hintNewChars) + "FRESH_TAIL"}},
	)
	if !strings.Contains(system, notes) {
		t.Fatal("the system message does not contain the notes")
	}
	if strings.Contains(user, notes) {
		t.Fatal("the user message contains the notes")
	}
	if !strings.Contains(system, "Write hints in: en.") {
		t.Fatal("the system message does not pin the language")
	}
	merged := "You: You first synthetic part you second synthetic part\nThem: Them synthetic question"
	if !strings.Contains(user, merged) {
		t.Fatalf("the user message does not merge same-speaker captions; want %q in:\n%s", merged, user)
	}
	if strings.Contains(user, "Me:") || strings.Contains(user, "Speaker:") {
		t.Fatal("the transcript uses labels other than You:/Them:")
	}
	if strings.Contains(user, "FRESH_HEAD") {
		t.Fatal("the fresh window kept its oldest chars beyond the cap")
	}
	if !strings.Contains(user, "FRESH_TAIL") {
		t.Fatal("the fresh window lost its newest chars")
	}
	freshSection := user[strings.Index(user, "Transcript, NEW:\n")+len("Transcript, NEW:\n"):]
	if utf8.RuneCountInString(freshSection) > hintNewChars {
		t.Fatalf("the fresh window is %d chars, want at most %d", utf8.RuneCountInString(freshSection), hintNewChars)
	}
	firstFresh, _, _ := strings.Cut(freshSection, "\n")
	if !strings.HasPrefix(firstFresh, "Them: ") {
		t.Fatalf("the first fresh transcript line lost its speaker label: %q", firstFresh)
	}
	if !strings.Contains(user, "- latest synthetic shown") {
		t.Fatal("the user message does not list already-shown hints")
	}
}
