import XCTest
@testable import DictationCore

/// The words are the keys themselves, so an assertion names the string a user would read.
private let words: (L10nKey) -> String = { $0.rawValue }

private final class FakeBackend: CommandSessionBackend {
    let states: AsyncStream<SessionState>
    let emit: AsyncStream<SessionState>.Continuation
    private let lock = NSLock()
    private var _calls: [String] = []
    private var release: CheckedContinuation<Void, Never>?
    var calls: [String] { lock.lock(); defer { lock.unlock() }; return _calls }

    init() { (states, emit) = AsyncStream.makeStream(of: SessionState.self) }

    private func note(_ call: String) { lock.lock(); _calls.append(call); lock.unlock() }

    /// A run lasts until `stop` or `finish`.
    func run(request: String) async -> SessionState {
        note("run:\(request)")
        await withCheckedContinuation { c in lock.lock(); release = c; lock.unlock() }
        return .done(nil)
    }
    func answer(_ text: String) async -> Bool { note("answer:\(text)"); return true }
    func answerConfirm(_ yes: Bool) async { note("confirm:\(yes)") }
    func stop(_ reason: StopReason) async {
        note("stop:\(reason.rawValue)")
        emit.yield(.stopped(reason))
        finish()
    }
    var correctWorks = true
    func correct(_ text: String) async -> Bool {
        note("correct:\(text)")
        return correctWorks
    }
    func finish() { lock.lock(); let c = release; release = nil; lock.unlock(); c?.resume() }
}

private final class KeyToken {}

@MainActor
private final class Rig {
    let backend = FakeBackend()
    var press: (() -> Void)?
    weak var token: KeyToken?
    var registered = 0
    var changes = 0
    private(set) var controller: CommandModeController?

    func open() {
        let controller = CommandModeController(driver: CommandSessionDriver(backend: backend), registerKey: { press in
            self.registered += 1
            self.press = press
            let t = KeyToken()
            self.token = t
            return t
        }, text: words)
        controller.onChange = { [unowned self] in changes += 1 }
        self.controller = controller
    }

    /// The controller is let go of, as the app does when the flag goes off.
    func close() {
        controller?.close()
        controller = nil
        press = nil
    }

    func send(_ state: SessionState) async {
        let before = changes
        backend.emit.yield(state)
        await until("the state arrives") { self.changes > before }
    }

    func until(_ what: String, _ condition: @escaping () -> Bool) async {
        for _ in 0..<300 where !condition() { try? await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(condition(), what)
    }
}

@MainActor
final class CommandModeControllerTests: XCTestCase {
    // MARK: the key follows the flag

    /// Mutation: CommandModeController.init, drop the registerKey call -> RED.
    func testTheKeyExistsOnlyWhileTheControllerDoes() {
        let rig = Rig()
        XCTAssertEqual(rig.registered, 0, "off by default: nothing registered")
        rig.open()
        XCTAssertEqual(rig.registered, 1)
        XCTAssertNotNil(rig.token)
        rig.close()
        XCTAssertNil(rig.token, "the registration is dropped with the controller")
    }

    func testTurningItOffStopsARunThatIsGoing() async {
        let rig = Rig()
        rig.open()
        rig.controller?.keyPressed()
        rig.controller?.submit("open Calculator")
        await rig.until("run") { rig.backend.calls == ["run:open Calculator"] }
        await rig.send(.running(0))
        rig.close()
        await rig.until("stop") { rig.backend.calls.contains("stop:userStopped") }
    }

    // MARK: the entry field

    func testThePressOpensTheFieldAndEscClosesIt() {
        let rig = Rig()
        rig.open()
        rig.press?()
        XCTAssertEqual(rig.controller?.content?.kind, .entry)
        XCTAssertEqual(rig.controller?.content?.title, "command.entry.placeholder")
        rig.controller?.closeEntry()
        XCTAssertNil(rig.controller?.content)
        XCTAssertEqual(rig.changes, 2)
    }

    /// The pill must be down before the run looks at the screen. Mutation: submit hands the text over before changed() -> RED.
    func testEnterTakesThePillDownThenHandsTheTextOver() async {
        let rig = Rig()
        rig.open()
        rig.press?()
        var contentAtSubmit: CommandPillContent?? = .none
        rig.controller?.onChange = { [unowned rig] in contentAtSubmit = .some(rig.controller?.content) }
        rig.controller?.submit("  Open Calculator  ")
        XCTAssertEqual(contentAtSubmit, .some(nil), "the pill is down when the task goes out")
        await rig.until("task") { rig.backend.calls == ["run:Open Calculator"] }
    }

    func testAnEmptyEntryIsNotSubmittedAndAClosedOneNeitherHolds() async {
        let rig = Rig()
        rig.open()
        rig.controller?.submit("hello")
        rig.press?()
        rig.controller?.submit("   ")
        try? await Task.sleep(nanoseconds: 50_000_000)
        XCTAssertTrue(rig.backend.calls.isEmpty)
        XCTAssertEqual(rig.controller?.entryOpen, true, "the field stays for a real task")
    }

    /// The press during a run opens the field; the typed line goes to the session as a correction, and no second run
    /// starts. Mutation: driver.submit, stop and start a new run instead of `correct` -> RED.
    func testThePressDuringARunOpensTheFieldForACorrectionTheSessionTakes() async {
        let rig = Rig()
        rig.open()
        rig.press?()
        rig.controller?.submit("open Calculator")
        await rig.until("run") { rig.backend.calls == ["run:open Calculator"] }
        await rig.send(.running(0))
        rig.press?()
        XCTAssertEqual(rig.controller?.content?.kind, .entry)
        XCTAssertEqual(rig.controller?.content?.title, "command.entry.correction")
        XCTAssertEqual(rig.backend.calls, ["run:open Calculator"], "the press alone stops nothing")
        rig.controller?.submit("and add 2 and 3")
        await rig.until("correction") { rig.backend.calls.count == 2 }
        XCTAssertEqual(rig.backend.calls, ["run:open Calculator", "correct:and add 2 and 3"])
        rig.backend.finish()
    }

    /// The run ended between the press and Enter: the line is a task. Mutation: driver.submit, drop the `!correct` fallback -> RED.
    func testACorrectionTheSessionRefusesStartsARun() async {
        let rig = Rig()
        rig.open()
        rig.press?()
        rig.controller?.submit("first")
        await rig.until("run") { rig.backend.calls == ["run:first"] }
        rig.backend.correctWorks = false
        rig.press?()
        rig.controller?.submit("second")
        await rig.until("fallback") { rig.backend.calls.count == 3 }
        XCTAssertEqual(rig.backend.calls, ["run:first", "correct:second", "run:second"])
        rig.backend.finish()
    }

    func testThePressWhileAQuestionWaitsOpensNothing() async {
        let rig = Rig()
        rig.open()
        await rig.send(.confirming("Send it?"))
        rig.press?()
        XCTAssertEqual(rig.controller?.content?.kind, .confirm)
        XCTAssertEqual(rig.controller?.entryOpen, false)
    }

    // MARK: confirm and ask

    /// Mutation: CommandModeController.answer, pass an answer of the wrong kind through -> RED.
    func testAnswersGoBackToTheSessionAsAskedFor() async {
        let rig = Rig()
        rig.open()
        rig.controller?.answer(.confirm(true))
        await rig.send(.confirming("Delete it?"))
        rig.controller?.answer(.reply("yes please"))
        rig.controller?.answer(.confirm(false))
        await rig.until("confirm") { rig.backend.calls == ["confirm:false"] }
        await rig.send(.asking("Which one?"))
        XCTAssertEqual(rig.controller?.content?.kind, .ask)
        rig.controller?.answer(.confirm(true))
        rig.controller?.answer(.reply("   "))
        rig.controller?.answer(.reply(" the second "))
        await rig.until("reply") { rig.backend.calls.count == 2 }
        XCTAssertEqual(rig.backend.calls, ["confirm:false", "answer:the second"])
    }

    func testTheStopButtonStopsForGood() async {
        let rig = Rig()
        rig.open()
        rig.press?()
        rig.controller?.submit("task")
        await rig.until("run") { rig.backend.calls == ["run:task"] }
        await rig.send(.thinking)
        XCTAssertEqual(rig.controller?.content?.showsStop, true)
        rig.controller?.stop()
        await rig.until("stopped") { rig.controller?.content?.title == "command.state.stopped" }
        try? await Task.sleep(nanoseconds: 100_000_000)
        XCTAssertEqual(rig.backend.calls, ["run:task", "stop:userStopped"], "the button's own reason; no new run follows")
    }

    // MARK: what the pill shows

    func testAFinishedRunsPillGoesAwayWhenDismissedAndComesBackWithTheNextRun() async {
        let rig = Rig()
        rig.open()
        await rig.send(.said("Result is 408"))
        await rig.send(.done(nil))
        XCTAssertEqual(rig.controller?.content?.finished, true)
        XCTAssertEqual(rig.controller?.content?.detail, "Result is 408")
        rig.controller?.dismissFinished()
        XCTAssertNil(rig.controller?.content)
        await rig.send(.observing)
        XCTAssertEqual(rig.controller?.content?.title, "command.state.thinking")
        XCTAssertNil(rig.controller?.content?.detail, "a new run starts without the last run's line")
    }

    func testASaysLineStaysUpWhileTheStateMoves() async {
        let rig = Rig()
        rig.open()
        await rig.send(.running(0))
        await rig.send(.said("Opening"))
        XCTAssertEqual(rig.controller?.content?.title, "command.state.acting")
        XCTAssertEqual(rig.controller?.content?.detail, "Opening")
        await rig.send(.thinking)
        XCTAssertEqual(rig.controller?.content?.detail, "Opening")
    }

    private func title(_ state: SessionState) -> String? {
        CommandPillContent.of(state: state, say: nil, entryOpen: false, dismissed: false, text: words)?.title
    }

    func testEveryStateHasItsOwnLine() {
        XCTAssertNil(title(.idle))
        XCTAssertEqual(title(.observing), "command.state.thinking")
        XCTAssertEqual(title(.thinking), "command.state.thinking")
        XCTAssertEqual(title(.running(2)), "command.state.acting")
        XCTAssertEqual(title(.busy), "command.state.waiting")
        XCTAssertEqual(title(.done("x")), "command.state.done")
        XCTAssertEqual(title(.stopped(.userTookControl)), "command.state.stopped_took_control")
        XCTAssertEqual(title(.stopped(.focusLost)), "command.state.stopped_focus")
        XCTAssertEqual(title(.stopped(.userStopped)), "command.state.stopped", "plain Stopped for the person's own stop")
        XCTAssertEqual(title(.disabled), "command.state.stopped_off")
        XCTAssertEqual(title(.limit), "command.state.stopped")
    }

    func testHeldReasonsAreNamed() {
        XCTAssertEqual(title(.failed("model_busy")), "command.state.held_busy")
        XCTAssertEqual(title(.failed("notes")), "command.state.held_busy")
        XCTAssertEqual(title(.failed("dictation")), "command.state.held_dictation")
        XCTAssertEqual(title(.failed("accessibility_off")), "command.state.needs_accessibility")
        XCTAssertEqual(title(.failed("unreachable")), "command.state.unreachable")
        XCTAssertEqual(title(.failed("truncated")), "command.state.stopped")
        XCTAssertEqual(title(.modelUnavailable(words(.commandModelLowMemory))), "command.state.held_memory")
        XCTAssertEqual(title(.modelUnavailable(words(.commandModelNotInstalled))), "command.state.held_not_installed")
        XCTAssertEqual(title(.modelUnavailable("x")), "command.state.held_other")
    }

    func testOnlyARunningStateOffersStop() {
        func stop(_ state: SessionState) -> Bool? {
            CommandPillContent.of(state: state, say: nil, entryOpen: false, dismissed: false, text: words)?.showsStop
        }
        XCTAssertEqual([stop(.thinking), stop(.running(0)), stop(.busy)], [true, true, true])
        XCTAssertEqual([stop(.done(nil)), stop(.stopped(.focusLost)), stop(.failed("memory"))], [false, false, false])
    }

    /// The pill holds the key only while a field is up; any other content, and the takedown, give it back so the run's keys
    /// reach the target app. Mutation: keyAction, `.giveUpKey` -> `.none` -> RED.
    func testThePillGivesTheKeyBackWhenItStopsBeingAField() {
        func content(_ state: SessionState, entry: Bool = false) -> CommandPillContent? {
            CommandPillContent.of(state: state, say: nil, entryOpen: entry, dismissed: false, text: words)
        }
        typealias C = CommandPillContent
        XCTAssertEqual(C.keyAction(for: content(.idle, entry: true), panelIsKey: false), .takeKey)
        XCTAssertEqual(C.keyAction(for: content(.asking("Which?")), panelIsKey: true), .takeKey)
        XCTAssertEqual(C.keyAction(for: content(.running(0)), panelIsKey: true), .giveUpKey, "the field closed, the run goes on")
        XCTAssertEqual(C.keyAction(for: content(.confirming("Send?")), panelIsKey: true), .giveUpKey)
        XCTAssertEqual(C.keyAction(for: nil, panelIsKey: true), .giveUpKey, "taken down before the first command")
        XCTAssertEqual(C.keyAction(for: content(.running(0)), panelIsKey: false), .none)
        XCTAssertEqual(C.keyAction(for: nil, panelIsKey: false), .none)
    }

    func testAQuestionWinsOverTheEntryAndAnEmptySayIsNotShown() {
        let content = CommandPillContent.of(state: .confirming("Pay now?"), say: "", entryOpen: true, dismissed: false, text: words)
        XCTAssertEqual(content?.kind, .confirm)
        XCTAssertEqual(content?.title, "Pay now?")
        XCTAssertNil(content?.detail)
        XCTAssertEqual(content?.showsStop, true)
    }
}

final class CommandShortcutTests: XCTestCase {
    /// The Carbon and CGEvent spellings of ⌃⇧Space are different numbers; the stop layer's exemption must match the
    /// key that is registered. Mutation: CommandShortcut.chord, `maskControl` -> `maskCommand` -> RED.
    func testTheRegisteredChordIsExemptFromTakeoverButPlainSpaceIsNot() {
        var d = TakeoverDetector(exempt: CommandShortcut.chord)
        let chord = CommandEvent(kind: .keyDown, keyCode: 49, flags: 0x40000 | 0x20000, isOurs: false, time: 0)
        XCTAssertFalse(d.feed(chord))
        XCTAssertTrue(d.feed(CommandEvent(kind: .keyDown, keyCode: 49, flags: 0, isOurs: false, time: 1)))
        XCTAssertTrue(d.feed(CommandEvent(kind: .keyDown, keyCode: 49, flags: 0x20000, isOurs: false, time: 2)), "⇧Space alone")
        XCTAssertEqual(CommandShortcut.carbonModifiers, 0x1000 | 0x0200)
        XCTAssertEqual(CommandShortcut.title, "⌃⇧Space")
    }
}

final class CommandFlagClientTests: XCTestCase {
    private let token = String(repeating: "cd", count: 32)

    private func client(status: Int = 200, record: ((URLRequest) -> Void)? = nil) -> StudioClient {
        StudioClient(baseURL: URL(string: "http://127.0.0.1:8094")!) { request in
            record?(request)
            return (Data("{}".utf8), HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!)
        }
    }

    /// Mutation: MeetingClient.setCommandMode, drop the Authorization header -> RED.
    func testTurningItOnSendsTheFlagWithTheOwnerBearer() async throws {
        var seen: URLRequest?
        try await client(record: { seen = $0 }).setCommandMode(on: true, ownerToken: token)
        XCTAssertEqual(seen?.httpMethod, "PUT")
        XCTAssertEqual(seen?.url?.path, "/v1/meetings/settings")
        XCTAssertEqual(seen?.value(forHTTPHeaderField: "Authorization"), "Bearer \(token)")
        let body = try JSONSerialization.jsonObject(with: XCTUnwrap(seen?.httpBody)) as? [String: Bool]
        XCTAssertEqual(body, ["command_mode_enabled": true])
    }

    func testWithoutTheTokenNothingIsSentToTurnItOnButOffGoesThrough() async throws {
        var seen: URLRequest?
        do {
            try await client(record: { seen = $0 }).setCommandMode(on: true, ownerToken: nil)
            XCTFail("on without the owner token must not be tried")
        } catch { XCTAssertEqual(error as? LLMEndpointOwnerError, .tokenMissing) }
        XCTAssertNil(seen)
        try await client(record: { seen = $0 }).setCommandMode(on: false, ownerToken: nil)
        XCTAssertNil(seen?.value(forHTTPHeaderField: "Authorization"))
        let body = try JSONSerialization.jsonObject(with: XCTUnwrap(seen?.httpBody)) as? [String: Bool]
        XCTAssertEqual(body, ["command_mode_enabled": false])
    }

    func testAnUnacceptedTokenIsNamed() async {
        do {
            try await client(status: 401).setCommandMode(on: true, ownerToken: token)
            XCTFail("a 401 is a refusal")
        } catch { XCTAssertEqual(error as? LLMEndpointOwnerError, .denied) }
    }

    /// An older daemon has no flag in its answer: the switch stays unverified instead of reading "off".
    /// Mutation: MeetingDaemonSettings.decode, `commandModeEnabled: nil` -> `?? false` -> RED.
    func testAnOlderDaemonLeavesTheSwitchUnverified() {
        let old = MeetingDaemonSettings.decode(Data(#"{"retention_days":30}"#.utf8))
        XCTAssertNil(old?.commandModeEnabled)
        XCTAssertFalse(CommandSettingsValues.load(defaults: UserDefaults(suiteName: "cmd-\(UUID().uuidString)")!, daemon: old).verified)
        let new = MeetingDaemonSettings.decode(Data(#"{"retention_days":30,"command_mode_enabled":true}"#.utf8))
        let values = CommandSettingsValues.load(defaults: UserDefaults(suiteName: "cmd-\(UUID().uuidString)")!, daemon: new)
        XCTAssertTrue(values.enabled)
        XCTAssertTrue(values.verified)
    }

    func testTheSettingsSaysWhyItCouldNotTurnTheModeOn() async {
        let missing = await CommandSettings.setEnabled(true, client: client(), ownerToken: { nil }, text: words)
        XCTAssertEqual(missing, L10nKey.settingsLLMEndpointOwnerMissing.text)
        let ok = await CommandSettings.setEnabled(true, client: client(), ownerToken: { self.token }, text: words)
        XCTAssertNil(ok)
    }

    func testTheHooksAndTheFlagCopyAreKeptInDefaults() {
        let d = UserDefaults(suiteName: "cmd-\(UUID().uuidString)")!
        XCTAssertEqual(CommandModeSettings.startHook(d), "")
        XCTAssertFalse(CommandSettings.enabledCopy(d))
        CommandModeSettings.setStartHook("say hi", d)
        CommandModeSettings.setEndHook("say bye", d)
        CommandSettings.setEnabledCopy(true, d)
        XCTAssertEqual([CommandModeSettings.startHook(d), CommandModeSettings.endHook(d)], ["say hi", "say bye"])
        XCTAssertTrue(CommandSettings.enabledCopy(d))
        XCTAssertEqual(d.string(forKey: "commandModeStartHook"), "say hi")
    }
}

