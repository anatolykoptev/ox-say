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
    /// While true every release fails and posts nothing.
    var failing = false
    func postKeyUp(keyCode: Int64) -> Bool {
        if failing { return false }
        log.append("key\(keyCode)"); return true
    }
    func postMouseUp(button: Int, x: Double, y: Double) -> Bool {
        if failing { return false }
        log.append("mouse\(button)@\(Int(x)),\(Int(y))"); return true
    }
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

private func move(_ t: TimeInterval, dx: Double, dy: Double = 0) -> CommandEvent {
    CommandEvent(kind: .mouseMove, isOurs: false, time: t, dx: dx, dy: dy)
}

final class StopLayerFailClosedTests: XCTestCase {
    /// Mutation: TakeoverDetector.feed, drop the `isRepeat` early return -> RED.
    func testAnAutorepeatIsHeldNotANewTakeover() {
        let d = TakeoverDetector()
        XCTAssertEqual(d.feed(CommandEvent(kind: .keyDown, keyCode: 0, isOurs: false, time: 0, isRepeat: true)), .held)
        XCTAssertEqual(d.feed(CommandEvent(kind: .keyDown, keyCode: 53, isOurs: false, time: 0, isRepeat: true)), .held,
                       "a held Esc does not stop twice")
        XCTAssertEqual(d.feed(key(0)), .pause)
    }

    /// Mutation: StopController.feed, drop the `.held` branch -> RED (a repeat after resume pauses again).
    func testARepeatAfterResumeDoesNotPauseAgainButKeepsAPauseAlive() {
        let p = FakePoster()
        var now = 0.0
        var pauses = 0
        let c = StopController(release: ReleaseAll(poster: p), clock: { now }, onPause: { pauses += 1 }, onStop: { _ in })
        c.start()
        c.feed(key(0))
        now = 5
        c.feed(CommandEvent(kind: .keyDown, isOurs: false, time: 5, isRepeat: true))
        XCTAssertEqual(c.lastInput, 5, "the person still holds the key: the quiet restarts")
        c.resume()
        now = 6
        c.feed(CommandEvent(kind: .keyDown, isOurs: false, time: 6, isRepeat: true))
        XCTAssertEqual(pauses, 1)
        XCTAssertFalse(c.halted)
        XCTAssertEqual(c.lastInput, -.infinity)
    }

    /// Mutation: TakeoverDetector, compare against 0 instead of `deadband` -> RED.
    func testASmallPointerBrushIsNotATakeoverAndALargerMotionIs() {
        let d = TakeoverDetector()
        XCTAssertEqual(d.feed(move(0, dx: 2)), .none)
        XCTAssertEqual(d.feed(move(0.05, dx: 2)), .none, "4 pt so far")
        XCTAssertEqual(d.feed(move(0.1, dx: 3)), .pause, "7 pt adds up past the deadband")
        let e = TakeoverDetector()
        XCTAssertEqual(e.feed(move(0, dx: 40)), .pause)
    }

    /// Mutation: TakeoverDetector, drop the `motionGap` reset -> RED (slow drift adds up over minutes).
    func testSlowDriftDoesNotAddUp() {
        let d = TakeoverDetector()
        for i in 0..<20 { XCTAssertEqual(d.feed(move(Double(i), dx: 2)), .none) }
    }

    func testClicksAndScrollsAreNeverUnderTheDeadband() {
        XCTAssertEqual(TakeoverDetector().feed(mouse(0)), .pause)
    }

    /// Mutation: CommandEvent.init(type:), map a move to `.mouse` -> RED.
    func testAMoveEventCarriesItsDelta() {
        let e = CGEvent(mouseEventSource: nil, mouseType: .mouseMoved, mouseCursorPosition: .zero, mouseButton: .left)!
        e.setDoubleValueField(.mouseEventDeltaX, value: 3)
        e.setDoubleValueField(.mouseEventDeltaY, value: -4)
        XCTAssertEqual(CommandEvent(type: .mouseMoved, event: e, time: 1), CommandEvent(kind: .mouseMove, isOurs: false, time: 1, dx: 3, dy: -4))
        let k = CGEvent(keyboardEventSource: nil, virtualKey: 0, keyDown: true)!
        k.setIntegerValueField(.keyboardEventAutorepeat, value: 1)
        XCTAssertEqual(CommandEvent(type: .keyDown, event: k, time: 1)?.isRepeat, true)
    }

    private func make() -> (StopController, FakePoster) {
        let p = FakePoster()
        let r = ReleaseAll(poster: p)
        r.keyDown(55)
        let c = StopController(release: r, onStop: { _ in })
        c.start()
        return (c, p)
    }

    /// Mutation: ReleaseAll.releaseAll, drop the re-keeping of failed releases -> RED (a retry finds nothing held).
    func testAFailedReleaseStaysHeldInTheBooksForARetry() {
        let p = FakePoster()
        let r = ReleaseAll(poster: p)
        r.keyDown(55)
        p.failing = true
        XCTAssertFalse(r.releaseAll())
        p.failing = false
        XCTAssertTrue(r.releaseAll())
        XCTAssertEqual(p.log, ["key55"])
    }

    /// Mutation: StopController.letGo, ignore the result of `releaseAll()` -> RED.
    func testAFailedReleaseKeepsThePauseUntilARetrySucceeds() {
        let (c, p) = make()
        p.failing = true
        c.feed(key(0))
        c.resume()
        XCTAssertTrue(c.isPaused, "keys may still be down: no resume")
        XCTAssertTrue(c.halted)
        p.failing = false
        c.resume()
        XCTAssertFalse(c.halted)
        XCTAssertEqual(p.log, ["key55"])
    }

    /// Mutation: StopController.finish, call `release.releaseAll()` directly instead of `letGo()` -> RED.
    func testARunThatEndsWithAFailedReleaseEndsPausedNotRunning() {
        let (c, p) = make()
        p.failing = true
        c.finish()
        XCTAssertTrue(c.halted)
        XCTAssertTrue(c.isPaused)
    }

    /// Mutation: StopController.stop, call `release.releaseAll()` directly instead of `letGo()` -> RED.
    func testAStopWithAFailedReleaseLeavesTheRunHalted() {
        let (c, p) = make()
        p.failing = true
        c.feed(key(0, code: 53))
        XCTAssertEqual(c.reason, .userStopped)
        XCTAssertTrue(c.isPaused)
    }
}
