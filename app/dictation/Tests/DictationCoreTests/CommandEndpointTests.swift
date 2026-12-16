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
        XCTAssertEqual(run(["Это было моё."]), [])
        XCTAssertEqual(run(["Это было мое."]), [])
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
}
