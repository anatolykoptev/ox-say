import CoreGraphics
import XCTest
@testable import DictationCore

private func mouse(_ t: TimeInterval, ours: Bool = false) -> CommandEvent { CommandEvent(kind: .mouse, isOurs: ours, time: t) }
private func key(_ t: TimeInterval, code: Int64 = 0, flags: UInt64 = 0, ours: Bool = false) -> CommandEvent {
    CommandEvent(kind: .keyDown, keyCode: code, flags: flags, isOurs: ours, time: t)
}

final class TakeoverDetectorTests: XCTestCase {
    func testOurMarkedEventsNeverTrigger() {
        var d = TakeoverDetector()
        for i in 0...40 { XCTAssertFalse(d.feed(mouse(Double(i) * 0.1, ours: true))) }
        XCTAssertFalse(d.feed(key(5, ours: true)))
    }

    func testNinetyHundredthsOfMovementDoesNotStopAndOneSecondDoes() {
        var d = TakeoverDetector()
        for t in [0.0, 0.2, 0.4, 0.6, 0.8, 0.9] { XCTAssertFalse(d.feed(mouse(t)), "t=\(t)") }
        XCTAssertTrue(d.feed(mouse(1.0)))
    }

    func testAGapLongerThanAQuarterSecondResetsTheStreak() {
        var d = TakeoverDetector()
        for t in [0.0, 0.2, 0.4, 0.6, 0.8] { XCTAssertFalse(d.feed(mouse(t))) }
        XCTAssertFalse(d.feed(mouse(1.1)), "0.3 s gap: new streak")
        XCTAssertFalse(d.feed(mouse(1.3)))
        XCTAssertFalse(d.feed(mouse(2.0)), "0.7 s gap resets again")
        XCTAssertFalse(d.feed(mouse(2.2)))
    }

    func testAUserKeyStopsAtOnce() {
        var d = TakeoverDetector()
        XCTAssertTrue(d.feed(key(0.0)))
    }

    func testExemptChordIsIgnoredButTheSameKeyWithoutModifiersStops() {
        let command: UInt64 = 0x10_0000, shift: UInt64 = 0x2_0000
        let chord = CommandChord(keyCode: 49, modifiers: command | shift)
        var d = TakeoverDetector(exempt: chord)
        XCTAssertFalse(d.feed(key(0, code: 49, flags: command | shift)))
        XCTAssertFalse(d.feed(key(0.1, code: 49, flags: command | shift | 0x8_0000)), "extra modifiers still match")
        XCTAssertTrue(d.feed(key(0.2, code: 49)), "same key, no modifiers")
        XCTAssertTrue(d.feed(key(0.3, code: 49, flags: command)), "missing a required modifier")
        XCTAssertTrue(d.feed(key(0.4, code: 0, flags: command | shift)), "other key")
    }

    func testThresholdsAreInjectable() {
        var d = TakeoverDetector(streak: 0.5, gap: 0.1)
        XCTAssertFalse(d.feed(mouse(0)))
        XCTAssertFalse(d.feed(mouse(0.05)))
        XCTAssertFalse(d.feed(mouse(0.1)))
        XCTAssertFalse(d.feed(mouse(0.15)))
        XCTAssertFalse(d.feed(mouse(0.2)))
        for t in [0.25, 0.3, 0.35, 0.4, 0.45] { _ = d.feed(mouse(t)) }
        XCTAssertTrue(d.feed(mouse(0.5)))
    }
}

final class FocusRestoreTests: XCTestCase {
    private final class Fake: FocusSystem {
        var front: FocusApp?
        var activated: [FocusApp] = []
        var onActivate: ((FocusApp) -> Void)?
        func frontmost() -> FocusApp? { front }
        func activate(_ app: FocusApp) { activated.append(app); onActivate?(app) }
    }
    private let editor = FocusApp(pid: 10, bundleID: "ed", name: "Editor")
    private let other = FocusApp(pid: 20, bundleID: "ot", name: "Other")

    func testNoActivationWhenAlreadyFront() async throws {
        let sys = Fake(); sys.front = editor
        let f = FocusRestore(system: sys, clock: { 0 }, sleep: { _ in })
        f.remember()
        try await f.ensureFocus()
        XCTAssertTrue(sys.activated.isEmpty)
    }

    func testSucceedsWhenTheAppComesForwardWithinTheWindow() async throws {
        var now = 0.0
        let sys = Fake(); sys.front = editor
        let f = FocusRestore(system: sys, clock: { now }, sleep: { now += $0; if now >= 0.5 { sys.front = self.editor } })
        f.remember()
        sys.front = other
        try await f.ensureFocus()
        XCTAssertEqual(sys.activated, [editor])
        XCTAssertEqual(sys.front, editor)
    }

    func testFailsClosedAfterTwoSecondsWithTheAppNamed() async {
        var now = 0.0
        var sleeps = 0
        let sys = Fake(); sys.front = editor
        let f = FocusRestore(system: sys, clock: { now }, sleep: { now += $0; sleeps += 1 })
        f.remember()
        sys.front = other
        do {
            try await f.ensureFocus()
            XCTFail("must not succeed")
        } catch {
            XCTAssertEqual("\(error)", "could not return focus to Editor")
        }
        XCTAssertGreaterThanOrEqual(now, 2.0)
        XCTAssertLessThan(now, 2.05)
        XCTAssertGreaterThanOrEqual(sleeps, 99)
    }

    func testCancellationStopsWaitingAndFailsClosed() async {
        var sleeps = 0
        let sys = Fake(); sys.front = editor
        // Without the cancellation check the loop would spin (clock never advances) until this fake lets it succeed.
        let f = FocusRestore(system: sys, clock: { 0 }, sleep: { _ in sleeps += 1; if sleeps > 10_000 { sys.front = self.editor } })
        f.remember()
        sys.front = other
        let task = Task { try await f.ensureFocus() }
        task.cancel()
        do { try await task.value; XCTFail("must not succeed after cancel") } catch { XCTAssertEqual("\(error)", "could not return focus to Editor") }
        XCTAssertLessThan(sleeps, 10_000)
    }

    func testNothingRememberedFailsClosed() async {
        let f = FocusRestore(system: Fake(), clock: { 0 }, sleep: { _ in })
        do { try await f.ensureFocus(); XCTFail() } catch { XCTAssertTrue("\(error)".hasPrefix("could not return focus")) }
    }
}

private final class FakePoster: ReleasePoster {
    var log: [String] = []
    func postKeyUp(keyCode: Int64) { log.append("key\(keyCode)") }
    func postMouseUp(button: Int, x: Double, y: Double) { log.append("mouse\(button)@\(Int(x)),\(Int(y))") }
}

final class ReleaseAllTests: XCTestCase {
    func testReleasesExactlyWhatIsHeldAndIsIdempotent() {
        let p = FakePoster()
        let r = ReleaseAll(poster: p)
        r.keyDown(55); r.keyDown(8); r.keyDown(8); r.keyDown(9); r.keyUp(9)
        r.mouseDown(button: 0, x: 5, y: 6); r.mouseDown(button: 1, x: 1, y: 2); r.mouseUp(button: 1)
        r.releaseAll()
        XCTAssertEqual(p.log, ["key8", "key55", "mouse0@5,6"])
        r.releaseAll()
        XCTAssertEqual(p.log.count, 3)
    }
}

final class StopControllerTests: XCTestCase {
    private func make() -> (StopController, FakePoster, () -> [StopReason]) {
        let p = FakePoster()
        let r = ReleaseAll(poster: p)
        r.keyDown(55)
        var stops: [StopReason] = []
        let c = StopController(release: r) { stops.append($0) }
        c.start()
        return (c, p, { stops })
    }

    func testEmitsOnceThenReleases() {
        let (c, p, stops) = make()
        c.feed(key(0))
        c.feed(key(0.1))
        c.focusLost()
        XCTAssertEqual(stops(), [.userTookControl])
        XCTAssertEqual(p.log, ["key55"])
    }

    func testOurEventsAndALoneMouseBumpDoNothing() {
        let (c, p, stops) = make()
        c.feed(key(0, ours: true)); c.feed(mouse(0.1, ours: true)); c.feed(mouse(0.2))
        XCTAssertTrue(stops().isEmpty)
        XCTAssertTrue(p.log.isEmpty)
    }

    func testSustainedMovementStops() {
        let (c, _, stops) = make()
        for t in [0.0, 0.2, 0.4, 0.6, 0.8, 1.0] { c.feed(mouse(t)) }
        XCTAssertEqual(stops(), [.userTookControl])
    }

    func testFocusLostStopsOnce() {
        let (c, p, stops) = make()
        c.focusLost(); c.focusLost()
        XCTAssertEqual(stops(), [.focusLost])
        XCTAssertEqual(p.log, ["key55"])
    }

    func testStartResetsDetectorState() {
        let (c, _, stops) = make()
        for t in [0.0, 0.2, 0.4, 0.6, 0.8] { c.feed(mouse(t)) }
        c.finish()
        c.start()
        c.feed(mouse(1.0))
        XCTAssertTrue(stops().isEmpty, "a reused controller must not continue the old streak")
    }

    func testIgnoresEventsBeforeStartAndAfterFinish() {
        let (c, _, stops) = make()
        c.finish()
        c.feed(key(0))
        XCTAssertTrue(stops().isEmpty)
    }

    func testModelMessage() {
        XCTAssertEqual(StopController.modelMessage,
                       "user took control; earlier actions may already have taken effect — check the screen before repeating anything")
    }
}

final class CommandEventMarkerTests: XCTestCase {
    func testMarkedEventIsOursAndMapsToOurs() throws {
        // A private source and explicit flags: an event from live session state carries a modifier the person holds.
        let e = try XCTUnwrap(CGEvent(keyboardEventSource: CGEventSource(stateID: .privateState), virtualKey: 53, keyDown: true))
        e.flags = []
        XCTAssertFalse(CommandEventMarker.isOurs(e))
        XCTAssertEqual(CommandEvent(type: .keyDown, event: e, time: 1)?.isOurs, false)
        CommandEventMarker.mark(e)
        XCTAssertTrue(CommandEventMarker.isOurs(e))
        let mapped = CommandEvent(type: .keyDown, event: e, time: 1)
        XCTAssertEqual(mapped, CommandEvent(kind: .keyDown, keyCode: 53, flags: 0, isOurs: true, time: 1))
        XCTAssertNil(CommandEvent(type: .keyUp, event: e, time: 1))
        XCTAssertNil(CommandEvent(type: .flagsChanged, event: e, time: 1))
    }
}
