package meeting

import (
	"errors"
	"fmt"
	"reflect"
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
	if lines, _ := gate.Feed("[sk"); len(lines) != 0 {
		t.Fatalf("Feed([sk) released %v", lines)
	}
	if lines, _ := gate.Feed("ip]\n"); len(lines) != 0 {
		t.Fatalf("Feed(ip]\\n) released %v", lines)
	}
	lines, skipped := gate.Close()
	if !skipped || len(lines) != 0 {
		t.Fatalf("Close = lines %v skipped %v; want no lines and skipped", lines, skipped)
	}

	gate = HintGate{}
	_, _ = gate.Feed("[skip] extra")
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
			if lines, _ := gate.Feed(first + "\n"); len(lines) != 1 || lines[0] != first {
				t.Fatalf("the first JSON line released %v", lines)
			}
			lines, _ := gate.Feed(tail)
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
	second := `{"t":"answer","src":"notes","id":"N1"}`
	third := `{"t":"general","text":"synthetic general"}`
	var gate HintGate
	feeds := []string{
		first[:10],
		first[10:] + "\n" + second[:12],
		second[12:] + "\n" + third[:8],
		third[8:],
	}
	var released []string
	for i, delta := range feeds {
		lines, err := gate.Feed(delta)
		if err != nil {
			t.Fatal(err)
		}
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
	lines, _ := gate.Feed("Sure! Here are hints\n")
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
	line, ok := ParseHintLine(`prefix {"t":"answer","src":"notes","id":"N3","text":"model junk","quote":"fragment","label":"model label"} suffix`)
	if !ok {
		t.Fatal("a factual hint line inside prose did not parse")
	}
	if line.T != "answer" || line.Src != "notes" || line.ID != "N3" || line.Text != "" {
		t.Fatalf("hint = %#v, want the raw type, source and id, and no prose read for a factual kind", line)
	}
	if _, ok := ParseHintLine(`{"t":"answer","src":"notes"}`); ok {
		t.Fatal("a factual hint without an id parsed")
	}
	if _, ok := ParseHintLine(`{"t":"ask"}`); ok {
		t.Fatal("an ask without text parsed")
	}
}

// hintTestEvidence is the PromptEvidence of a prompt built from notes and captions, the only way to get one.
func hintTestEvidence(notes, language string, captions []LiveSegment) PromptEvidence {
	_, _, evidence := BuildHintPrompt(HintContext{Notes: notes, Language: language}, "", nil, nil, captions)
	return evidence
}

func hintTestUnits() PromptEvidence {
	return hintTestEvidence(
		"No evidence that Acme signed the deal.\nBudget is 150 units",
		"en",
		[]LiveSegment{
			{Seq: 41, Channel: LiveThem, Text: "Have you used Kubernetes?"},
			{Seq: 42, Channel: LiveMe, Text: "I can answer on Friday"},
		},
	)
}

func TestNotesUnitDisplaysTheWholeLineByteForByte(t *testing.T) {
	units := hintTestUnits()
	h, ok := GroundHint(HintLine{T: "answer", Src: "notes", ID: "N1"}, units)
	want := "No evidence that Acme signed the deal."
	if !ok {
		t.Fatal("a reference to notes line N1 was dropped")
	}
	if h.Text != want {
		t.Fatalf("display text = %q, want the whole unit byte-for-byte %q", h.Text, want)
	}
	if !strings.Contains(h.Text, "No evidence that") {
		t.Fatalf("display text %q lost the leading qualifier", h.Text)
	}
	if h.ID != "N1" || h.Src != "notes" || h.Label != HintLabelFromNotes || h.LabelText != "from notes" {
		t.Fatalf("wire fields = %#v, want N1/notes with the from-notes label", h)
	}
}

func TestModelJunkOnAFactualHintIsIgnored(t *testing.T) {
	units := hintTestUnits()
	line, ok := ParseHintLine(`{"t":"answer","src":"notes","id":"N1","text":"Acme signed","quote":"Acme signed","label":"they said"}`)
	if !ok {
		t.Fatal("a factual hint carrying model junk did not parse")
	}
	h, ok := GroundHint(line, units)
	want := "No evidence that Acme signed the deal."
	if !ok || h.Text != want || h.Label != HintLabelFromNotes || h.LabelText != "from notes" {
		t.Fatalf("grounded hint = %#v, %v; want exactly unit N1 and the code label", h, ok)
	}
}

func TestWrongUnknownAndIneligibleUnitIDsAreDropped(t *testing.T) {
	units := hintTestUnits()
	long := strings.Repeat("long ", hintUnitRunes/5+1) + "end"
	longUnits := hintTestEvidence(long, "en", nil)
	for _, tc := range []struct {
		name  string
		line  HintLine
		units PromptEvidence
	}{
		{"wrong source for a transcript id", HintLine{T: "answer", Src: "notes", ID: "T41"}, units},
		{"wrong source for a notes id", HintLine{T: "note", Src: "transcript", ID: "N1"}, units},
		{"out of range notes id", HintLine{T: "answer", Src: "notes", ID: "N99"}, units},
		{"out of range transcript id", HintLine{T: "note", Src: "transcript", ID: "T99"}, units},
		{"malformed id", HintLine{T: "answer", Src: "notes", ID: "N0"}, units},
		{"ineligible long notes unit", HintLine{T: "answer", Src: "notes", ID: "N1"}, longUnits},
		{"missing on a notes id", HintLine{T: "missing", ID: "N1"}, units},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if h, ok := GroundHint(tc.line, tc.units); ok {
				t.Fatalf("%s grounded as %#v; want it dropped", tc.name, h)
			}
		})
	}
}

func TestMissingHintDisplaysTheCaptionWhole(t *testing.T) {
	units := hintTestUnits()
	h, ok := GroundHint(HintLine{T: "missing", ID: "T41"}, units)
	want := "Have you used Kubernetes?"
	if !ok {
		t.Fatal("a missing hint for caption T41 was dropped")
	}
	if h.Kind != "missing" || h.Text != want || h.ID != "T41" || h.Src != "transcript" {
		t.Fatalf("missing hint = %#v, want the whole caption T41", h)
	}
	if h.Label != HintLabelNotInNotes || h.LabelText != "not in your notes" {
		t.Fatalf("missing hint label = %q/%q, want not_in_notes rendered as not in your notes", h.Label, h.LabelText)
	}
}

func TestMissingHintOnACaptionFromMeIsDropped(t *testing.T) {
	units := hintTestUnits()
	if h, ok := GroundHint(HintLine{T: "missing", ID: "T42"}, units); ok {
		t.Fatalf("a missing hint on the user's own caption grounded as %#v; want it dropped", h)
	}
}

func TestTranscriptCaptionFromMeIsLabeledYouSaid(t *testing.T) {
	units := hintTestUnits()
	h, ok := GroundHint(HintLine{T: "note", Src: "transcript", ID: "T42"}, units)
	want := "I can answer on Friday"
	if !ok || h.Text != want {
		t.Fatalf("grounded transcript hint = %#v, %v; want the whole me caption", h, ok)
	}
	if h.Label != HintLabelYouSaid || h.LabelText != "you said" {
		t.Fatalf("me caption label = %q/%q, want you_said rendered as you said", h.Label, h.LabelText)
	}
}

func TestTranscriptCaptionFromThemIsLabeledTheySaid(t *testing.T) {
	units := hintTestUnits()
	h, ok := GroundHint(HintLine{T: "answer", Src: "transcript", ID: "T41"}, units)
	if !ok {
		t.Fatal("a reference to a them caption was dropped")
	}
	if h.Label != HintLabelTheySaid || h.LabelText != "they said" {
		t.Fatalf("them caption label = %q/%q, want they_said rendered as they said", h.Label, h.LabelText)
	}
}

func TestAskWithADigitIsDroppedAndAskWithoutDigitsIsShown(t *testing.T) {
	units := hintTestUnits()
	if h, ok := GroundHint(HintLine{T: "ask", Text: "Can we confirm the 150 unit budget?"}, units); ok {
		t.Fatalf("an ask containing a digit passed as %#v", h)
	}
	h, ok := GroundHint(HintLine{T: "ask", Text: "Can we confirm the budget?"}, units)
	if !ok {
		t.Fatal("an ask without digits was dropped")
	}
	if h.Kind != "ask" || h.Text != "Can we confirm the budget?" || h.Src != "" || h.ID != "" || h.Label != "" || h.LabelText != "" {
		t.Fatalf("ask = %#v, want only the model prose and no evidence fields", h)
	}
}

func TestRussianUILabels(t *testing.T) {
	units := hintTestEvidence(
		"Нет доказательств подписания сделки.",
		"ru-RU",
		[]LiveSegment{
			{Seq: 41, Channel: LiveThem, Text: "Когда сможете ответить?"},
			{Seq: 42, Channel: LiveMe, Text: "Я отвечу в пятницу"},
		},
	)

	notes, ok := GroundHint(HintLine{T: "answer", Src: "notes", ID: "N1"}, units)
	if !ok || notes.LabelText != "из заметок" {
		t.Fatalf("notes label = %#v, %v; want из заметок", notes, ok)
	}
	them, ok := GroundHint(HintLine{T: "answer", Src: "transcript", ID: "T41"}, units)
	if !ok || them.LabelText != "они сказали" {
		t.Fatalf("them label = %#v, %v; want они сказали", them, ok)
	}
	me, ok := GroundHint(HintLine{T: "note", Src: "transcript", ID: "T42"}, units)
	if !ok || me.LabelText != "вы сказали" {
		t.Fatalf("me label = %#v, %v; want вы сказали", me, ok)
	}
	missing, ok := GroundHint(HintLine{T: "missing", ID: "T41"}, units)
	if !ok || missing.LabelText != "нет в заметках" {
		t.Fatalf("missing label = %#v, %v; want нет в заметках", missing, ok)
	}
}

func TestGeneralMayNotSpeakInTheFirstPerson(t *testing.T) {
	for _, text := range []string{"I have 8 years of Go", "у меня 8 лет", "моё мнение"} {
		line := HintLine{T: "general", Text: text}
		if _, ok := GroundHint(line, hintTestUnits()); ok {
			t.Fatalf("general first-person text %q passed grounding", text)
		}
	}
	line := HintLine{T: "general", Text: "Kubernetes: container orchestration"}
	h, ok := GroundHint(line, hintTestUnits())
	if !ok || h.Kind != "general" || h.Text != line.Text || h.Src != "general" || h.ID != "" || h.Label != "" || h.LabelText != "" {
		t.Fatalf("neutral general answer = %#v, %v; want the unverified general prose", h, ok)
	}
}

func TestCaptionWithoutSeqUsesItsPosition(t *testing.T) {
	units := hintTestEvidence("", "en", []LiveSegment{{Channel: LiveThem, Text: "caption without a seq"}})
	h, ok := GroundHint(HintLine{T: "missing", ID: "T1"}, units)
	if !ok || h.Text != "caption without a seq" {
		t.Fatalf("caption fallback id grounded as %#v, %v; want T1 with the whole caption", h, ok)
	}
}

func TestUnitsVersionReportsSnapshotMismatch(t *testing.T) {
	captions := []LiveSegment{{Seq: 41, Channel: LiveThem, Text: "question"}}
	base := HintUnits("notes", captions)
	if base.Version == "" {
		t.Fatal("Units.Version is empty")
	}
	if !base.SameSnapshot(HintUnits("notes", captions)) {
		t.Fatal("identical snapshots report different versions")
	}
	if base.SameSnapshot(HintUnits("notes edited", captions)) {
		t.Fatal("a notes edit did not change the snapshot version")
	}
	withCaption := HintUnits("notes", append(captions, LiveSegment{Seq: 42, Channel: LiveThem, Text: "next"}))
	if base.SameSnapshot(withCaption) {
		t.Fatal("an appended caption did not change the snapshot version")
	}
}

func TestPromptListsOnlyEligibleUnitsWithIDs(t *testing.T) {
	longNote := "LONG_NOTE_" + strings.Repeat("x", hintUnitRunes)
	longCaption := "LONG_CAPTION_" + strings.Repeat("y", hintUnitRunes)
	notes := "first synthetic fact\n\n" + longNote + "\nthird synthetic fact   "
	earlier := []LiveSegment{
		{Seq: 40, Channel: LiveMe, Text: "earlier synthetic answer"},
		{Seq: 41, Channel: LiveThem, Text: longCaption},
	}
	fresh := []LiveSegment{
		{Seq: 42, Channel: LiveThem, Text: "fresh synthetic question"},
		{Seq: 43, Channel: LiveMe, Text: "fresh synthetic answer"},
	}
	system, user, units := BuildHintPrompt(
		HintContext{Notes: notes, Language: "en"},
		"SYNTHETIC_MEMORY",
		[]Hint{{Text: "latest synthetic shown"}},
		earlier,
		fresh,
	)
	combined := append(append([]LiveSegment{}, earlier...), fresh...)
	if !units.SameSnapshot(HintUnits(notes, combined)) || units.Version != HintUnits(notes, combined).Version {
		t.Fatal("BuildHintPrompt did not return the evidence of the snapshot it was built from")
	}
	for _, want := range []string{
		"N1: first synthetic fact",
		"N4: third synthetic fact",
		"T40: You: earlier synthetic answer",
		"T42: Them: fresh synthetic question",
		"T43: You: fresh synthetic answer",
		`{"t":"answer|note","src":"notes|transcript","id":"N3"}`,
		`{"t":"missing","id":"T41"}`,
		`{"t":"general","text":"..."}`,
	} {
		if !strings.Contains(system+user, want) {
			t.Fatalf("the prompt does not contain %q:\nSYSTEM\n%s\nUSER\n%s", want, system, user)
		}
	}
	if strings.Contains(system+user, longNote) {
		t.Fatal("an over-cap notes unit reached the prompt")
	}
	if strings.Contains(system+user, longCaption) {
		t.Fatal("an over-cap transcript unit reached the prompt")
	}
	if strings.Contains(system+user, "N2:") || strings.Contains(system+user, "N3:") {
		t.Fatal("the prompt numbered an empty or over-cap notes line")
	}
	if strings.Contains(system+user, "T41:") {
		t.Fatal("the prompt numbered an over-cap transcript caption")
	}
	if strings.Contains(system+user, "first synthetic fact   ") {
		t.Fatal("trailing whitespace of a notes line was not trimmed")
	}
	if !strings.Contains(system, "Write hints in: en.") {
		t.Fatal("the system message does not pin the language")
	}
	if !strings.Contains(user, "- latest synthetic shown") {
		t.Fatal("the user message does not list already-shown hints")
	}
}

func TestPromptTranscriptWindowsKeepWholeUnitsNewestFirst(t *testing.T) {
	var fresh []LiveSegment
	for i := range 30 {
		fresh = append(fresh, LiveSegment{Seq: 100 + i, Channel: LiveThem, Text: fmt.Sprintf("fresh synthetic caption %02d ", i) + strings.Repeat("x", 80)})
	}
	_, user, _ := BuildHintPrompt(HintContext{Language: "en"}, "", nil, nil, fresh)
	freshSection := user[strings.Index(user, "Transcript, NEW:\n")+len("Transcript, NEW:\n"):]
	if utf8.RuneCountInString(freshSection) > hintNewChars {
		t.Fatalf("the fresh window is %d chars, want at most %d", utf8.RuneCountInString(freshSection), hintNewChars)
	}
	if !strings.Contains(freshSection, "T129: Them: fresh synthetic caption 29") {
		t.Fatal("the fresh window lost its newest whole caption")
	}
	if strings.Contains(freshSection, "T100: Them: fresh synthetic caption 00") {
		t.Fatal("the fresh window kept its oldest caption beyond the cap")
	}
	for _, line := range strings.Split(freshSection, "\n") {
		if strings.HasPrefix(line, "T") && !strings.Contains(line, "synthetic caption") {
			t.Fatalf("the prompt contains a truncated caption line %q", line)
		}
	}
}

func TestACaptionCutFromThePromptWindowCannotBeGrounded(t *testing.T) {
	var fresh []LiveSegment
	for i := range 30 {
		fresh = append(fresh, LiveSegment{Seq: 100 + i, Channel: LiveThem, Text: fmt.Sprintf("fresh synthetic caption %02d ", i) + strings.Repeat("x", 80)})
	}
	_, user, units := BuildHintPrompt(HintContext{Language: "en"}, "", nil, nil, fresh)
	if strings.Contains(user, "T100:") {
		t.Fatal("precondition: caption T100 is still in the prompt window")
	}
	for _, line := range []HintLine{
		{T: "answer", Src: "transcript", ID: "T100"},
		{T: "missing", ID: "T100"},
	} {
		if h, ok := GroundHint(line, units); ok {
			t.Fatalf("%s on a caption the model never saw grounded as %#v; want it dropped", line.T, h)
		}
	}
	if _, ok := GroundHint(HintLine{T: "answer", Src: "transcript", ID: "T129"}, units); !ok {
		t.Fatal("a caption inside the prompt window was dropped")
	}
}

func TestBuildHintPromptCarriesTheUILanguageToLabels(t *testing.T) {
	_, _, units := BuildHintPrompt(HintContext{Notes: "Бюджет согласован", Language: "ru"}, "", nil, nil,
		[]LiveSegment{{Seq: 7, Channel: LiveThem, Text: "Какой у вас опыт?"}})
	h, ok := GroundHint(HintLine{T: "answer", Src: "notes", ID: "N1"}, units)
	if !ok || h.LabelText != "из заметок" {
		t.Fatalf("notes hint from a ru prompt = %#v, %v; want the RU label из заметок", h, ok)
	}
	m, ok := GroundHint(HintLine{T: "missing", ID: "T7"}, units)
	if !ok || m.LabelText != "нет в заметках" {
		t.Fatalf("missing hint from a ru prompt = %#v, %v; want the RU label нет в заметках", m, ok)
	}
}

// Codex gate review of #796 at 84f714c, MAJOR hints.go:761: raw Units shared a Version with the prompt's evidence,
// so a caller could ground against a caption the prompt cut. GroundHint must accept only PromptEvidence.
func TestGroundHintTakesOnlyPromptEvidence(t *testing.T) {
	in := reflect.TypeOf(GroundHint).In(1)
	if in != reflect.TypeOf(PromptEvidence{}) {
		t.Fatalf("GroundHint grounds against %v; want PromptEvidence, which only BuildHintPrompt fills", in)
	}
	if h, ok := GroundHint(HintLine{T: "answer", Src: "notes", ID: "N1"}, PromptEvidence{}); ok {
		t.Fatalf("the zero PromptEvidence grounded %#v; want nothing", h)
	}
}

// Codex gate review of #796 at 84f714c, MINOR hints.go:738: the digit rule must read the whole ask, not the clip.
func TestAskWithADigitPastTheClipIsDropped(t *testing.T) {
	text := "Can we " + strings.Repeat("a", 140) + " confirm 7?"
	if h, ok := GroundHint(HintLine{T: "ask", Text: text}, hintTestUnits()); ok {
		t.Fatalf("an ask with a digit past the 140-rune clip passed as %#v", h)
	}
}

// Codex gate review of #796 at 84f714c, MINOR hints.go:602: a non-string text on a factual line must not reject it.
func TestFactualLineWithNonStringTextStillGrounds(t *testing.T) {
	for _, raw := range []string{
		`{"t":"answer","src":"notes","id":"N1","text":{"x":1}}`,
		`{"t":"answer","src":"notes","id":"N1","text":42}`,
	} {
		line, ok := ParseHintLine(raw)
		if !ok {
			t.Fatalf("factual line %s was rejected before grounding", raw)
		}
		h, ok := GroundHint(line, hintTestUnits())
		if !ok || h.Text != "No evidence that Acme signed the deal." {
			t.Fatalf("factual line %s grounded as %#v, %v; want unit N1", raw, h, ok)
		}
	}
	if _, ok := ParseHintLine(`{"t":"ask","text":{"x":1}}`); ok {
		t.Fatal("an ask with a non-string text parsed")
	}
}

// Codex gate review of #796 at 84f714c, MAJOR chat.go:314 (gate part): the gate's unterminated tail is bounded.
func TestHintGateBoundsALineWithoutANewline(t *testing.T) {
	var gate HintGate
	chunk := `{"t":"ask","text":"` + strings.Repeat("a", 1024)
	var err error
	for i := 0; i < hintLineMax/1024+2 && err == nil; i++ {
		_, err = gate.Feed(chunk)
	}
	if !errors.Is(err, ErrHintLineTooLong) {
		t.Fatalf("Feed after more than %d bytes without a newline = %v, want ErrHintLineTooLong", hintLineMax, err)
	}
	if len(gate.buf) > hintLineMax {
		t.Fatalf("the gate still holds %d bytes", len(gate.buf))
	}
}

// Mutation: removing the new bound check from the skipPending branch turns this RED BY ASSERTION.
func TestHintGateBoundsAWhitespaceOnlyReply(t *testing.T) {
	var gate HintGate
	chunk := strings.Repeat(" ", 1024)
	var err error
	for i := 0; i < hintLineMax/1024+2 && err == nil; i++ {
		_, err = gate.Feed(chunk)
	}
	if !errors.Is(err, ErrHintLineTooLong) {
		t.Fatalf("Feed after more than %d bytes of spaces without a newline = %v, want ErrHintLineTooLong", hintLineMax, err)
	}
	if len(gate.buf) > hintLineMax {
		t.Fatalf("the gate still holds %d bytes", len(gate.buf))
	}
}

// Mutation: changing the comparison in tailTooLong from > to >= turns this RED BY ASSERTION.
func TestHintGateAcceptsExactlyTheLineBoundOfPendingWhitespace(t *testing.T) {
	var gate HintGate
	if _, err := gate.Feed(strings.Repeat(" ", hintLineMax)); err != nil {
		t.Fatalf("Feed of exactly %d bytes of spaces = %v, want no error", hintLineMax, err)
	}
	if _, err := gate.Feed(" "); !errors.Is(err, ErrHintLineTooLong) {
		t.Fatalf("Feed of one more byte = %v, want ErrHintLineTooLong", err)
	}
}

func TestHintGateKeepsAShortSkipPrefixWithLeadingSpace(t *testing.T) {
	var gate HintGate
	lines, err := gate.Feed("  [sk")
	if err != nil || len(lines) != 0 {
		t.Fatalf("Feed(%q) = %q, %v; want no lines and no error", "  [sk", lines, err)
	}
	lines, err = gate.Feed("ip]")
	if err != nil || len(lines) != 0 {
		t.Fatalf("Feed(%q) = %q, %v; want no lines and no error", "ip]", lines, err)
	}
	if _, skipped := gate.Close(); !skipped {
		t.Fatal("Close did not report the [skip] reply as skipped")
	}
}

func TestHintGateAcceptsALongDeltaOfCompleteLines(t *testing.T) {
	var gate HintGate
	line := "{\"t\":\"ask\",\"text\":\"x\"}\n"
	delta := strings.Repeat(line, hintLineMax/len(line)+2)
	lines, err := gate.Feed(delta)
	if err != nil {
		t.Fatalf("Feed of %d bytes of complete lines = %v; want nil error", len(delta), err)
	}
	want := hintLineMax/len(line) + 2
	if len(lines) != want {
		t.Fatalf("Feed returned %d lines, want %d", len(lines), want)
	}
	if len(gate.buf) != 0 {
		t.Fatalf("the gate still holds %d bytes", len(gate.buf))
	}
}

// Codex gate review of #796 at 84f714c, MINOR hints.go:118: ordinary captions must not push a pending question.
func TestOrdinaryCaptionsDoNotDelayAPendingQuestion(t *testing.T) {
	start := hintTestTime()
	t.Run("before the first run", func(t *testing.T) {
		tr := &HintTrigger{}
		tr.OnCaption(hintTestSegment(LiveThem, "What is the synthetic deadline?"), start)
		tr.OnCaption(hintTestSegment(LiveThem, "and some ordinary synthetic speech"), start.Add(100*time.Millisecond))
		requireNextAt(t, tr, start.Add(hintQuestionWait))
		if !tr.Due(start.Add(hintQuestionWait)) {
			t.Fatal("an ordinary caption after the question delayed it past its 300 ms coalesce")
		}
	})
	t.Run("inside the gap", func(t *testing.T) {
		tr := &HintTrigger{}
		tr.OnCaption(hintTestSegment(LiveThem, "What is the synthetic first question?"), start)
		runAt := start.Add(hintQuestionWait)
		if !tr.Due(runAt) {
			t.Fatal("the first question was not due")
		}
		tr.Started(runAt)
		tr.Finished(runAt, HintRan)
		tr.OnCaption(hintTestSegment(LiveThem, "When is the synthetic checkpoint?"), runAt.Add(time.Second))
		for i := 2; i <= 5; i++ {
			at := runAt.Add(time.Duration(i) * time.Second)
			tr.OnCaption(hintTestSegment(LiveThem, "ordinary synthetic speech"), at)
			if tr.Due(at) {
				t.Fatalf("the question ran inside its 6 s gap at +%ds", i)
			}
		}
		requireNextAt(t, tr, runAt.Add(hintQuestionGap))
		if !tr.Due(runAt.Add(hintQuestionGap)) {
			t.Fatal("ordinary captions pushed the pending question past its 6 s gap end")
		}
	})
}
