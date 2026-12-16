import XCTest
@testable import DictationCore

private let words: (L10nKey) -> String = { $0.rawValue }
private final class KeyToken {}

/// Command mode by voice: what the controller does with a dictated transcript, partial or final.
@MainActor
final class CommandVoiceTests: XCTestCase {
    private var backend = FakeBackend()
    private var controller: CommandModeController!
    private var token = KeyToken()
    private var changes = 0

    override func setUp() async throws {
        backend = FakeBackend()
        let driver = CommandSessionDriver(backend: backend)
        controller = CommandModeController(driver: driver, registerKey: { [token] _ in token }, text: words)
        controller.onChange = { [unowned self] in changes += 1 }
        changes = 0
    }

    override func tearDown() async throws {
        controller.close()
        backend.finish()
    }

    private func send(_ state: SessionState) async {
        let before = changes
        backend.emit.yield(state)
        for _ in 0..<300 where changes == before { try? await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertGreaterThan(changes, before, "the state arrives")
    }

    private func settle() async { try? await Task.sleep(nanoseconds: 60_000_000) }

    private func startRun() async {
        controller.keyPressed()
        controller.submit("x")
        await send(.thinking)
    }

    private func calls(_ prefix: String) -> [String] { backend.calls.filter { $0.hasPrefix(prefix) } }

    // MARK: 1. spoken stop

    /// Mutation: CommandModeController.voiceFinal, drop the isStop branch -> RED.
    func testASpokenStopEndsTheRunLikeTheButton() async {
        await startRun()
        controller.voiceFinal("Стоп.")
        await settle()
        XCTAssertEqual(calls("stop:"), ["stop:userStopped"])
        XCTAssertTrue(calls("correct:").isEmpty, "a stop word is not a correction")
    }

    func testEveryStopWordStopsAndLongerSpeechDoesNot() async {
        await startRun()
        controller.voiceFinal("стоп-кран")
        controller.voiceFinal("не останавливайся.")
        await settle()
        XCTAssertTrue(calls("stop:").isEmpty)
        XCTAssertEqual(calls("correct:"), ["correct:add:стоп-кран", "correct:add:не останавливайся."])
    }

    /// Mutation: CommandModeController.voicePartial, drop the isStop guard -> RED (the partial "Стоп." goes out as a correction).
    func testAPartialStopWordIsHeldNotSentAsACorrection() async {
        await startRun()
        controller.voicePartial("Стоп.")
        await settle()
        XCTAssertTrue(backend.calls.filter { !$0.hasPrefix("run:") }.isEmpty, "a partial never stops and never corrects")
    }

    func testAStopWordWhenNothingRunsDoesNothing() async {
        controller.voiceFinal("стоп")
        await settle()
        XCTAssertTrue(backend.calls.isEmpty)
    }

    // MARK: 2. spoken yes / no

    /// Mutation: CommandModeController.voiceFinal, drop the confirm branch -> RED.
    func testSpokenYesAndNoResolveAConfirm() async {
        await startRun()
        await send(.confirming("Send?"))
        controller.voiceFinal("Да.")
        await settle()
        XCTAssertEqual(calls("confirm:"), ["confirm:true"])
        await send(.confirming("Delete?"))
        controller.voiceFinal("не надо")
        await settle()
        XCTAssertEqual(calls("confirm:"), ["confirm:true", "confirm:false"])
        XCTAssertTrue(calls("stop:").isEmpty, "inside a confirm «стоп» is the answer no, not a stop")
    }

    func testInsideAConfirmStopMeansNo() async {
        await startRun()
        await send(.confirming("Send?"))
        controller.voiceFinal("стоп")
        await settle()
        XCTAssertEqual(calls("confirm:"), ["confirm:false"])
        XCTAssertTrue(calls("stop:").isEmpty)
    }

    /// Mutation: CommandModeController.voiceFinal, treat `other` as yes -> RED.
    func testAnythingElseStaysPendingWithAHint() async {
        await startRun()
        await send(.confirming("Send?"))
        controller.voiceFinal("может быть")
        await settle()
        XCTAssertTrue(calls("confirm:").isEmpty)
        XCTAssertEqual(controller.content?.kind, .confirm)
        XCTAssertEqual(controller.content?.detail, "command.voice.confirm_hint")
    }

    func testOneConfirmReplacingAnotherDoesNotInheritTheHint() async {
        await startRun()
        await send(.confirming("Send?"))
        controller.voiceFinal("hmm")
        XCTAssertEqual(controller.content?.detail, "command.voice.confirm_hint")
        await send(.confirming("Delete?"))
        XCTAssertNotEqual(controller.content?.detail, "command.voice.confirm_hint")
    }

    func testTheHintGoesWhenTheConfirmDoes() async {
        await startRun()
        await send(.confirming("Send?"))
        controller.voiceFinal("hmm")
        await send(.running(0))
        XCTAssertNotEqual(controller.content?.detail, "command.voice.confirm_hint")
        await send(.confirming("Again?"))
        XCTAssertNotEqual(controller.content?.detail, "command.voice.confirm_hint", "a new confirm starts without the old hint")
    }

    /// Mutation: CommandModeController.voicePartial, let a partial reach the confirm branch -> RED.
    func testAPartialTranscriptNeverAnswersAConfirm() async {
        await startRun()
        await send(.confirming("Send?"))
        controller.voicePartial("да")
        controller.voicePartial("да.")
        await settle()
        XCTAssertTrue(calls("confirm:").isEmpty)
        XCTAssertTrue(calls("correct:").isEmpty)
        XCTAssertTrue(calls("stop:").isEmpty)
    }

    // MARK: 3. streaming corrections

    /// Mutation: CommandModeController.voicePartial, drop the dispatch to the driver -> RED.
    func testCompletedSentencesGoOutWhileTheUserIsStillTalking() async {
        await startRun()
        controller.voicePartial("Открой Safari")
        controller.voicePartial("Открой Safari. Найди пог")
        await settle()
        XCTAssertEqual(calls("correct:"), ["correct:add:Открой Safari."])
        controller.voicePartial("Открой Safari. Найди погоду.")
        await settle()
        XCTAssertEqual(calls("correct:"), ["correct:add:Открой Safari.", "correct:add:Найди погоду."], "each sentence once")
    }

    /// Mutation: CommandModeController.dispatch, send a correction as `add` -> RED.
    func testASpokenCorrectionReplacesWhatIsQueued() async {
        await startRun()
        controller.voicePartial("Открой Safari. Нет, точнее, открой Chrome.")
        await settle()
        XCTAssertEqual(calls("correct:"), ["correct:add:Открой Safari.", "correct:replace:открой Chrome."])
    }

    func testTheFinalFlushesTheTailAndTheNextUtteranceStartsFresh() async {
        await startRun()
        controller.voicePartial("Открой Safari")
        controller.voiceFinal("Открой Safari")
        await settle()
        XCTAssertEqual(calls("correct:"), ["correct:add:Открой Safari"])
        controller.voicePartial("Найди погоду.")
        await settle()
        XCTAssertEqual(calls("correct:"), ["correct:add:Открой Safari", "correct:add:Найди погоду."])
    }

    /// With no run going a partial is nothing, and the final is a task, as if typed; a lone stop word is not.
    /// Mutation: CommandModeController.voiceFinal, drop the no-run branch -> RED.
    func testAFinalWithNoRunStartsOneAndAPartialDoesNot() async {
        controller.voicePartial("Открой Safari.")
        await settle()
        XCTAssertTrue(backend.calls.isEmpty)
        controller.voiceFinal("Стоп.")
        await settle()
        XCTAssertTrue(backend.calls.isEmpty, "nothing to stop, and not a task")
        controller.voiceFinal("Открой Safari.")
        await settle()
        XCTAssertEqual(backend.calls, ["run:Открой Safari."])
    }

    // MARK: order

    /// The calls reach the session in the order they were made, even when the first one is slow.
    /// Mutation: CommandSessionDriver.correct, back to one unstructured Task per call -> RED.
    func testCallsReachTheSessionInOrderWhateverTheirSpeed() async {
        let slow = SlowFirstBackend()
        let slowController = CommandModeController(driver: CommandSessionDriver(backend: slow), registerKey: { [token] _ in token }, text: words)
        var seen = 0
        slowController.onChange = { seen += 1 }
        slowController.keyPressed()
        slowController.submit("x")
        let before = seen
        slow.emit.yield(.thinking)
        for _ in 0..<300 where seen == before { try? await Task.sleep(nanoseconds: 10_000_000) }
        slowController.voicePartial("Открой Safari. Нет, точнее, открой Chrome.")
        for _ in 0..<300 where slow.applied < 2 { try? await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertEqual(slow.queued, "открой Chrome.", "the replacing correction came last, so it wins")
        slowController.close()
        slow.finish()
    }

    /// A stop never waits behind a slow correction. Mutation: CommandSessionDriver.stopNow, route stop through `calls` -> RED.
    func testStopReachesTheSessionWhileACorrectionIsStuck() async {
        let slow = SlowFirstBackend()
        slow.correctDelay = 5_000_000_000
        let c = CommandModeController(driver: CommandSessionDriver(backend: slow), registerKey: { [token] _ in token }, text: words)
        var seen = 0
        c.onChange = { seen += 1 }
        c.keyPressed()
        c.submit("x")
        let before = seen
        slow.emit.yield(.thinking)
        for _ in 0..<300 where seen == before { try? await Task.sleep(nanoseconds: 10_000_000) }
        c.voicePartial("Открой Safari.")   // its correct() now blocks for 5 s
        try? await Task.sleep(nanoseconds: 50_000_000)
        c.stop()
        for _ in 0..<200 where slow.stops == 0 { try? await Task.sleep(nanoseconds: 10_000_000) }   // up to 2 s, far under the 5 s block
        XCTAssertEqual(slow.stops, 1, "stop reached the session while the correction was stuck")
        c.close()
        slow.finish()
    }
}

/// A backend whose first `correct` is slow, and that models the session's queued correction.
private final class SlowFirstBackend: CommandSessionBackend {
    let states: AsyncStream<SessionState>
    let emit: AsyncStream<SessionState>.Continuation
    private let lock = NSLock()
    private var release: CheckedContinuation<Void, Never>?
    private var calls = 0
    private var _queued: String?
    private var _applied = 0
    private var _stops = 0
    var correctDelay: UInt64 = 150_000_000
    var stops: Int { lock.lock(); defer { lock.unlock() }; return _stops }
    var queued: String? { lock.lock(); defer { lock.unlock() }; return _queued }
    var applied: Int { lock.lock(); defer { lock.unlock() }; return _applied }

    init() { (states, emit) = AsyncStream.makeStream(of: SessionState.self) }

    func run(request: String, generation: Int) async -> SessionState {
        await withCheckedContinuation { c in lock.lock(); release = c; lock.unlock() }
        return .done(nil)
    }
    func answer(_ text: String, generation: Int) async -> Bool { true }
    func answerConfirm(_ yes: Bool, generation: Int) async {}
    func resume(generation: Int) async {}
    func correct(_ text: String, generation: Int) async -> Bool { await correct(text, replacing: false, generation: generation) }
    func stop(_ reason: StopReason) async { lock.lock(); _stops += 1; lock.unlock(); finish() }
    func finish() { lock.lock(); let c = release; release = nil; lock.unlock(); c?.resume() }
    func correct(_ text: String, replacing: Bool, generation: Int) async -> Bool {
        lock.lock(); calls += 1; let first = calls == 1; lock.unlock()
        if first { try? await Task.sleep(nanoseconds: correctDelay) }
        lock.lock()
        _queued = replacing ? (text.isEmpty ? nil : text) : (_queued.map { $0 + "\n" } ?? "") + text
        _applied += 1
        lock.unlock()
        return true
    }
}
