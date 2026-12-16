import XCTest
@testable import DictationCore

/// The words are the keys themselves, so an assertion names the string a user would read.
private let words: (L10nKey) -> String = { $0.rawValue }

@MainActor
private final class FakeSession: CommandSessionDriving {
    var onChange: ((CommandSnapshot) -> Void)?
    var calls: [String] = []
    func submit(_ text: String) { calls.append("submit:\(text)") }
    func answer(_ answer: CommandAnswer) { calls.append("answer:\(answer)") }
    func stop() { calls.append("stop") }
    func emit(_ snapshot: CommandSnapshot) { onChange?(snapshot) }
}

private final class KeyToken {}

@MainActor
private final class Rig {
    var session: FakeSession? = FakeSession()
    var presses: (() -> Void)?
    weak var token: KeyToken?
    var registered = 0
    var shown: [CommandPillContent?] = []
    var events: [String] = []
    lazy var controller: CommandModeController = {
        let c = CommandModeController(makeSession: { [unowned self] in self.session },
                                      registerKey: { [unowned self] press in
                                          self.registered += 1
                                          self.presses = press
                                          let t = KeyToken()
                                          self.token = t
                                          return t
                                      }, text: words)
        c.onChange = { [unowned self] content in
            self.shown.append(content)
            self.events.append("pill:\(content?.kind == nil ? "down" : "up")")
        }
        return c
    }()
}

@MainActor
final class CommandModeControllerTests: XCTestCase {
    // MARK: the key follows the flag

    /// Mutation: CommandModeController.setEnabled, register the key without checking `enabled` -> RED.
    func testTheKeyAndTheSessionExistOnlyWhileTheFlagIsOn() {
        let rig = Rig()
        XCTAssertEqual(rig.registered, 0, "off by default: nothing registered")
        rig.controller.setEnabled(true)
        rig.controller.setEnabled(true)
        XCTAssertEqual(rig.registered, 1, "one registration however often the flag is read")
        XCTAssertNotNil(rig.token)
        XCTAssertTrue(rig.controller.enabled)
        rig.controller.setEnabled(false)
        XCTAssertNil(rig.token, "the registration is dropped with the flag")
        XCTAssertFalse(rig.controller.enabled)
        rig.controller.keyPressed()
        XCTAssertNil(rig.controller.content, "a press after it is off opens nothing")
        rig.controller.setEnabled(true)
        XCTAssertEqual(rig.registered, 2)
    }

    func testWithNoSessionToDriveTheKeyStaysOff() {
        let rig = Rig()
        rig.session = nil
        rig.controller.setEnabled(true)
        XCTAssertEqual(rig.registered, 0)
        XCTAssertFalse(rig.controller.enabled)
    }

    func testTurningItOffStopsARunThatIsGoing() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        session.emit(CommandSnapshot(state: .acting))
        rig.controller.setEnabled(false)
        XCTAssertEqual(session.calls, ["stop"])
        XCTAssertNil(rig.controller.content, "the pill goes down with it")
        session.emit(CommandSnapshot(state: .acting))
        XCTAssertNil(rig.controller.content, "a torn-down session is not listened to")
    }

    // MARK: the entry field

    func testThePressOpensTheFieldAndEscClosesIt() {
        let rig = Rig()
        rig.controller.setEnabled(true)
        rig.presses?()
        XCTAssertEqual(rig.controller.content?.kind, .entry)
        XCTAssertEqual(rig.controller.content?.title, "command.entry.placeholder")
        XCTAssertTrue(rig.controller.entryOpen)
        rig.controller.closeEntry()
        XCTAssertNil(rig.controller.content)
        XCTAssertFalse(rig.controller.entryOpen)
    }

    /// The pill must be down before the run looks at the screen. Mutation: submit hands the text over before refresh -> RED.
    func testEnterTakesThePillDownThenHandsTheTextOver() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        rig.presses?()
        session.calls = []
        rig.controller.onChange = { content in session.calls.append("pill:\(content == nil ? "down" : "up")") }
        rig.controller.submit("  Open Calculator  ")
        XCTAssertEqual(session.calls, ["pill:down", "submit:Open Calculator"])
        XCTAssertFalse(rig.controller.entryOpen)
    }

    func testAnEmptyEntryIsNotSubmittedAndAnClosedOneNeitherHolds() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        rig.controller.submit("hello")
        XCTAssertTrue(session.calls.isEmpty, "no field open: nothing to submit")
        rig.presses?()
        rig.controller.submit("   ")
        XCTAssertTrue(session.calls.isEmpty)
        XCTAssertTrue(rig.controller.entryOpen, "the field stays for a real task")
    }

    /// The press during a run opens the field for a correction; it does not stop the run.
    func testThePressDuringARunOpensTheFieldForACorrection() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        session.emit(CommandSnapshot(state: .acting, say: "Opening it"))
        rig.presses?()
        XCTAssertEqual(rig.controller.content?.kind, .entry)
        XCTAssertEqual(rig.controller.content?.title, "command.entry.correction")
        XCTAssertFalse(session.calls.contains("stop"))
        rig.controller.submit("in the other window")
        XCTAssertEqual(session.calls, ["submit:in the other window"])
    }

    func testThePressWhileAQuestionWaitsOpensNothing() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        session.emit(CommandSnapshot(state: .waiting, question: CommandQuestion(kind: .confirm, text: "Send it?")))
        rig.presses?()
        XCTAssertEqual(rig.controller.content?.kind, .confirm)
        XCTAssertFalse(rig.controller.entryOpen)
    }

    // MARK: confirm and ask

    /// Mutation: CommandModeController.answer, pass an answer of the wrong kind through -> RED.
    func testAnswersGoBackToTheSessionAsAskedFor() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        rig.controller.answer(.confirm(true))
        XCTAssertTrue(session.calls.isEmpty, "no question, no answer")
        session.emit(CommandSnapshot(state: .waiting, question: CommandQuestion(kind: .confirm, text: "Delete it?")))
        rig.controller.answer(.reply("yes please"))
        XCTAssertTrue(session.calls.isEmpty, "a confirm is answered Yes or No, not with text")
        rig.controller.answer(.confirm(false))
        XCTAssertEqual(session.calls, ["answer:confirm(false)"])
        session.calls = []
        session.emit(CommandSnapshot(state: .waiting, question: CommandQuestion(kind: .ask, text: "Which one?")))
        XCTAssertEqual(rig.controller.content?.kind, .ask)
        rig.controller.answer(.confirm(true))
        rig.controller.answer(.reply("   "))
        XCTAssertTrue(session.calls.isEmpty)
        rig.controller.answer(.reply(" the second "))
        XCTAssertEqual(session.calls, ["answer:reply(\"the second\")"])
    }

    func testStopGoesToTheSession() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        session.emit(CommandSnapshot(state: .thinking))
        XCTAssertEqual(rig.controller.content?.showsStop, true)
        rig.controller.stop()
        XCTAssertEqual(session.calls, ["stop"])
    }

    // MARK: a finished run

    func testAFinishedRunsPillGoesAwayWhenDismissedAndComesBackWithTheNextRun() {
        let rig = Rig()
        let session = rig.session!
        rig.controller.setEnabled(true)
        session.emit(CommandSnapshot(state: .done, say: "Result is 408"))
        XCTAssertEqual(rig.controller.content?.finished, true)
        XCTAssertEqual(rig.controller.content?.detail, "Result is 408")
        rig.controller.dismissFinished()
        XCTAssertNil(rig.controller.content)
        session.emit(CommandSnapshot(state: .thinking))
        XCTAssertEqual(rig.controller.content?.title, "command.state.thinking")
    }
}

final class CommandPillContentTests: XCTestCase {
    private func title(_ state: CommandRunState) -> String? {
        CommandPillContent.of(CommandSnapshot(state: state), entryOpen: false, dismissed: false, text: words)?.title
    }

    func testEveryStateHasItsOwnLine() {
        XCTAssertNil(title(.idle))
        XCTAssertEqual(title(.thinking), "command.state.thinking")
        XCTAssertEqual(title(.acting), "command.state.acting")
        XCTAssertEqual(title(.waiting), "command.state.waiting")
        XCTAssertEqual(title(.done), "command.state.done")
    }

    func testStopReasonsAreNamed() {
        XCTAssertEqual(title(.stopped("userTookControl")), "command.state.stopped_took_control")
        XCTAssertEqual(title(.stopped("focusLost")), "command.state.stopped_focus")
        XCTAssertEqual(title(.stopped("disabled")), "command.state.stopped_off")
        XCTAssertEqual(title(.stopped("something new")), "command.state.stopped", "an unknown reason reads as a plain stop")
    }

    func testHeldReasonsAreNamed() {
        XCTAssertEqual(title(.held("model_busy")), "command.state.held_busy")
        XCTAssertEqual(title(.held("notes")), "command.state.held_busy")
        XCTAssertEqual(title(.held("memory")), "command.state.held_memory")
        XCTAssertEqual(title(.held("dictation")), "command.state.held_dictation")
        XCTAssertEqual(title(.held("not_installed")), "command.state.held_not_installed")
        XCTAssertEqual(title(.held("other")), "command.state.held_other")
    }

    func testOnlyARunningStateOffersStop() {
        func stop(_ state: CommandRunState) -> Bool? {
            CommandPillContent.of(CommandSnapshot(state: state), entryOpen: false, dismissed: false, text: words)?.showsStop
        }
        XCTAssertEqual([stop(.thinking), stop(.acting), stop(.waiting)], [true, true, true])
        XCTAssertEqual([stop(.done), stop(.stopped("x")), stop(.held("memory"))], [false, false, false])
    }

    func testAQuestionWinsOverTheStateAndAnEmptySayIsNotShown() {
        let confirm = CommandSnapshot(state: .waiting, say: "", question: CommandQuestion(kind: .confirm, text: "Pay now?"))
        let content = CommandPillContent.of(confirm, entryOpen: true, dismissed: false, text: words)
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
        XCTAssertEqual(CommandSettings.hook(.start, d), "")
        XCTAssertFalse(CommandSettings.enabledCopy(d))
        CommandSettings.setHook(.start, "say hi", d)
        CommandSettings.setHook(.end, "say bye", d)
        CommandSettings.setEnabledCopy(true, d)
        XCTAssertEqual([CommandSettings.hook(.start, d), CommandSettings.hook(.end, d)], ["say hi", "say bye"])
        XCTAssertTrue(CommandSettings.enabledCopy(d))
        XCTAssertEqual(d.string(forKey: "commandModeStartHook"), "say hi")
    }
}
