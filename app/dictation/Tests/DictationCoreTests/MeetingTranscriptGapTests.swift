import Foundation
import XCTest
@testable import DictationCore

/// The gap between "recording stopped" and "notes done" (2026-12-08: a 37 min call opened right after it ended showed
/// no text at all, though the daemon held 498 captions and, a minute later, the transcript).
final class MeetingTranscriptGapTests: XCTestCase {
    private func meeting(_ status: MeetingInfo.Status, transcript: String? = nil, id: String = "m1") -> MeetingInfo {
        MeetingInfo(id: id, status: status, transcriptMD: transcript)
    }

    private func feed(_ lines: Int) -> LiveFeed {
        var f = LiveFeed()
        let rows = (1...lines).map { #"{"seq":\#($0),"channel":"them","start":1,"end":2,"text":"line \#($0)"}"# }.joined(separator: ",")
        f.apply(LiveAnswer.decode(Data(#"{"segments":[\#(rows)],"next":\#(lines),"state":{"recording":false}}"#.utf8))!)
        return f
    }

    // MARK: F1 - journey 3: the transcript is shown the moment it exists

    /// Mutation: MeetingLive.swift MeetingBody.awaitsTranscript, `return !hasTranscript(info)` -> `return true` (the
    /// preview stays up over a transcript that is there) -> RED.
    func testASummarizingMeetingWithItsTranscriptShowsTheTabsNotThePreview() {
        let summarizing = meeting(.summarizing, transcript: "**You:** hello")
        XCTAssertEqual(MeetingBody.of(summarizing, hasCaptions: true), .tabs,
                       "the transcript exists: the tabs are back even while the notes are being written")
        for status in [MeetingInfo.Status.queued, .transcribing, .summarizing, .transcribed, .done, .failed] {
            XCTAssertEqual(MeetingBody.of(meeting(status, transcript: "text"), hasCaptions: true), .tabs, "\(status)")
        }
    }

    /// Mutation: MeetingLive.swift MeetingBody.hasTranscript, drop the trimming -> RED (a blank transcript counts).
    func testABlankTranscriptIsNoTranscript() {
        XCTAssertEqual(MeetingBody.of(meeting(.transcribing, transcript: " \n"), hasCaptions: true), .preview)
        XCTAssertFalse(MeetingBody.hasTranscript(meeting(.summarizing, transcript: nil)))
    }

    // MARK: F2 - journey 2: a meeting that just stopped keeps its captions as a preview

    /// Mutation: MeetingLive.swift MeetingBody.of, `awaitsTranscript(info) && hasCaptions ? .preview : .tabs` -> `.tabs`
    /// (only `.recording` has a live body) -> RED.
    func testAStoppedMeetingWithoutATranscriptShowsItsCaptionsAsAPreview() {
        XCTAssertEqual(MeetingBody.of(meeting(.recording), hasCaptions: false), .live)
        XCTAssertEqual(MeetingBody.of(meeting(.queued), hasCaptions: true), .preview)
        XCTAssertEqual(MeetingBody.of(meeting(.transcribing), hasCaptions: true), .preview)
        XCTAssertEqual(MeetingBody.of(meeting(.transcribing), hasCaptions: false), .tabs,
                       "no captions were kept: not a 'Listening' view for a call that is over")
    }

    /// Mutation: MeetingLive.swift LiveTargeting.target, `selected.status == .recording || MeetingBody.awaitsTranscript(selected)`
    /// -> `selected.status == .recording` -> RED (the stopped meeting's captions are never read).
    func testTheMeetingThatJustStoppedIsReadOnceMoreAndThenNeverAgain() {
        var t = LiveTargeting()
        let row = meeting(.transcribing)
        XCTAssertEqual(t.target(visible: true, selected: row, meetings: [row], recordingID: nil), "m1")
        t.reportedStopped("m1")
        XCTAssertNil(t.target(visible: true, selected: row, meetings: [row], recordingID: nil), "once, not on every pass")
        let done = meeting(.done)
        XCTAssertNil(LiveTargeting().target(visible: true, selected: done, meetings: [done], recordingID: nil))
        XCTAssertNil(LiveTargeting().target(visible: false, selected: row, meetings: [row], recordingID: nil))
    }

    /// The list read after the stop used to drop the captions (only `.recording` rows kept theirs), so the preview was
    /// gone before it could be shown.
    /// Mutation: MeetingLive.swift LiveFeeds.retained, `|| MeetingBody.awaitsTranscript($0)` removed -> RED.
    func testTheCaptionsOutliveTheStopUntilTheTranscriptArrives() {
        let feeds = ["m1": feed(3), "m2": feed(3), "m3": feed(3), "gone": feed(3)]
        let rows = [meeting(.transcribing, id: "m1"), meeting(.done, id: "m2"), meeting(.recording, id: "m3")]
        XCTAssertEqual(Set(LiveFeeds.retained(feeds, meetings: rows).keys), ["m1", "m3"],
                       "a finished meeting and an unknown one lose theirs")
    }

    /// The daemon pages `/live` (500 lines): a stopped meeting is read until a page brings nothing new, not until its
    /// first page.
    /// Mutation: MeetingLive.swift LivePolling.ends, `&& answer.next <= cursorBefore` removed -> RED (a long call keeps
    /// only its first page).
    func testThePollOfAStoppedMeetingEndsOnlyOnceItIsDrained() throws {
        let stopped = #"{"recording":false}"#
        let page = try XCTUnwrap(LiveAnswer.decode(Data(
            #"{"segments":[{"seq":1,"channel":"me","start":0,"end":1,"text":"a"}],"next":1,"state":\#(stopped)}"#.utf8)))
        XCTAssertFalse(LivePolling.ends(page, cursorBefore: 0), "a page with lines may be followed by more")
        let empty = try XCTUnwrap(LiveAnswer.decode(Data(#"{"segments":[],"next":1,"state":\#(stopped)}"#.utf8)))
        XCTAssertTrue(LivePolling.ends(empty, cursorBefore: 1))
        let running = try XCTUnwrap(LiveAnswer.decode(Data(#"{"segments":[],"next":1,"state":{"recording":true}}"#.utf8)))
        XCTAssertFalse(LivePolling.ends(running, cursorBefore: 1), "a recording goes on")
    }

    // MARK: audio - the recording is playable from the same view once it has stopped

    /// The audio is a file as soon as the status leaves `recording`; the daemon serves it from `queued` on.
    /// Mutation: MeetingPlayback.swift PlaybackGate.decide, add `if status == .queued || status == .transcribing || status == .summarizing { return .notReady }`
    /// (the gate waits for the notes) -> RED.
    func testAJustStoppedMeetingIsPlayable() {
        for status in [MeetingInfo.Status.queued, .transcribing, .summarizing, .transcribed, .done] {
            XCTAssertEqual(PlaybackGate.decide(audioDeleted: false, recordingRunning: false, status: status), .allowed, "\(status)")
        }
        XCTAssertEqual(PlaybackGate.decide(audioDeleted: false, recordingRunning: false, status: .recording), .notReady)
        XCTAssertEqual(PlaybackGate.decide(audioDeleted: true, recordingRunning: false, status: .transcribing), .audioRemoved)
    }

    /// A click on a caption of the preview plays the call from that line, like a click in the transcript.
    /// Mutation: MeetingLive.swift LiveCaption.asTurn, `time: MeetingBadgeModel.clock(start)` -> `time: ""` -> RED.
    func testAClickOnACaptionPlaysFromItsStart() {
        let caption = LiveCaption(seq: 7, channel: .them, start: 125.7, end: 130, text: "so we agreed")
        let turn = caption.asTurn(speaker: "Others")
        XCTAssertEqual(PlaybackPlan.start(turn: turn, gate: .allowed), .play(from: 125))
        XCTAssertEqual(PlaybackPlan.start(turn: turn, gate: .blockedByRecording), .refused(.recording))
    }

    /// The transcript replaces the preview in place: the view opens on it, not on the notes' progress line.
    /// Mutation: MeetingLive.swift MeetingBody.opensOnTranscript, `&& info.notesMD == nil` dropped -> RED (finished
    /// notes would be hidden behind the transcript tab); `hasTranscript(info)` -> `false` -> RED.
    func testTheTranscriptTabOpensWhenTheTranscriptIsThereAndTheNotesAreNot() {
        XCTAssertTrue(MeetingBody.opensOnTranscript(meeting(.summarizing, transcript: "text")))
        XCTAssertFalse(MeetingBody.opensOnTranscript(meeting(.transcribing)))
        var done = meeting(.done, transcript: "text")
        done.notesMD = "# Notes"
        XCTAssertFalse(MeetingBody.opensOnTranscript(done))
    }
}
