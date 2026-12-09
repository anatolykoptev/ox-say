import AppKit
import XCTest
@testable import DictationCore

/// The live transcript inside the cue card: ONE shared source reads the captions for the window and the card, the card
/// follows the app's own recording with the main window closed, long calls page through `/live` without a repeat or a
/// gap, and the stored mode decides what the card draws. Each test names the mutation that must make it RED. Nothing is
/// put on a screen: the card is handed a recorder instead of `orderFrontRegardless`, and the daemon is a fake.
@MainActor
final class CueCardCaptionsTests: XCTestCase {
    // MARK: fakes

    /// A daemon that serves `/live` in pages of 500 and counts the requests it gets.
    @MainActor private final class Daemon {
        var captions: [LiveCaption] = []
        var recording = true
        var failing = false
        private(set) var requests: [(id: String, after: Int)] = []

        func read(_ id: String, _ after: Int) async throws -> LiveAnswer {
            requests.append((id, after))
            if failing { throw StudioError.daemonUnreachable }
            let page = Array(captions.filter { $0.seq > after }.prefix(500))
            return LiveAnswer(captions: page, next: page.last?.seq ?? after, state: LiveCaptionState(recording: recording))
        }

        func add(_ range: ClosedRange<Int>, channel: LiveChannel = .them) {
            captions += range.map { LiveCaption(seq: $0, channel: channel, start: Double($0), end: Double($0) + 1, text: "line \($0)") }
        }
    }

    /// The poll's sleep, parked until the test releases it: one round of polls per `release()`.
    private final class Ticker {
        private var waiters: [CheckedContinuation<Void, Never>] = []
        var waiting: Int { waiters.count }
        func sleep(_ seconds: TimeInterval) async { await withCheckedContinuation { waiters.append($0) } }
        func release() {
            let all = waiters
            waiters = []
            all.forEach { $0.resume() }
        }
    }

    private func until(_ what: String, timeout: TimeInterval = 5, _ condition: () -> Bool) async {
        let end = Date().addingTimeInterval(timeout)
        while !condition() {
            if Date() > end { return XCTFail("timed out waiting for \(what)") }
            try? await Task.sleep(nanoseconds: 2_000_000)
        }
    }

    /// Lets every task that can run, run: a second poll that should not exist would have started by now.
    private func settle() async { for _ in 0..<30 { await Task.yield() } }

    /// A poll's sleep that is short but real, so the loop never spins.
    private let fastPause: (TimeInterval) async -> Void = { _ in try? await Task.sleep(nanoseconds: 1_000_000) }

    private func source(_ daemon: Daemon, pause: @escaping (TimeInterval) async -> Void) -> LiveCaptionsSource {
        LiveCaptionsSource(read: { try await daemon.read($0, $1) }, pause: pause)
    }

    private func suite() -> UserDefaults { UserDefaults(suiteName: "cuecard-captions-\(UUID().uuidString)")! }

    @MainActor private final class Harness {
        let defaults: UserDefaults
        var recordingID: String?
        var presented = 0
        private(set) var card: CueCard!

        init(_ defaults: UserDefaults, source: LiveCaptionsSource, recordingID: String?) {
            self.defaults = defaults
            self.recordingID = recordingID
            card = CueCard(defaults: defaults, present: { [unowned self] _ in self.presented += 1 }, dismiss: { _ in },
                           displayKey: { _ in "test-display" }, captions: source, recordingID: { [unowned self] in self.recordingID })
        }

        var bodyText: String { card.panel?.card.text.string ?? "" }
    }

    // MARK: F1 - the card reads with the window closed

    /// F1 — the shared source reads the app's recording for the card while the window is NOT visible.
    /// Mutation: LiveCaptionsSource.cardTarget (LiveCaptionsSource.swift), add `window?.visible == true` to its guard
    /// (the window's own condition) -> RED "the card's meeting is read although the window is closed".
    func testTheCardsMeetingIsReadWithTheWindowClosed() async {
        let daemon = Daemon()
        daemon.add(1...2)
        let hub = source(daemon, pause: fastPause)
        defer { hub.setCard(nil) }
        hub.setWindow(nil)
        hub.setCard(.init(meeting: "m1", polling: true, recording: true))
        await until("the first poll") { !daemon.requests.isEmpty }
        XCTAssertEqual(daemon.requests.first?.id, "m1", "the card's meeting is read although the window is closed")
        await until("the captions") { hub.feeds["m1"]?.captions.count == 2 }
        XCTAssertEqual(hub.feeds["m1"]?.captions.map(\.text), ["line 1", "line 2"])
    }

    /// The window's own rule is unchanged: a hidden window, or no meeting being recorded, reads nothing.
    func testAHiddenWindowStillReadsNothing() {
        let daemon = Daemon()
        let hub = source(daemon, pause: fastPause)
        let recording = MeetingInfo(id: "m1", status: .recording)
        hub.setWindow(.init(visible: false, selected: recording, meetings: [recording], recordingID: "m1"))
        XCTAssertTrue(hub.polling.isEmpty, "a hidden window wants nothing")
        hub.setWindow(.init(visible: true, selected: MeetingInfo(id: "m2", status: .done), meetings: [], recordingID: nil))
        XCTAssertTrue(hub.polling.isEmpty, "a finished meeting is not read")
        hub.setWindow(.init(visible: true, selected: recording, meetings: [recording], recordingID: "m1"))
        XCTAssertEqual(hub.polling, ["m1"])
        hub.setWindow(nil)
        XCTAssertTrue(hub.polling.isEmpty, "a window that left the Meetings page stops its poll")
    }

    // MARK: F2 - one poll per meeting

    /// F2 — the window and the card both show the recording: one request per round, one task.
    /// Mutation: LiveCaptionsSource.reconcile, start the card's meeting under its own task key (a second, independent
    /// poll) -> RED "one poll per meeting".
    func testTheWindowAndTheCardTogetherPollOncePerMeeting() async {
        let daemon = Daemon()
        daemon.add(1...1)
        let ticker = Ticker()
        let hub = source(daemon) { await ticker.sleep($0) }
        defer { hub.setWindow(nil); hub.setCard(nil); ticker.release() }
        let recording = MeetingInfo(id: "m1", status: .recording)
        hub.setWindow(.init(visible: true, selected: recording, meetings: [recording], recordingID: "m1"))
        hub.setCard(.init(meeting: "m1", polling: true, recording: true))
        await until("the first round") { !daemon.requests.isEmpty }
        await settle()
        XCTAssertEqual(daemon.requests.count, 1, "one poll per meeting: the window and the card share it")
        XCTAssertEqual(hub.polling, ["m1"], "one poll per meeting: one task")
        for round in 2...3 {
            ticker.release()
            await until("round \(round)") { daemon.requests.count >= round }
            await settle()
            XCTAssertEqual(daemon.requests.count, round, "one poll per meeting in round \(round)")
        }
    }

    /// A card that shows its notes asks for nothing; opening the transcript starts the poll; closing the card stops it
    /// and lets the feed go.
    /// Mutation: CueCard.syncFollow, `polling: CueCardStore.mode(defaults) == .transcript` -> `polling: true` -> RED.
    func testNotesModePollsNothingAndAClosedCardLetsGo() async {
        let daemon = Daemon()
        daemon.add(1...1)
        let hub = source(daemon, pause: fastPause)
        let h = Harness(suite(), source: hub, recordingID: "m1")
        h.card.show()
        await settle()
        XCTAssertTrue(hub.polling.isEmpty, "the notes need no captions")
        XCTAssertTrue(daemon.requests.isEmpty)
        h.card.setMode(.transcript)
        await until("the poll") { hub.feeds["m1"]?.captions.count == 1 }
        h.card.hide()
        XCTAssertTrue(hub.polling.isEmpty, "a closed card reads nothing")
        XCTAssertNil(hub.feeds["m1"], "and its captions are let go")
    }

    // MARK: F3 - order and no repeats across a page

    /// F3 — a call of 1200 lines comes in three pages of at most 500; the card's model holds them in order, once each.
    /// Mutation: LiveCaptionsSource.poll, `let cursor = feeds[id]?.cursor ?? 0` -> `let cursor = 0` (no cursor advance
    /// after a full page) -> RED "every line once, in order".
    func testCaptionsReachTheCardInOrderAcrossPageBoundaries() async {
        let daemon = Daemon()
        daemon.add(1...1200)
        let hub = source(daemon, pause: fastPause)
        let defaults = suite()
        CueCardStore.setMode(.transcript, defaults)
        let h = Harness(defaults, source: hub, recordingID: "m1")
        h.card.show()
        defer { h.card.hide() }
        await until("all 1200 lines") { h.card.transcript().captions.count >= 1200 }
        await settle()
        XCTAssertEqual(h.card.transcript().captions.map(\.seq), Array(1...1200), "every line once, in order")
        XCTAssertEqual(daemon.requests.prefix(3).map(\.after), [0, 500, 1000], "each page asks from the last line held")
        XCTAssertEqual(h.bodyText.components(separatedBy: "line 500").count - 1, 1, "the boundary line is on the card once")
    }

    // MARK: F4 - the mode

    /// F4 — the mode round-trips through defaults, and a card in Transcript mode draws the transcript, not the notes.
    /// Mutation: CueCardStore.mode (CueCardTranscript.swift), return `.notes` whatever is stored -> RED.
    func testTheStoredModeDecidesWhatTheCardDraws() async {
        let defaults = suite()
        XCTAssertEqual(CueCardStore.mode(defaults), .notes, "a card never set up shows its notes, as before")
        CueCardStore.setMode(.transcript, defaults)
        XCTAssertEqual(CueCardStore.mode(defaults), .transcript, "the mode round-trips through defaults")
        defaults.set("garbage", forKey: CueCardStore.modeKey)
        XCTAssertEqual(CueCardStore.mode(defaults), .notes, "an unknown value is the notes")

        let daemon = Daemon()
        daemon.add(1...1, channel: .me)
        daemon.add(2...2, channel: .them)
        let hub = source(daemon, pause: fastPause)
        CueCardStore.setText("my private notes", defaults)
        CueCardStore.setMode(.transcript, defaults)
        let h = Harness(defaults, source: hub, recordingID: "m1")
        h.card.show()
        defer { h.card.hide() }
        await until("the transcript on the card") { h.bodyText.contains("line 2") }
        XCTAssertTrue(h.bodyText.contains("line 1"))
        XCTAssertFalse(h.bodyText.contains("my private notes"), "the transcript replaces the notes in the one text view")
        XCTAssertTrue(h.bodyText.contains(L10nKey.meetingSpeakerYou.text), "the microphone's lines carry the owner's label")
        XCTAssertTrue(h.bodyText.contains(L10nKey.meetingLiveThem.text), "the other side's lines carry theirs")

        h.card.setMode(.notes)
        XCTAssertEqual(h.bodyText, "my private notes", "back to the notes")
    }

    /// The header's segmented control is the way in: the click chooses the mode and the card follows.
    /// Mutation: CueCard.makePanel, delete `card.onMode = ...` -> RED.
    func testTheHeaderControlChoosesTheMode() throws {
        let hub = source(Daemon(), pause: fastPause)
        let defaults = suite()
        let h = Harness(defaults, source: hub, recordingID: nil)
        h.card.show()
        let view = try XCTUnwrap(h.card.panel).card
        XCTAssertTrue(view.modeControl.acceptsFirstMouse(for: nil), "the control acts on the first click")
        XCTAssertEqual(view.modeControl.segmentCount, 2)
        XCTAssertFalse(view.modeControl.mouseDownCanMoveWindow, "a drag from the control must not move the card")
        view.modeControl.selectedSegment = 1
        let target = try XCTUnwrap(view.modeControl.target as? NSObject)
        target.perform(try XCTUnwrap(view.modeControl.action), with: view.modeControl)
        XCTAssertEqual(CueCardStore.mode(defaults), .transcript)
        XCTAssertEqual(view.title.stringValue, L10nKey.cueCardModeTranscript.text, "the title names the mode shown")
        XCTAssertFalse(view.quiet.isHidden, "nothing is recording: one quiet line")
    }

    // MARK: the states

    /// Nothing recording, captions off, waiting and lines: what the card says in each.
    /// Mutation: CueCardTranscript.make, move the `!followed` idle return above the `enabled == false` check -> RED
    /// (a card with captions off says "the transcript appears when a recording starts").
    func testTheTranscriptStates() {
        var feed = LiveFeed()
        feed.apply(LiveAnswer(captions: [], next: 0, state: LiveCaptionState(enabled: false)))
        XCTAssertEqual(CueCardTranscript.make(feed: feed, followed: true, recording: true, captionsCopy: true).kind, .off,
                       "the daemon says captions are off")
        XCTAssertEqual(CueCardTranscript.make(feed: nil, followed: false, recording: false, captionsCopy: false).kind, .off,
                       "the app's last copy says off and the daemon has not answered")
        XCTAssertEqual(CueCardTranscript.make(feed: nil, followed: false, recording: false, captionsCopy: nil).kind, .idle,
                       "nothing recording")
        XCTAssertEqual(CueCardTranscript.make(feed: LiveFeed(), followed: true, recording: true, captionsCopy: nil).kind, .waiting)
        var live = LiveFeed()
        live.apply(LiveAnswer(captions: [LiveCaption(seq: 1, channel: .me, start: 0, end: 1, text: "hi")], next: 1,
                              state: LiveCaptionState(enabled: false)))
        let kept = CueCardTranscript.make(feed: live, followed: true, recording: false, captionsCopy: false)
        XCTAssertEqual(kept.kind, .lines, "lines already held stay on the card")
        XCTAssertEqual(kept.footer, [.meetingLiveOff, .meetingLivePreparing], "the notice, then the preview footer of an ended call")
        XCTAssertEqual(CueCardTranscript.make(feed: live, followed: true, recording: true, captionsCopy: nil).footer.last, .meetingLivePreview)
    }

    /// A call that has just ended keeps its captions (with the preparing footer) until the card is closed or another
    /// recording starts; a card opened with nothing recording says so in one line.
    /// Mutation: CueCardFollow.observe, `meeting = recordingID` unconditionally (nil clears it) -> RED.
    func testTheEndedCallStaysUntilTheCardClosesOrANewRecordingStarts() async {
        let daemon = Daemon()
        daemon.add(1...2)
        let hub = source(daemon, pause: fastPause)
        let defaults = suite()
        CueCardStore.setMode(.transcript, defaults)
        let h = Harness(defaults, source: hub, recordingID: "m1")
        h.card.show()
        await until("the captions") { h.card.transcript().captions.count == 2 }

        h.recordingID = nil
        daemon.recording = false
        h.card.recordingChanged()
        await until("the drain to end") { hub.polling.isEmpty }
        XCTAssertEqual(h.card.transcript().kind, .lines, "the ended call's lines stay")
        XCTAssertEqual(h.card.transcript().footer, [.meetingLivePreparing], "with the preview footer")
        XCTAssertTrue(h.bodyText.contains("line 2"))

        h.recordingID = "m2"
        h.card.recordingChanged()
        XCTAssertEqual(h.card.transcript().kind, .waiting, "a new recording replaces the old call's lines")
        h.card.hide()

        h.recordingID = nil
        h.card.show()
        XCTAssertEqual(h.card.transcript().kind, .idle, "opened with nothing recording: one quiet line")
        h.card.hide()
    }

    // MARK: the shared source's rules

    /// The #786 stop rules hold in the shared source: a drained, stopped recording ends its poll once and is never read
    /// again, and the window is told so it can read the list.
    /// Mutation: LiveCaptionsSource.poll, drop `targeting.reportedStopped(id)` -> RED (the poll restarts).
    func testAStoppedRecordingIsDrainedAndNeverReadAgain() async {
        let daemon = Daemon()
        daemon.add(1...3)
        daemon.recording = false
        let hub = source(daemon, pause: fastPause)
        var events: [LiveCaptionsSource.Event] = []
        hub.addObserver { events.append($0) }
        hub.setCard(.init(meeting: "m1", polling: true, recording: false))
        await until("the end") { events.contains(.ended("m1")) }
        XCTAssertEqual(hub.feeds["m1"]?.captions.count, 3, "the tail is drained before the poll ends")
        let requests = daemon.requests.count
        hub.setCard(.init(meeting: "m1", polling: true, recording: false))
        await settle()
        XCTAssertEqual(daemon.requests.count, requests, "a stopped meeting is never targeted again")
    }

    /// A stopped call whose `/live` keeps failing is given up (its captions stay); a recording is never given up.
    /// Mutation: LiveCaptionsSource.poll, pass `recording: true` to `LivePolling.shouldGiveUp` -> RED.
    func testAStoppedCallThatKeepsFailingIsGivenUpAndARecordingIsNot() async {
        let stopped = Daemon()
        stopped.failing = true
        let hub = source(stopped, pause: fastPause)
        hub.setCard(.init(meeting: "m1", polling: true, recording: false))
        await until("the give-up") { hub.polling.isEmpty }
        XCTAssertEqual(stopped.requests.count, LivePolling.drainFailureBudget)

        let live = Daemon()
        live.failing = true
        let liveHub = source(live, pause: fastPause)
        liveHub.setCard(.init(meeting: "m2", polling: true, recording: true))
        await until("many failures") { live.requests.count > LivePolling.drainFailureBudget + 3 }
        XCTAssertEqual(liveHub.polling, ["m2"], "a recording is tried for as long as it runs")
        liveHub.setCard(nil)
    }

    /// The window drops a feed it no longer shows, but never the one the card follows or one being read.
    func testTheWindowsRetentionNeverDropsTheCardsFeed() async {
        let daemon = Daemon()
        daemon.add(1...1)
        let hub = source(daemon, pause: fastPause)
        hub.setCard(.init(meeting: "m1", polling: true, recording: true))
        await until("the feed") { hub.feeds["m1"] != nil }
        hub.windowRetains([])
        XCTAssertNotNil(hub.feeds["m1"], "the card still follows it")
        hub.setCard(nil)
        XCTAssertNil(hub.feeds["m1"])
    }
}
