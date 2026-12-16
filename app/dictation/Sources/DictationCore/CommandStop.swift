import Foundation

public enum StopReason: String, Equatable {
    case focusLost
    /// The pill's Stop button or Esc: the person ended the run on purpose.
    case userStopped
    /// The person kept the run paused for longer than `CommandSession.pauseLimit`.
    case pauseTimeout
}

/// Posts the releases. The real poster (the session's) must mark every event it
/// posts with `CommandEventMarker`, or the stop layer will read the release as
/// the person's input.
public protocol ReleasePoster {
    func postKeyUp(keyCode: Int64)
    func postMouseUp(button: Int, x: Double, y: Double)
}

/// Tracks the keys and buttons a run holds down, so a stop can let go of all of them.
/// Called from the executor's thread and from the stop path; state is locked.
public final class ReleaseAll {
    private let lock = NSLock()
    private var keys: [Int64] = []
    private var buttons: [Int: (x: Double, y: Double)] = [:]
    private let poster: ReleasePoster

    public init(poster: ReleasePoster) { self.poster = poster }

    public func keyDown(_ keyCode: Int64) {
        lock.lock(); defer { lock.unlock() }
        if !keys.contains(keyCode) { keys.append(keyCode) }
    }
    public func keyUp(_ keyCode: Int64) {
        lock.lock(); defer { lock.unlock() }
        keys.removeAll { $0 == keyCode }
    }
    public func mouseDown(button: Int, x: Double, y: Double) {
        lock.lock(); defer { lock.unlock() }
        buttons[button] = (x, y)
    }
    public func mouseUp(button: Int) {
        lock.lock(); defer { lock.unlock() }
        buttons[button] = nil
    }

    /// Idempotent: a second call finds nothing held.
    public func releaseAll() {
        lock.lock()
        let heldKeys = keys.reversed() as [Int64]
        let heldButtons = buttons
        keys = []
        buttons = [:]
        lock.unlock()
        for key in heldKeys { poster.postKeyUp(keyCode: key) }
        for (button, at) in heldButtons.sorted(by: { $0.key < $1.key }) {
            poster.postMouseUp(button: button, x: at.x, y: at.y)
        }
    }
}

/// Ties the detector to one run. The person's first input pauses it (`onPause` once, keys released, `halted` true so
/// the executor posts nothing more); further input only moves `lastInput`, which the session reads to judge the quiet.
/// Esc or the session's `focusLost` emit one `StopReason`. `feed` comes from the event monitor (main thread),
/// `resume`/`waiting`/`finish` from the session, `focusLost` from the executor; state is locked and the callbacks run
/// outside the lock.
public final class StopController {
    private let lock = NSLock()
    private let takeover: TakeoverDetector
    private let release: ReleaseAll
    private let clock: () -> TimeInterval
    private let onPause: () -> Void
    private let onStop: (StopReason) -> Void
    private var active = false
    private var answering = false
    private var paused = false
    private var input = -TimeInterval.infinity
    private var stopReason: StopReason?
    public var reason: StopReason? { lock.lock(); defer { lock.unlock() }; return stopReason }
    public var isPaused: Bool { lock.lock(); defer { lock.unlock() }; return paused }
    /// The executor's stop check: stopped, or paused (the person has the mouse and keyboard).
    public var halted: Bool { lock.lock(); defer { lock.unlock() }; return stopReason != nil || paused }
    /// When the person last acted (the clock's time); `-infinity` before any input.
    public var lastInput: TimeInterval { lock.lock(); defer { lock.unlock() }; return input }

    public init(takeover: TakeoverDetector = TakeoverDetector(), release: ReleaseAll,
                clock: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
                onPause: @escaping () -> Void = {}, onStop: @escaping (StopReason) -> Void) {
        self.takeover = takeover
        self.release = release
        self.clock = clock
        self.onPause = onPause
        self.onStop = onStop
    }

    public func start() {
        lock.lock(); defer { lock.unlock() }
        active = true
        answering = false
        paused = false
        input = -.infinity
        stopReason = nil
    }

    public func feed(_ event: CommandEvent) {
        let verdict = takeover.feed(event)
        guard verdict != .none else { return }
        if verdict == .stop { return stop(.userStopped) }
        lock.lock()
        guard active, !answering, stopReason == nil else { lock.unlock(); return }
        input = clock()
        let first = !paused
        paused = true
        lock.unlock()
        guard first else { return }
        release.releaseAll()
        onPause()
    }

    /// The quiet is over: the run may post again, and the next input pauses it afresh.
    public func resume() {
        lock.lock(); paused = false; input = -.infinity; lock.unlock()
    }

    /// A question waits for the person's answer: reaching for its button is not a pause. Esc still stops.
    public func waiting(_ on: Bool) {
        lock.lock(); answering = on; lock.unlock()
    }

    /// The focus could not be returned before posting keys.
    public func focusLost() { stop(.focusLost) }

    /// Normal end of a run: no reason, nothing emitted, still lets go of everything.
    public func finish() {
        lock.lock(); active = false; paused = false; lock.unlock()
        release.releaseAll()
    }

    private func stop(_ why: StopReason) {
        lock.lock()
        guard active else { lock.unlock(); return }
        active = false
        stopReason = why
        lock.unlock()
        release.releaseAll()
        onStop(why)
    }
}
