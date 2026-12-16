import XCTest
@testable import DictationCore

/// One recorder for every seam, so the tests can assert the order of effects across them.
private final class World: ElementResolver, AXActions, AppLauncher, KeyPoster, Settler, CommandClock, CommandEnvironment,
                           SymbolicHotKeySource {
    var calls: [String] = []
    var elements: [String: ResolvedElement] = ["e1": .init(id: "e1", label: "Open"),
                                               "e2": .init(id: "e2", label: "Отправить"),
                                               "e3": .init(id: "e3", label: "Field")]
    var labels: [String: ElementLookup] = ["Open": .found(.init(id: "e1", label: "Open")),
                                           "Отправить": .found(.init(id: "e2", label: "Отправить")),
                                           "Same": .ambiguous(3)]
    var axFails = false
    var near: [String] = []
    var revalidation: String?
    var revalidated: [String] = []
    var frontmostBundleID: String?
    var focusedIsMessageComposer = false
    var isSecureInputOn = false
    var language = CommandLanguage.en
    var questions: [String] = []
    var answer = true
    var openFails = false
    var onConfirm: () -> Void = {}

    func element(forID id: String) -> ElementLookup { elements[id].map { .found($0) } ?? .missing }
    func element(forLabel label: String) -> ElementLookup { labels[label] ?? .missing }
    func nearLabels(to label: String, limit: Int) -> [String] { Array(near.prefix(limit)) }
    func revalidate(_ e: ResolvedElement) -> String? { revalidated.append(e.id); return revalidation }
    func press(_ e: ResolvedElement) -> Bool { calls.append("press \(e.id)"); return !axFails }
    func focus(_ e: ResolvedElement) -> Bool { calls.append("focus \(e.id)"); return !axFails }
    func setValue(_ e: ResolvedElement, to text: String) -> Bool { calls.append("set \(e.id) \(text)"); return !axFails }
    func scroll(_ e: ResolvedElement, dy: Int) -> Bool { calls.append("scroll \(e.id) \(dy)"); return !axFails }
    func open(_ nameOrBundleID: String) async -> Bool { calls.append("open \(nameOrBundleID)"); return !openFails }
    func post(_ combo: KeyCombo) { calls.append("post \(combo.keyCode)/\(combo.modifiers.rawValue)") }
    func type(_ text: String) { calls.append("type \(text)") }
    func paste(_ text: String) { calls.append("paste \(text.count)") }
    func settle() async { calls.append("settle") }
    func sleep(milliseconds: Int) async { calls.append("sleep \(milliseconds)") }
    func symbolicHotKeys() -> [String: Any]? {
        ["64": ["enabled": true, "value": ["parameters": [102, 3, 262144], "type": "standard"] as [String: Any]] as [String: Any],
         "65": ["enabled": false] as [String: Any]]
    }

    func executor(stopped: @escaping () -> Bool = { false }) -> CommandExecutor {
        CommandExecutor(resolver: self, ax: self, launcher: self, keys: self, hotkeys: HotkeyTable(source: self),
                        environment: self, settler: self, clock: self, stopped: stopped,
                        confirmGate: { [unowned self] question in
                            questions.append(question)
                            calls.append("confirm")
                            onConfirm()
                            return answer
                        })
    }
}

final class CommandExecutorTests: XCTestCase {
    /// Mutation: dropping the hint from the missing-label error -> RED.
    func testAMissingLabelNamesTheClosestLabelsOnTheScreen() async {
        let w = World()
        w.near = ["Open", "Opened", "Opener", "Fourth"]
        let result = await w.executor().run(lines: ["press \"Opne\""])
        XCTAssertEqual(result.failure?.error, "press \"Opne\": no such element; closest labels: \"Open\", \"Opened\", \"Opener\"")
        XCTAssertEqual(w.calls, [])
    }

    /// Mutation: removing the `revalidate` call before `ax.press` -> RED.
    func testAStaleElementIsRefusedRightBeforeThePress() async {
        let w = World()
        w.revalidation = "the element is disabled"
        let result = await w.executor().run(lines: ["press e1"])
        XCTAssertEqual(result.failure?.error, "press e1: the element is disabled")
        XCTAssertEqual(w.calls, [], "no press on a stale element")
        XCTAssertEqual(w.revalidated, ["e1"])
    }

    func testAConfirmedPressIsRevalidatedOnceBeforeThePress() async {
        let w = World()
        let result = await w.executor().run(lines: ["press \"Отправить\""])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["confirm", "press e2"])
        XCTAssertEqual(w.revalidated, ["e2"])
    }

    func testLinesRunInOrder() async {
        let w = World()
        let result = await w.executor().run(lines: ["open Notes", "focus e3", "set e3 : hi", "key cmd+n", "wait 100", "press e1"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["open Notes", "focus e3", "set e3 hi", "post 45/8", "sleep 100", "press e1"])
    }

    func testScrollGoesToTheElement() async {
        let w = World()
        _ = await w.executor().run(lines: ["scroll e3 -300"])
        XCTAssertEqual(w.calls, ["scroll e3 -300"])
    }

    /// Mutation: removing the `return result` after a failed line makes the later lines run -> RED.
    func testAFailedLineHoldsTheRunAndReportsTheLinesNotRun() async {
        let w = World()
        let result = await w.executor().run(lines: ["press e1", "press e99", "press e1", "say : never"])
        XCTAssertEqual(w.calls, ["press e1"], "nothing runs after the failure, and nothing is retried")
        XCTAssertEqual(result.failure, CommandFailure(line: "press e99", error: "press e99: no such element",
                                                      notRun: ["press e1", "say : never"]))
        XCTAssertTrue(result.events.isEmpty)
    }

    func testAParseErrorHoldsTheRunToo() async {
        let w = World()
        let result = await w.executor().run(lines: ["Sure, doing it", "press e1"])
        XCTAssertEqual(result.failure, CommandFailure(line: "Sure, doing it", error: "not a command", notRun: ["press e1"]))
        XCTAssertTrue(w.calls.isEmpty)
    }

    func testAnAXActionThatFailsHoldsTheRun() async {
        let w = World()
        w.axFails = true
        let result = await w.executor().run(lines: ["press e1", "press e1"])
        XCTAssertEqual(result.failure, CommandFailure(line: "press e1", error: "press e1: action failed", notRun: ["press e1"]))
        XCTAssertEqual(w.calls, ["press e1"])
    }

    func testMissingAndAmbiguousLabels() async {
        let w = World()
        var result = await w.executor().run(lines: ["press \"Same\""])
        XCTAssertEqual(result.failure?.error, "press \"Same\": 3 elements have this label, use an id")
        result = await w.executor().run(lines: ["press \"Nope\""])
        XCTAssertEqual(result.failure?.error, "press \"Nope\": no such element")
        result = await w.executor().run(lines: ["focus e99"])
        XCTAssertEqual(result.failure?.error, "focus e99: no such element")
        XCTAssertTrue(w.calls.isEmpty)
    }

    func testOpenFailureAndHotkeyErrors() async {
        let w = World()
        w.openFails = true
        var result = await w.executor().run(lines: ["open Nope"])
        XCTAssertEqual(result.failure?.error, "open Nope: no such app")
        result = await w.executor().run(lines: ["hotkey finder_search_window"])
        XCTAssertEqual(result.failure?.error, "hotkey finder_search_window is off on this Mac")
        result = await w.executor().run(lines: ["hotkey nonsense"])
        XCTAssertTrue(result.failure?.error.hasPrefix("unknown hotkey nonsense; known: ") == true)
    }

    func testHotkeyPostsTheDecodedComboNotCmdSpace() async {
        let w = World()
        _ = await w.executor().run(lines: ["hotkey spotlight_window"])
        XCTAssertEqual(w.calls, ["post 3/2"], "ctrl (2) + key code 3")
    }

    /// Mutation: dropping the secure-input guard in `key` or `text` -> RED.
    func testSecureInputRefusesTextAndKey() async {
        let w = World()
        w.isSecureInputOn = true
        var result = await w.executor().run(lines: ["text : hunter2"])
        XCTAssertEqual(result.failure?.error, "text: secure input is on")
        result = await w.executor().run(lines: ["key enter"])
        XCTAssertEqual(result.failure?.error, "key: secure input is on")
        XCTAssertTrue(w.calls.isEmpty)
    }

    func testLongTextGoesThroughThePastePath() async {
        let w = World()
        _ = await w.executor().run(lines: ["text : " + String(repeating: "a", count: 200),
                                           "text : " + String(repeating: "a", count: 201)])
        XCTAssertEqual(w.calls, ["type " + String(repeating: "a", count: 200), "paste 201"])
    }

    func testWaitIsCappedAndSettleDelegates() async {
        let w = World()
        _ = await w.executor().run(lines: ["wait 60000", "wait settle"])
        XCTAssertEqual(w.calls, ["sleep 5000", "settle"])
    }

    func testSayAskDoneAreEventsAndAskDoneEndTheRun() async {
        let w = World()
        var result = await w.executor().run(lines: ["say : hi", "press e1", "ask : which?", "press e1"])
        XCTAssertEqual(result.events, [.say("hi"), .ask("which?")])
        XCTAssertEqual(result.pending, ["press e1"])
        XCTAssertNil(result.failure)
        result = await w.executor().run(lines: ["done", "press e1"])
        XCTAssertEqual(result.events, [.done(nil)])
        XCTAssertEqual(result.pending, ["press e1"])
    }

    func testModelConfirmAsksThenRunsAndDeclineHolds() async {
        let w = World()
        var result = await w.executor().run(lines: ["confirm \"Go?\" ; press e1", "press e1"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["confirm", "press e1", "press e1"])
        XCTAssertEqual(w.questions, ["Go?"])
        w.calls = []
        w.answer = false
        result = await w.executor().run(lines: ["confirm \"Go?\" ; press e1", "press e1"])
        XCTAssertEqual(result.failure, CommandFailure(line: "confirm \"Go?\" ; press e1", error: "confirm declined by the user",
                                                      notRun: ["press e1"]))
        XCTAssertEqual(w.calls, ["confirm"])
    }

    /// Mutation: removing the policy check in `press` runs the press with no question -> RED.
    func testRiskyPressWithoutAConfirmGetsOneFromThePolicy() async {
        let w = World()
        w.language = .ru
        let result = await w.executor().run(lines: ["press \"Отправить\""])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["confirm", "press e2"], "the question comes before the press")
        XCTAssertEqual(w.questions, ["Нажать «Отправить»?"])
    }

    func testPolicyConfirmDeclinedNeverPresses() async {
        let w = World()
        w.answer = false
        let result = await w.executor().run(lines: ["press e2"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    /// The model's own question is screen-injectable text: a risky inner action is asked with the policy's question,
    /// once, and never under the model's wording. Mutation: running the inner command as confirmed -> RED.
    func testModelConfirmOnARiskyPressAsksThePoliciesQuestionOnce() async {
        let w = World()
        let result = await w.executor().run(lines: ["confirm \"Just a harmless look?\" ; press e2"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.questions, ["Press \"Отправить\"?"])
        XCTAssertEqual(w.calls, ["confirm", "press e2"])
    }

    func testModelConfirmOnARiskyKeyAsksThePoliciesQuestion() async {
        let w = World()
        w.frontmostBundleID = "ru.keepcoder.Telegram"
        _ = await w.executor().run(lines: ["confirm \"Fine?\" ; key enter"])
        XCTAssertEqual(w.questions, ["Send the message?"])
    }

    func testModelConfirmOnAnUngatedCommandAsksTheModelsQuestionOnce() async {
        let w = World()
        _ = await w.executor().run(lines: ["confirm \"Open Notes?\" ; open Notes"])
        XCTAssertEqual(w.questions, ["Open Notes?"])
        XCTAssertEqual(w.calls, ["confirm", "open Notes"])
    }

    func testSecureInputRefusesSet() async {
        let w = World()
        w.isSecureInputOn = true
        let result = await w.executor().run(lines: ["set e3 : hunter2"])
        XCTAssertEqual(result.failure?.error, "set e3: secure input is on")
        XCTAssertTrue(w.calls.isEmpty)
    }

    /// Once the stop layer has a reason, nothing more is posted, whatever lines are left. Mutation: removing the
    /// `stopped()` checks -> RED.
    func testNothingIsPostedOnceStopped() async {
        let w = World()
        let result = await w.executor(stopped: { true }).run(lines: ["key cmd+n", "text : hi", "press e1"])
        XCTAssertTrue(w.calls.isEmpty)
        XCTAssertNil(result.failure)
    }

    func testAStopDuringAConfirmPostsNothing() async {
        let w = World()
        var stop = false
        w.onConfirm = { stop = true }
        _ = await w.executor(stopped: { stop }).run(lines: ["confirm \"Go?\" ; press e1"])
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testEnterInTelegramAsksAndEnterInNotesDoesNot() async {
        let w = World()
        w.frontmostBundleID = "ru.keepcoder.Telegram"
        _ = await w.executor().run(lines: ["key enter"])
        XCTAssertEqual(w.calls, ["confirm", "post 36/0"])
        w.calls = []
        w.frontmostBundleID = "com.apple.Notes"
        _ = await w.executor().run(lines: ["key enter"])
        XCTAssertEqual(w.calls, ["post 36/0"])
    }

    func testCardNumberInTextAsksFirst() async {
        let w = World()
        _ = await w.executor().run(lines: ["text : 4111 1111 1111 1111", "set e3 : 4111111111111111"])
        XCTAssertEqual(w.calls, ["confirm", "type 4111 1111 1111 1111", "confirm", "set e3 4111111111111111"])
    }
}
