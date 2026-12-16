import CoreGraphics
import XCTest
@testable import DictationCore

/// Every event the run posts carries the marker; a key held at a stop is let go of. Events are collected, never posted.
final class CommandInputTests: XCTestCase {
    private final class Sink {
        var events: [CGEvent] = []
        func take(_ e: CGEvent) { events.append(e) }
    }
    private final class Poster: ReleasePoster {
        var ups: [Int64] = []
        func postKeyUp(keyCode: Int64) -> Bool { ups.append(keyCode); return true }
        func postMouseUp(button: Int, x: Double, y: Double) -> Bool { true }
    }

    /// Mutation: dropping `CommandEventMarker.mark` in `keyEvent` -> RED.
    func testAComboIsPostedAsMarkedDownAndUpWithItsModifiers() throws {
        let sink = Sink()
        let input = CommandInput(release: ReleaseAll(poster: Poster()), sink: sink.take)
        input.post(KeyCombo(modifiers: [.command, .shift], keyCode: 45))
        XCTAssertEqual(sink.events.count, 2)
        for event in sink.events {
            XCTAssertTrue(CommandEventMarker.isOurs(event))
            XCTAssertEqual(event.getIntegerValueField(.keyboardEventKeycode), 45)
            XCTAssertTrue(event.flags.contains(.maskCommand) && event.flags.contains(.maskShift))
        }
        XCTAssertEqual(sink.events.map(\.type), [.keyDown, .keyUp])
    }

    func testTypedTextIsMarkedAndChunkedAndLongTextTypesToo() {
        let sink = Sink()
        let input = CommandInput(release: ReleaseAll(poster: Poster()), sink: sink.take)
        input.type("hello")
        XCTAssertEqual(sink.events.count, 2)
        sink.events = []
        input.paste(String(repeating: "x", count: 45)) // 3 chunks of at most 20 units, a down and an up each
        XCTAssertEqual(sink.events.count, 6)
        XCTAssertTrue(sink.events.allSatisfy(CommandEventMarker.isOurs))
    }

    /// Mutation: removing the per-chunk `stopped()` check -> all six events post -> RED.
    func testATypedTextStopsAtTheChunkWhereTheStopLanded() {
        let sink = Sink()
        var stop = false
        let input = CommandInput(release: ReleaseAll(poster: Poster()), stopped: { stop }, sink: { sink.take($0); stop = sink.events.count >= 2 })
        input.type(String(repeating: "x", count: 45))
        XCTAssertEqual(sink.events.count, 2, "one chunk posted, then the stop ended the text")
    }

    func testAKeyIsHeldInReleaseAllWhileItIsBeingPostedAndNotAfter() {
        let poster = Poster()
        let release = ReleaseAll(poster: poster)
        let input = CommandInput(release: release, sink: { _ in release.releaseAll() })
        input.post(KeyCombo(keyCode: 36)) // a stop lands while the key is down
        XCTAssertEqual(poster.ups, [36])
        release.releaseAll()
        XCTAssertEqual(poster.ups, [36], "nothing is left held after the key went up")
    }

    func testTheReleasePosterMarksItsEvents() {
        let sink = Sink()
        let poster = CommandReleasePoster(sink: sink.take)
        poster.postKeyUp(keyCode: 12)
        poster.postMouseUp(button: 0, x: 5, y: 5)
        XCTAssertEqual(sink.events.count, 2)
        XCTAssertTrue(sink.events.allSatisfy(CommandEventMarker.isOurs))
    }
}
