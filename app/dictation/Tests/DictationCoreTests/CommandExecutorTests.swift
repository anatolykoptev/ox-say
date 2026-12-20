import XCTest
@testable import DictationCore

/// One recorder for every seam, so the tests can assert the order of effects across them.
private final class World: ElementResolver, AXActions, AppLauncher, KeyPoster, Settler, CommandClock, CommandEnvironment,
                           SymbolicHotKeySource, ScreenTextSource, PointTarget {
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
    var focusReads = 0
    private var storedFocus = FocusSnapshot(elementRole: "AXTextField")
    var focus: FocusSnapshot {
        get { focusReads += 1; return storedFocus }
        set { storedFocus = newValue }
    }
    /// Runs when the user is asked, before the answer returns: lets a test move the screen during a confirm.
    var language = CommandLanguage.en
    var questions: [String] = []
    var answer = true
    var openFails = false
    var onConfirm: () -> Void = {}
    var openTargetFails = false
    var menuOutcome = MenuOutcome.pressed
    var appleMenu = false
    /// A menu is open on screen; `closeMenu` closes it unless `cancelWorks` is false (then only Escape does).
    var menuOpen = false
    var cancelWorks = true
    /// What the screen shows at each clock tick (a `sleep` advances it): the probe value and the full text.
    var timeline: [(probe: Int, text: String)] = [(0, "")]
    var tickText: ((Int) -> String)?
    var tick = 0
    var textReads = 0
    /// What `click X,Y` resolves to; `onResolve` runs on each read (a test moves the screen through it).
    var pointResolution = PointResolution.staleLook
    var onResolve: (World, Int) -> Void = { _, _ in }
    var resolves = 0
    var clickPosts = true
    var invalidations = 0
    /// A real pointer forgets its look; off by default so one run can keep clicking in the older tests.
    var forgetsLookOnInvalidate = false
    func invalidate() { invalidations += 1; if forgetsLookOnInvalidate { pointResolution = .staleLook } }

    func resolve(x: Int, y: Int) -> PointResolution {
        resolves += 1
        onResolve(self, resolves)
        return pointResolution
    }
    func click(at point: CGPoint) -> Bool { calls.append("click \(Int(point.x)),\(Int(point.y))"); return clickPosts }

    func element(forID id: String) -> ElementLookup { elements[id].map { .found($0) } ?? .missing }
    func element(forLabel label: String) -> ElementLookup { labels[label] ?? .missing }
    func nearLabels(to label: String, limit: Int) -> [String] { Array(near.prefix(limit)) }
    func revalidate(_ e: ResolvedElement) -> String? { revalidated.append(e.id); return revalidation }
    func press(_ e: ResolvedElement) -> Bool { calls.append("press \(e.id)"); return !axFails }
    func focus(_ e: ResolvedElement) -> Bool { calls.append("focus \(e.id)"); return !axFails }
    func setValue(_ e: ResolvedElement, to text: String) -> Bool { calls.append("set \(e.id) \(text)"); return !axFails }
    func scroll(_ e: ResolvedElement, dy: Int) -> Bool { calls.append("scroll \(e.id) \(dy)"); return !axFails }
    func open(_ nameOrBundleID: String) async -> FocusApp? {
        calls.append("open \(nameOrBundleID)")
        return openFails ? nil : FocusApp(pid: 900, bundleID: nil, name: nameOrBundleID)
    }
    func openTarget(_ target: String, app: String?) async -> FocusApp? {
        calls.append("openTarget \(target)|\(app ?? "-")")
        return openTargetFails ? nil : FocusApp(pid: 901, bundleID: nil, name: app ?? "handler")
    }
    func menuStartsAtAppleMenu(_ path: [String]) -> Bool { appleMenu }
    func menuIsOpen() -> Bool { menuOpen }
    func closeMenu() { calls.append("closeMenu"); if cancelWorks { menuOpen = false } }
    func pressMenu(path: [String]) -> MenuOutcome { calls.append("menu \(path.joined(separator: ">"))"); return menuOutcome }
    func probe() -> Int { timeline[min(tick, timeline.count - 1)].probe }
    func text() -> String { textReads += 1; return tickText?(tick) ?? timeline[min(tick, timeline.count - 1)].text }
    func post(_ combo: KeyCombo) {
        calls.append("post \(combo.keyCode)/\(combo.modifiers.rawValue)")
        if combo.keyCode == 53 { menuOpen = false }
    }
    func type(_ text: String) { calls.append("type \(text)") }
    func paste(_ text: String) { calls.append("paste \(text.count)") }
    func settle() async { calls.append("settle") }
    /// Runs after each sleep with the total slept so far: lets a test change the screen while the executor waits.
    var onSleep: ((World, Int) -> Void)?
    private var slept = 0
    func sleep(milliseconds: Int) async {
        calls.append("sleep \(milliseconds)"); tick += 1
        slept += milliseconds
        onSleep?(self, slept)
    }
    func symbolicHotKeys() -> [String: Any]? {
        ["64": ["enabled": true, "value": ["parameters": [102, 3, 262144], "type": "standard"] as [String: Any]] as [String: Any],
         "65": ["enabled": false] as [String: Any]]
    }

    func executor(stopped: @escaping () -> Bool = { false }, focus: CommandFocusGate? = nil) -> CommandExecutor {
        CommandExecutor(resolver: self, ax: self, launcher: self, keys: self, hotkeys: HotkeyTable(source: self),
                        environment: self, settler: self, clock: self, screen: self, stopped: stopped, focus: focus,
                        pointer: self,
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

    /// Mutation: dropping `focusIsEditable()` before typing -> text goes to the list while the rename editor is
    /// still opening -> RED.
    func testTextWaitsForAnEditableFocusThatAppearsLate() async {
        let w = World()
        w.focus = FocusSnapshot(elementRole: "AXList")
        w.onSleep = { w, slept in if slept >= 300 { w.focus = FocusSnapshot(elementRole: "AXTextField") } }
        let result = await w.executor().run(lines: ["text : test-folder"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["sleep 150", "sleep 150", "type test-folder"])
    }

    /// Mutation: typing anyway when nothing editable ever shows up -> RED.
    func testTextWithNoEditableFocusErrorsAfterOneSecondAndTypesNothing() async {
        let w = World()
        w.focus = FocusSnapshot(elementRole: "AXList")
        let result = await w.executor().run(lines: ["text : test-folder", "key enter"])
        XCTAssertEqual(result.failure?.error, "text: nothing editable has keyboard focus; click or focus the field first")
        XCTAssertEqual(result.failure?.notRun, ["key enter"])
        XCTAssertEqual(w.calls.filter { $0.hasPrefix("sleep") }.count, 7)
        XCTAssertFalse(w.calls.contains { $0.hasPrefix("type") || $0.hasPrefix("paste") })
    }

    /// Mutation: failing closed on an unread focus (nil role) -> text errors where it used to type -> RED.
    func testTextTypesAtOnceWhenTheFocusCannotBeRead() async {
        let w = World()
        w.focus = FocusSnapshot()
        let result = await w.executor().run(lines: ["text : hi"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["type hi"])
    }

    /// Mutation: adding AXGroup/AXWindow back to the container roles -> Chromium/Electron web editors error -> RED.
    func testGenericGroupAndWindowFocusTypesAtOnce() async {
        for role in ["AXGroup", "AXWindow"] {
            let w = World()
            w.focus = FocusSnapshot(elementRole: role)
            let result = await w.executor().run(lines: ["text : hi"])
            XCTAssertNil(result.failure, role)
            XCTAssertEqual(w.calls, ["type hi"], role)
        }
    }

    func testOnlyAReadNonTextContainerBlocksTyping() {
        for role in ["AXList", "AXOutline", "AXTable", "AXBrowser", "AXScrollArea"] {
            XCTAssertTrue(FocusSnapshot(elementRole: role).blocksTyping, role)
            XCTAssertFalse(FocusSnapshot(elementRole: role, acceptsText: true).blocksTyping, role)
        }
        for role in ["AXTextField", "AXTextArea", "AXWebArea", "AXButton", "AXStaticText", "AXGroup", "AXWindow", "AXSplitGroup",
                     "AXCell", "AXRow"] {
            XCTAssertFalse(FocusSnapshot(elementRole: role).blocksTyping, role)
        }
        XCTAssertFalse(FocusSnapshot().blocksTyping)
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

    /// Mutation: dropping `focusLost()` before a key -> the key goes into the wrong app -> RED.
    func testKeysAreNotPostedWhenTheRunsAppWillNotComeBack() async {
        let w = World()
        let gate = CommandFocusGate(ensure: { false }, remember: {})
        let result = await w.executor(focus: gate).run(lines: ["key cmd+n", "text : hi", "hotkey spotlight_window", "press e1"])
        XCTAssertEqual(result.failure?.error, "could not return focus to the app the run started in")
        XCTAssertTrue(w.calls.isEmpty)
    }

    private final class FakeSystem: FocusSystem {
        var front: FocusApp?
        var activated: [FocusApp] = []
        func frontmost() -> FocusApp? { front }
        func activate(_ app: FocusApp) { activated.append(app) }
    }

    /// The opened app takes the front 300 ms after `open` returns. Mutation: `remember()` right after the open (the old
    /// code) -> the old app is remembered -> RED.
    func testOpenFollowsTheNewAppOnceItIsFrontmost() async {
        let w = World()
        var now = 0.0
        let old = FocusApp(pid: 1, bundleID: "old", name: "Safari")
        let system = FakeSystem(); system.front = old
        let restore = FocusRestore(system: system, clock: { now },
                                   sleep: { now += $0; if now >= 0.3 { system.front = FocusApp(pid: 900, bundleID: nil, name: "Terminal") } })
        restore.remember()
        let gate = CommandFocusGate(ensure: { true }, remember: { restore.remember() }, follow: { await restore.follow($0) })
        let result = await w.executor(focus: gate).run(.open("Terminal"))
        XCTAssertEqual(result, .ok)
        XCTAssertEqual(restore.remembered?.pid, 900)
        XCTAssertTrue(system.activated.isEmpty)
    }

    func testOpenThatNeverComesToTheFrontIsAnErrorAndKeepsTheOldApp() async {
        let w = World()
        var now = 0.0
        let old = FocusApp(pid: 1, bundleID: "old", name: "Safari")
        let system = FakeSystem(); system.front = old
        let restore = FocusRestore(system: system, clock: { now }, sleep: { now += $0 })
        restore.remember()
        let gate = CommandFocusGate(ensure: { true }, remember: { restore.remember() }, follow: { await restore.follow($0) })
        let result = await w.executor(focus: gate).run(.open("Terminal"))
        XCTAssertEqual(result, .error("open Terminal: did not come to the front"))
        XCTAssertEqual(system.activated.map(\.pid), [900], "activated explicitly once")
        XCTAssertEqual(restore.remembered?.pid, 1)
    }

    func testAnAppTheRunOpenedBecomesTheOneKeysGoTo() async {
        let w = World()
        var remembered = 0
        let gate = CommandFocusGate(ensure: { true }, remember: { remembered += 1 })
        _ = await w.executor(focus: gate).run(lines: ["open Notes", "key cmd+n"])
        XCTAssertEqual(remembered, 1)
        XCTAssertEqual(w.calls, ["open Notes", "post 45/8"])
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

    // MARK: Safety v2

    func testWithheldWindowRefusesEveryActionAndNeverAsks() async {
        let w = World()
        w.focus = FocusSnapshot(windowTitle: "Bank - Private Browsing")
        let result = await w.executor().run(lines: ["press e1", "focus e3", "set e3 : x", "text : hello", "key cmd+n", "hotkey spotlight_window",
                                                    "confirm \"sure?\"; press e1"])
        XCTAssertEqual(result.failure?.error, "window withheld: private")
        for line in ["press e1", "focus e3", "set e3 : x", "text : hello", "key cmd+n", "hotkey spotlight_window", "confirm \"sure?\"; press e1"] {
            let one = await w.executor().run(lines: [line])
            XCTAssertEqual(one.failure?.error, "window withheld: private", line)
        }
        XCTAssertEqual(w.calls, [], "nothing was posted, asked or pressed")
    }

    /// Live bug: the model pressed "Allow" on a macOS consent alert (frontmost UserNotificationCenter).
    /// Mutation: removing the bundle id from `systemPromptBundleIDs` -> RED.
    func testASystemConsentAlertIsNeverActedOn() async {
        for id in ["com.apple.UserNotificationCenter", "com.apple.SecurityAgent", "com.apple.coreservices.uiagent",
                   "com.apple.accessibility.universalAccessAuthWarn", "com.apple.LocalAuthentication.UIAgent"] {
            let w = World()
            w.frontmostBundleID = id
            for line in ["press \"Allow\"", "press e1", "set e3 : x", "text : hello", "key return", "menu \"File > New\""] {
                let result = await w.executor().run(lines: [line])
                XCTAssertEqual(result.failure?.error, ConfirmPolicy.systemPromptLine, "\(id) \(line)")
            }
            XCTAssertEqual(w.calls, [], "\(id): nothing pressed, typed, posted or asked")
        }
    }

    func testWithheldAppRefusesEvenWithAnOrdinaryTitle() async {
        let w = World()
        w.frontmostBundleID = "com.1password.1password"
        let result = await w.executor().run(lines: ["press e1"])
        XCTAssertEqual(result.failure?.error, "window withheld: private")
        XCTAssertEqual(w.calls, [])
    }

    func testSetOnASecureFieldRefusedByRoleEvenWhenSecureInputIsOff() async {
        let w = World()
        w.elements["e9"] = .init(id: "e9", label: "Password", role: "AXSecureTextField")
        let result = await w.executor().run(lines: ["set e9 : hunter2"])
        XCTAssertEqual(result.failure?.error, "secure text field: nothing is typed there")
        XCTAssertEqual(w.calls, [])
    }

    func testTextIntoAFocusedSecureFieldRefused() async {
        let w = World()
        w.focus = FocusSnapshot(elementRole: "AXSecureTextField")
        let result = await w.executor().run(lines: ["text : hunter2"])
        XCTAssertEqual(result.failure?.error, "secure text field: nothing is typed there")
        XCTAssertEqual(w.calls, [])
    }

    func testTerminalEnterAfterTypingConfirmsWithTheTypedCommand() async {
        let w = World()
        w.frontmostBundleID = "com.apple.Terminal"
        let result = await w.executor().run(lines: ["text : rm -rf build", "key enter"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.questions, ["Run in the terminal: rm -rf build?"])
        XCTAssertEqual(w.calls, ["type rm -rf build", "confirm", "post 36/0"])
    }

    func testTerminalEnterDeclinedPostsNothing() async {
        let w = World()
        w.frontmostBundleID = "com.googlecode.iterm2"
        w.answer = false
        let result = await w.executor().run(lines: ["key enter"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.questions, ["Press Enter in the terminal?"])
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testTerminalTextWithANewlineConfirmsBeforeTyping() async {
        let w = World()
        w.frontmostBundleID = "com.mitchellh.ghostty"
        w.answer = false
        let outcome = await w.executor().run(.text("ls -la\n"))
        XCTAssertEqual(outcome, .error("confirm declined by the user"))
        XCTAssertEqual(w.questions, ["Run in the terminal: ls -la?"])
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testTypedMemoryDoesNotCarryPastAnEnter() async {
        let w = World()
        w.frontmostBundleID = "com.apple.Terminal"
        let executor = w.executor()
        _ = await executor.run(lines: ["text : first", "key enter", "key enter"])
        XCTAssertEqual(w.questions, ["Run in the terminal: first?", "Press Enter in the terminal?"])
    }

    func testCmdQWithUnsavedChangesConfirmsAndCmdQWithoutDoesNot() async {
        let w = World()
        w.frontmostBundleID = "com.apple.TextEdit"
        w.focus = FocusSnapshot(documentEdited: true)
        _ = await w.executor().run(lines: ["key cmd+q"])
        XCTAssertEqual(w.questions, ["Close? The document has unsaved changes."])
        w.questions = []
        w.calls = []
        w.focus = FocusSnapshot()
        _ = await w.executor().run(lines: ["key cmd+q"])
        XCTAssertEqual(w.questions, [])
        XCTAssertEqual(w.calls, ["post 12/8"])
    }

    func testHotkeyGoesThroughThePolicyToo() async {
        let w = World()
        w.frontmostBundleID = "com.apple.TextEdit"
        w.focus = FocusSnapshot(documentEdited: true)
        w.answer = false
        // "spotlight_window" decodes to the fixture's cmd+space; ask for a close through a model confirm instead.
        let result = await w.executor().run(lines: ["confirm \"Quit?\"; hotkey spotlight_window"])
        XCTAssertEqual(w.questions, ["Quit?"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testOpenOfARiskyNameAsksFirst() async {
        let w = World()
        w.answer = false
        let result = await w.executor().run(lines: ["open Uninstall Tool"])
        XCTAssertEqual(w.questions, ["Open \"Uninstall Tool\"?"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testCRLFTextInATerminalConfirms() async {
        let w = World()
        w.frontmostBundleID = "com.apple.Terminal"
        w.answer = false
        let outcome = await w.executor().run(.text("ls\r\n"))
        XCTAssertEqual(outcome, .error("confirm declined by the user"))
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testFocusIsReadOnceForActingVerbsAndNeverForSayDoneWait() async {
        let w = World()
        _ = await w.executor().run(lines: ["say hi", "wait 10", "wait settle", "open Notes", "done"])
        XCTAssertEqual(w.focusReads, 0)
        w.frontmostBundleID = "com.apple.Terminal"
        for line in ["press e1", "text : a", "key cmd+n", "hotkey spotlight_window", "focus e3", "set e3 : x"] {
            w.focusReads = 0
            _ = await w.executor().run(lines: [line])
            XCTAssertEqual(w.focusReads, line.hasPrefix("text") ? 2 : 1, line + " (text reads once more: is the focus editable)")
        }
        w.focusReads = 0
        _ = await w.executor().run(lines: ["confirm \"ok?\"; text : a"])
        XCTAssertEqual(w.focusReads, 3, "one before the confirm's refusal check is skipped; one read by the run, one after the answer")
    }

    func testConsecutiveTextChunksAreAppendedAndAnActionClearsThem() async {
        let w = World()
        w.frontmostBundleID = "com.apple.Terminal"
        _ = await w.executor().run(lines: ["text : git", "text : -push", "key enter"])
        XCTAssertEqual(w.questions, ["Run in the terminal: git-push?"])
        w.questions = []
        for clearing in ["press e1", "focus e3", "set e3 : x"] {
            _ = await w.executor().run(lines: ["text : stale", clearing, "key enter"])
        }
        XCTAssertEqual(w.questions, Array(repeating: "Press Enter in the terminal?", count: 3))
    }

    func testFocusMovingToAWithheldWindowDuringAConfirmRefuses() async {
        let w = World()
        w.frontmostBundleID = "ru.keepcoder.Telegram"
        w.onConfirm = { w.frontmostBundleID = "com.1password.1password" }
        let result = await w.executor().run(lines: ["key enter"])
        XCTAssertEqual(result.failure?.error, "window withheld: private")
        XCTAssertEqual(w.calls, ["confirm"], "the key was never posted")
    }

    // MARK: open <url or path>

    func testOpenTargetGoesThroughTheLauncherWithTheApp() async {
        let w = World()
        let result = await w.executor().run(lines: ["open \"https://example.com/a\" in \"Safari\"", "open /tmp/x.txt"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["openTarget https://example.com/a|Safari", "confirm", "openTarget /tmp/x.txt|-"],
                       "a link opens at once; a file path asks first")
    }

    func testOpenTargetFailureHoldsTheRun() async {
        let w = World()
        w.openTargetFails = true
        let result = await w.executor().run(lines: ["open \"https://example.com\"", "say : never"])
        XCTAssertEqual(result.failure?.error, "open https://example.com: could not open it")
        XCTAssertEqual(result.failure?.notRun, ["say : never"])
    }

    func testOpenTargetPostsNothingOnceStopped() async {
        let w = World()
        let result = await w.executor(stopped: { true }).run(lines: ["open https://example.com"])
        XCTAssertTrue(result.events.isEmpty)
        XCTAssertTrue(w.calls.isEmpty)
    }

    func testModelConfirmWrapsOpenTargetAndAsksOnce() async {
        let w = World()
        w.answer = false
        let result = await w.executor().run(lines: ["confirm \"Open the link?\" ; open https://example.com"])
        XCTAssertEqual(w.questions, ["Open the link?"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    // MARK: menu

    func testMenuPressesThePath() async {
        let w = World()
        let result = await w.executor().run(lines: ["menu \"File > New Window\""])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["menu File>New Window"])
    }

    func testMenuErrorsNameTheLevelAndWhatIsThere() async {
        let w = World()
        w.menuOutcome = .missing(level: 1, available: ["New Window", "Open"])
        var result = await w.executor().run(lines: ["menu \"File > Nope\""])
        XCTAssertEqual(result.failure?.error, "menu \"File > Nope\": no \"Nope\" in \"File\"; available: New Window, Open")
        w.menuOutcome = .missing(level: 0, available: ["File", "Edit"])
        result = await w.executor().run(lines: ["menu \"Nope > X\""])
        XCTAssertEqual(result.failure?.error, "menu \"Nope > X\": no \"Nope\" in the menu bar; available: File, Edit")
        w.menuOutcome = .noMenuBar
        result = await w.executor().run(lines: ["menu \"File > X\""])
        XCTAssertEqual(result.failure?.error, "menu \"File > X\": the frontmost app has no menu bar to read")
        w.menuOutcome = .failed
        result = await w.executor().run(lines: ["menu \"File > X\""])
        XCTAssertEqual(result.failure?.error, "menu \"File > X\": action failed")
    }

    /// Live bug: `menu "Shell > New Window"` pressed a submenu parent, left the menu open and reported success.
    /// Mutation: dropping the `.submenu` case from `menuResult` (or from the glue) -> RED.
    func testASubmenuParentIsAnErrorNamingItsChoices() async {
        let w = World()
        w.menuOutcome = .submenu(titles: ["Basic", "Homebrew", "", "Pro"])
        let result = await w.executor().run(lines: ["menu \"Shell > New Window\""])
        XCTAssertEqual(result.failure?.error,
                       "menu \"Shell > New Window\": \"New Window\" opens a submenu: Basic, Homebrew, Pro — name one")
    }

    func testSubmenuChoicesAreCappedAtTwelve() async {
        let w = World()
        w.menuOutcome = .submenu(titles: (1...15).map { "P\($0)" })
        let result = await w.executor().run(lines: ["menu \"Shell > New Window\""])
        XCTAssertEqual(result.failure?.error,
                       "menu \"Shell > New Window\": \"New Window\" opens a submenu: "
                       + (1...12).map { "P\($0)" }.joined(separator: ", ") + ", … — name one")
    }

    /// Mutation: removing the `closeOpenMenu()` call after a failed menu outcome -> RED.
    func testAFailedMenuLineClosesWhatItOpened() async {
        for outcome in [MenuOutcome.submenu(titles: ["A"]), .failed, .disabled, .missing(level: 1, available: ["X"])] {
            let w = World()
            w.menuOutcome = outcome
            w.menuOpen = true
            let result = await w.executor().run(lines: ["menu \"Shell > New Window\""])
            XCTAssertNotNil(result.failure, "\(outcome)")
            XCTAssertEqual(w.calls, ["menu Shell>New Window", "closeMenu"], "\(outcome)")
            XCTAssertFalse(w.menuOpen)
        }
    }

    /// Mutation: dropping the Escape fallback in `closeOpenMenu` -> RED.
    func testEscapeClosesAMenuThatCancelCouldNot() async {
        let w = World()
        w.menuOutcome = .failed
        w.menuOpen = true
        w.cancelWorks = false
        _ = await w.executor().run(lines: ["menu \"Shell > X\""])
        XCTAssertEqual(w.calls, ["menu Shell>X", "closeMenu", "post 53/0"])
        XCTAssertFalse(w.menuOpen)
    }

    /// Mutation: dropping the `wasOpen` check after a pressed outcome -> RED.
    func testAPressThatLeavesTheMenuOpenIsClosedAndReported() async {
        let w = World()
        w.menuOutcome = .pressed
        w.menuOpen = true
        let result = await w.executor().run(lines: ["menu \"File > New\""])
        XCTAssertEqual(w.calls, ["menu File>New", "closeMenu"])
        XCTAssertTrue(result.failure?.error.contains("menu stayed open") == true, "\(String(describing: result.failure))")
    }

    func testACleanMenuPressClosesNothing() async {
        let w = World()
        let result = await w.executor().run(lines: ["menu \"File > New\""])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["menu File>New"])
    }

    func testMenuRiskyItemNeedsAYesAndDeclineNeverPresses() async {
        let w = World()
        w.answer = false
        let result = await w.executor().run(lines: ["menu \"File > Delete\""])
        XCTAssertEqual(w.questions, ["Press \"Delete\"?"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"], "nothing is pressed")
    }

    /// Merge of safety v2 (withheld windows refuse every action) and the menu verb: a menu press acts on the frontmost app.
    func testMenuInAWithheldAppIsRefused() async {
        let w = World()
        w.frontmostBundleID = "com.1password.1password"
        let result = await w.executor().run(lines: ["menu \"File > New\""])
        XCTAssertEqual(result.failure?.error, "window withheld: private")
        XCTAssertEqual(w.calls, [])
    }

    func testMenuPostsNothingOnceStopped() async {
        let w = World()
        _ = await w.executor(stopped: { true }).run(lines: ["menu \"File > New\""])
        XCTAssertTrue(w.calls.isEmpty)
    }

    // MARK: wait until

    func testWaitUntilReturnsAsSoonAsTheTextAppears() async {
        let w = World()
        w.timeline = [(1, "Generating"), (2, "Generating"), (3, "Агент закончил")]
        let result = await w.executor().run(lines: ["wait until \"агент закончил\""])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["sleep 500", "sleep 500"])
    }

    func testWaitUntilFoldsCaseAndYo() async {
        let w = World()
        w.timeline = [(1, "Всё готово")]
        let result = await w.executor().run(lines: ["wait until \"ВСЕ ГОТОВО\""])
        XCTAssertNil(result.failure)
        XCTAssertTrue(w.calls.isEmpty, "already there: no sleeping")
    }

    func testWaitUntilTimesOutWithTheTextAndTheLimit() async {
        let w = World()
        w.timeline = [(1, "Generating")]
        let result = await w.executor().run(lines: ["wait until \"Done\" <= 2 s", "say : never"])
        XCTAssertEqual(result.failure?.error, "wait until \"Done\": not on screen after 2 s")
        XCTAssertEqual(w.calls.filter { $0 == "sleep 500" }.count, 4)
        XCTAssertEqual(result.failure?.notRun, ["say : never"])
    }

    func testWaitUntilGone() async {
        let w = World()
        w.timeline = [(1, "Generating..."), (2, "Generating..."), (3, "Idle")]
        var result = await w.executor().run(lines: ["wait until \"generating\" gone"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["sleep 500", "sleep 500"])
        w.timeline = [(1, "Generating")]
        result = await w.executor().run(lines: ["wait until \"Generating\" gone <= 1 s"])
        XCTAssertEqual(result.failure?.error, "wait until \"Generating\" gone: still on screen after 1 s")
    }

    /// The full read happens only when the cheap probe moved.
    func testWaitUntilReadsTheTextOnlyWhenTheProbeChanges() async {
        let w = World()
        w.timeline = [(7, "a"), (7, "a"), (7, "a"), (8, "done")]
        _ = await w.executor().run(lines: ["wait until \"done\""])
        XCTAssertEqual(w.textReads, 2, "once at the start, once after the probe moved")
    }

    func testWaitUntilEndsOnStop() async {
        let w = World()
        w.timeline = [(1, "Generating")]
        var polls = 0
        let result = await w.executor(stopped: {
            polls += 1
            return polls > 4
        }).run(lines: ["wait until \"Done\""])
        XCTAssertEqual(result.failure?.error, "stopped by the user")
        XCTAssertLessThan(w.calls.count, 10, "a stop ends the wait, it does not run to 30 s")
    }

    // MARK: fix round: file opens, system menus, stale probe

    /// Mutation: dropping the `.openTarget` arm of ConfirmPolicy.reason -> RED.
    func testOpeningAFilePathAlwaysAsksAndNamesTheResolvedPath() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("verbs-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let real = dir.appendingPathComponent("run.command")
        try "echo".write(to: real, atomically: true, encoding: .utf8)
        let link = dir.appendingPathComponent("harmless.txt")
        try FileManager.default.createSymbolicLink(at: link, withDestinationURL: real)
        let w = World()
        w.answer = false
        let result = await w.executor().run(lines: ["open \"\(link.path)\""])
        XCTAssertEqual(w.questions, ["Open the file \"\(real.resolvingSymlinksInPath().path)\"?"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"], "declined: nothing opens")
        w.answer = true
        _ = await w.executor().run(lines: ["open \"\(link.path)\" in \"TextEdit\""])
        XCTAssertEqual(w.calls.last, "openTarget \(link.path)|TextEdit")
    }

    func testOpeningALinkNeedsNoConfirm() async {
        let w = World()
        _ = await w.executor().run(lines: ["open https://example.com", "open \"mailto:a@b.co\""])
        XCTAssertTrue(w.questions.isEmpty)
        XCTAssertEqual(w.calls.count, 2)
    }

    /// Mutation: removing the system-item list from the menu arm -> RED.
    func testSystemMenuItemsAskInEnglishAndRussian() async {
        for item in ["Move to Trash", "Empty Trash…", "Quit Safari", "Log Out Anna…", "Shut Down…", "Restart…", "Sleep",
                     "Force Quit…", "Erase All Content and Settings…", "Переместить в корзину", "Очистить корзину",
                     "Стереть диск", "Завершить Safari", "Выйти из системы…", "Выключить…", "Перезагрузить…",
                     "Режим сна", "Завершить принудительно…"] {
            let w = World()
            w.answer = false
            _ = await w.executor().run(lines: ["menu \"File > \(item)\""])
            XCTAssertEqual(w.calls, ["confirm"], "\(item) must ask and not press")
        }
        let w = World()
        _ = await w.executor().run(lines: ["menu \"File > Open Recent\""])
        XCTAssertTrue(w.questions.isEmpty)
    }

    /// Mutation: dropping the Apple-menu check in the menu case -> RED.
    func testAnythingUnderTheAppleMenuAsks() async {
        let w = World()
        w.appleMenu = true
        w.answer = false
        let result = await w.executor().run(lines: ["menu \"Apple > About This Mac\""])
        XCTAssertEqual(w.questions.count, 1)
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testADisabledMenuItemSaysSo() async {
        let w = World()
        w.menuOutcome = .disabled
        let result = await w.executor().run(lines: ["menu \"Edit > Paste\""])
        XCTAssertEqual(result.failure?.error, "menu \"Edit > Paste\": menu item disabled")
    }

    /// The probe never moves, the text does (a status label going away): a periodic full read must catch it.
    /// Mutation: removing the periodic read in waitUntil -> RED.
    func testWaitUntilGoneSeesAChangeTheProbeMisses() async {
        let w = World()
        w.timeline = [(5, "")]
        w.tickText = { $0 < 6 ? "Generating" : "Idle" }
        let result = await w.executor().run(lines: ["wait until \"Generating\" gone <= 10 s"])
        XCTAssertNil(result.failure)
        XCTAssertLessThanOrEqual(w.calls.count, 8, "seen within about 2 s of the change, not at the limit")
    }

    func testWaitUntilBlankTextIsRefused() async {
        let w = World()
        let result = await w.executor().run(lines: ["wait until \"  …  \""])
        XCTAssertEqual(result.failure?.error, "wait until needs: wait until \"text\" [gone] [<= N s]")
    }
}

// MARK: opening a folder needs no confirm
extension CommandExecutorTests {
    private func openWithTemp(_ make: (URL) throws -> URL) async throws -> World {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("opens-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let target = try make(dir)
        let w = World()
        _ = await w.executor().run(lines: ["open \"\(target.path)\""])
        return w
    }

    /// Mutation: reverting the `isPlainFolder` exemption in ConfirmPolicy -> RED.
    func testOpeningAPlainFolderNeedsNoConfirm() async throws {
        let w = try await openWithTemp { dir in
            let folder = dir.appendingPathComponent("some-folder")
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: false)
            return folder
        }
        XCTAssertTrue(w.questions.isEmpty)
        XCTAssertEqual(w.calls.count, 1)
    }

    /// Mutation: treating every directory as plain (dropping the package check) -> RED.
    func testOpeningAnAppBundleStillAsks() async throws {
        let w = try await openWithTemp { dir in
            let app = dir.appendingPathComponent("Thing.app")
            try FileManager.default.createDirectory(at: app, withIntermediateDirectories: false)
            return app
        }
        XCTAssertEqual(w.questions.count, 1)
    }

    func testOpeningAFileStillAsks() async throws {
        let w = try await openWithTemp { dir in
            let f = dir.appendingPathComponent("a.txt")
            try "x".write(to: f, atomically: true, encoding: .utf8)
            return f
        }
        XCTAssertEqual(w.questions.count, 1)
    }
}

/// `click X,Y`: a pixel click is judged by what is under the point, exactly as a `press` on that element would be.
final class CommandExecutorClickTests: XCTestCase {
    private func world(_ hits: [ResolvedElement], at point: CGPoint = CGPoint(x: 410, y: 220)) -> World {
        let w = World()
        w.pointResolution = .point(point, hits: hits)
        return w
    }

    /// Mutation: dropping the `.click` case from `looksAtScreen`/the executor's switch, or the `keys.click` call -> RED.
    func testAClickOnAnOrdinaryElementPostsAtTheResolvedPointAfterNoQuestion() async {
        let w = world([ResolvedElement(id: "", label: "Canvas", role: "AXGroup")])
        let result = await w.executor().run(lines: ["click 500,400"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.calls, ["click 410,220"])
        XCTAssertEqual(w.questions, [])
    }

    /// Mutation: not passing the hit's label to `gate` (or dropping `.click` from `ConfirmPolicy.reason`) -> RED: the
    /// pixel click would be a way around the Send confirm.
    func testAClickOnASendLikeButtonAsksTheSameQuestionAsPress() async {
        let w = world([ResolvedElement(id: "", label: nil, role: "AXImage"),
                       ResolvedElement(id: "", label: "Send", role: "AXButton")])
        let result = await w.executor().run(lines: ["click 900,900"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.questions, ["Press \"Send\"?"])
        XCTAssertEqual(w.calls, ["confirm", "click 410,220"])
    }

    func testADeclinedConfirmPostsNothing() async {
        let w = world([ResolvedElement(id: "", label: "Удалить", role: "AXButton")])
        w.answer = false
        let result = await w.executor().run(lines: ["click 10,10"])
        XCTAssertEqual(result.failure?.error, "confirm declined by the user")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    /// Mutation: removing the `refusal(forClickOn:)` call in `click` -> RED.
    func testAClickOnAnAgentChatInputIsRefusedWithoutAsking() async {
        let w = world([ResolvedElement(id: "", label: "Message input", role: "AXTextArea")])
        let result = await w.executor().run(lines: ["click 500,950"])
        XCTAssertEqual(result.failure?.error, "click: " + ActionRefusal.agentChatInput.message)
        XCTAssertEqual(w.calls, [])
        XCTAssertEqual(w.questions, [])
    }

    func testAClickOnASecureFieldIsRefused() async {
        let w = world([ResolvedElement(id: "", label: "Password", role: "AXSecureTextField")])
        let result = await w.executor().run(lines: ["click 500,500"])
        XCTAssertEqual(result.failure?.error, "click: " + ActionRefusal.secureField.message)
        XCTAssertEqual(w.calls, [])
    }

    /// Mutation: removing the `invalidate` call after an action in `execute` -> RED for every verb below.
    func testEveryActionButLookAndTheQuietVerbsInvalidatesTheLook() async {
        let acting = ["press e1", "text : hi", "key return", "set e3 : x", "focus e3", "menu File > New", "scroll e1 3",
                      "open Notes", "click 500,500"]
        for line in acting {
            let w = world([ResolvedElement(id: "", label: "Canvas", role: "AXGroup")])
            _ = await w.executor().run(lines: [line])
            XCTAssertGreaterThan(w.invalidations, 0, line)
        }
        for line in ["say hi", "wait 1", "look", "done ok", "ask why"] {
            let w = world([ResolvedElement(id: "", label: "Canvas", role: "AXGroup")])
            _ = await w.executor().run(lines: [line])
            XCTAssertEqual(w.invalidations, 0, line)
        }
    }

    func testAClickAfterAnActionNeedsANewLook() async {
        let w = world([ResolvedElement(id: "", label: "Canvas", role: "AXGroup")])
        w.forgetsLookOnInvalidate = true
        let result = await w.executor().run(lines: ["key return", "click 500,500"])
        XCTAssertEqual(result.failure?.error, "click needs a fresh look")
        XCTAssertFalse(w.calls.contains { $0.hasPrefix("click ") })
    }

    /// Mutation: dropping the `.covered` branch in `click` -> RED (a covered point reads as a stale look).
    func testAClickUnderAnotherAppsWindowIsBlockedWithAReasonTheModelCanActOn() async {
        let w = World()
        w.pointResolution = .covered
        let result = await w.executor().run(lines: ["click 500,500"])
        XCTAssertEqual(result.failure?.error, "click blocked: another window covers that point; look again")
        XCTAssertFalse(w.calls.contains { $0.hasPrefix("click ") })
    }

    /// Mutation: treating `.staleLook` as a point, or skipping the `guard` on the first resolve -> RED.
    func testAClickWithoutAFreshLookIsRefusedAndNothingIsPosted() async {
        let w = World()
        let result = await w.executor().run(lines: ["click 500,500"])
        XCTAssertEqual(result.failure, CommandFailure(line: "click 500,500", error: "click needs a fresh look", notRun: []))
        XCTAssertEqual(w.calls, [])
    }

    func testWithoutAPointTargetAClickIsRefusedToo() async {
        let w = World()
        let bare = CommandExecutor(resolver: w, ax: w, launcher: w, keys: w, hotkeys: HotkeyTable(source: w), environment: w,
                                   settler: w, clock: w, confirmGate: { _ in true })
        let result = await bare.run(lines: ["click 1,1"])
        XCTAssertEqual(result.failure?.error, "click needs a fresh look")
    }

    /// Nothing under the point judges nothing; the model's own confirm is still honoured, as for an unlabelled press.
    func testAnUnknownTargetKeepsTheModelsConfirm() async {
        let w = world([])
        let result = await w.executor().run(lines: ["confirm \"Delete the drawing?\" ; click 500,500"])
        XCTAssertNil(result.failure)
        XCTAssertEqual(w.questions, ["Delete the drawing?"])
        XCTAssertEqual(w.calls, ["confirm", "click 410,220"])
    }

    /// Mutation: removing the second `resolve` after the confirm -> RED: a window that moved while the question was
    /// open would take the click.
    func testTheScreenMovingDuringTheConfirmCancelsTheClick() async {
        let w = world([ResolvedElement(id: "", label: "Send", role: "AXButton")])
        w.onResolve = { w, n in if n == 2 { w.pointResolution = .staleLook } }
        let result = await w.executor().run(lines: ["click 1,1"])
        XCTAssertEqual(result.failure?.error, "click needs a fresh look")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    func testADifferentElementUnderThePointAfterTheConfirmCancelsTheClick() async {
        let w = world([ResolvedElement(id: "", label: "Send", role: "AXButton")])
        w.onResolve = { w, n in
            if n == 2 { w.pointResolution = .point(CGPoint(x: 410, y: 220), hits: [ResolvedElement(id: "", label: "Send all", role: "AXButton")]) }
        }
        let result = await w.executor().run(lines: ["click 1,1"])
        XCTAssertEqual(result.failure?.error, "click needs a fresh look")
        XCTAssertEqual(w.calls, ["confirm"])
    }

    /// Mutation: dropping `.click` from the policy's withheld/system-prompt case list -> RED.
    func testAClickInAWithheldAppIsRefused() async {
        let w = world([ResolvedElement(id: "", label: "Reveal", role: "AXButton")])
        w.frontmostBundleID = "com.1password.1password"
        let result = await w.executor().run(lines: ["click 500,500"])
        XCTAssertEqual(result.failure?.error, "window withheld: private")
        XCTAssertEqual(w.calls, [])
        XCTAssertEqual(w.resolves, 0, "nothing under a withheld window is read")
    }

    /// Mutation: removing the `stopped()` check before `keys.click` -> RED.
    func testAStopBeforeThePostPostsNothing() async {
        let w = world([])
        var stop = false
        w.onResolve = { _, n in if n == 2 { stop = true } }
        let result = await w.executor(stopped: { stop }).run(lines: ["click 5,5"])
        XCTAssertEqual(result.failure?.error, "stopped by the user")
        XCTAssertEqual(w.calls, [])
    }

    func testAClickThatWasNotPostedIsAnError() async {
        let w = world([])
        w.clickPosts = false
        let result = await w.executor().run(lines: ["click 5,5"])
        XCTAssertEqual(result.failure?.error, "click 5,5: not posted")
    }

    func testAClickForgetsTheTextTypedBefore() async {
        let w = world([])
        w.frontmostBundleID = "com.apple.Terminal"
        _ = await w.executor().run(lines: ["text : ls", "click 5,5", "key enter"])
        XCTAssertEqual(w.questions, ["Press Enter in the terminal?"], "the typed command is no longer shown after a click moved the focus")
    }
}
