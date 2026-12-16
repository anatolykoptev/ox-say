import CoreGraphics
import XCTest
@testable import DictationCore

private func mouse(_ t: TimeInterval, ours: Bool = false) -> CommandEvent { CommandEvent(kind: .mouse, isOurs: ours, time: t) }
private func key(_ t: TimeInterval, code: Int64 = 0, flags: UInt64 = 0, ours: Bool = false) -> CommandEvent {
    CommandEvent(kind: .keyDown, keyCode: code, flags: flags, isOurs: ours, time: t)
}

final class TakeoverDetectorTests: XCTestCase {
    private let escape: Int64 = 53

    func testOurMarkedEventsNeverCount() {
        let d = TakeoverDetector()
        for i in 0...40 { XCTAssertEqual(d.feed(mouse(Double(i) * 0.1, ours: true)), .none) }
        XCTAssertEqual(d.feed(key(5, ours: true)), .none)
        XCTAssertEqual(d.feed(key(6, code: escape, ours: true)), .none, "our own Esc is not the person's")
    }

    /// The person acts, the run waits: any key or any mouse action pauses at once, no streak to build up.
    func testAnyUserKeyOrMouseActionPausesAtOnce() {
        let d = TakeoverDetector()
        XCTAssertEqual(d.feed(key(0)), .pause)
        XCTAssertEqual(d.feed(mouse(0)), .pause)
    }

    func testEscapeStopsForGood() {
        let d = TakeoverDetector()
        XCTAssertEqual(d.feed(key(0, code: escape)), .stop)
        XCTAssertEqual(d.feed(key(0, code: escape, flags: 0x10_0000)), .stop, "with a modifier too")
        XCTAssertEqual(d.feed(key(0, code: 36)), .pause, "Return is only a key")
    }

    func testExemptChordIsIgnoredButTheSameKeyWithoutModifiersPauses() {
        let command: UInt64 = 0x10_0000, shift: UInt64 = 0x2_0000
        let chord = CommandChord(keyCode: 49, modifiers: command | shift)
        let d = TakeoverDetector(exempt: chord)
        XCTAssertEqual(d.feed(key(0, code: 49, flags: command | shift)), .none)
        XCTAssertEqual(d.feed(key(0.1, code: 49, flags: command | shift | 0x8_0000)), .none, "extra modifiers still match")
        XCTAssertEqual(d.feed(key(0.2, code: 49)), .pause, "same key, no modifiers")
        XCTAssertEqual(d.feed(key(0.3, code: 49, flags: command)), .pause, "missing a required modifier")
        XCTAssertEqual(d.feed(key(0.4, code: 0, flags: command | shift)), .pause, "other key")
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
    private final class Box {
        var stops: [StopReason] = []
        var pauses = 0
        var now = 0.0
    }

    private func make(exempt: CommandChord? = nil) -> (StopController, FakePoster, Box) {
        let p = FakePoster()
        let r = ReleaseAll(poster: p)
        r.keyDown(55)
        let box = Box()
        let c = StopController(takeover: TakeoverDetector(exempt: exempt), release: r, clock: { box.now },
                               onPause: { box.pauses += 1 }, onStop: { box.stops.append($0) })
        c.start()
        return (c, p, box)
    }

    /// Mutation: StopController.feed, drop the `releaseAll()` on the pause path -> RED (keys stay held).
    func testTheFirstInputPausesOnceReleasesAndHaltsTheRun() {
        let (c, p, box) = make()
        XCTAssertFalse(c.halted)
        c.feed(key(0)); c.feed(mouse(0.1)); c.feed(key(0.2))
        XCTAssertEqual(box.pauses, 1, "one transition, not one call per event")
        XCTAssertEqual(p.log, ["key55"])
        XCTAssertTrue(c.isPaused)
        XCTAssertTrue(c.halted, "the executor's stop check covers a pause: nothing more is posted")
        XCTAssertNil(c.reason, "a pause is not a stop")
        XCTAssertTrue(box.stops.isEmpty)
    }

    func testInputWhilePausedKeepsTheQuietClockMoving() {
        let (c, _, box) = make()
        box.now = 10; c.feed(mouse(0))
        XCTAssertEqual(c.lastInput, 10)
        box.now = 11.2; c.feed(mouse(0))
        XCTAssertEqual(c.lastInput, 11.2)
        box.now = 12; c.feed(key(0, ours: true))
        XCTAssertEqual(c.lastInput, 11.2, "our own events do not move it")
    }

    func testResumeLetsTheRunGoAndTheNextInputPausesAgain() {
        let (c, _, box) = make()
        c.feed(key(0))
        c.resume()
        XCTAssertFalse(c.isPaused)
        XCTAssertFalse(c.halted)
        c.feed(mouse(1))
        XCTAssertEqual(box.pauses, 2)
        XCTAssertTrue(c.halted)
    }

    func testEscapeStopsAsUserStoppedOnceEvenWhilePaused() {
        let (c, p, box) = make()
        c.feed(key(0))
        c.feed(key(0.1, code: 53))
        c.feed(key(0.2, code: 53))
        c.focusLost()
        XCTAssertEqual(box.stops, [.userStopped])
        XCTAssertEqual(c.reason, .userStopped)
        XCTAssertEqual(p.log, ["key55"])
    }

    func testOurEventsAndTheExemptChordDoNothing() {
        let chord = CommandChord(keyCode: 49, modifiers: 0x40000 | 0x20000)
        let (c, p, box) = make(exempt: chord)
        c.feed(key(0, ours: true)); c.feed(mouse(0.1, ours: true)); c.feed(key(0.2, code: 49, flags: 0x40000 | 0x20000))
        XCTAssertEqual(box.pauses, 0)
        XCTAssertTrue(box.stops.isEmpty)
        XCTAssertTrue(p.log.isEmpty)
        XCTAssertFalse(c.halted)
    }

    /// While a question waits for its answer, reaching for the Yes button must not pause the run.
    func testInputWhileAnAnswerIsAwaitedIsIgnored() {
        let (c, _, box) = make()
        c.waiting(true)
        c.feed(mouse(0)); c.feed(key(0.1))
        XCTAssertEqual(box.pauses, 0)
        XCTAssertFalse(c.halted)
        c.feed(key(0.2, code: 53))
        XCTAssertEqual(box.stops, [.userStopped], "Esc still stops")
        let (d, _, box2) = make()
        d.waiting(true); d.waiting(false)
        d.feed(mouse(0))
        XCTAssertEqual(box2.pauses, 1)
    }

    func testFocusLostStopsOnce() {
        let (c, p, box) = make()
        c.focusLost(); c.focusLost()
        XCTAssertEqual(box.stops, [.focusLost])
        XCTAssertEqual(p.log, ["key55"])
        XCTAssertTrue(c.halted)
    }

    func testStartClearsAPauseOfAnEarlierRun() {
        let (c, _, box) = make()
        c.feed(mouse(0))
        c.finish()
        c.start()
        XCTAssertFalse(c.halted)
        c.feed(mouse(1))
        XCTAssertEqual(box.pauses, 2)
    }

    func testIgnoresEventsBeforeStartAndAfterFinish() {
        let (c, _, box) = make()
        c.finish()
        c.feed(key(0)); c.feed(key(0, code: 53))
        XCTAssertEqual(box.pauses, 0)
        XCTAssertTrue(box.stops.isEmpty)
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
