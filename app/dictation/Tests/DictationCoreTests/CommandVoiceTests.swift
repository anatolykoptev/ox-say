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
        XCTAssertEqual(calls("stop:"), ["stop:userTookControl"])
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

    func testNothingIsSentWhileNothingRuns() async {
        controller.voicePartial("Открой Safari.")
        controller.voiceFinal("Открой Safari.")
        await settle()
        XCTAssertTrue(backend.calls.isEmpty)
    }
}
