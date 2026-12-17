import XCTest
@testable import DictationCore

@MainActor
private final class FakeSpeaker: CommandSpeaking {
    private(set) var events: [String] = []
    func speak(_ text: String) { events.append("speak:\(text)") }
    func stop() { events.append("stop") }
    var spoken: [String] { events.filter { $0.hasPrefix("speak:") }.map { String($0.dropFirst(6)) } }
    var stops: Int { events.filter { $0 == "stop" }.count }
}

/// Which session states are read aloud, and what silences speech. The router and the driver are the production types;
/// only the speaker (audio) is a fake.
@MainActor
final class CommandSpeechRouterTests: XCTestCase {
    private var speaker: FakeSpeaker!
    private var on = true
    private var secure = false
    private var router: CommandSpeechRouter!

    override func setUp() {
        speaker = FakeSpeaker()
        on = true
        secure = false
        router = CommandSpeechRouter(speaker: speaker, enabled: { [unowned self] in on }, secure: { [unowned self] in secure })
    }

    /// Mutation: dropping `.said`, `.asking` or `.confirming` from the spoken cases of `CommandSpeechRouter.route` -> RED.
    func testSayAskAndConfirmAreSpoken() {
        router.route(.said("в Казани −10, облачно"))
        router.route(.asking("Which folder?"))
        router.route(.confirming("Send it?"))
        XCTAssertEqual(speaker.spoken, ["в Казани −10, облачно", "Which folder?", "Send it?"])
    }

    /// Mutation: adding `.running` or `.done` to the spoken cases -> RED.
    func testActionsAndDoneAreSilent() {
        for state in [SessionState.idle, .observing, .thinking, .running(0), .busy, .done("finished"), .done(nil)] {
            router.route(state)
        }
        XCTAssertEqual(speaker.events, [])
    }

    /// Mutation: removing the `enabled()` check -> RED.
    func testSettingOffSpeaksNothing() {
        on = false
        router.route(.said("hello"))
        router.route(.asking("why?"))
        XCTAssertEqual(speaker.spoken, [])
    }

    /// A line that is not spoken still ends the older one, so a stale answer never keeps playing under it.
    /// Mutation: dropping `speaker.stop()` from the guard -> RED.
    func testSkippedLineSilencesTheOlderOne() {
        router.route(.said("first"))
        on = false
        router.route(.said("second"))
        XCTAssertEqual(speaker.events, ["speak:first", "stop"])
    }

    /// Mutation: removing the `secure()` check -> RED.
    func testSecureContextIsNotSpoken() {
        secure = true
        router.route(.said("your code is 123456"))
        XCTAssertEqual(speaker.spoken, [])
        XCTAssertEqual(speaker.stops, 1)
    }

    func testEmptyLineChangesNothing() {
        router.route(.said("first"))
        router.route(.said("  \n"))
        XCTAssertEqual(speaker.events, ["speak:first"])
    }

    /// The person took the mouse or keyboard (`.paused`) or the run ended another way than done: speech ends.
    /// Mutation: dropping `.paused` / `.stopped` from the stop cases -> RED.
    func testPauseAndEveryEndExceptDoneSilenceSpeech() {
        let ends: [SessionState] = [.paused, .stopped(.userStopped), .stopped(.focusLost), .stopped(.pauseTimeout),
                                    .failed("timeout"), .modelUnavailable("x"), .disabled, .limit]
        for state in ends {
            let before = speaker.stops
            router.route(state)
            XCTAssertEqual(speaker.stops, before + 1, "\(state)")
        }
    }

    /// Mutation: adding `.done` to the stop cases (the last `say` would be cut off the moment the run ends) -> RED.
    func testDoneLetsTheLastLineFinish() {
        router.route(.said("done soon"))
        router.route(.done("summary"))
        XCTAssertEqual(speaker.events, ["speak:done soon"])
    }

    func testSecureGate() {
        XCTAssertFalse(CommandSpeechGate.isSecure(bundleID: "com.apple.TextEdit", windowTitle: "Notes", secureInput: false, focusRole: "AXTextArea"))
        XCTAssertTrue(CommandSpeechGate.isSecure(bundleID: "com.apple.TextEdit", windowTitle: nil, secureInput: true, focusRole: nil))
        XCTAssertTrue(CommandSpeechGate.isSecure(bundleID: nil, windowTitle: nil, secureInput: false, focusRole: "AXSecureTextField"))
        XCTAssertTrue(CommandSpeechGate.isSecure(bundleID: "com.apple.SecurityAgent", windowTitle: nil, secureInput: false, focusRole: nil))
        XCTAssertTrue(CommandSpeechGate.isSecure(bundleID: "org.mozilla.firefox", windowTitle: "Private Browsing", secureInput: false, focusRole: nil))
    }

    /// Mutation: dropping the `VoicePreviewGate` term from `CommandSpeechGate.mayPlay` -> RED.
    func testNoSpeechWhileAMeetingIsRecordedOrAnUpdateInstalls() {
        XCTAssertTrue(CommandSpeechGate.mayPlay(recordingRunning: false, updating: false))
        XCTAssertFalse(CommandSpeechGate.mayPlay(recordingRunning: true, updating: false))
        XCTAssertFalse(CommandSpeechGate.mayPlay(recordingRunning: false, updating: true))
    }

    func testSettingDefaultsOnAndRoundTrips() {
        let d = UserDefaults(suiteName: "CommandSpeechTests-\(UUID().uuidString)")!
        XCTAssertTrue(CommandModeSettings.speakAnswers(d))
        CommandModeSettings.setSpeakAnswers(false, d)
        XCTAssertFalse(CommandModeSettings.speakAnswers(d))
        XCTAssertFalse(CommandSettingsValues.load(defaults: d, daemon: nil).speakAnswers)
    }
}

/// The driver is what feeds the router: a state of the run reaches the speaker, and the person's own actions end speech.
@MainActor
final class CommandSpeechDriverTests: XCTestCase {
    private var speaker: FakeSpeaker!
    private var backend: FakeBackend!
    private var driver: CommandSessionDriver!

    override func setUp() {
        speaker = FakeSpeaker()
        backend = FakeBackend()
        let router = CommandSpeechRouter(speaker: speaker, enabled: { true }, secure: { false })
        driver = CommandSessionDriver(backend: backend, speech: router)
    }

    override func tearDown() {
        driver.close()
        backend.finish()
    }

    private func settle(_ what: String, _ condition: @escaping () -> Bool) async {
        for _ in 0..<300 where !condition() { try? await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(condition(), what)
    }

    /// Mutation: removing `speech?.route(new)` from `CommandSessionDriver.received` -> RED.
    func testRunStatesReachTheSpeaker() async {
        backend.emit.yield(.said("answer"))
        await settle("say spoken") { self.speaker.spoken == ["answer"] }
        backend.emit.yield(.confirming("sure?"))
        await settle("confirm spoken") { self.speaker.spoken == ["answer", "sure?"] }
        backend.emit.yield(.paused)
        await settle("pause stops") { self.speaker.stops == 1 }
    }

    /// A newer line is handed over in order; the speaker replaces the older one (see `CommandSpeakerTests`).
    func testNewerLineFollowsTheOlderOne() async {
        backend.emit.yield(.said("one"))
        backend.emit.yield(.said("two"))
        await settle("both") { self.speaker.spoken == ["one", "two"] }
    }

    /// Mutation: removing `speech?.interrupt()` from `stopNow` -> RED.
    func testStopEndsSpeechAtOnce() {
        driver.stop()
        XCTAssertEqual(speaker.events, ["stop"])
    }

    /// Mutation: removing `speech?.interrupt()` from `answer(_:)` -> RED.
    func testAnswerEndsTheQuestionSpeech() {
        driver.answer(.confirm(true))
        XCTAssertEqual(speaker.events, ["stop"])
    }

    /// Mutation: removing `speech?.interrupt()` from `submit(_:)` -> RED.
    func testTypedLineEndsSpeech() {
        driver.submit("another task")
        XCTAssertEqual(speaker.stops, 1)
    }

    /// The command key goes down (a spoken command begins).
    /// Mutation: removing `driver.userActed()` from `CommandModeController.keyPressed` -> RED.
    func testCommandKeyPressEndsSpeech() {
        final class Token {}
        let token = Token()
        let controller = CommandModeController(driver: driver, registerKey: { _ in token }, text: { $0.rawValue })
        controller.keyPressed()
        XCTAssertEqual(speaker.stops, 1)
        controller.close()
    }

    /// Mutation: removing `speech?.interrupt()` from `close()` -> RED (the flag went off mid-sentence).
    func testClosingEndsSpeech() {
        driver.close()
        XCTAssertEqual(speaker.stops, 1)
    }

    func testNoSpeechKeepsTheRunSilent() async {
        // A driver built without a router (a run with no speaker) takes every state without speaking.
        let other = FakeBackend()
        let silent = CommandSessionDriver(backend: other)
        other.emit.yield(.said("quiet"))
        other.emit.yield(.confirming("sure?"))
        try? await Task.sleep(nanoseconds: 50_000_000)
        XCTAssertEqual(silent.say, "quiet")
        silent.stop()
        silent.close()
        other.finish()
        XCTAssertEqual(speaker.events, [])
    }
}

private final class FakePlayer: CommandClipPlayer {
    private(set) var serial = 0
    private(set) var plays: [Data] = []
    private(set) var stops = 0
    var sounding = false
    var failing = false
    struct Boom: Error {}
    var isActivelyPlaying: Bool { sounding }
    func play(wav: Data) throws {
        if failing { throw Boom() }
        serial += 1
        plays.append(wav)
        sounding = true
    }
    func stop() { stops += 1; sounding = false }
    /// Another feature's clip starts.
    func foreign() { serial += 1; sounding = true }
}

/// One request at a time, a newer line replaces an older one, nothing is kept. The daemon is `SpeechClient`'s injected
/// transport: each request waits until the test lets it answer.
@MainActor
final class CommandSpeakerTests: XCTestCase {
    private final class Daemon: @unchecked Sendable {
        private let lock = NSLock()
        private(set) var texts: [String] = []
        private(set) var voices: [String?] = []
        private var gates: [CheckedContinuation<Void, Never>] = []
        func send(_ request: URLRequest) async throws -> (Data, URLResponse) {
            let body = try JSONSerialization.jsonObject(with: request.httpBody ?? Data()) as? [String: Any]
            let index: Int = {
                lock.lock(); defer { lock.unlock() }
                texts.append(body?["input"] as? String ?? "")
                voices.append(body?["voice"] as? String)
                return texts.count - 1
            }()
            await withCheckedContinuation { c in lock.lock(); gates.append(c); lock.unlock() }
            let url = request.url!
            return (Data("wav-\(index)".utf8), HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil)!)
        }
        var received: Int { lock.lock(); defer { lock.unlock() }; return texts.count }
        /// Lets the n-th request answer.
        func answer(_ n: Int) {
            lock.lock(); let gate = n < gates.count ? gates[n] : nil; lock.unlock()
            gate?.resume()
        }
    }

    private var daemon: Daemon!
    private var player: FakePlayer!
    private var speaker: CommandSpeaker!
    private var allowed = true
    private var before = 0

    override func setUp() {
        daemon = Daemon()
        player = FakePlayer()
        allowed = true
        before = 0
        let client = SpeechClient(send: { [daemon] in try await daemon!.send($0) })
        speaker = CommandSpeaker(client: client, player: player, voice: { $0.hasPrefix("в") ? "ru-voice" : nil },
                                 allowed: { [unowned self] in allowed }, beforePlay: { [unowned self] in before += 1 })
    }

    override func tearDown() {
        speaker.stop()
    }

    private func settle(_ what: String, _ condition: @escaping () -> Bool) async {
        for _ in 0..<300 where !condition() { try? await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(condition(), what)
    }

    /// Mutation: removing `client.speak` or `player.play` from `speak` -> RED.
    func testSpeaksTheTextWithTheChosenVoiceAndPlaysIt() async {
        speaker.speak("в Казани −10")
        await settle("request") { self.daemon.received == 1 }
        XCTAssertEqual(daemon.texts, ["в Казани −10"])
        XCTAssertEqual(daemon.voices, ["ru-voice"])
        daemon.answer(0)
        await settle("played") { self.player.plays.count == 1 }
        XCTAssertEqual(player.plays, [Data("wav-0".utf8)])
        XCTAssertEqual(before, 1)
        XCTAssertTrue(speaker.isBusy)
    }

    /// Mutation: dropping the `generation` check after the request -> RED (the old answer would play over the new line).
    func testNewerLineReplacesOlderOneStillInFlight() async {
        speaker.speak("first")
        await settle("first sent") { self.daemon.received == 1 }
        speaker.speak("second")
        await settle("second sent") { self.daemon.received == 2 }
        daemon.answer(1)
        await settle("second played") { self.player.plays.count == 1 }
        daemon.answer(0) // the older answer lands late
        try? await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertEqual(player.plays, [Data("wav-1".utf8)])
    }

    /// The clip of the older line is stopped the moment a new one is asked for.
    /// Mutation: dropping `stop()` from the start of `speak` -> RED.
    func testNewLineStopsTheOlderClip() async {
        speaker.speak("first")
        await settle("sent") { self.daemon.received == 1 }
        daemon.answer(0)
        await settle("playing") { self.player.plays.count == 1 }
        speaker.speak("second")
        XCTAssertEqual(player.stops, 1)
    }

    /// Mutation: removing the `player.stop()` from `stop()` -> RED.
    func testStopSilencesTheClip() async {
        speaker.speak("hello")
        await settle("sent") { self.daemon.received == 1 }
        daemon.answer(0)
        await settle("playing") { self.player.plays.count == 1 }
        speaker.stop()
        XCTAssertEqual(player.stops, 1)
        XCTAssertFalse(speaker.isBusy)
    }

    /// A stop while the request is in flight: the answer lands late and nothing plays.
    /// Mutation: removing `generation += 1` from `stop()` -> RED.
    func testStopBeforeTheAnswerPlaysNothing() async {
        speaker.speak("hello")
        await settle("sent") { self.daemon.received == 1 }
        speaker.stop()
        daemon.answer(0)
        try? await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertEqual(player.plays.count, 0)
        XCTAssertFalse(speaker.isBusy)
    }

    /// Another feature's clip is not ours to stop.
    /// Mutation: dropping the serial check in `stop()` -> RED.
    func testStopLeavesAnotherFeaturesClipAlone() async {
        speaker.speak("hello")
        await settle("sent") { self.daemon.received == 1 }
        daemon.answer(0)
        await settle("playing") { self.player.plays.count == 1 }
        player.foreign()
        speaker.stop()
        XCTAssertEqual(player.stops, 0)
        XCTAssertTrue(player.sounding)
    }

    /// Mutation: removing the `allowed()` guard -> RED (an update is installing: the daemon gets no new work).
    func testRefusedWhileTheDaemonMustNotGetWork() async {
        allowed = false
        speaker.speak("hello")
        try? await Task.sleep(nanoseconds: 50_000_000)
        XCTAssertEqual(daemon.received, 0)
        XCTAssertFalse(speaker.isBusy)
    }

    /// A recording that starts while the audio is made keeps the clip from sounding.
    /// Mutation: removing the second `allowed()` guard in `speak` -> RED.
    func testRecordingStartedMeanwhileDropsTheClip() async {
        speaker.speak("hello")
        await settle("sent") { self.daemon.received == 1 }
        allowed = false
        daemon.answer(0)
        try? await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertEqual(player.plays.count, 0)
        XCTAssertFalse(speaker.isBusy)
    }

    func testPlaybackFailureLeavesNothingRunning() async {
        player.failing = true
        speaker.speak("hello")
        await settle("sent") { self.daemon.received == 1 }
        daemon.answer(0)
        await settle("idle") { !self.speaker.isBusy }
        XCTAssertEqual(player.plays.count, 0)
    }
}
