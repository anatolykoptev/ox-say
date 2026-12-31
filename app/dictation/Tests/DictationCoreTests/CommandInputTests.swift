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
        func postKeyUp(keyCode: Int64) { ups.append(keyCode) }
        func postMouseUp(button: Int, x: Double, y: Double) {}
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

    /// Mutation: dropping `CommandEventMarker.mark` on the mouse events -> RED (the run would pause itself).
    func testAClickIsAMarkedMoveDownUpAtThePoint() {
        let sink = Sink()
        let release = ReleaseAll(poster: Poster())
        let input = CommandInput(release: release, sink: sink.take)
        XCTAssertTrue(input.click(at: CGPoint(x: 410, y: 220)))
        XCTAssertEqual(sink.events.map(\.type), [.mouseMoved, .leftMouseDown, .leftMouseUp])
        XCTAssertTrue(sink.events.allSatisfy(CommandEventMarker.isOurs))
        XCTAssertTrue(sink.events.allSatisfy { $0.location == CGPoint(x: 410, y: 220) })
        XCTAssertEqual(sink.events[1].getIntegerValueField(.mouseEventClickState), 1)
    }

    /// Mutation: removing the `stopped()` checks in `click` -> RED.
    func testAStopBeforeTheClickPostsNothingAndAStopAfterTheMoveLeavesNoButtonDown() {
        let sink = Sink()
        let input = CommandInput(release: ReleaseAll(poster: Poster()), stopped: { true }, sink: sink.take)
        XCTAssertFalse(input.click(at: .zero))
        XCTAssertTrue(sink.events.isEmpty)

        var stop = false
        let afterMove = CommandInput(release: ReleaseAll(poster: Poster()), stopped: { stop }, sink: { sink.take($0); stop = true })
        XCTAssertFalse(afterMove.click(at: .zero))
        XCTAssertEqual(sink.events.map(\.type), [.mouseMoved], "the press never went down")
    }

    func testTheButtonIsHeldInReleaseAllOnlyWhileItIsDown() {
        final class Buttons: ReleasePoster {
            var ups: [Int] = []
            func postKeyUp(keyCode: Int64) {}
            func postMouseUp(button: Int, x: Double, y: Double) { ups.append(button) }
        }
        let poster = Buttons()
        let release = ReleaseAll(poster: poster)
        let input = CommandInput(release: release, sink: { event in if event.type == .leftMouseDown { release.releaseAll() } })
        XCTAssertTrue(input.click(at: CGPoint(x: 1, y: 1)))
        XCTAssertEqual(poster.ups, [0], "a stop while the button is down lets it go")
        release.releaseAll()
        XCTAssertEqual(poster.ups, [0], "nothing is left held after the release")
    }
}
