import XCTest
@testable import DictationCore

/// The command-mode endpointer: successive transcript snapshots in, whole safe
/// sentences and spoken corrections out. Pure text logic, no audio and no app.
final class CommandEndpointTests: XCTestCase {
    private func run(_ snapshots: [String], final: String? = nil) -> [CommandUtteranceSplitter.Event] {
        var splitter = CommandUtteranceSplitter()
        var events: [CommandUtteranceSplitter.Event] = []
        for s in snapshots { events += splitter.update(s) }
        if let final { events += splitter.update(final, isFinal: true) }
        return events
    }

    func testRussianSentenceSentOnlyWhenTerminated() {
        XCTAssertEqual(run(["Открой", "Открой Калькулятор"]), [])
        XCTAssertEqual(run(["Открой Калькулятор", "Открой Калькулятор."]), [.sentence("Открой Калькулятор.")])
    }

    func testEnglishSentence() {
        XCTAssertEqual(run(["open the calendar", "open the calendar!"]), [.sentence("open the calendar!")])
    }

    func testUnfinishedLastWordHoldsTheSentence() {
        XCTAssertEqual(run(["Открой Калькулятор и"]), [])
        XCTAssertEqual(run(["Открой Калькулятор и."]), [])
        XCTAssertEqual(run(["Open the file and."]), [])
        XCTAssertEqual(run(["Закрой окно в…"]), [])
    }

    func testHeldSentenceJoinsTheNextOneAndIsSentOnce() {
        let events = run(["Открой Калькулятор и.", "Открой Калькулятор и. Набери пять."])
        XCTAssertEqual(events, [.sentence("Открой Калькулятор и. Набери пять.")])
    }

    func testUnfinishedWordMatchIsCaseInsensitiveAndYoFolds() {
        XCTAssertEqual(run(["Нажми НА."]), [])
        XCTAssertEqual(run(["Скажи ЧТОБЫ."]), [])
        // ё folds to е: the list holds "моё"/"мое" under one spelling.
        XCTAssertEqual(run(["Сделай это причём."]), [])
        XCTAssertEqual(run(["Сделай это ПРИЧЕМ."]), [])
    }

    func testWordsThatCanEndACommandAreSentAtOnce() {
        XCTAssertEqual(run(["Удали это."]), [.sentence("Удали это.")])
        XCTAssertEqual(run(["Что?"]), [.sentence("Что?")])
        XCTAssertEqual(run(["Сделай как."]), [.sentence("Сделай как.")])
    }

    func testPunctuationAroundLastWordIsStripped() {
        XCTAssertEqual(run(["Открой (калькулятор и)."]), [])
        XCTAssertEqual(run(["Открой «Калькулятор»."]), [.sentence("Открой «Калькулятор».")])
    }

    func testMultiSentenceSnapshotYieldsEachOnce() {
        let events = run(["Открой Safari. Найди погоду. Закрой"])
        XCTAssertEqual(events, [.sentence("Открой Safari."), .sentence("Найди погоду.")])
    }

    func testNothingIsReEmittedAsTextGrows() {
        let events = run(["Открой Safari.", "Открой Safari. Найди", "Открой Safari. Найди погоду?"])
        XCTAssertEqual(events, [.sentence("Открой Safari."), .sentence("Найди погоду?")])
    }

    func testTailRevisionBeforeTheBoundaryEmitsTheFinalWording() {
        let events = run(["Открой Сафари", "Открой Safari", "Открой Safari."])
        XCTAssertEqual(events, [.sentence("Открой Safari.")])
    }

    func testRevisionOfAlreadySentTextDoesNotReEmit() {
        let events = run(["Открой Safari. Найди погоду.", "Открой сафари. Найди погоду."])
        XCTAssertEqual(events, [.sentence("Открой Safari."), .sentence("Найди погоду.")])
    }

    func testRussianCorrectionMarker() {
        let events = run(["Открой Safari.", "Открой Safari. Нет, точнее, открой Chrome."])
        XCTAssertEqual(events, [.sentence("Открой Safari."), .correction("открой Chrome.")])
    }

    func testEnglishCorrectionMarker() {
        XCTAssertEqual(run(["Open Safari. No, I mean open Chrome."]),
                       [.sentence("Open Safari."), .correction("open Chrome.")])
        XCTAssertEqual(run(["Scratch that."]), [.correction("")])
    }

    func testMarkersAreCaseAndPunctuationTolerant() {
        XCTAssertEqual(run(["НЕТ ТОЧНЕЕ закрой окно."]), [.correction("закрой окно.")])
        XCTAssertEqual(run(["Вернее: закрой окно."]), [.correction("закрой окно.")])
        XCTAssertEqual(run(["Я имею в виду закрой окно."]), [.correction("закрой окно.")])
        XCTAssertEqual(run(["Отмена."]), [.correction("")])
    }

    func testMarkerMustStartTheSentenceAndBeWholeWord() {
        XCTAssertEqual(run(["Скажи что вернее всего да."]), [.sentence("Скажи что вернее всего да.")])
        XCTAssertEqual(run(["Actually it works."]), [.sentence("Actually it works.")])
        XCTAssertEqual(run(["I mean it."]), [.sentence("I mean it.")])
        XCTAssertEqual(run(["Actuallyness matters."]), [.sentence("Actuallyness matters.")])
    }

    func testFinalFlushSendsAnUnpunctuatedTail() {
        let events = run(["Открой Safari. Найди погоду"], final: "Открой Safari. Найди погоду")
        XCTAssertEqual(events, [.sentence("Открой Safari."), .sentence("Найди погоду")])
    }

    func testFinalFlushSendsEvenAnUnfinishedWordTail() {
        XCTAssertEqual(run([], final: "Открой Калькулятор и"), [.sentence("Открой Калькулятор и")])
    }

    func testFinalFlushOfCorrectionTail() {
        XCTAssertEqual(run([], final: "Нет, точнее, закрой окно"), [.correction("закрой окно")])
    }

    func testFinalWithNothingNewEmitsNothing() {
        XCTAssertEqual(run(["Открой Safari."], final: "Открой Safari."), [.sentence("Открой Safari.")])
    }

    func testDecimalPointIsNotASentenceEnd() {
        XCTAssertEqual(run(["Поставь 3.5 градуса."]), [.sentence("Поставь 3.5 градуса.")])
    }

    func testEllipsisAndMixedTerminators() {
        XCTAssertEqual(run(["Ну?! Ладно… Открой Safari..."]),
                       [.sentence("Ну?!"), .sentence("Ладно…"), .sentence("Открой Safari...")])
    }

    // Gate review fixes (PR #837).

    func testCancelledHeldSentenceIsDroppedWhenACorrectionFollows() {
        XCTAssertEqual(run(["Открой Safari и. Нет, точнее открой Chrome."]), [.correction("открой Chrome.")])
        XCTAssertEqual(run(["Open Safari and. Scratch that. Open Chrome."]),
                       [.correction(""), .sentence("Open Chrome.")])
    }

    func testHeldCorrectionJoinsTheNextSentence() {
        XCTAssertEqual(run(["Нет, точнее открой и. Chrome."]), [.correction("открой и. Chrome.")])
    }

    func testFinalFlushDropsHeldTextBeforeACorrectionTail() {
        XCTAssertEqual(run([], final: "Открой Safari и. Нет, точнее закрой"), [.correction("закрой")])
    }

    func testPunctuationOnlySlicesAreNeverEmitted() {
        XCTAssertEqual(run(["Открой Safari...", "Открой Safari....."]), [.sentence("Открой Safari...")])
        XCTAssertEqual(run(["Открой Safari. ..."]), [.sentence("Открой Safari.")])
        XCTAssertEqual(run([], final: "Открой Safari. ?!"), [.sentence("Открой Safari.")])
    }

    func testCommonCommandEndingsAreSentAtOnce() {
        for text in ["Дай мне.", "Сделай то.", "Undo that.", "Turn it on.", "Log in.", "Open this.",
                     "Покажи моё.", "Не надо, потом.", "Take my."] {
            XCTAssertEqual(run([text]), [.sentence(text)], text)
        }
    }

    func testDigitDotAtEndOfSnapshotWaitsUnlessFinal() {
        XCTAssertEqual(run(["Поставь 3."]), [])
        XCTAssertEqual(run(["Поставь 3.", "Поставь 3.5 градуса."]), [.sentence("Поставь 3.5 градуса.")])
        XCTAssertEqual(run([], final: "Поставь 3."), [.sentence("Поставь 3.")])
        XCTAssertEqual(run(["Поставь 3. Потом закрой."]), [.sentence("Поставь 3."), .sentence("Потом закрой.")])
    }

    func testSingleLetterAbbreviationsDoNotSplit() {
        XCTAssertEqual(run(["Закрой окна, двери и т. д. Потом уходи."]),
                       [.sentence("Закрой окна, двери и т. д. Потом уходи.")])
        XCTAssertEqual(run(["Смотри e.g. вот это."]), [.sentence("Смотри e.g. вот это.")])
    }

    func testClosingQuoteOrBracketAfterTerminatorStillEndsTheSentence() {
        XCTAssertEqual(run(["Скажи «открой Safari.» Потом закрой."]),
                       [.sentence("Скажи «открой Safari.»"), .sentence("Потом закрой.")])
        XCTAssertEqual(run(["Открой (Safari.) Закрой."]), [.sentence("Открой (Safari.)"), .sentence("Закрой.")])
        XCTAssertEqual(run(["He said \"open it.\""]), [.sentence("He said \"open it.\"")])
    }

    func testActuallyIsAMarkerOnlyBeforeAComma() {
        XCTAssertEqual(run(["Actually, open Chrome."]), [.correction("open Chrome.")])
        XCTAssertEqual(run(["I mean, open Chrome."]), [.correction("open Chrome.")])
    }
}
