import XCTest
@testable import DictationCore

private final class KeyToken {}

/// The command key held as a microphone: the hold borrows dictation's recorder and session, and its end goes to the
/// voice layer instead of the paste. The recognizer is a closure; the recorder and output are the dictation fakes.
@MainActor
final class CommandVoiceHoldTests: XCTestCase {
    private let token = KeyToken()
    private var rec: FakeRecorder!
    private var out: FakeOutput!
    private var dictation: DictationController!
    private var backend: FakeBackend!
    private var command: CommandModeController!
    private var transcript = "открой заметки"
    private var failure: Error?
    private var transcribed = 0

    override func setUp() async throws {
        rec = FakeRecorder()
        rec.samples = [Float](repeating: 0.1, count: 16000)
        out = FakeOutput()
        transcribed = 0
        failure = nil
        dictation = DictationController(recorder: rec, output: out, mode: .hold) { [unowned self] _ in
            transcribed += 1
            if let failure { throw failure }
            return transcript
        }
        backend = FakeBackend()
        command = CommandModeController(driver: CommandSessionDriver(backend: backend), registerKey: { [token] _ in token },
                                        voice: dictation, text: { $0.rawValue })
    }

    override func tearDown() async throws {
        command.close()
        backend.finish()
    }

    private func idle() async {
        for _ in 0..<400 where dictation.state != .idle { try? await Task.sleep(nanoseconds: 5_000_000) }
        XCTAssertEqual(dictation.state, .idle)
        try? await Task.sleep(nanoseconds: 60_000_000)
    }

    private func calls(_ prefix: String) -> [String] { backend.calls.filter { $0.hasPrefix(prefix) } }

    private func runGoing() async {
        command.keyPressed(); command.keyReleased(); await idle()   // a run from a first spoken command
        backend.emit.yield(.thinking)
        for _ in 0..<300 where command.content?.kind != .status { try? await Task.sleep(nanoseconds: 10_000_000) }
    }

    // MARK: hold -> final

    /// Mutation: CommandModeController.captured, drop the `.text` case -> RED.
    func testAHoldThatEndsInSpeechStartsARunAndPastesNothing() async {
        command.keyPressed()
        XCTAssertEqual(dictation.state, .recording, "the key down opens the microphone")
        XCTAssertFalse(command.entryOpen, "the field waits for the release")
        command.keyReleased()
        await idle()
        XCTAssertEqual(calls("run:"), ["run:открой заметки"])
        XCTAssertEqual(out.delivered, [], "a command is never pasted")
        XCTAssertTrue(dictation.history.isEmpty, "and never kept as a dictation")
        XCTAssertEqual(rec.stopped, 1, "the microphone is released")
    }

    /// Mutation: DictationController.finish, call the capture end before `state = .idle` -> RED (the run would start
    /// while the dictation still holds the daemon).
    func testTheCaptureEndsOnlyOnceTheDictationIsIdle() async {
        var seen: [DictationState] = []
        XCTAssertTrue(dictation.beginCapture { _ in seen.append(self.dictation.state) })
        dictation.endCapture()
        await idle()
        XCTAssertEqual(seen, [.idle])
    }

    /// Mutation: CommandModeController.voiceFinal, drop the isStop branch (or the hold's final) -> RED.
    func testAHeldStopWordStopsTheRun() async {
        await runGoing()
        transcript = "Стоп."
        command.keyPressed(); command.keyReleased()
        await idle()
        XCTAssertEqual(calls("stop:"), ["stop:userStopped"])
        XCTAssertEqual(calls("run:"), ["run:открой заметки"], "no second run")
    }

    // MARK: partials

    /// Mutation: CommandModeController.holdPartial, drop the `holding` guard -> RED on the late partial.
    func testPartialsFlowOnlyWhileTheKeyIsHeld() async {
        await runGoing()
        command.keyPressed()
        command.holdPartial("Нажми «Сохранить». Потом")
        try? await Task.sleep(nanoseconds: 60_000_000)
        XCTAssertEqual(calls("correct:add:"), ["correct:add:Нажми «Сохранить»."], "a finished sentence goes at once")
        command.keyReleased()
        command.holdPartial("Нажми «Сохранить». Потом закрой окно.")
        try? await Task.sleep(nanoseconds: 60_000_000)
        XCTAssertEqual(calls("correct:add:").count, 1, "a partial after the release is the final's job")
        await idle()
    }

    // MARK: tap

    /// Mutation: DictationController.finish, drop `completeCapture(.tap)` -> RED.
    func testATapOpensTheTypedField() async {
        rec.samples = [Float](repeating: 0, count: 1600)   // 0.1 s: under the min hold
        command.keyPressed(); command.keyReleased()
        await idle()
        XCTAssertTrue(command.entryOpen)
        XCTAssertEqual(transcribed, 0, "a tap sends nothing to the recognizer")
        XCTAssertEqual(calls("run:"), [])
        XCTAssertEqual(rec.stopped, 1)
    }

    func testAHoldWithNoSpeechOpensTheTypedFieldToo() async {
        transcript = ""
        command.keyPressed(); command.keyReleased()
        await idle()
        XCTAssertTrue(command.entryOpen)
        XCTAssertEqual(calls("run:"), [])
    }

    // MARK: arbitration

    /// Mutation: DictationController.beginCapture, drop the `state == .idle` guard -> RED.
    func testADictationInProgressKeepsTheMicrophoneAndTheKeyFallsBackToTheField() async {
        dictation.keyDown()
        XCTAssertEqual(dictation.state, .recording)
        command.keyPressed()
        XCTAssertEqual(rec.started, 1, "no second capture")
        XCTAssertTrue(command.entryOpen, "today's behaviour")
        command.keyReleased()
        XCTAssertEqual(dictation.state, .recording, "the release is not the dictation's")
        dictation.keyUp()
        await idle()
        XCTAssertEqual(out.delivered, ["открой заметки"], "the dictation still pastes")
    }

    func testAHoldDuringATranscribingDictationFallsBack() async {
        dictation.keyDown(); dictation.keyUp()
        XCTAssertEqual(dictation.state, .transcribing)
        command.keyPressed()
        XCTAssertEqual(rec.started, 1)
        XCTAssertTrue(command.entryOpen)
        await idle()
    }

    func testARefusedStartFallsBackToTheField() {
        dictation.startAllowed = { false }
        command.keyPressed()
        XCTAssertEqual(rec.started, 0)
        XCTAssertTrue(command.entryOpen)
    }

    // MARK: every path lets the microphone go

    /// Mutation: CommandModeController.close, drop `voice?.cancelCapture()` -> RED.
    func testClosingCommandModeMidHoldReleasesTheMicrophone() async {
        command.keyPressed()
        command.close()
        XCTAssertEqual(dictation.state, .idle)
        XCTAssertEqual(rec.stopped, 1)
        XCTAssertNil(rec.onSamples, "no chunk route left")
        await idle()
        XCTAssertEqual(calls("run:"), [])
    }

    func testEscapeMidHoldDropsItAndALaterReleaseIsHarmless() async {
        command.keyPressed()
        dictation.cancel()   // what Esc does
        XCTAssertEqual(rec.stopped, 1)
        command.keyReleased()
        await idle()
        XCTAssertEqual(calls("run:"), [])
        XCTAssertFalse(command.entryOpen)
        command.holdPartial("late. text.")   // the hold is over
        XCTAssertEqual(calls("correct:"), [])
        dictation.keyDown(); dictation.keyUp()
        await idle()
        XCTAssertEqual(out.delivered, ["открой заметки"], "the dropped hold left no capture behind to swallow a dictation")
    }

    func testAFailedTranscriptionStartsNothingAndLetsGo() async {
        failure = TranscriptionError.badResponse
        var errors = 0
        dictation.onError = { _ in errors += 1 }
        command.keyPressed(); command.keyReleased()
        await idle()
        XCTAssertEqual(errors, 1)
        XCTAssertEqual(calls("run:"), [])
        XCTAssertEqual(out.delivered, [])
        XCTAssertEqual(rec.stopped, 1)
        // the key works again afterwards
        failure = nil
        command.keyPressed(); command.keyReleased()
        await idle()
        XCTAssertEqual(calls("run:"), ["run:открой заметки"])
    }

    func testAPlainDictationAfterACaptureStillPastes() async {
        command.keyPressed(); command.keyReleased()
        await idle()
        transcript = "обычный текст"
        dictation.keyDown(); dictation.keyUp()
        await idle()
        XCTAssertEqual(out.delivered, ["обычный текст"], "a stale capture must not swallow the next dictation")
    }
}
