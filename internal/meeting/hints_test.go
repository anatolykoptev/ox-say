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
	second := `{"t":"answer","text":"synthetic answer","src":"general","quote":""}`
	third := `{"t":"note","text":"synthetic note","src":"general","quote":""}`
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

func TestParseHintLineReturnsRawFieldsWithoutRendering(t *testing.T) {
	memory, ok := ParseHintLine(`{"memory":"` + strings.Repeat("m", hintMemoryChars+20) + `"}`)
	if !ok {
		t.Fatal("a memory line did not parse")
	}
	if utf8.RuneCountInString(memory.Memory) != hintMemoryChars {
		t.Fatalf("memory length = %d, want %d", utf8.RuneCountInString(memory.Memory), hintMemoryChars)
	}
	modelText := strings.Repeat("x", 150)
	line, ok := ParseHintLine(`prefix {"t":"answer","text":"` + modelText + `","src":"general","quote":""} suffix`)
	if !ok {
		t.Fatal("a hint line inside prose did not parse")
	}
	if line.T != "answer" || line.Src != "general" || line.Text != modelText {
		t.Fatalf("hint = %#v, want answer/general with the raw model text preserved", line)
	}
	quoteOnly, ok := ParseHintLine(`{"t":"note","src":"transcript","quote":"Have you used Kubernetes?","label":"Not In Your Notes"}`)
	if !ok {
		t.Fatal("a quote-only factual hint did not parse")
	}
	if quoteOnly.T != "note" || quoteOnly.Src != "transcript" || quoteOnly.Quote != "Have you used Kubernetes?" || quoteOnly.Label != "Not In Your Notes" || quoteOnly.Text != "" {
		t.Fatalf("quote-only hint = %#v, want raw type, source, quote and label with no rendered text", quoteOnly)
	}
	if _, ok := ParseHintLine(`{"t":"answer","text":"","src":"general"}`); ok {
		t.Fatal("a hint with neither text nor quote parsed")
	}
}

func TestAQuoteThatIsNotInItsSourceIsDropped(t *testing.T) {
	line := HintLine{T: "answer", Src: "notes", Quote: "absent synthetic words"}
	if _, ok := GroundHint(line, "completely different synthetic notes", "synthetic transcript"); ok {
		t.Fatal("a quote absent from its notes source passed grounding")
	}
	line.Quote = "thetic words"
	if _, ok := GroundHint(line, "synthetic words", "synthetic transcript"); ok {
		t.Fatal("a partial-word quote passed grounding")
	}
	line.Quote = "$"
	if _, ok := GroundHint(line, "the price is $150", "synthetic transcript"); ok {
		t.Fatal("a quote without a letter or digit passed grounding")
	}
}

func TestQuoteMatchingIgnoresCasePunctuationAndYo(t *testing.T) {
	line := HintLine{T: "answer", Src: "notes", Quote: "Ещё, тариф 150 $/час"}
	h, ok := GroundHint(line, "Синтетическая заметка: еще тариф 150 $ / час.", "synthetic transcript")
	want := "еще тариф 150 $ / час."
	if !ok || h.Kind != "answer" || h.Text != want || h.Src != "notes" || h.Quote != want {
		t.Fatalf("GroundHint = %#v, %v; want the source span %q", h, ok, want)
	}
}

func TestFactualHintsDisplayTheOriginalSourceSpan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		src    string
		source string
		quote  string
		want   string
	}{
		{"notes question mark", "notes", "Acme signed the deal?", "Acme signed the deal.", "Acme signed the deal?"},
		{"transcript question mark", "transcript", "Them: Did Acme sign?", "Did Acme sign.", "Did Acme sign?"},
		{"exclamation mark", "notes", "The deadline is Friday!", "the deadline is Friday", "The deadline is Friday!"},
		{"negative budget", "notes", "Budget: -150 units", "budget -150 units", "Budget: -150 units"},
		{"unicode negative budget", "notes", "Budget: −150 units", "budget −150 units", "Budget: −150 units"},
		{"percent discount", "notes", "Discount: 15%", "discount 15 %", "Discount: 15%"},
		{"postfix currency price", "notes", "Price: 150 $", "price 150$", "Price: 150 $"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notes, transcript := "synthetic notes", "synthetic transcript"
			if tc.src == "notes" {
				notes = tc.source
			} else {
				transcript = tc.source
			}
			h, ok := GroundHint(HintLine{T: "note", Src: tc.src, Quote: tc.quote}, notes, transcript)
			if !ok {
				t.Fatal("the grounded quote was dropped")
			}
			if h.Text != tc.want || h.Quote != tc.want {
				t.Fatalf("GroundHint text %q quote %q, want the original source span %q", h.Text, h.Quote, tc.want)
			}
		})
	}
}

func TestNumberSignsPercentAndCurrencyMustMatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		quote  string
	}{
		{"missing ascii minus", "Budget: -150 units", "Budget: 150 units"},
		{"extra ascii minus", "Budget: 150 units", "Budget: -150 units"},
		{"missing unicode minus", "Budget: −150 units", "Budget: 150 units"},
		{"missing percent", "Discount: 15%", "Discount: 15"},
		{"extra percent", "Discount: 15", "Discount: 15%"},
		{"bare number missing percent", "Discount: 15%", "15"},
		{"missing prefix currency", "Price: $150", "Price: 150"},
		{"missing postfix currency", "Price: 150 $", "Price: 150"},
		{"extra postfix currency", "Price: 150", "Price: 150 $"},
		{"bare number missing minus", "Budget: -150 units", "150 units"},
		{"wrong currency", "Price: 150 €", "Price: 150 $"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := HintLine{T: "note", Src: "notes", Quote: tc.quote}
			if h, ok := GroundHint(line, tc.source, ""); ok {
				t.Fatalf("quote %q grounded against %q as %#v; want it dropped", tc.quote, tc.source, h)
			}
		})
	}
}

func TestFactualHintsDisplayOnlyAVerbatimQuote(t *testing.T) {
	notes := "Acme did not sign the deal"
	line := HintLine{T: "note", Text: "Acme signed the deal", Src: "notes", Quote: "Acme signed the deal"}
	if _, ok := GroundHint(line, notes, "synthetic transcript"); ok {
		t.Fatal("a quote with the opposite polarity passed grounding")
	}
	line.Quote = "Acme did not sign the deal"
	h, ok := GroundHint(line, notes, "synthetic transcript")
	if !ok {
		t.Fatal("the verbatim negative quote was dropped")
	}
	if h.Text != "Acme did not sign the deal" || !strings.Contains(h.Text, "not") {
		t.Fatalf("rendered hint = %q, want the verbatim quote containing not", h.Text)
	}
	if h.Quote != line.Quote || h.Src != "notes" || h.Label != "" {
		t.Fatalf("wire fields = quote %q label %q src %q, want the verified quote and notes source", h.Quote, h.Label, h.Src)
	}
}

func TestFactualQuoteCannotBindAValueToTheWrongSubject(t *testing.T) {
	notes := "Budget: 150 units; attendance: 200"
	line := HintLine{T: "note", Src: "notes", Quote: "Budget: 200 units"}
	if _, ok := GroundHint(line, notes, "synthetic transcript"); ok {
		t.Fatal("a 200 bound to the wrong subject passed as a budget quote")
	}
}

func TestInvalidLabelsAreRemovedAndTheQuoteIsKept(t *testing.T) {
	base := HintLine{T: "note", Src: "notes", Quote: "Acme did not sign the deal"}
	notes := "Acme did not sign the deal"
	for _, label := range []string{"Acme signed", "answer 2", "answer from notes they said"} {
		line := base
		line.Label = label
		h, ok := GroundHint(line, notes, "synthetic transcript")
		if !ok {
			t.Fatalf("label %q dropped the whole hint", label)
		}
		if h.Label != "" || h.Text != base.Quote || h.Quote != base.Quote {
			t.Fatalf("label %q survived as %q with text %q; want it removed and the quote kept", label, h.Label, h.Text)
		}
	}
	line := base
	line.Label = "from notes"
	h, ok := GroundHint(line, notes, "synthetic transcript")
	want := "from notes: " + base.Quote
	if !ok || h.Label != "from notes" || h.Text != want {
		t.Fatalf("valid label rendered as %#v, %v; want label from notes and text %q", h, ok, want)
	}
}

func TestGroundHintCutsModelProseOnlyAfterParsing(t *testing.T) {
	modelText := strings.Repeat("x", 150)
	line, ok := ParseHintLine(`{"t":"answer","src":"general","text":"` + modelText + `"}`)
	if !ok {
		t.Fatal("a raw general answer did not parse")
	}
	h, ok := GroundHint(line, "", "")
	if !ok {
		t.Fatal("a neutral general answer was dropped")
	}
	if utf8.RuneCountInString(h.Text) != 140 {
		t.Fatalf("grounded general answer length = %d, want 140", utf8.RuneCountInString(h.Text))
	}
}

func TestLabelsAreCanonicalWholePhrasesPerSource(t *testing.T) {
	for _, tc := range []struct {
		name      string
		src       string
		label     string
		wantLabel string
	}{
		{"reordered notes words are removed", "notes", "not from notes", ""},
		{"inner whitespace is exact", "notes", "from  notes", ""},
		{"yo is not folded in labels", "notes", "из замёток", ""},
		{"a transcript label on notes is removed", "notes", "they said", ""},
		{"notes label is canonicalised", "notes", "From Notes", "from notes"},
		{"notes answer label survives", "notes", "answer", "answer"},
		{"transcript label is canonicalised", "transcript", "They Said", "they said"},
		{"a notes label on transcript is removed", "transcript", "from notes", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quote := "Acme did not sign the deal"
			notes, transcript := "synthetic notes", "synthetic transcript"
			if tc.src == "notes" {
				notes = quote
			} else {
				transcript = quote
			}
			line := HintLine{T: "note", Src: tc.src, Quote: quote, Label: tc.label}
			h, ok := GroundHint(line, notes, transcript)
			if !ok {
				t.Fatal("the grounded quote was dropped with its label")
			}
			wantText := quote
			if tc.wantLabel != "" {
				wantText = tc.wantLabel + ": " + quote
			}
			if h.Label != tc.wantLabel || h.Text != wantText {
				t.Fatalf("label %q on %s rendered label %q text %q; want label %q text %q", tc.label, tc.src, h.Label, h.Text, tc.wantLabel, wantText)
			}
		})
	}
}

func TestNotInNotesUsesTheTranscriptQuestionVerbatim(t *testing.T) {
	line := HintLine{T: "note", Src: "transcript", Quote: "Have you used Kubernetes?", Label: "not in your notes"}
	h, ok := GroundHint(line, "", "Them: Have you used Kubernetes?")
	want := "not in your notes: Have you used Kubernetes?"
	if !ok || h.Text != want || h.Quote != line.Quote || h.Label != "not in your notes" || h.Src != "transcript" {
		t.Fatalf("not-in-notes hint = %#v, %v; want rendered text %q", h, ok, want)
	}
}

func TestRussianVerbatimQuoteAndLabelPass(t *testing.T) {
	notes := "Заплатить теперь надо в пятницу"
	line := HintLine{T: "answer", Src: "notes", Quote: "Заплатить теперь надо в пятницу", Label: "из заметок"}
	h, ok := GroundHint(line, notes, "synthetic transcript")
	want := "из заметок: Заплатить теперь надо в пятницу"
	if !ok || h.Text != want || h.Label != "из заметок" || h.Quote != line.Quote {
		t.Fatalf("Russian hint = %#v, %v; want rendered text %q", h, ok, want)
	}
}

func TestAQuoteOverFourteenWordsIsDropped(t *testing.T) {
	words := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliet", "kilo", "lima", "mike", "november", "oscar"}
	notes := strings.Join(words, " ")
	line := HintLine{T: "note", Src: "notes", Quote: strings.Join(words[:14], " ")}
	if _, ok := GroundHint(line, notes, ""); !ok {
		t.Fatal("a 14-word quote was dropped")
	}
	line.Quote = notes
	if _, ok := GroundHint(line, notes, ""); ok {
		t.Fatal("a 15-word quote passed grounding")
	}
}

func TestSourceFreeAskCannotUseItsQuoteAsEvidence(t *testing.T) {
	line := HintLine{T: "ask", Text: "Can we confirm the $999 deposit?", Quote: "999 deposit"}
	if _, ok := GroundHint(line, "", ""); ok {
		t.Fatal("a source-free ask used its own quote as digit evidence")
	}
	withSrc := line
	withSrc.Src = "transcript"
	if _, ok := GroundHint(withSrc, "", "The deposit is $999."); ok {
		t.Fatal("an ask carrying a source passed instead of keeping the source-free ask shape")
	}
	h, ok := GroundHint(line, "", "The deposit is $999.")
	if !ok {
		t.Fatal("a source-free ask grounded in the transcript was dropped")
	}
	if h.Text != line.Text || h.Quote != "" || h.Label != "" || h.Src != "" {
		t.Fatalf("ask = %#v, want only the model question with no trusted quote, label or source", h)
	}
}

func TestGeneralMayNotSpeakInTheFirstPerson(t *testing.T) {
	for _, text := range []string{"I have 8 years of Go", "у меня 8 лет"} {
		line := HintLine{T: "answer", Text: text, Src: "general"}
		if _, ok := GroundHint(line, "", ""); ok {
			t.Fatalf("general first-person text %q passed grounding", text)
		}
	}
	line := HintLine{T: "answer", Text: "Kubernetes: container orchestration", Src: "general"}
	h, ok := GroundHint(line, "", "")
	if !ok || h.Text != line.Text || h.Src != "general" || h.Quote != "" || h.Label != "" {
		t.Fatalf("neutral general answer = %#v, %v; want the unverified general prose", h, ok)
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
	if !strings.Contains(system, `{"t":"answer|note","src":"notes|transcript","quote":"exact words","label":"from notes"}`) {
		t.Fatal("the system message does not use the quote-first t/quote/label shape")
	}
	if strings.Contains(system, `{"k"`) {
		t.Fatal("the system message still uses the old k shape")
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
