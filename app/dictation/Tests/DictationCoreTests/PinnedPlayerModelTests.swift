import Foundation
import XCTest
@testable import DictationCore

final class PinnedPlayerModelTests: XCTestCase {
    private let id = "m1"
    private let gates: [PlaybackGate] = [.allowed, .audioRemoved, .blockedByRecording, .notReady]

    private func playback(_ meeting: String, playing: Bool = true, at: Double = 42, duration: Double? = 300) -> PlaybackValues {
        PlaybackValues(meetingID: meeting, isPlaying: playing, position: at, duration: duration)
    }

    /// Every gate x playback combination: the bar shows exactly when the gate shows the affordance.
    /// Mutation: PinnedPlayerModel.make, `guard gate.showsAffordance` -> `guard true` -> RED.
    func testBarShowsExactlyWhenTheGateShowsTheAffordance() {
        for gate in gates {
            for pb in [nil, playback(id), playback("other")] {
                let m = PinnedPlayerModel.make(gate: gate, playback: pb, meetingID: id, durationS: 300)
                XCTAssertEqual(m != nil, gate.showsAffordance, "\(gate) \(String(describing: pb))")
            }
        }
    }

    /// Idle: nothing plays (or another meeting plays): 0:00 of the manifest duration.
    /// Mutation: make, treat another meeting's playback as this one's -> RED.
    func testIdleShowsZeroAndTheManifestDuration() throws {
        for pb in [nil, playback("other")] {
            let m = try XCTUnwrap(PinnedPlayerModel.make(gate: .allowed, playback: pb, meetingID: id, durationS: 125))
            XCTAssertEqual(m.mode, .idle)
            XCTAssertFalse(m.isPlaying)
            XCTAssertEqual(m.position, 0)
            XCTAssertEqual(m.duration, 125)
            XCTAssertEqual(m.clockText, "0:00 / 2:05")
        }
        let unknown = try XCTUnwrap(PinnedPlayerModel.make(gate: .allowed, playback: nil, meetingID: id, durationS: nil))
        XCTAssertNil(unknown.duration)
        XCTAssertEqual(unknown.clockText, "0:00 / –:––")
    }

    /// Active: this meeting's player, its own duration wins once it knows it.
    func testActiveFollowsThePlayer() throws {
        let m = try XCTUnwrap(PinnedPlayerModel.make(gate: .allowed, playback: playback(id, playing: false, at: 61, duration: 290),
                                                     meetingID: id, durationS: 300))
        XCTAssertEqual(m.mode, .active)
        XCTAssertFalse(m.isPlaying)
        XCTAssertEqual(m.position, 61)
        XCTAssertEqual(m.duration, 290)
        let fallback = try XCTUnwrap(PinnedPlayerModel.make(gate: .allowed, playback: playback(id, duration: nil), meetingID: id, durationS: 300))
        XCTAssertEqual(fallback.duration, 300)
    }

    /// Blocked: the refusal reason, no transport, whatever the player says.
    /// Mutation: make, `.blockedByRecording` returns `.idle` -> RED.
    func testBlockedCarriesTheReasonAndIgnoresThePlayer() throws {
        for pb in [nil, playback(id)] {
            let m = try XCTUnwrap(PinnedPlayerModel.make(gate: .blockedByRecording, playback: pb, meetingID: id, durationS: 300))
            XCTAssertEqual(m.mode, .blocked(reason: .playBlockedRecording))
            XCTAssertFalse(m.isPlaying)
            XCTAssertEqual(m.position, 0)
        }
    }

    /// The idle play button starts from the beginning through the same path as a click on a line.
    func testStartTurnPlaysFromZero() {
        XCTAssertEqual(PlaybackPlan.start(turn: PinnedPlayerModel.startTurn, gate: .allowed), .play(from: 0))
    }

    // MARK: the window's layout

    private func info(_ status: MeetingInfo.Status, audioDeleted: Bool = false, transcript: String? = nil) -> MeetingInfo {
        MeetingInfo(id: id, status: status, transcriptMD: transcript, audioDeleted: audioDeleted, durationSeconds: 300)
    }

    /// The bar is the window's, not a tab's: the layout takes no tab, so it is the same in notes, transcript, speakers
    /// and the preview body. A finished call (the tabs body) and the wait for its transcript (the preview) both have it.
    /// Mutation: MeetingWindowLayout.of, `pinnedPlayer: nil` -> RED.
    func testBarIsPresentInTheTabsBodyAndInThePreview() throws {
        let done = info(.done, transcript: "x")
        XCTAssertEqual(MeetingBody.of(done, hasCaptions: true), .tabs)
        XCTAssertNotNil(MeetingWindowLayout.of(info: done, recordingRunning: false, playback: nil).pinnedPlayer)
        let waiting = info(.transcribing)
        XCTAssertEqual(MeetingBody.of(waiting, hasCaptions: true), .preview)
        XCTAssertNotNil(MeetingWindowLayout.of(info: waiting, recordingRunning: false, playback: nil).pinnedPlayer)
        // blocked while another recording runs, in both
        XCTAssertEqual(MeetingWindowLayout.of(info: waiting, recordingRunning: true, playback: nil).pinnedPlayer?.mode,
                       .blocked(reason: .playBlockedRecording))
    }

    /// Nothing to play, nothing shown: live recording, audio removed.
    func testNoBarWithoutAudio() {
        XCTAssertNil(MeetingWindowLayout.of(info: info(.recording), recordingRunning: true, playback: nil).pinnedPlayer)
        XCTAssertNil(MeetingWindowLayout.of(info: info(.done, audioDeleted: true), recordingRunning: false, playback: nil).pinnedPlayer)
    }

    /// A click on a preview caption starts the player, and the pinned bar shows it: idle before, active after.
    /// Mutation: restore the bottom inset and remove the pinned bar (layout.pinnedPlayer -> nil) -> RED.
    func testPlayTurnFromThePreviewShowsOnThePinnedBar() throws {
        let waiting = info(.transcribing)
        let before = MeetingWindowLayout.of(info: waiting, recordingRunning: false, playback: nil)
        XCTAssertEqual(before.pinnedPlayer?.mode, .idle)
        let caption = LiveCaption(seq: 3, channel: .them, start: 12, end: 14, text: "hello").asTurn(speaker: "Anna")
        guard case .play(let from) = PlaybackPlan.start(turn: caption, gate: before.gate) else { return XCTFail("click must play") }
        let after = MeetingWindowLayout.of(info: waiting, recordingRunning: false,
                                           playback: PlaybackValues(meetingID: id, isPlaying: true, position: from, duration: 300))
        let bar = try XCTUnwrap(after.pinnedPlayer)
        XCTAssertEqual(bar.mode, .active)
        XCTAssertTrue(bar.isPlaying)
        XCTAssertEqual(bar.position, 12)
    }
}
