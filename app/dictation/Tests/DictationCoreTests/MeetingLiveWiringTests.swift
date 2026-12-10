import Foundation
import XCTest
@testable import DictationCore

/// The shim compiles DictationCore only, so the window's glue for live captions is read as text, WITHOUT its comments,
/// and pinned to the expressions that matter: what the decisions DO is tested in MeetingLiveTests; these prove the
/// window calls them from the place that counts, so the view cannot sit on "Listening…" while nothing polls.
final class MeetingLiveWiringTests: XCTestCase {
    private func source(_ relative: String) throws -> String {
        let root = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return MeetingWiringTests.stripComments(try String(contentsOf: root.appendingPathComponent("Sources/\(relative)"), encoding: .utf8))
    }

    private func body(_ text: String, of signature: String) throws -> String {
        let start = try XCTUnwrap(text.range(of: signature), "\(signature) not found")
        let rest = text[start.lowerBound...]
        var end = rest.endIndex
        if let next = rest.dropFirst(signature.count).range(of: "\n    private func |\n    func |\n    // MARK", options: .regularExpression) {
            end = next.lowerBound
        }
        return String(rest[..<end])
    }

    /// A refresh pass and a route change reach the shared source, which asks `LiveTargeting` before it polls.
    /// Mutation: MainWindowSource.schedulePolling, delete `syncLive()` -> RED; syncLive, drop the `.meetings` guard or
    /// the `setWindow` call -> RED; LiveCaptionsSource.windowTarget, drop `targeting.target(` -> RED (a finished meeting is
    /// polled, or none is).
    func testThePollIsStartedFromTheWindowsPollingAndAsksLivePolling() throws {
        let text = try source("OxSayDictation/MainWindowSource.swift")
        let schedule = try body(text, of: "private func schedulePolling() {")
        XCTAssertTrue(schedule.contains("syncLive()"))
        let sync = try body(text, of: "private func syncLive() {")
        XCTAssertTrue(sync.contains("guard model.section == .meetings else {"))
        XCTAssertTrue(sync.contains("host.liveCaptions.setWindow(.init(visible: visible, selected: selected, meetings: model.data.meetings,"))
        XCTAssertTrue(sync.contains("recordingID: host.meetings()?.recordingID"))
        XCTAssertTrue(sync.contains("stopLive()"))
        let hub = try source("DictationCore/LiveCaptionsSource.swift")
        XCTAssertTrue(hub.contains("targeting.target(visible: $0.visible, selected: $0.selected, meetings: $0.meetings, recordingID: $0.recordingID)"))
        let stop = try body(text, of: "private func stopClocks() {")
        XCTAssertTrue(stop.contains("stopLive()"), "a hidden or closed window polls nothing")
    }

    /// One poll asks from the cursor the feed holds, applies the answer to the feed and stores it where the view reads.
    /// Mutation: LiveCaptionsSource.poll, `let cursor = feeds[id]?.cursor ?? 0` -> `0` -> RED (every poll repeats the whole call;
    /// CueCardCaptionsTests runs it for real); the app reads through the one `StudioClient.liveCaptions`; the window shows
    /// what the source holds through `LiveWindowBinding` (its behaviour is driven in CueCardCaptionsTests, not pinned here).
    func testAPollAsksFromTheCursorAndStoresTheFeed() throws {
        let hub = try source("DictationCore/LiveCaptionsSource.swift")
        let read = try body(hub, of: "private func poll(_ id: String) async -> Bool {")
        XCTAssertTrue(read.contains("let cursor = feeds[id]?.cursor ?? 0"))
        XCTAssertTrue(read.contains("try await read(id, cursor, asked)"))
        XCTAssertTrue(read.contains("feed.apply(answer)"))
        XCTAssertTrue(read.contains("store(feed, for: id)"))
        XCTAssertTrue(read.contains("if LivePolling.ends(answer, cursorBefore: cursorBefore) {"), "the loop ends once a stopped recording is drained")
        XCTAssertTrue(read.contains("feed.pollFailed()"), "a failed poll is counted, not swallowed")
        XCTAssertTrue(hub.contains("LivePolling.delay(failures:"), "the poll slows down after repeated failures")
        let app = try source("OxSayDictation/AppDelegate.swift")
        XCTAssertTrue(app.contains("try await self.studioClient.liveCaptions(id: id, after: after, hintsAfter: hintsAfter)"), "the source reads the daemon's /live")
        let window = try source("OxSayDictation/MainWindowSource.swift")
        XCTAssertTrue(window.contains("LiveWindowBinding(source: host.liveCaptions,"), "the window listens through the one binding")
        XCTAssertTrue(window.contains("ended: { [weak self] in self?.refresh() }"), "a recording that ended moves its row on")
        XCTAssertFalse(window.contains("model.data.live["), "the window never writes a feed itself: it is a copy of the source's")
    }

    /// The window and the card are two readers of ONE source: both are handed the same instance.
    /// Mutation: AppDelegate, give the card its own `LiveCaptionsSource(` -> RED (two polls per meeting).
    func testTheWindowAndTheCardShareOneSource() throws {
        let app = try source("OxSayDictation/AppDelegate.swift")
        XCTAssertEqual(app.components(separatedBy: "LiveCaptionsSource(").count - 1, 1, "one source in the app")
        XCTAssertTrue(app.contains("CueCard(captions: liveCaptions,"))
        XCTAssertTrue(app.contains("liveCaptions: liveCaptions,"))
        XCTAssertTrue(app.contains("self.cueCard.recordingChanged()"), "the card learns when a recording starts and ends")
    }

    /// A recording meeting shows the captions in place of the tabs, fed from the window's own data.
    /// Mutation: MeetingDetailView.body, delete the `case .live:` branch -> RED (the tabs show for a recording);
    /// `model.data.live[info.id]` -> `LiveFeed()` -> RED (the view is never fed).
    func testARecordingMeetingShowsTheLiveView() throws {
        let view = try source("MainWindowUI/MeetingDetailView.swift")
        XCTAssertTrue(view.contains("private var live: LiveFeed { model.data.live[info.id] ?? LiveFeed() }"))
        let main = try body(view, of: "var body: some View {")
        XCTAssertTrue(main.contains("switch bodyKind {"))
        XCTAssertTrue(main.contains("case .live, .preview:"), "one view for the recording and the preview: the scroll position survives the stop")
        XCTAssertTrue(main.contains("LiveCaptionsView(feed: live, ownerName: info.ownerLabel ?? \"\", ended: bodyKind == .preview,"))
        XCTAssertTrue(main.contains("model.actions.playTurn(info.id, $0)"))
        let captions = try source("MainWindowUI/LiveCaptionsView.swift")
        XCTAssertTrue(captions.contains("LiveNotice.key(for: feed)"))
    }

    /// A list read keeps the captions of a meeting that is still waiting for its transcript.
    /// Mutation: LiveCaptionsSource.windowFeeds, `LiveFeeds.retained(feeds, meetings: ...)` -> the filter that keeps
    /// only `.recording` rows -> RED (the preview is gone before it can be shown).
    func testTheListReadKeepsTheCaptionsOfAMeetingWaitingForItsTranscript() throws {
        let text = try source("OxSayDictation/MainWindowSource.swift")
        XCTAssertTrue(text.contains("host.liveCaptions.setWindowView(.init("), "the source is told what the window shows")
        XCTAssertTrue(text.contains("meetings: model.data.meetings, selected: model.selectedMeeting,"))
        XCTAssertTrue(text.contains("                    publishWindowView()"), "a list read publishes the window's view")
        XCTAssertTrue(try source("DictationCore/LiveCaptionsSource.swift").contains("LiveFeeds.retained(feeds, meetings: v.meetings,"))
    }
}
